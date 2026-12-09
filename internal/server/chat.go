package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/store"
)

// Live chat between client-portal visitors and technicians, with an
// optional AI assistant (see ai.go) that can answer when nobody is around.
//
// Visitors have no account: starting a chat returns a random token that the
// portal keeps in the browser and sends as the X-Chat-Token header.

const (
	maxChatMsg        = 4000
	chatIdleClose     = 24 * time.Hour
	presenceWindow    = 3 * time.Minute
	maxChatMessages   = 200000
	defaultAIAutoWait = 120
)

// ---------- technician presence ----------

var presence sync.Map // user id -> time.Time of last authenticated request

func markPresent(u *authUser) {
	if u != nil && u.Role != store.RoleReadOnly {
		presence.Store(u.ID, time.Now())
	}
}

// techOnline reports whether any technician/admin used the console recently.
func techOnline() bool {
	online := false
	presence.Range(func(_, v any) bool {
		if time.Since(v.(time.Time)) < presenceWindow {
			online = true
			return false
		}
		return true
	})
	return online
}

// ---------- shared helpers ----------

func (s *Server) addChatMsgLocked(st *store.State, sess *store.ChatSession, from, author, body string) *store.ChatMessage {
	now := time.Now().Unix()
	m := &store.ChatMessage{ID: st.NextID("chat_message"), SessionID: sess.ID, From: from, Author: author, Body: body, Created: now}
	st.ChatMessages[m.ID] = m
	sess.Updated = now
	switch from {
	case "visitor":
		sess.LastVisitorAt = now
	case "staff", "ai":
		sess.LastStaffAt = now
	}
	if len(st.ChatMessages) > maxChatMessages {
		ids := sortedKeys(st.ChatMessages)
		for _, id := range ids[:len(ids)-maxChatMessages] {
			delete(st.ChatMessages, id)
		}
	}
	return m
}

func chatMessagesLocked(st *store.State, sessionID, after int64) []store.ChatMessage {
	out := []store.ChatMessage{}
	for _, m := range st.ChatMessages {
		if m.SessionID == sessionID && m.ID > after {
			out = append(out, *m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func transcriptLocked(st *store.State, sess *store.ChatSession) string {
	var b strings.Builder
	for _, m := range chatMessagesLocked(st, sess.ID, 0) {
		who := m.Author
		if who == "" {
			who = m.From
		}
		fmt.Fprintf(&b, "[%s] %s: %s\n", time.Unix(m.Created, 0).Format("15:04"), who, m.Body)
	}
	return b.String()
}

// chatToTicketLocked creates (once) a ticket holding the chat transcript.
func (s *Server) chatToTicketLocked(st *store.State, sess *store.ChatSession, reason string) *store.Ticket {
	if t := st.Tickets[sess.TicketID]; t != nil {
		return t
	}
	subject := "Chat with " + sess.VisitorName
	for _, m := range chatMessagesLocked(st, sess.ID, 0) {
		if m.From == "visitor" {
			subject = truncate(m.Body, 80)
			break
		}
	}
	body := fmt.Sprintf("Created from live chat #%d (%s).\nVisitor: %s <%s>\n", sess.ID, reason, sess.VisitorName, sess.VisitorEmail)
	if sess.Computer != "" {
		body += "Computer: " + sess.Computer + "\n"
	}
	body += "\n--- Transcript ---\n" + transcriptLocked(st, sess)
	t := s.newTicketLocked(st, sess.ClientID, sess.DeviceID, subject, body, "chat", "normal", sess.VisitorName, sess.VisitorEmail)
	sess.TicketID = t.ID
	return t
}

func publicSession(sess store.ChatSession) store.ChatSession {
	sess.TokenHash = ""
	return sess
}

// ---------- portal (visitor) endpoints ----------

var chatStartLimiter = newRateLimiter(5, 10*time.Minute)
var chatSendLimiter = newRateLimiter(40, time.Minute)

func (s *Server) chatSettings() store.Settings {
	var set store.Settings
	s.db.View(func(st *store.State) { set = st.Settings })
	return set
}

func (s *Server) handlePortalChatStatus(w http.ResponseWriter, r *http.Request) {
	c, _ := s.portalClient(r.PathValue("key"))
	if c == nil {
		http.NotFound(w, r)
		return
	}
	set := s.chatSettings()
	writeJSON(w, 200, map[string]bool{"chat_enabled": set.ChatEnabled, "tech_online": techOnline(), "ai_enabled": s.aiReady(set)})
}

// visitorSession resolves the X-Chat-Token header to a session of this client.
func (s *Server) visitorSession(r *http.Request, clientID int64) (store.ChatSession, bool) {
	tok := r.Header.Get("X-Chat-Token")
	var out store.ChatSession
	ok := false
	if tok == "" {
		return out, false
	}
	h := sha256Hex(tok)
	s.db.View(func(st *store.State) {
		for _, cs := range st.ChatSessions {
			if cs.ClientID == clientID && constEq(cs.TokenHash, h) {
				out, ok = *cs, true
				return
			}
		}
	})
	return out, ok
}

func (s *Server) handlePortalChatStart(w http.ResponseWriter, r *http.Request) {
	c, _ := s.portalClient(r.PathValue("key"))
	if c == nil {
		http.NotFound(w, r)
		return
	}
	set := s.chatSettings()
	if !set.ChatEnabled {
		writeErr(w, 403, "chat is not enabled")
		return
	}
	if !chatStartLimiter.allow(clientIP(r)) {
		writeErr(w, 429, "too many chats started from your network, please try again later")
		return
	}
	var in struct {
		Name, Email, Computer, Message, Mode string
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	in.Name, in.Email, in.Message = strings.TrimSpace(in.Name), strings.TrimSpace(in.Email), strings.TrimSpace(in.Message)
	if in.Name == "" || in.Message == "" {
		writeErr(w, 400, "name and message are required")
		return
	}
	if _, err := mail.ParseAddress(in.Email); err != nil {
		writeErr(w, 400, "please enter a valid email so we can follow up")
		return
	}
	mode := "human"
	if in.Mode == "ai" && s.aiReady(set) {
		mode = "ai"
	}
	tok := "chat_" + randToken(24)
	var id int64
	var note *notification
	s.db.Update(func(st *store.State) error {
		now := time.Now().Unix()
		sess := &store.ChatSession{ID: st.NextID("chat_session"), ClientID: c.ID, TokenHash: sha256Hex(tok),
			VisitorName: truncate(in.Name, 100), VisitorEmail: truncate(in.Email, 200), Computer: truncate(strings.TrimSpace(in.Computer), 100),
			Status: "open", Mode: mode, Created: now, Updated: now}
		for _, d := range st.Devices {
			if sess.Computer != "" && d.ClientID == c.ID && (strings.EqualFold(d.Hostname, sess.Computer) || strings.EqualFold(d.DisplayName, sess.Computer)) {
				sess.DeviceID = d.ID
			}
		}
		st.ChatSessions[sess.ID] = sess
		s.addChatMsgLocked(st, sess, "visitor", sess.VisitorName, truncate(in.Message, maxChatMsg))
		if mode == "human" {
			wait := "A technician will be with you shortly."
			if !techOnline() {
				wait = "No technician is online right now. Leave your details here and we'll reply as soon as possible."
				if s.aiReady(set) {
					wait += " You can also ask our AI assistant for help in the meantime."
				}
			}
			s.addChatMsgLocked(st, sess, "system", "", wait)
		}
		id = sess.ID
		note = &notification{subject: fmt.Sprintf("New chat from %s (%s)", sess.VisitorName, c.Name), body: in.Message}
		return nil
	})
	s.notify(note.subject, note.body)
	if mode == "ai" {
		go s.aiRespond(id)
	}
	writeJSON(w, 201, map[string]any{"token": tok, "session_id": id})
}

func (s *Server) handlePortalChatSend(w http.ResponseWriter, r *http.Request) {
	c, _ := s.portalClient(r.PathValue("key"))
	if c == nil {
		http.NotFound(w, r)
		return
	}
	sess, ok := s.visitorSession(r, c.ID)
	if !ok {
		writeErr(w, 401, "chat not found")
		return
	}
	if !chatSendLimiter.allow(fmt.Sprint("chat", sess.ID)) {
		writeErr(w, 429, "slow down a little")
		return
	}
	var in struct{ Body string }
	if err := readJSON(r, &in); err != nil || strings.TrimSpace(in.Body) == "" {
		writeErr(w, 400, "message required")
		return
	}
	var mode string
	err := s.db.Update(func(st *store.State) error {
		cs := st.ChatSessions[sess.ID]
		if cs == nil || cs.Status != "open" {
			return errors.New("this chat has ended — start a new one")
		}
		s.addChatMsgLocked(st, cs, "visitor", cs.VisitorName, truncate(strings.TrimSpace(in.Body), maxChatMsg))
		mode = cs.Mode
		return nil
	})
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	if mode == "ai" {
		go s.aiRespond(sess.ID)
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handlePortalChatPoll(w http.ResponseWriter, r *http.Request) {
	c, _ := s.portalClient(r.PathValue("key"))
	if c == nil {
		http.NotFound(w, r)
		return
	}
	sess, ok := s.visitorSession(r, c.ID)
	if !ok {
		writeErr(w, 401, "chat not found")
		return
	}
	after := qInt(r, "after", 0)
	var msgs []store.ChatMessage
	var cur store.ChatSession
	s.db.View(func(st *store.State) {
		cur = *st.ChatSessions[sess.ID]
		msgs = chatMessagesLocked(st, sess.ID, after)
	})
	writeJSON(w, 200, map[string]any{
		"status": cur.Status, "mode": cur.Mode, "ticket_id": cur.TicketID, "ai_typing": cur.AIBusy,
		"tech_online": techOnline(), "ai_enabled": s.aiReady(s.chatSettings()), "messages": msgs,
	})
}

func (s *Server) handlePortalChatAction(w http.ResponseWriter, r *http.Request) {
	c, _ := s.portalClient(r.PathValue("key"))
	if c == nil {
		http.NotFound(w, r)
		return
	}
	sess, ok := s.visitorSession(r, c.ID)
	if !ok {
		writeErr(w, 401, "chat not found")
		return
	}
	var in struct{ Action string }
	readJSON(r, &in)
	set := s.chatSettings()
	var note *notification
	var runAI bool
	err := s.db.Update(func(st *store.State) error {
		cs := st.ChatSessions[sess.ID]
		if cs == nil || cs.Status != "open" {
			return errors.New("this chat has ended")
		}
		switch in.Action {
		case "ai":
			if !s.aiReady(set) {
				return errors.New("the AI assistant is not available")
			}
			cs.Mode, cs.HumanRequested = "ai", false
			s.addChatMsgLocked(st, cs, "system", "", "You're now chatting with our AI assistant. You can ask for a technician at any time.")
			runAI = cs.LastVisitorAt > cs.LastStaffAt
		case "human":
			cs.Mode, cs.HumanRequested = "human", true
			msg := "We've asked a technician to join."
			if !techOnline() {
				t := s.chatToTicketLocked(st, cs, "visitor asked for a technician")
				msg = fmt.Sprintf("No technician is online right now, so we've created ticket #%d with this conversation. We'll email you at %s.", t.ID, cs.VisitorEmail)
			}
			s.addChatMsgLocked(st, cs, "system", "", msg)
			note = &notification{subject: fmt.Sprintf("Chat #%d: %s is asking for a technician (%s)", cs.ID, cs.VisitorName, clientName(st, cs.ClientID)), body: transcriptLocked(st, cs)}
		case "ticket":
			t := s.chatToTicketLocked(st, cs, "requested by visitor")
			s.addChatMsgLocked(st, cs, "system", "", fmt.Sprintf("Ticket #%d created. We'll follow up by email at %s.", t.ID, cs.VisitorEmail))
		case "close":
			cs.Status = "closed"
			s.addChatMsgLocked(st, cs, "system", "", "Chat ended by visitor.")
		default:
			return errors.New("unknown action")
		}
		return nil
	})
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if note != nil {
		s.notify(note.subject, note.body)
	}
	if runAI {
		go s.aiRespond(sess.ID)
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---------- console (technician) endpoints ----------

type chatRow struct {
	store.ChatSession
	ClientName   string `json:"client_name"`
	AssigneeName string `json:"assignee_name"`
	LastMessage  string `json:"last_message"`
	LastFrom     string `json:"last_from"`
	Unread       int    `json:"unread"`
	Waiting      bool   `json:"waiting"` // visitor spoke last and nobody answered
}

func chatRowLocked(st *store.State, cs *store.ChatSession) chatRow {
	row := chatRow{ChatSession: publicSession(*cs), ClientName: clientName(st, cs.ClientID)}
	if cs.AssignedUserID != 0 {
		row.AssigneeName = userName(st, cs.AssignedUserID)
	}
	var last *store.ChatMessage
	for _, m := range st.ChatMessages {
		if m.SessionID != cs.ID {
			continue
		}
		if m.From == "visitor" && m.ID > cs.StaffSeenID {
			row.Unread++
		}
		if m.From != "system" && (last == nil || m.ID > last.ID) {
			last = m
		}
	}
	if last != nil {
		row.LastMessage, row.LastFrom = truncate(last.Body, 120), last.From
	}
	row.Waiting = cs.Status == "open" && cs.Mode == "human" && cs.LastVisitorAt > cs.LastStaffAt
	return row
}

func countWaitingChats(st *store.State) int {
	n := 0
	for _, cs := range st.ChatSessions {
		if cs.Status == "open" && cs.Mode == "human" && cs.LastVisitorAt > cs.LastStaffAt {
			n++
		}
	}
	return n
}

func (s *Server) handleListChats(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	out := []chatRow{}
	s.db.View(func(st *store.State) {
		for _, cs := range st.ChatSessions {
			if (status == "" || status == "open") && cs.Status != "open" {
				continue
			}
			if status == "closed" && cs.Status != "closed" {
				continue
			}
			out = append(out, chatRowLocked(st, cs))
		}
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].Waiting != out[j].Waiting {
			return out[i].Waiting
		}
		return out[i].Updated > out[j].Updated
	})
	if len(out) > 300 {
		out = out[:300]
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleGetChat(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	after := qInt(r, "after", 0)
	var out map[string]any
	s.db.Update(func(st *store.State) error {
		cs := st.ChatSessions[id]
		if cs == nil {
			return nil
		}
		msgs := chatMessagesLocked(st, id, after)
		if n := len(msgs); n > 0 && msgs[n-1].ID > cs.StaffSeenID {
			cs.StaffSeenID = msgs[n-1].ID
		}
		out = map[string]any{"session": chatRowLocked(st, cs), "messages": msgs}
		return nil
	})
	if out == nil {
		writeErr(w, 404, "not found")
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleStaffChatMessage(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var in struct{ Body string }
	if err := readJSON(r, &in); err != nil || strings.TrimSpace(in.Body) == "" {
		writeErr(w, 400, "message required")
		return
	}
	u := userFrom(r)
	name := u.Name
	if name == "" {
		name = u.Email
	}
	err := s.db.Update(func(st *store.State) error {
		cs := st.ChatSessions[id]
		if cs == nil {
			return errors.New("not found")
		}
		if cs.Status != "open" {
			return errors.New("chat is closed")
		}
		if cs.Mode == "ai" || cs.AssignedUserID != u.ID {
			s.addChatMsgLocked(st, cs, "system", "", name+" (technician) joined the chat.")
		}
		cs.Mode, cs.AssignedUserID, cs.HumanRequested = "human", u.ID, false
		s.addChatMsgLocked(st, cs, "staff", name, truncate(strings.TrimSpace(in.Body), maxChatMsg))
		return nil
	})
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 201, map[string]bool{"ok": true})
}

func (s *Server) handleStaffChatAction(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	action := r.PathValue("action")
	u := userFrom(r)
	set := s.chatSettings()
	var ticketID int64
	var runAI bool
	err := s.db.Update(func(st *store.State) error {
		cs := st.ChatSessions[id]
		if cs == nil {
			return errors.New("not found")
		}
		switch action {
		case "take":
			cs.AssignedUserID, cs.Mode = u.ID, "human"
		case "ai":
			if !s.aiReady(set) {
				return errors.New("enable the AI assistant in Settings › Live chat & AI first")
			}
			cs.Mode, cs.AssignedUserID, cs.HumanRequested = "ai", 0, false
			s.addChatMsgLocked(st, cs, "system", "", "You're now chatting with our AI assistant. You can ask for a technician at any time.")
			runAI = cs.LastVisitorAt > cs.LastStaffAt
		case "ticket":
			t := s.chatToTicketLocked(st, cs, "created by "+u.Email)
			ticketID = t.ID
			s.addChatMsgLocked(st, cs, "system", "", fmt.Sprintf("Ticket #%d created for this conversation.", t.ID))
		case "close":
			cs.Status = "closed"
			s.addChatMsgLocked(st, cs, "system", "", "Chat closed. Thanks for contacting us!")
		case "reopen":
			cs.Status = "open"
		default:
			return errors.New("unknown action")
		}
		return nil
	})
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if runAI {
		go s.aiRespond(id)
	}
	s.audit(r, "chat_"+action, fmt.Sprint(id), "")
	writeJSON(w, 200, map[string]any{"ok": true, "ticket_id": ticketID})
}

// runChatWorker hands unanswered chats to the AI (or a ticket) and closes
// idle chats. Called every 10 seconds.
func (s *Server) runChatWorker() {
	set := s.chatSettings()
	wait := int64(set.AIAutoAfterSec)
	now := time.Now().Unix()
	var aiIDs []int64
	s.db.Update(func(st *store.State) error {
		for _, cs := range st.ChatSessions {
			if cs.Status != "open" {
				continue
			}
			if now-cs.Updated > int64(chatIdleClose.Seconds()) {
				cs.Status = "closed"
				s.addChatMsgLocked(st, cs, "system", "", "Chat closed after a period of inactivity.")
				continue
			}
			if wait <= 0 || cs.Mode != "human" || cs.LastVisitorAt <= cs.LastStaffAt || now-cs.LastVisitorAt < wait {
				continue
			}
			if s.aiReady(set) && !cs.HumanRequested {
				cs.Mode = "ai"
				s.addChatMsgLocked(st, cs, "system", "", "No technician is available right now, so our AI assistant will help you. A technician can still join at any time.")
				aiIDs = append(aiIDs, cs.ID)
			} else if cs.TicketID == 0 {
				t := s.chatToTicketLocked(st, cs, "no technician available")
				s.addChatMsgLocked(st, cs, "system", "", fmt.Sprintf("Sorry for the wait. We've created ticket #%d with your messages and will reply by email at %s.", t.ID, cs.VisitorEmail))
				cs.LastStaffAt = now // don't keep re-triggering
			}
		}
		return nil
	})
	for _, id := range aiIDs {
		go s.aiRespond(id)
	}
}

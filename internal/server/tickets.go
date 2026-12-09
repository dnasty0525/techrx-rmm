package server

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/mail"
	"sort"
	"strings"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/store"
)

var ticketStatuses = map[string]bool{"open": true, "in_progress": true, "waiting": true, "resolved": true, "closed": true}
var ticketPriorities = map[string]bool{"low": true, "normal": true, "high": true, "urgent": true}

// newTicketLocked creates a ticket; caller holds the write lock.
func (s *Server) newTicketLocked(st *store.State, clientID, deviceID int64, subject, body, source, priority, reqName, reqEmail string) *store.Ticket {
	now := time.Now().Unix()
	if !ticketPriorities[priority] {
		priority = "normal"
	}
	sla := st.Settings.TicketSLAHours
	if sla <= 0 {
		sla = 24
	}
	slaMult := map[string]float64{"urgent": 0.25, "high": 0.5, "normal": 1, "low": 2}[priority]
	id := st.NextID("ticket")
	t := &store.Ticket{ID: id, ClientID: clientID, DeviceID: deviceID, Subject: truncate(subject, 200), Body: body,
		Status: "open", Priority: priority, Source: source, RequesterName: reqName, RequesterEmail: reqEmail,
		Created: now, Updated: now, DueAt: now + int64(float64(sla)*slaMult*3600)}
	st.Tickets[id] = t
	return t
}

type ticketRow struct {
	store.Ticket
	ClientName   string `json:"client_name"`
	DeviceName   string `json:"device_name"`
	AssigneeName string `json:"assignee_name"`
	Overdue      bool   `json:"overdue"`
	Minutes      int    `json:"minutes"`
}

func (s *Server) ticketRowLocked(st *store.State, t *store.Ticket) ticketRow {
	row := ticketRow{Ticket: *t, ClientName: clientName(st, t.ClientID)}
	if t.DeviceID != 0 {
		row.DeviceName = deviceLabel(st, t.DeviceID)
	}
	if u := st.Users[t.AssigneeID]; u != nil {
		row.AssigneeName = u.Name
		if row.AssigneeName == "" {
			row.AssigneeName = u.Email
		}
	}
	open := t.Status != "resolved" && t.Status != "closed"
	row.Overdue = open && t.DueAt > 0 && time.Now().Unix() > t.DueAt
	for _, te := range st.TimeEntries {
		if te.TicketID == t.ID {
			row.Minutes += te.Minutes
		}
	}
	return row
}

func (s *Server) handleListTickets(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status") // open (all unresolved), resolved, all, or specific
	client := qInt(r, "client", 0)
	assignee := qInt(r, "assignee", 0)
	dev := qInt(r, "device", 0)
	q := strings.ToLower(r.URL.Query().Get("q"))
	out := []ticketRow{}
	s.db.View(func(st *store.State) {
		for _, t := range st.Tickets {
			if (client != 0 && t.ClientID != client) || (assignee != 0 && t.AssigneeID != assignee) || (dev != 0 && t.DeviceID != dev) {
				continue
			}
			open := t.Status != "resolved" && t.Status != "closed"
			switch status {
			case "", "open":
				if !open {
					continue
				}
			case "all":
			case "resolved":
				if open {
					continue
				}
			default:
				if t.Status != status {
					continue
				}
			}
			if q != "" && !strings.Contains(strings.ToLower(t.Subject+" "+t.Body+" "+t.RequesterEmail), q) && fmt.Sprint(t.ID) != q {
				continue
			}
			out = append(out, s.ticketRowLocked(st, t))
		}
	})
	prio := map[string]int{"urgent": 4, "high": 3, "normal": 2, "low": 1}
	sort.Slice(out, func(i, j int) bool {
		if prio[out[i].Priority] != prio[out[j].Priority] {
			return prio[out[i].Priority] > prio[out[j].Priority]
		}
		return out[i].ID > out[j].ID
	})
	writeJSON(w, 200, out)
}

func (s *Server) handleCreateTicket(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ClientID       int64  `json:"client_id"`
		DeviceID       int64  `json:"device_id"`
		Subject        string `json:"subject"`
		Body           string `json:"body"`
		Priority       string `json:"priority"`
		AssigneeID     int64  `json:"assignee_id"`
		RequesterName  string `json:"requester_name"`
		RequesterEmail string `json:"requester_email"`
	}
	if err := readJSON(r, &in); err != nil || strings.TrimSpace(in.Subject) == "" {
		writeErr(w, 400, "subject required")
		return
	}
	var id int64
	err := s.db.Update(func(st *store.State) error {
		if in.DeviceID != 0 {
			d := st.Devices[in.DeviceID]
			if d == nil {
				return errors.New("unknown device")
			}
			in.ClientID = d.ClientID
		}
		if st.Clients[in.ClientID] == nil {
			return errors.New("client required")
		}
		t := s.newTicketLocked(st, in.ClientID, in.DeviceID, in.Subject, in.Body, "tech", in.Priority, in.RequesterName, in.RequesterEmail)
		t.AssigneeID = in.AssigneeID
		id = t.ID
		return nil
	})
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.audit(r, "ticket_create", fmt.Sprint(id), in.Subject)
	writeJSON(w, 201, map[string]int64{"id": id})
}

func (s *Server) handleGetTicket(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var out map[string]any
	s.db.View(func(st *store.State) {
		t := st.Tickets[id]
		if t == nil {
			return
		}
		comments := []store.TicketComment{}
		for _, c := range st.TicketComments {
			if c.TicketID == id {
				comments = append(comments, *c)
			}
		}
		sort.Slice(comments, func(i, j int) bool { return comments[i].ID < comments[j].ID })
		times := []map[string]any{}
		for _, te := range st.TimeEntries {
			if te.TicketID == id {
				who := ""
				if u := st.Users[te.UserID]; u != nil {
					who = u.Email
				}
				times = append(times, map[string]any{"entry": te, "user": who})
			}
		}
		out = map[string]any{"ticket": s.ticketRowLocked(st, t), "comments": comments, "time": times}
	})
	if out == nil {
		writeErr(w, 404, "not found")
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleUpdateTicket(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var in struct {
		Status     *string `json:"status"`
		Priority   *string `json:"priority"`
		AssigneeID *int64  `json:"assignee_id"`
		Subject    *string `json:"subject"`
		DeviceID   *int64  `json:"device_id"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var notifyEmail, subj, status string
	err := s.db.Update(func(st *store.State) error {
		t := st.Tickets[id]
		if t == nil {
			return errors.New("not found")
		}
		now := time.Now().Unix()
		var changes []string
		if in.Status != nil && *in.Status != t.Status {
			if !ticketStatuses[*in.Status] {
				return errors.New("bad status")
			}
			changes = append(changes, "status "+t.Status+" → "+*in.Status)
			t.Status = *in.Status
			if t.Status == "resolved" || t.Status == "closed" {
				t.ResolvedAt = now
				notifyEmail, subj, status = t.RequesterEmail, t.Subject, t.Status
			}
		}
		if in.Priority != nil && ticketPriorities[*in.Priority] && *in.Priority != t.Priority {
			changes = append(changes, "priority → "+*in.Priority)
			t.Priority = *in.Priority
		}
		if in.AssigneeID != nil && *in.AssigneeID != t.AssigneeID {
			if *in.AssigneeID != 0 && st.Users[*in.AssigneeID] == nil {
				return errors.New("unknown assignee")
			}
			t.AssigneeID = *in.AssigneeID
			changes = append(changes, "assigned to "+userName(st, t.AssigneeID))
		}
		if in.Subject != nil && *in.Subject != "" {
			t.Subject = *in.Subject
		}
		if in.DeviceID != nil {
			t.DeviceID = *in.DeviceID
		}
		t.Updated = now
		if len(changes) > 0 {
			cid := st.NextID("ticket_comment")
			st.TicketComments[cid] = &store.TicketComment{ID: cid, TicketID: id, Author: userFrom(r).Email,
				Body: strings.Join(changes, "; "), Internal: true, Created: now}
		}
		return nil
	})
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if notifyEmail != "" {
		s.emailRequester(notifyEmail, fmt.Sprintf("[Ticket #%d] %s — %s", id, subj, status),
			fmt.Sprintf("Your request \"%s\" has been marked %s.\n\nReply to your technician if anything is still not working.", subj, status))
	}
	s.audit(r, "ticket_update", fmt.Sprint(id), "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func userName(st *store.State, id int64) string {
	if u := st.Users[id]; u != nil {
		if u.Name != "" {
			return u.Name
		}
		return u.Email
	}
	return "nobody"
}

func (s *Server) handleAddComment(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var in struct {
		Body     string `json:"body"`
		Internal bool   `json:"internal"`
	}
	if err := readJSON(r, &in); err != nil || strings.TrimSpace(in.Body) == "" {
		writeErr(w, 400, "body required")
		return
	}
	var email, subj string
	err := s.db.Update(func(st *store.State) error {
		t := st.Tickets[id]
		if t == nil {
			return errors.New("not found")
		}
		now := time.Now().Unix()
		cid := st.NextID("ticket_comment")
		st.TicketComments[cid] = &store.TicketComment{ID: cid, TicketID: id, Author: userFrom(r).Email, Body: in.Body, Internal: in.Internal, Created: now}
		t.Updated = now
		if t.Status == "open" {
			t.Status = "in_progress"
		}
		if !in.Internal {
			email, subj = t.RequesterEmail, t.Subject
		}
		return nil
	})
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	if email != "" {
		s.emailRequester(email, fmt.Sprintf("[Ticket #%d] %s — update", id, subj), in.Body)
	}
	writeJSON(w, 201, map[string]bool{"ok": true})
}

func (s *Server) handleAddTime(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var in struct {
		Minutes  int    `json:"minutes"`
		Billable bool   `json:"billable"`
		Note     string `json:"note"`
	}
	if err := readJSON(r, &in); err != nil || in.Minutes <= 0 || in.Minutes > 24*60 {
		writeErr(w, 400, "minutes must be 1-1440")
		return
	}
	err := s.db.Update(func(st *store.State) error {
		t := st.Tickets[id]
		if t == nil {
			return errors.New("not found")
		}
		eid := st.NextID("time_entry")
		st.TimeEntries[eid] = &store.TimeEntry{ID: eid, TicketID: id, ClientID: t.ClientID, UserID: userFrom(r).ID,
			Minutes: in.Minutes, Billable: in.Billable, Note: in.Note, Date: time.Now().Unix()}
		return nil
	})
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	writeJSON(w, 201, map[string]bool{"ok": true})
}

func (s *Server) emailRequester(to, subject, body string) {
	var set store.Settings
	s.db.View(func(st *store.State) { set = st.Settings })
	if set.SMTPHost == "" || to == "" {
		return
	}
	go sendEmail(set, []string{to}, subject, body+"\n\n— "+set.CompanyName)
}

// ---------- end-user portal ----------

var portalTmpl = template.Must(template.New("portal").Parse(`<!doctype html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Company}} — Support</title>
<style>
body{font-family:system-ui,-apple-system,Segoe UI,sans-serif;background:#0f1419;color:#e6e6e6;margin:0;display:flex;justify-content:center}
.card{background:#171d24;border:1px solid #2a323c;border-radius:10px;padding:28px;margin:40px 16px;max-width:560px;width:100%}
h1{margin:0 0 4px;font-size:22px} p.sub{color:#8b98a5;margin:0 0 20px}
label{display:block;font-size:13px;color:#8b98a5;margin:14px 0 4px}
input,textarea,select{width:100%;box-sizing:border-box;background:#0f1419;border:1px solid #2a323c;color:#e6e6e6;border-radius:6px;padding:10px;font:inherit}
textarea{min-height:120px} button{margin-top:18px;background:#3ba7ff;color:#04121f;border:0;border-radius:6px;padding:11px 18px;font-weight:600;cursor:pointer}
.ok{background:#12301f;border:1px solid #1f6b3e;padding:12px;border-radius:6px;margin-bottom:12px}
.err{background:#3a1616;border:1px solid #7a2a2a;padding:12px;border-radius:6px;margin-bottom:12px}
hr{border:0;border-top:1px solid #2a323c;margin:26px 0}
#chat .box{border:1px solid #2a323c;border-radius:8px;background:#0f1419;height:340px;overflow:auto;padding:10px;display:flex;flex-direction:column;gap:8px}
#chat .m{max-width:85%;padding:8px 11px;border-radius:10px;white-space:pre-wrap;word-wrap:break-word;line-height:1.4}
#chat .visitor{align-self:flex-end;background:#1d4f7a}
#chat .staff,#chat .ai{align-self:flex-start;background:#222b36}
#chat .ai{border:1px solid #3b3f6b}
#chat .system{align-self:center;color:#8b98a5;font-size:12.5px;text-align:center;max-width:95%}
#chat .who{font-size:11.5px;color:#8b98a5;margin-bottom:2px}
#chat .row{display:flex;gap:8px;margin-top:8px}#chat .row input{flex:1}#chat .row button{margin-top:0}
#chat .links{font-size:12.5px;margin-top:8px;color:#8b98a5}#chat .links a{color:#3ba7ff;cursor:pointer;margin-right:12px}
.pill{display:inline-block;font-size:12px;padding:2px 9px;border-radius:10px;background:#12301f;color:#6fe3a0;margin-left:6px}
.pill.off{background:#2a2f37;color:#8b98a5}
button.alt{background:#222b36;color:#e6e6e6;border:1px solid #2a323c}
</style></head><body><div class="card">
<h1>{{.Company}} support</h1><p class="sub">{{.Client}} — chat with us or submit a request and we'll get back to you.</p>
<div id="chat" data-key="{{.Key}}"></div>
<script src="/portal-chat.js"></script>
{{if .Message}}<div class="ok">{{.Message}}</div>{{end}}{{if .Error}}<div class="err">{{.Error}}</div>{{end}}
<h2 style="font-size:17px;margin:4px 0 0">Submit a ticket</h2>
<form method="post" action="/portal/{{.Key}}/tickets">
<label>Your name</label><input name="name" required maxlength="100">
<label>Email</label><input name="email" type="email" required maxlength="200">
<label>Computer name (optional)</label><input name="computer" maxlength="100" placeholder="Shown on the sticker or in Settings > About">
<label>How urgent is it?</label><select name="priority"><option value="low">Whenever you can</option><option value="normal" selected>Normal</option><option value="high">I can't work</option></select>
<label>Subject</label><input name="subject" required maxlength="200">
<label>Describe the problem</label><textarea name="body" required maxlength="10000"></textarea>
<input name="website" style="display:none" tabindex="-1" autocomplete="off">
<button type="submit">Submit request</button></form>
<hr><form method="get" action="/portal/{{.Key}}/status"><label>Check a request: ticket number</label><input name="ticket" required>
<label>Email used</label><input name="email" type="email" required><button type="submit">Check status</button></form>
{{if .Status}}<div class="ok" style="margin-top:16px">{{.Status}}</div>{{end}}
</div></body></html>`))

func (s *Server) portalClient(key string) (*store.Client, string) {
	var c *store.Client
	var company string
	s.db.View(func(st *store.State) {
		company = st.Settings.CompanyName
		for _, x := range st.Clients {
			if key != "" && constEq(x.PortalKey, key) {
				cc := *x
				c = &cc
			}
		}
	})
	return c, company
}

func (s *Server) handlePortalPage(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	c, company := s.portalClient(key)
	if c == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	portalTmpl.Execute(w, map[string]string{"Company": company, "Client": c.Name, "Key": key, "Message": r.URL.Query().Get("m")})
}

var portalLimiter = newRateLimiter(5, 10*time.Minute)

func (s *Server) handlePortalSubmit(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	c, company := s.portalClient(key)
	if c == nil {
		http.NotFound(w, r)
		return
	}
	render := func(errMsg string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		portalTmpl.Execute(w, map[string]string{"Company": company, "Client": c.Name, "Key": key, "Error": errMsg})
	}
	if err := r.ParseForm(); err != nil {
		render("Could not read the form.")
		return
	}
	if r.FormValue("website") != "" { // honeypot
		http.Redirect(w, r, "/portal/"+key+"?m=Thanks!", http.StatusSeeOther)
		return
	}
	if !portalLimiter.allow(clientIP(r)) {
		render("Too many requests from your network, please try again later.")
		return
	}
	email := strings.TrimSpace(r.FormValue("email"))
	if _, err := mail.ParseAddress(email); err != nil {
		render("Please enter a valid email address.")
		return
	}
	subject, body := strings.TrimSpace(r.FormValue("subject")), strings.TrimSpace(r.FormValue("body"))
	if subject == "" || body == "" {
		render("Subject and description are required.")
		return
	}
	pr := r.FormValue("priority")
	if pr != "low" && pr != "high" {
		pr = "normal"
	}
	comp := strings.TrimSpace(r.FormValue("computer"))
	var tid int64
	var techNote *notification
	s.db.Update(func(st *store.State) error {
		var devID int64
		for _, d := range st.Devices {
			if comp != "" && d.ClientID == c.ID && (strings.EqualFold(d.Hostname, comp) || strings.EqualFold(d.DisplayName, comp)) {
				devID = d.ID
			}
		}
		t := s.newTicketLocked(st, c.ID, devID, truncate(subject, 200), truncate(body, 10000), "portal", pr, truncate(r.FormValue("name"), 100), email)
		if comp != "" && devID == 0 {
			t.Body += "\n\n(Computer given: " + comp + ")"
		}
		tid = t.ID
		techNote = &notification{subject: fmt.Sprintf("New portal ticket #%d from %s: %s", t.ID, c.Name, t.Subject), body: t.Body}
		return nil
	})
	s.notify(techNote.subject, techNote.body)
	s.emailRequester(email, fmt.Sprintf("[Ticket #%d] We received your request: %s", tid, subject),
		fmt.Sprintf("Thanks — your ticket number is #%d. We'll be in touch shortly.\n\nYour message:\n%s", tid, body))
	http.Redirect(w, r, fmt.Sprintf("/portal/%s?m=Thanks!+Your+ticket+number+is+%%23%d", key, tid), http.StatusSeeOther)
}

func (s *Server) handlePortalStatus(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	c, company := s.portalClient(key)
	if c == nil {
		http.NotFound(w, r)
		return
	}
	var tid int64
	fmt.Sscan(strings.TrimPrefix(r.URL.Query().Get("ticket"), "#"), &tid)
	email := r.URL.Query().Get("email")
	status := "No matching ticket found for that number and email."
	s.db.View(func(st *store.State) {
		if t := st.Tickets[tid]; t != nil && t.ClientID == c.ID && strings.EqualFold(t.RequesterEmail, email) {
			status = fmt.Sprintf("Ticket #%d \"%s\" is %s (last updated %s).", t.ID, t.Subject,
				strings.ReplaceAll(t.Status, "_", " "), time.Unix(t.Updated, 0).Format("Jan 2, 3:04 PM"))
		}
	})
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	portalTmpl.Execute(w, map[string]string{"Company": company, "Client": c.Name, "Key": key, "Status": status})
}

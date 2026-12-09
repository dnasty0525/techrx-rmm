package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/store"
)

// AI assistant for portal chats, using the Anthropic Messages API.
// It only talks: it has no access to devices, scripts or accounts.

const (
	defaultAIModel = "claude-haiku-5-5"
	escalateToken  = "[[ESCALATE]]"
	aiMaxHistory   = 40
)

func anthropicURL() string {
	if u := os.Getenv("RMM_ANTHROPIC_URL"); u != "" { // tests / proxies
		return u
	}
	return "https://api.anthropic.com/v1/messages"
}

func (s *Server) aiReady(set store.Settings) bool {
	return set.ChatEnabled && set.AIEnabled && set.AnthropicAPIKey != ""
}

type aiMsg struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func callClaude(ctx context.Context, key, model, system string, msgs []aiMsg) (string, error) {
	if model == "" {
		model = defaultAIModel
	}
	body, _ := json.Marshal(map[string]any{"model": model, "max_tokens": 700, "system": system, "messages": msgs})
	req, err := http.NewRequestWithContext(ctx, "POST", anthropicURL(), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("x-api-key", key)
	req.Header.Set("anthropic-version", "2023-06-01")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	json.Unmarshal(data, &out)
	if resp.StatusCode >= 300 {
		msg := resp.Status
		if out.Error != nil {
			msg = out.Error.Message
		}
		return "", fmt.Errorf("anthropic API: %s", msg)
	}
	var b strings.Builder
	for _, c := range out.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	if strings.TrimSpace(b.String()) == "" {
		return "", errors.New("anthropic API returned no text")
	}
	return strings.TrimSpace(b.String()), nil
}

// aiPromptLocked builds the system prompt and message history.
func aiPromptLocked(st *store.State, cs *store.ChatSession) (string, []aiMsg, int64) {
	set := st.Settings
	var sys strings.Builder
	fmt.Fprintf(&sys, `You are the virtual IT support assistant for %s, a managed IT services and computer repair company. You are chatting through our support portal with %s from %s, one of our customers.

How to help:
- Help them fix common computer, email, printer, Wi-Fi and software problems themselves with short, numbered, non-technical steps.
- Ask one clarifying question at a time. Keep replies brief (usually under 150 words). Use plain text, no markdown headings.
- Be warm and patient; many customers are not technical.

Rules you must follow:
- Never ask for, and never accept, passwords, MFA/verification codes, credit card or bank numbers. If they share one, tell them not to and suggest changing it.
- You cannot see, connect to, or control their computer, and you cannot run anything. Never claim you did something on their device or account.
- Do not suggest risky steps: formatting or resetting the PC, deleting files, registry or BIOS changes, disabling antivirus or firewalls, or installing software from unknown sites.
- Escalate to a technician when: it may be a security incident (ransomware message, suspected hack or virus, clicked a phishing link, gave a password to a scammer), hardware is failing or damaged, several people or a whole office are affected, the fix needs admin access or anything risky, they ask for a person, or two attempts haven't solved it. To escalate, tell them you're creating a support ticket so a technician will contact them, and end your message with the exact text %s on its own line.
- If unsure, escalate rather than guess.
`, set.CompanyName, cs.VisitorName, clientName(st, cs.ClientID), escalateToken)
	if strings.TrimSpace(set.AIInstructions) != "" {
		fmt.Fprintf(&sys, "\nInformation from %s (hours, contact details, policies):\n%s\n", set.CompanyName, set.AIInstructions)
	}
	if d := st.Devices[cs.DeviceID]; d != nil {
		fmt.Fprintf(&sys, "\nThe customer is using the managed computer %q: %s, ", deviceLabel(st, d.ID), d.OSVersion)
		if d.Online {
			sys.WriteString("currently online")
		} else {
			fmt.Fprintf(&sys, "offline since %s", time.Unix(d.LastSeen, 0).Format("Jan 2 15:04"))
		}
		if m := d.LastMetrics; m != nil {
			maxD := 0.0
			for _, k := range m.Disks {
				maxD = max(maxD, k.Percent)
			}
			fmt.Fprintf(&sys, ", CPU %.0f%%, memory %.0f%%, fullest disk %.0f%%", m.CPU, m.MemPercent, maxD)
		}
		fmt.Fprintf(&sys, ", security status: %s. Use this only as background; don't recite it unless relevant.\n", securityState(d))
	} else if cs.Computer != "" {
		fmt.Fprintf(&sys, "\nThe customer says they are using a computer named %q.\n", cs.Computer)
	}

	all := chatMessagesLocked(st, cs.ID, 0)
	if len(all) > aiMaxHistory {
		all = all[len(all)-aiMaxHistory:]
	}
	var msgs []aiMsg
	var lastVisitorID int64
	for _, m := range all {
		role, text := "", m.Body
		switch m.From {
		case "visitor":
			role, lastVisitorID = "user", m.ID
		case "ai":
			role = "assistant"
		case "staff":
			role, text = "assistant", "[Technician "+m.Author+" wrote:] "+m.Body
		default:
			continue
		}
		if n := len(msgs); n > 0 && msgs[n-1].Role == role {
			msgs[n-1].Content += "\n\n" + text
		} else {
			msgs = append(msgs, aiMsg{Role: role, Content: text})
		}
	}
	for len(msgs) > 0 && msgs[0].Role != "user" {
		msgs = msgs[1:]
	}
	return sys.String(), msgs, lastVisitorID
}

// aiRespond answers the latest visitor message(s) in an AI-mode chat.
func (s *Server) aiRespond(sessionID int64) {
	for attempt := 0; attempt < 5; attempt++ {
		var system string
		var msgs []aiMsg
		var answered int64
		var set store.Settings
		proceed := false
		s.db.Update(func(st *store.State) error {
			cs := st.ChatSessions[sessionID]
			set = st.Settings
			if cs == nil || cs.Status != "open" || cs.Mode != "ai" || cs.AIBusy || !s.aiReady(set) {
				return nil
			}
			system, msgs, answered = aiPromptLocked(st, cs)
			if len(msgs) == 0 || msgs[len(msgs)-1].Role != "user" {
				return nil
			}
			cs.AIBusy, proceed = true, true
			return nil
		})
		if !proceed {
			return
		}
		ctx, cancel := context.WithTimeout(s.ctx, 90*time.Second)
		reply, err := callClaude(ctx, set.AnthropicAPIKey, set.AIModel, system, msgs)
		cancel()

		var note *notification
		again := false
		s.db.Update(func(st *store.State) error {
			cs := st.ChatSessions[sessionID]
			if cs == nil {
				return nil
			}
			cs.AIBusy = false
			if cs.Mode != "ai" { // a technician took over meanwhile
				return nil
			}
			if err != nil {
				log.Printf("chat %d: AI error: %v", sessionID, err)
				cs.Mode, cs.HumanRequested = "human", true
				msg := "Sorry, the AI assistant is unavailable right now. A technician will reply as soon as possible."
				if !techOnline() {
					t := s.chatToTicketLocked(st, cs, "AI assistant unavailable")
					msg = fmt.Sprintf("Sorry, the AI assistant is unavailable right now. We've created ticket #%d and will reply by email at %s.", t.ID, cs.VisitorEmail)
				}
				s.addChatMsgLocked(st, cs, "system", "", msg)
				note = &notification{subject: fmt.Sprintf("Chat #%d needs a technician (AI error)", cs.ID), body: err.Error()}
				return nil
			}
			escalate := strings.Contains(reply, escalateToken)
			reply = strings.TrimSpace(strings.ReplaceAll(reply, escalateToken, ""))
			if reply != "" {
				s.addChatMsgLocked(st, cs, "ai", "AI assistant", reply)
			}
			if escalate {
				t := s.chatToTicketLocked(st, cs, "escalated by AI assistant")
				cs.Mode, cs.HumanRequested = "human", true
				s.addChatMsgLocked(st, cs, "system", "", fmt.Sprintf("Ticket #%d created. A technician will contact you at %s. If a technician is online they may join this chat.", t.ID, cs.VisitorEmail))
				note = &notification{subject: fmt.Sprintf("AI escalated chat #%d to ticket #%d (%s)", cs.ID, t.ID, clientName(st, cs.ClientID)), body: transcriptLocked(st, cs)}
				return nil
			}
			// the visitor may have written again while we were waiting
			for _, m := range st.ChatMessages {
				if m.SessionID == sessionID && m.From == "visitor" && m.ID > answered {
					again = true
				}
			}
			return nil
		})
		if note != nil {
			s.notify(note.subject, note.body)
		}
		if !again {
			return
		}
	}
}

// handleTestAI sends a tiny prompt to verify the key and model.
func (s *Server) handleTestAI(w http.ResponseWriter, r *http.Request) {
	set := s.chatSettings()
	if set.AnthropicAPIKey == "" {
		writeJSON(w, 200, map[string]any{"ok": false, "message": "No API key saved yet."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	reply, err := callClaude(ctx, set.AnthropicAPIKey, set.AIModel, "Reply with exactly: OK", []aiMsg{{Role: "user", Content: "ping"}})
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "Connected. Model replied: " + truncate(reply, 60)})
}

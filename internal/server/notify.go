package server

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/smtp"
	"strings"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/store"
)

var httpClient = &http.Client{Timeout: 30 * time.Second}

// notify fans out to email + chat webhook according to settings.
func (s *Server) notify(subject, body string) {
	var set store.Settings
	s.db.View(func(st *store.State) { set = st.Settings })
	go func() {
		if set.AlertEmails != "" && set.SMTPHost != "" {
			if err := sendEmail(set, splitList(set.AlertEmails), subject, body); err != nil {
				log.Printf("notify email: %v", err)
			}
		}
		if set.AlertWebhookURL != "" {
			if err := postChatWebhook(set.AlertWebhookURL, subject+"\n"+body); err != nil {
				log.Printf("notify webhook: %v", err)
			}
		}
	}()
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' }) {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// postChatWebhook sends a payload understood by Slack ("text"),
// Discord ("content") and Teams/Power Automate workflows ("text").
func postChatWebhook(url, text string) error {
	b, _ := json.Marshal(map[string]string{"text": text, "content": truncate(text, 1900)})
	resp, err := httpClient.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook status %d", resp.StatusCode)
	}
	return nil
}

func sendEmail(set store.Settings, to []string, subject, body string) error {
	if len(to) == 0 {
		return nil
	}
	from := set.SMTPFrom
	if from == "" {
		from = set.SMTPUser
	}
	msg := "From: " + from + "\r\nTo: " + strings.Join(to, ", ") + "\r\nSubject: " + mimeHeader(subject) +
		"\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nDate: " + time.Now().Format(time.RFC1123Z) +
		"\r\n\r\n" + strings.ReplaceAll(body, "\n", "\r\n")
	addr := net.JoinHostPort(set.SMTPHost, fmt.Sprint(set.SMTPPort))
	var auth smtp.Auth
	if set.SMTPUser != "" {
		auth = smtp.PlainAuth("", set.SMTPUser, set.SMTPPass, set.SMTPHost)
	}
	if set.SMTPPort == 465 { // implicit TLS
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 20 * time.Second}, "tcp", addr, &tls.Config{ServerName: set.SMTPHost})
		if err != nil {
			return err
		}
		c, err := smtp.NewClient(conn, set.SMTPHost)
		if err != nil {
			return err
		}
		defer c.Close()
		if auth != nil {
			if err := c.Auth(auth); err != nil {
				return err
			}
		}
		if err := c.Mail(from); err != nil {
			return err
		}
		for _, t := range to {
			if err := c.Rcpt(t); err != nil {
				return err
			}
		}
		wc, err := c.Data()
		if err != nil {
			return err
		}
		if _, err := wc.Write([]byte(msg)); err != nil {
			return err
		}
		if err := wc.Close(); err != nil {
			return err
		}
		return c.Quit()
	}
	// 587/25: smtp.SendMail upgrades with STARTTLS when offered
	return smtp.SendMail(addr, auth, from, to, []byte(msg))
}

func mimeHeader(s string) string {
	for _, r := range s {
		if r > 127 {
			return "=?UTF-8?B?" + b64(s) + "?="
		}
	}
	return s
}

func (s *Server) handleTestNotify(w http.ResponseWriter, r *http.Request) {
	var set store.Settings
	s.db.View(func(st *store.State) { set = st.Settings })
	res := map[string]string{}
	if set.AlertEmails != "" && set.SMTPHost != "" {
		if err := sendEmail(set, splitList(set.AlertEmails), "RMM test notification", "If you can read this, email alerts work."); err != nil {
			res["email"] = err.Error()
		} else {
			res["email"] = "sent"
		}
	} else {
		res["email"] = "not configured"
	}
	if set.AlertWebhookURL != "" {
		if err := postChatWebhook(set.AlertWebhookURL, "RMM test notification — webhook alerts work."); err != nil {
			res["webhook"] = err.Error()
		} else {
			res["webhook"] = "sent"
		}
	} else {
		res["webhook"] = "not configured"
	}
	writeJSON(w, 200, res)
}

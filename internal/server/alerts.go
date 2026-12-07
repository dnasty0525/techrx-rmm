package server

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/store"
)

type notification struct {
	subject, body string
}

// raiseAlert opens (or refreshes) an alert identified by key. Must be
// called with the state lock held (inside Update). Returns a notification
// to send after the lock is released, if any.
func (s *Server) raiseAlertLocked(st *store.State, key string, ruleID, deviceID, clientID int64, severity, title, msg, source string, createTicket, notify bool) *notification {
	now := time.Now().Unix()
	for _, a := range st.Alerts {
		if a.Key == key && a.Status != "resolved" {
			a.Updated, a.Message = now, msg
			return nil
		}
	}
	id := st.NextID("alert")
	a := &store.Alert{ID: id, RuleID: ruleID, DeviceID: deviceID, ClientID: clientID, Key: key, Severity: severity,
		Title: title, Message: msg, Source: source, Status: "open", Created: now, Updated: now}
	st.Alerts[id] = a
	if createTicket {
		t := s.newTicketLocked(st, clientID, deviceID, "[Alert] "+title, msg, "alert", priorityFor(severity), "", "")
		t.AlertID = id
		a.TicketID = t.ID
	}
	pruneAlerts(st)
	if !notify {
		return nil
	}
	host, client := deviceLabel(st, deviceID), clientName(st, clientID)
	return &notification{
		subject: fmt.Sprintf("[%s] %s — %s", strings.ToUpper(severity), title, host),
		body:    fmt.Sprintf("Client: %s\nDevice: %s\nSeverity: %s\n\n%s\n\nAlert #%d", client, host, severity, msg, id),
	}
}

func (s *Server) resolveAlertLocked(st *store.State, key, note string) *notification {
	now := time.Now().Unix()
	for _, a := range st.Alerts {
		if a.Key == key && a.Status != "resolved" {
			a.Status, a.Resolved, a.Updated = "resolved", now, now
			if a.TicketID != 0 {
				cid := st.NextID("ticket_comment")
				st.TicketComments[cid] = &store.TicketComment{ID: cid, TicketID: a.TicketID, Author: "system",
					Body: "Linked alert auto-resolved: " + note, Internal: true, Created: now}
			}
			if a.Severity == "critical" {
				return &notification{subject: "[RESOLVED] " + a.Title + " — " + deviceLabel(st, a.DeviceID), body: note}
			}
		}
	}
	return nil
}

func pruneAlerts(st *store.State) {
	if len(st.Alerts) <= 20000 {
		return
	}
	ids := sortedKeys(st.Alerts)
	for _, id := range ids[:len(ids)-20000] {
		if st.Alerts[id].Status == "resolved" {
			delete(st.Alerts, id)
		}
	}
}

func priorityFor(sev string) string {
	switch sev {
	case "critical":
		return "high"
	case "warning":
		return "normal"
	}
	return "low"
}

func deviceLabel(st *store.State, id int64) string {
	if d := st.Devices[id]; d != nil {
		if d.DisplayName != "" {
			return d.DisplayName
		}
		return d.Hostname
	}
	if id == 0 {
		return "(no device)"
	}
	return fmt.Sprintf("device #%d", id)
}

func clientName(st *store.State, id int64) string {
	if c := st.Clients[id]; c != nil {
		return c.Name
	}
	return "(none)"
}

// evaluateAlerts runs every rule against every device.
func (s *Server) evaluateAlerts() {
	now := time.Now()
	var notes []*notification
	// metric averages are read outside the state lock
	type avgKey struct {
		dev    int64
		metric string
		dur    int
	}
	avgs := map[avgKey][2]float64{} // value, ok
	s.db.View(func(st *store.State) {
		for _, r := range st.AlertRules {
			if !r.Enabled || (r.Metric != "cpu" && r.Metric != "mem" && r.Metric != "disk") {
				continue
			}
			for _, d := range st.Devices {
				dur := r.DurationMin
				if dur < 1 {
					dur = 1
				}
				avgs[avgKey{d.ID, r.Metric, dur}] = [2]float64{}
			}
		}
	})
	for k := range avgs {
		v, ok := s.db.Metrics.Avg(k.dev, k.metric, now.Add(-time.Duration(k.dur)*time.Minute).Unix())
		okf := 0.0
		if ok {
			okf = 1
		}
		avgs[k] = [2]float64{v, okf}
	}

	s.db.Update(func(st *store.State) error {
		for _, r := range st.AlertRules {
			if !r.Enabled {
				continue
			}
			for _, d := range st.Devices {
				if r.ClientID != 0 && d.ClientID != r.ClientID {
					continue
				}
				key := fmt.Sprintf("rule:%d:dev:%d", r.ID, d.ID)
				if d.Maintenance {
					continue
				}
				fire, clear, msg := evalRule(st, r, d, now, avgs[avgKey{d.ID, r.Metric, max(r.DurationMin, 1)}])
				switch {
				case fire:
					if n := s.raiseAlertLocked(st, key, r.ID, d.ID, d.ClientID, r.Severity, r.Name, msg, "rule", r.CreateTicket, r.Notify); n != nil {
						notes = append(notes, n)
					}
				case clear:
					if n := s.resolveAlertLocked(st, key, "condition cleared"); n != nil && r.Notify {
						notes = append(notes, n)
					}
				}
			}
		}
		return nil
	})
	for _, n := range notes {
		s.notify(n.subject, n.body)
	}
}

// evalRule returns fire / clear decisions. Neither means "unknown, leave as is".
func evalRule(st *store.State, r *store.AlertRule, d *store.Device, now time.Time, avg [2]float64) (fire, clear bool, msg string) {
	switch r.Metric {
	case "cpu", "mem", "disk":
		if !d.Online || avg[1] == 0 {
			return false, false, ""
		}
		names := map[string]string{"cpu": "CPU", "mem": "Memory", "disk": "Disk"}
		if avg[0] > r.Threshold {
			return true, false, fmt.Sprintf("%s averaged %.1f%% over %d min (threshold %.0f%%)", names[r.Metric], avg[0], max(r.DurationMin, 1), r.Threshold)
		}
		return false, true, ""
	case "offline":
		if d.Online {
			return false, true, ""
		}
		mins := now.Sub(time.Unix(d.LastSeen, 0)).Minutes()
		if mins >= r.Threshold {
			return true, false, fmt.Sprintf("No contact for %.0f minutes (last seen %s)", mins, time.Unix(d.LastSeen, 0).Format(time.RFC1123))
		}
		return false, false, ""
	case "av", "firewall":
		cat := map[string]string{"av": "antivirus", "firewall": "firewall"}[r.Metric]
		localKnown, localGood, intCrit := false, false, false
		var problems []string
		if d.Security != nil {
			for _, p := range d.Security.Products {
				if p.Category != cat {
					continue
				}
				localKnown = true
				if p.Enabled && (p.UpToDate == nil || *p.UpToDate) {
					localGood = true
				} else if p.Enabled {
					problems = append(problems, p.Name+" out of date")
				} else {
					problems = append(problems, p.Name+" disabled")
				}
			}
		}
		for _, a := range d.Integrations {
			if a.Category == cat && a.Status == "critical" {
				intCrit = true
				problems = append(problems, a.Provider+": "+a.Detail)
			}
		}
		if d.Security == nil && !intCrit {
			return false, false, "" // no data yet
		}
		if !localKnown && !intCrit && d.OS == "linux" {
			return false, true, "" // unmanaged Linux AV is common; don't nag
		}
		if intCrit || !localGood {
			if len(problems) == 0 {
				problems = append(problems, "no active "+cat+" detected")
			}
			return true, false, strings.Join(problems, "; ")
		}
		return false, true, ""
	case "backup", "integration":
		var crit []string
		for _, a := range d.Integrations {
			isBackup := a.Category == "backup"
			if (r.Metric == "backup") != isBackup || (r.Metric == "integration" && a.Category == "antivirus") {
				continue
			}
			if a.Status == "critical" {
				crit = append(crit, fmt.Sprintf("%s (%s): %s", a.Provider, a.Name, a.Detail))
			}
		}
		if len(crit) > 0 {
			return true, false, strings.Join(crit, "; ")
		}
		return false, true, ""
	case "patches":
		n := 0
		cutoff := now.Unix() - int64(r.Threshold*86400)
		for _, p := range st.Patches[d.ID] {
			if (p.State == store.PatchAvailable || p.State == store.PatchApproved || p.State == store.PatchFailed) &&
				p.FirstSeen < cutoff && autoApproves("security", p) {
				n++
			}
		}
		if n > 0 {
			return true, false, fmt.Sprintf("%d security/critical updates pending more than %.0f days", n, r.Threshold)
		}
		return false, true, ""
	}
	return false, false, ""
}

// ---------- API ----------

func (s *Server) handleListAlerts(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status") // open (default: open+ack), resolved, all
	client := qInt(r, "client", 0)
	dev := qInt(r, "device", 0)
	limit := int(qInt(r, "limit", 500))
	type row struct {
		store.Alert
		Hostname   string `json:"hostname"`
		ClientName string `json:"client_name"`
	}
	out := []row{}
	s.db.View(func(st *store.State) {
		ids := sortedKeys(st.Alerts)
		for i := len(ids) - 1; i >= 0 && len(out) < limit; i-- {
			a := st.Alerts[ids[i]]
			if (client != 0 && a.ClientID != client) || (dev != 0 && a.DeviceID != dev) {
				continue
			}
			switch status {
			case "", "open":
				if a.Status == "resolved" {
					continue
				}
			case "resolved":
				if a.Status != "resolved" {
					continue
				}
			}
			out = append(out, row{Alert: *a, Hostname: deviceLabel(st, a.DeviceID), ClientName: clientName(st, a.ClientID)})
		}
	})
	sevRank := map[string]int{"critical": 3, "warning": 2, "info": 1}
	if status == "" || status == "open" {
		sort.SliceStable(out, func(i, j int) bool { return sevRank[out[i].Severity] > sevRank[out[j].Severity] })
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleAlertAction(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	action := r.PathValue("action")
	var ticketID int64
	err := s.db.Update(func(st *store.State) error {
		a := st.Alerts[id]
		if a == nil {
			return errors.New("not found")
		}
		now := time.Now().Unix()
		switch action {
		case "ack":
			a.Status, a.Updated = "acknowledged", now
		case "resolve":
			a.Status, a.Resolved, a.Updated = "resolved", now, now
		case "ticket":
			if a.TicketID == 0 {
				t := s.newTicketLocked(st, a.ClientID, a.DeviceID, "[Alert] "+a.Title, a.Message, "alert", priorityFor(a.Severity), "", "")
				t.AlertID = a.ID
				a.TicketID = t.ID
			}
			ticketID = a.TicketID
		default:
			return errors.New("unknown action")
		}
		return nil
	})
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.audit(r, "alert_"+action, fmt.Sprint(id), "")
	writeJSON(w, 200, map[string]any{"ok": true, "ticket_id": ticketID})
}

func (s *Server) handleListAlertRules(w http.ResponseWriter, r *http.Request) {
	out := []store.AlertRule{}
	s.db.View(func(st *store.State) {
		for _, id := range sortedKeys(st.AlertRules) {
			out = append(out, *st.AlertRules[id])
		}
	})
	writeJSON(w, 200, out)
}

func (s *Server) handleSaveAlertRule(w http.ResponseWriter, r *http.Request) {
	var in store.AlertRule
	if err := readJSON(r, &in); err != nil || in.Name == "" {
		writeErr(w, 400, "name required")
		return
	}
	valid := map[string]bool{"cpu": true, "mem": true, "disk": true, "offline": true, "av": true, "firewall": true, "backup": true, "integration": true, "patches": true}
	if !valid[in.Metric] {
		writeErr(w, 400, "unknown metric")
		return
	}
	if in.Severity == "" {
		in.Severity = "warning"
	}
	id, _ := pathID(r, "id")
	err := s.db.Update(func(st *store.State) error {
		if id == 0 {
			id = st.NextID("alert_rule")
		} else if st.AlertRules[id] == nil {
			return errors.New("not found")
		}
		in.ID = id
		st.AlertRules[id] = &in
		return nil
	})
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	s.audit(r, "alert_rule_save", in.Name, "")
	writeJSON(w, 200, map[string]int64{"id": id})
}

func (s *Server) handleDeleteAlertRule(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	s.db.Update(func(st *store.State) error {
		delete(st.AlertRules, id)
		return nil
	})
	s.audit(r, "alert_rule_delete", fmt.Sprint(id), "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

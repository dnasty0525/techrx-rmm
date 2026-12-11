package server

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/proto"
	"github.com/dnasty0525/techrx-rmm/internal/store"
	"github.com/dnasty0525/techrx-rmm/internal/ws"
)

// deviceSummary is the list view (no inventory/software blobs).
type deviceSummary struct {
	ID            int64          `json:"id"`
	ClientID      int64          `json:"client_id"`
	ClientName    string         `json:"client_name"`
	Hostname      string         `json:"hostname"`
	DisplayName   string         `json:"display_name"`
	OS            string         `json:"os"`
	OSVersion     string         `json:"os_version"`
	Role          string         `json:"role"`
	Online        bool           `json:"online"`
	LastSeen      int64          `json:"last_seen"`
	AgentVersion  string         `json:"agent_version"`
	RemoteIP      string         `json:"remote_ip"`
	Metrics       *proto.Metrics `json:"metrics,omitempty"`
	OpenAlerts    int            `json:"open_alerts"`
	PendingPatch  int            `json:"pending_patches"`
	SecurityState string         `json:"security_state"` // ok | warning | critical | unknown
	Tags          []string       `json:"tags"`
	Maintenance   bool           `json:"maintenance"`
	RebootReq     bool           `json:"reboot_required"`
	UpdateAvail   bool           `json:"update_available"`
}

// securityState rolls up local agent findings + integration assets.
func securityState(d *store.Device) string {
	state := "unknown"
	rank := map[string]int{"unknown": 0, "ok": 1, "warning": 2, "critical": 3}
	bump := func(s string) {
		if rank[s] > rank[state] {
			state = s
		}
	}
	if d.Security != nil {
		av, fw := false, false
		for _, p := range d.Security.Products {
			switch p.Category {
			case "antivirus":
				if p.Enabled && (p.UpToDate == nil || *p.UpToDate) {
					av = true
				}
			case "firewall":
				if p.Enabled {
					fw = true
				}
			}
		}
		bump("ok")
		if !fw {
			bump("warning")
		}
		if !av {
			bump("critical")
		}
	}
	for _, a := range d.Integrations {
		bump(a.Status)
	}
	return state
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	clientID := qInt(r, "client", 0)
	q := strings.ToLower(r.URL.Query().Get("q"))
	out := []deviceSummary{}
	s.db.View(func(st *store.State) {
		alerts := map[int64]int{}
		for _, a := range st.Alerts {
			if a.Status != "resolved" {
				alerts[a.DeviceID]++
			}
		}
		for _, id := range sortedKeys(st.Devices) {
			d := st.Devices[id]
			if clientID != 0 && d.ClientID != clientID {
				continue
			}
			if q != "" && !strings.Contains(strings.ToLower(d.Hostname+" "+d.DisplayName+" "+d.RemoteIP+" "+strings.Join(d.Tags, " ")), q) {
				continue
			}
			pending := 0
			for _, p := range st.Patches[id] {
				if p.State == store.PatchAvailable || p.State == store.PatchApproved {
					pending++
				}
			}
			cn := ""
			if c := st.Clients[d.ClientID]; c != nil {
				cn = c.Name
			}
			out = append(out, deviceSummary{ID: d.ID, ClientID: d.ClientID, ClientName: cn, Hostname: d.Hostname,
				DisplayName: d.DisplayName, OS: d.OS, OSVersion: d.OSVersion, Role: d.Role, Online: d.Online,
				LastSeen: d.LastSeen, AgentVersion: d.AgentVersion, RemoteIP: d.RemoteIP, Metrics: d.LastMetrics,
				OpenAlerts: alerts[id], PendingPatch: pending, SecurityState: securityState(d), Tags: d.Tags,
				Maintenance: d.Maintenance, RebootReq: d.RebootRequired, UpdateAvail: s.updateAvailable(d)})
		}
	})
	writeJSON(w, 200, out)
}

func (s *Server) handleGetDevice(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var out map[string]any
	s.db.View(func(st *store.State) {
		d := st.Devices[id]
		if d == nil {
			return
		}
		dc := *d
		dc.TokenHash = ""
		cn := ""
		if c := st.Clients[d.ClientID]; c != nil {
			cn = c.Name
		}
		out = map[string]any{"device": dc, "client_name": cn, "security_state": securityState(d), "update_available": s.updateAvailable(d), "latest_agent": Version}
	})
	if out == nil {
		writeErr(w, 404, "not found")
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleUpdateDevice(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var in struct {
		DisplayName *string  `json:"display_name"`
		ClientID    *int64   `json:"client_id"`
		Role        *string  `json:"role"`
		Tags        []string `json:"tags"`
		Notes       *string  `json:"notes"`
		Billable    *bool    `json:"billable"`
		Maintenance *bool    `json:"maintenance"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	err := s.db.Update(func(st *store.State) error {
		d := st.Devices[id]
		if d == nil {
			return errors.New("not found")
		}
		if in.DisplayName != nil {
			d.DisplayName = *in.DisplayName
		}
		if in.ClientID != nil {
			if st.Clients[*in.ClientID] == nil {
				return errors.New("unknown client")
			}
			d.ClientID = *in.ClientID
		}
		if in.Role != nil && (*in.Role == "workstation" || *in.Role == "server") {
			d.Role = *in.Role
		}
		if in.Tags != nil {
			d.Tags = in.Tags
		}
		if in.Notes != nil {
			d.Notes = *in.Notes
		}
		if in.Billable != nil {
			d.Billable = *in.Billable
		}
		if in.Maintenance != nil {
			d.Maintenance = *in.Maintenance
		}
		return nil
	})
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.audit(r, "device_update", fmt.Sprint(id), "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var host string
	s.db.Update(func(st *store.State) error {
		if d := st.Devices[id]; d != nil {
			host = d.Hostname
		}
		delete(st.Devices, id)
		delete(st.Patches, id)
		return nil
	})
	s.db.Metrics.Delete(id)
	s.hub.mu.RLock()
	a := s.hub.agents[id]
	s.hub.mu.RUnlock()
	if a != nil {
		a.conn.Close()
	}
	s.audit(r, "device_delete", host, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func parseRange(r *http.Request) (from, to int64) {
	to = time.Now().Unix()
	rng := r.URL.Query().Get("range")
	d := 24 * time.Hour
	switch rng {
	case "1h":
		d = time.Hour
	case "6h":
		d = 6 * time.Hour
	case "7d":
		d = 7 * 24 * time.Hour
	case "30d":
		d = 30 * 24 * time.Hour
	case "90d":
		d = 90 * 24 * time.Hour
	}
	return to - int64(d.Seconds()), to
}

func (s *Server) handleDeviceMetrics(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	from, to := parseRange(r)
	pts := s.db.Metrics.Series(id, from, to)
	out := make([][5]float64, 0, len(pts))
	for _, p := range pts {
		out = append(out, [5]float64{float64(p.TS), float64(p.CPU), float64(p.Mem), float64(p.Disk), float64(p.MaxCPU)})
	}
	writeJSON(w, 200, map[string]any{"columns": []string{"ts", "cpu", "mem", "disk", "max_cpu"}, "points": out})
}

// uptimePercent computes availability for a device over [from,to].
func uptimePercent(st *store.State, deviceID, from, to int64) float64 {
	d := st.Devices[deviceID]
	if d == nil || to <= from {
		return 0
	}
	start := from
	if d.FirstSeen > start {
		start = d.FirstSeen
	}
	if start >= to {
		return 100
	}
	// state at start = last event before start
	online := false
	var evs []store.UptimeEvent
	for _, e := range st.UptimeEvents {
		if e.DeviceID != deviceID {
			continue
		}
		if e.TS <= start {
			online = e.Online
		} else if e.TS <= to {
			evs = append(evs, e)
		}
	}
	var up int64
	cur := start
	for _, e := range evs {
		if online {
			up += e.TS - cur
		}
		cur, online = e.TS, e.Online
	}
	if online {
		up += to - cur
	}
	return 100 * float64(up) / float64(to-start)
}

func (s *Server) handleDeviceUptime(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	from, to := parseRange(r)
	var evs []store.UptimeEvent
	var pct float64
	s.db.View(func(st *store.State) {
		for _, e := range st.UptimeEvents {
			if e.DeviceID == id && e.TS >= from {
				evs = append(evs, e)
			}
		}
		pct = uptimePercent(st, id, from, to)
	})
	sort.Slice(evs, func(i, j int) bool { return evs[i].TS > evs[j].TS })
	if len(evs) > 200 {
		evs = evs[:200]
	}
	if evs == nil {
		evs = []store.UptimeEvent{}
	}
	writeJSON(w, 200, map[string]any{"uptime_percent": round2(pct), "events": evs})
}

func (s *Server) handleDeviceAction(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var in struct{ Action string }
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	kinds := map[string]string{"reboot": proto.JobReboot, "inventory": proto.JobInventory,
		"security_scan": proto.JobSecurityScan, "patch_scan": proto.JobPatchScan, "update_agent": proto.JobUpdateAgent}
	kind, ok := kinds[in.Action]
	if !ok {
		writeErr(w, 400, "unknown action")
		return
	}
	var jid int64
	var err error
	if kind == proto.JobUpdateAgent {
		jid, err = s.queueAgentUpdate(userFrom(r).Email, id)
	} else {
		jid, err = s.createJob(userFrom(r).Email, store.Job{DeviceID: id, Kind: kind, TimeoutSec: 1800})
	}
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.audit(r, "device_action", fmt.Sprint(id), in.Action)
	writeJSON(w, 200, map[string]int64{"job_id": jid})
}

// handleTerminalWS bridges a browser terminal to a shell on the agent.
func (s *Server) handleTerminalWS(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	if !s.hub.isOnline(id) {
		writeErr(w, 409, "device offline")
		return
	}
	shell := r.URL.Query().Get("shell")
	c, err := ws.Upgrade(w, r, nil) // origin already checked by auth middleware
	if err != nil {
		return
	}
	ch, rl := s.hub.openChannel(id, "term", c)
	s.audit(r, "terminal_open", fmt.Sprint(id), shell)
	if err := s.hub.send(id, proto.TTermOpen, "", proto.TermOpen{Channel: ch, Shell: shell}); err != nil {
		c.Close()
		return
	}
	s.hub.runRelay(rl, ch, proto.BTermData, proto.TTermClose)
	s.audit(r, "terminal_close", fmt.Sprint(id), "")
}

// handleTunnelWS relays raw TCP to a port on (or reachable from) the
// device. Used by the in-browser VNC viewer and by `rmm-agent connect`
// for RDP/SSH/anything TCP.
func (s *Server) handleTunnelWS(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	port, _ := strconv.Atoi(r.URL.Query().Get("port"))
	if port <= 0 || port > 65535 {
		writeErr(w, 400, "port required")
		return
	}
	host := r.URL.Query().Get("host")
	if !s.hub.isOnline(id) {
		writeErr(w, 409, "device offline")
		return
	}
	c, err := ws.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	ch, rl := s.hub.openChannel(id, "tunnel", c)
	s.audit(r, "tunnel_open", fmt.Sprint(id), fmt.Sprintf("%s:%d", host, port))
	if err := s.hub.send(id, proto.TTunnelOpen, "", proto.TunnelOpen{Channel: ch, Port: port, Host: host}); err != nil {
		c.Close()
		return
	}
	s.hub.runRelay(rl, ch, proto.BTunnelData, proto.TTunnelClose)
}

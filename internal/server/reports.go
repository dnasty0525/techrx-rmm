package server

import (
	"encoding/csv"
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/store"
)

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	client := qInt(r, "client", 0)
	type hot struct {
		ID       int64   `json:"id"`
		Hostname string  `json:"hostname"`
		Client   string  `json:"client"`
		Value    float64 `json:"value"`
	}
	out := map[string]any{}
	s.db.View(func(st *store.State) {
		var devices, online, servers, secCrit, secWarn, reboot int
		var cpuHot, diskHot []hot
		os := map[string]int{}
		for _, d := range st.Devices {
			if client != 0 && d.ClientID != client {
				continue
			}
			devices++
			if d.Online {
				online++
			}
			if d.Role == "server" {
				servers++
			}
			if d.RebootRequired {
				reboot++
			}
			os[d.OS]++
			switch securityState(d) {
			case "critical":
				secCrit++
			case "warning":
				secWarn++
			}
			if d.Online && d.LastMetrics != nil {
				cpuHot = append(cpuHot, hot{d.ID, deviceLabel(st, d.ID), clientName(st, d.ClientID), round2(d.LastMetrics.CPU)})
				maxDisk := 0.0
				for _, dk := range d.LastMetrics.Disks {
					maxDisk = max(maxDisk, dk.Percent)
				}
				diskHot = append(diskHot, hot{d.ID, deviceLabel(st, d.ID), clientName(st, d.ClientID), round2(maxDisk)})
			}
		}
		sort.Slice(cpuHot, func(i, j int) bool { return cpuHot[i].Value > cpuHot[j].Value })
		sort.Slice(diskHot, func(i, j int) bool { return diskHot[i].Value > diskHot[j].Value })
		if len(cpuHot) > 5 {
			cpuHot = cpuHot[:5]
		}
		if len(diskHot) > 5 {
			diskHot = diskHot[:5]
		}
		alerts := map[string]int{}
		for _, a := range st.Alerts {
			if a.Status != "resolved" && (client == 0 || a.ClientID == client) {
				alerts[a.Severity]++
			}
		}
		tickets := map[string]int{}
		overdue := 0
		now := time.Now().Unix()
		for _, t := range st.Tickets {
			if client != 0 && t.ClientID != client {
				continue
			}
			if t.Status != "resolved" && t.Status != "closed" {
				tickets[t.Status]++
				if t.DueAt > 0 && now > t.DueAt {
					overdue++
				}
			}
		}
		pending, critPending, failed := 0, 0, 0
		for did, recs := range st.Patches {
			if d := st.Devices[did]; d == nil || (client != 0 && d.ClientID != client) {
				continue
			}
			for _, p := range recs {
				switch p.State {
				case store.PatchAvailable, store.PatchApproved:
					pending++
					if autoApproves("security", p) {
						critPending++
					}
				case store.PatchFailed:
					failed++
				}
			}
		}
		jobsRunning := 0
		for _, j := range st.Jobs {
			if j.Status == store.JobRunning || j.Status == store.JobSent || j.Status == store.JobQueued {
				jobsRunning++
			}
		}
		intErr := 0
		for _, it := range st.Integrations {
			if it.Enabled && it.LastError != "" {
				intErr++
			}
		}
		out = map[string]any{
			"devices": devices, "online": online, "offline": devices - online, "servers": servers, "reboot_pending": reboot,
			"os": os, "security_critical": secCrit, "security_warning": secWarn,
			"alerts": alerts, "tickets": tickets, "tickets_overdue": overdue,
			"patches_pending": pending, "patches_security": critPending, "patches_failed": failed,
			"jobs_active": jobsRunning, "integration_errors": intErr,
			"top_cpu": cpuHot, "top_disk": diskHot, "clients": len(st.Clients),
			"chats_waiting": countWaitingChats(st),
		}
	})
	writeJSON(w, 200, out)
}

// clientSummaryLocked builds the numbers for executive/client reports.
type clientReport struct {
	Client        store.Client
	Company       string
	From, To      time.Time
	Devices       []deviceReportRow
	AvgUptime     float64
	AlertsTotal   int
	AlertsCrit    int
	TicketsOpened int
	TicketsClosed int
	LaborHours    float64
	PatchesInst   int
	PatchesPend   int
	SecurityOK    int
	SecurityBad   int
	Integrations  []store.IntegrationAsset
}

type deviceReportRow struct {
	ID       int64
	Name     string
	OS       string
	Role     string
	Online   bool
	Uptime   float64
	AvgCPU   float64
	MaxCPU   float64
	AvgMem   float64
	MaxDisk  float64
	Security string
	PendingP int
	LastSeen time.Time
}

func (s *Server) buildClientReport(clientID int64, days int) (*clientReport, bool) {
	to := time.Now()
	from := to.AddDate(0, 0, -days)
	var rep *clientReport
	var devIDs []int64
	s.db.View(func(st *store.State) {
		c := st.Clients[clientID]
		if c == nil {
			return
		}
		rep = &clientReport{Client: *c, Company: st.Settings.CompanyName, From: from, To: to}
		for _, d := range st.Devices {
			if d.ClientID == clientID {
				devIDs = append(devIDs, d.ID)
			}
		}
	})
	if rep == nil {
		return nil, false
	}
	sums := map[int64]store.Summary{}
	for _, id := range devIDs {
		sums[id] = s.db.Metrics.Summarize(id, from.Unix(), to.Unix())
	}
	s.db.View(func(st *store.State) {
		var upSum float64
		for _, id := range devIDs {
			d := st.Devices[id]
			if d == nil {
				continue
			}
			pend := 0
			for _, p := range st.Patches[id] {
				switch p.State {
				case store.PatchAvailable, store.PatchApproved, store.PatchFailed:
					pend++
				case store.PatchInstalled:
					if p.InstalledAt >= from.Unix() {
						rep.PatchesInst++
					}
				}
			}
			rep.PatchesPend += pend
			sec := securityState(d)
			if sec == "ok" {
				rep.SecurityOK++
			} else if sec != "unknown" {
				rep.SecurityBad++
			}
			up := uptimePercent(st, id, from.Unix(), to.Unix())
			upSum += up
			sm := sums[id]
			rep.Devices = append(rep.Devices, deviceReportRow{ID: id, Name: deviceLabel(st, id), OS: d.OS + " " + d.OSVersion, Role: d.Role,
				Online: d.Online, Uptime: round2(up), AvgCPU: round2(sm.AvgCPU), MaxCPU: round2(sm.MaxCPU), AvgMem: round2(sm.AvgMem),
				MaxDisk: round2(sm.MaxDisk), Security: sec, PendingP: pend, LastSeen: time.Unix(d.LastSeen, 0)})
			for _, a := range d.Integrations {
				rep.Integrations = append(rep.Integrations, a)
			}
		}
		if n := len(rep.Devices); n > 0 {
			rep.AvgUptime = round2(upSum / float64(n))
		}
		sort.Slice(rep.Devices, func(i, j int) bool { return rep.Devices[i].Name < rep.Devices[j].Name })
		for _, a := range st.Alerts {
			if a.ClientID == clientID && a.Created >= from.Unix() {
				rep.AlertsTotal++
				if a.Severity == "critical" {
					rep.AlertsCrit++
				}
			}
		}
		for _, t := range st.Tickets {
			if t.ClientID != clientID {
				continue
			}
			if t.Created >= from.Unix() {
				rep.TicketsOpened++
			}
			if t.ResolvedAt >= from.Unix() {
				rep.TicketsClosed++
			}
		}
		for _, te := range st.TimeEntries {
			if te.ClientID == clientID && te.Date >= from.Unix() {
				rep.LaborHours += float64(te.Minutes) / 60
			}
		}
		rep.LaborHours = round2(rep.LaborHours)
	})
	return rep, true
}

func (s *Server) handleReportSummary(w http.ResponseWriter, r *http.Request) {
	days := int(qInt(r, "days", 30))
	client := qInt(r, "client", 0)
	var ids []int64
	s.db.View(func(st *store.State) {
		for _, id := range sortedKeys(st.Clients) {
			if client == 0 || id == client {
				ids = append(ids, id)
			}
		}
	})
	out := []map[string]any{}
	for _, id := range ids {
		rep, ok := s.buildClientReport(id, days)
		if !ok {
			continue
		}
		out = append(out, map[string]any{"client_id": id, "client": rep.Client.Name, "devices": len(rep.Devices),
			"avg_uptime": rep.AvgUptime, "alerts": rep.AlertsTotal, "critical_alerts": rep.AlertsCrit,
			"tickets_opened": rep.TicketsOpened, "tickets_closed": rep.TicketsClosed, "labor_hours": rep.LaborHours,
			"patches_installed": rep.PatchesInst, "patches_pending": rep.PatchesPend,
			"security_ok": rep.SecurityOK, "security_issues": rep.SecurityBad})
	}
	writeJSON(w, 200, out)
}

var reportTmpl = template.Must(template.New("rep").Funcs(template.FuncMap{
	"pct":  func(v float64) string { return fmt.Sprintf("%.1f%%", v) },
	"date": func(t time.Time) string { return t.Format("Jan 2, 2006") },
	"ago": func(t time.Time) string {
		d := time.Since(t)
		switch {
		case d < time.Minute:
			return "just now"
		case d < time.Hour:
			return fmt.Sprintf("%dm ago", int(d.Minutes()))
		case d < 48*time.Hour:
			return fmt.Sprintf("%dh ago", int(d.Hours()))
		}
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	},
}).Parse(`<!doctype html><html><head><meta charset="utf-8"><title>{{.Client.Name}} — IT Report</title>
<style>body{font-family:system-ui,sans-serif;color:#1a1a1a;max-width:1000px;margin:30px auto;padding:0 20px}
h1{margin:0}h2{margin-top:32px;border-bottom:2px solid #eee;padding-bottom:6px}.muted{color:#666}
.kpis{display:grid;grid-template-columns:repeat(4,1fr);gap:12px;margin-top:20px}.kpi{border:1px solid #e3e3e3;border-radius:8px;padding:14px}
.kpi b{display:block;font-size:26px}table{width:100%;border-collapse:collapse;font-size:13px}th,td{padding:6px 8px;border-bottom:1px solid #eee;text-align:left}
.ok{color:#137333}.warning{color:#b06000}.critical{color:#c5221f}.unknown{color:#666}@media print{button{display:none}}</style></head><body>
<button onclick="print()">Print / Save PDF</button>
<h1>{{.Client.Name}}</h1><div class="muted">IT service report by {{.Company}} · {{date .From}} – {{date .To}}</div>
<div class="kpis">
<div class="kpi"><span class="muted">Managed devices</span><b>{{len .Devices}}</b></div>
<div class="kpi"><span class="muted">Average uptime</span><b>{{pct .AvgUptime}}</b></div>
<div class="kpi"><span class="muted">Updates installed</span><b>{{.PatchesInst}}</b></div>
<div class="kpi"><span class="muted">Updates pending</span><b>{{.PatchesPend}}</b></div>
<div class="kpi"><span class="muted">Alerts (critical)</span><b>{{.AlertsTotal}} ({{.AlertsCrit}})</b></div>
<div class="kpi"><span class="muted">Tickets opened / closed</span><b>{{.TicketsOpened}} / {{.TicketsClosed}}</b></div>
<div class="kpi"><span class="muted">Technician hours</span><b>{{.LaborHours}}</b></div>
<div class="kpi"><span class="muted">Security: healthy / issues</span><b>{{.SecurityOK}} / {{.SecurityBad}}</b></div>
</div>
<h2>Devices</h2><table><tr><th>Device</th><th>OS</th><th>Uptime</th><th>Avg CPU</th><th>Peak CPU</th><th>Avg RAM</th><th>Peak disk</th><th>Security</th><th>Pending updates</th><th>Last seen</th></tr>
{{range .Devices}}<tr><td>{{.Name}}</td><td>{{.OS}}</td><td>{{pct .Uptime}}</td><td>{{pct .AvgCPU}}</td><td>{{pct .MaxCPU}}</td><td>{{pct .AvgMem}}</td><td>{{pct .MaxDisk}}</td><td class="{{.Security}}">{{.Security}}</td><td>{{.PendingP}}</td><td>{{if .Online}}online{{else}}{{ago .LastSeen}}{{end}}</td></tr>{{end}}</table>
{{if .Integrations}}<h2>Security &amp; backup integrations</h2><table><tr><th>Product</th><th>Asset</th><th>Status</th><th>Detail</th></tr>
{{range .Integrations}}<tr><td>{{.Provider}}</td><td>{{.Name}}</td><td class="{{.Status}}">{{.Status}}</td><td>{{.Detail}}</td></tr>{{end}}</table>{{end}}
</body></html>`))

func (s *Server) handleClientReportHTML(w http.ResponseWriter, r *http.Request) {
	rep, ok := s.buildClientReport(qInt(r, "client", 0), int(qInt(r, "days", 30)))
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	reportTmpl.Execute(w, rep)
}

var deviceReportTmpl = template.Must(template.New("dev").Funcs(template.FuncMap{
	"pct": func(v float64) string { return fmt.Sprintf("%.1f%%", v) },
}).Parse(`<!doctype html><html><head><meta charset="utf-8"><title>{{.Name}} — Device report</title>
<style>body{font-family:system-ui,sans-serif;max-width:900px;margin:30px auto;padding:0 20px}table{width:100%;border-collapse:collapse;font-size:13px;margin-top:10px}
th,td{padding:6px 8px;border-bottom:1px solid #eee;text-align:left}h2{margin-top:28px}@media print{button{display:none}}</style></head><body>
<button onclick="print()">Print / Save PDF</button><h1>{{.Name}}</h1><div>{{.Client}} · last {{.Days}} days</div>
<h2>Performance</h2><table><tr><th>Uptime</th><th>Avg CPU</th><th>Peak CPU</th><th>Avg RAM</th><th>Peak RAM</th><th>Avg disk</th><th>Peak disk</th></tr>
<tr><td>{{pct .Uptime}}</td><td>{{pct .S.AvgCPU}}</td><td>{{pct .S.MaxCPU}}</td><td>{{pct .S.AvgMem}}</td><td>{{pct .S.MaxMem}}</td><td>{{pct .S.AvgDisk}}</td><td>{{pct .S.MaxDisk}}</td></tr></table>
{{with .Inv}}<h2>Hardware</h2><table><tr><td>Model</td><td>{{.Vendor}} {{.Model}}</td></tr><tr><td>Serial</td><td>{{.Serial}}</td></tr>
<tr><td>CPU</td><td>{{.CPUModel}} ({{.CPUCores}} cores)</td></tr><tr><td>Memory</td><td>{{printf "%.1f" .MemTotalMB}} MB</td></tr>
<tr><td>OS</td><td>{{.OS}} {{.OSVersion}} ({{.Arch}})</td></tr><tr><td>IPs</td><td>{{range .IPs}}{{.}} {{end}}</td></tr></table>
<h2>Disks</h2><table><tr><th>Volume</th><th>Size GB</th><th>Used GB</th><th>Used</th></tr>{{range .Disks}}<tr><td>{{.Mount}}</td><td>{{printf "%.1f" .TotalGB}}</td><td>{{printf "%.1f" .UsedGB}}</td><td>{{printf "%.1f" .Percent}}%</td></tr>{{end}}</table>
<h2>Installed software ({{len .Software}})</h2><table><tr><th>Name</th><th>Version</th><th>Publisher</th></tr>{{range .Software}}<tr><td>{{.Name}}</td><td>{{.Version}}</td><td>{{.Publisher}}</td></tr>{{end}}</table>{{end}}
{{if .Patches}}<h2>Updates</h2><table><tr><th>Update</th><th>Severity</th><th>State</th></tr>{{range .Patches}}<tr><td>{{.Title}}</td><td>{{.Severity}}</td><td>{{.State}}</td></tr>{{end}}</table>{{end}}
</body></html>`))

func (s *Server) handleDeviceReportHTML(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	days := int(qInt(r, "days", 30))
	to := time.Now().Unix()
	from := to - int64(days)*86400
	sum := s.db.Metrics.Summarize(id, from, to)
	var data map[string]any
	s.db.View(func(st *store.State) {
		d := st.Devices[id]
		if d == nil {
			return
		}
		var patches []store.PatchRecord
		for _, p := range st.Patches[id] {
			patches = append(patches, *p)
		}
		sort.Slice(patches, func(i, j int) bool { return patches[i].Title < patches[j].Title })
		data = map[string]any{"Name": deviceLabel(st, id), "Client": clientName(st, d.ClientID), "Days": days, "S": sum,
			"Uptime": uptimePercent(st, id, from, to), "Inv": d.Inventory, "Patches": patches}
	})
	if data == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	deviceReportTmpl.Execute(w, data)
}

func csvOut(w http.ResponseWriter, name string, rows [][]string) {
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", "attachment; filename="+name)
	cw := csv.NewWriter(w)
	for _, r := range rows {
		for i, c := range r { // neutralize spreadsheet formula injection
			if c != "" && strings.ContainsAny(c[:1], "=+-@") {
				r[i] = "'" + c
			}
		}
		cw.Write(r)
	}
	cw.Flush()
}

func (s *Server) handleDevicesCSV(w http.ResponseWriter, r *http.Request) {
	client := qInt(r, "client", 0)
	rows := [][]string{{"id", "client", "hostname", "display_name", "role", "os", "os_version", "online", "last_seen", "ip", "cpu_model", "ram_mb", "serial", "model", "security", "agent_version"}}
	s.db.View(func(st *store.State) {
		for _, id := range sortedKeys(st.Devices) {
			d := st.Devices[id]
			if client != 0 && d.ClientID != client {
				continue
			}
			cpu, ram, serial, model := "", "", "", ""
			if inv := d.Inventory; inv != nil {
				cpu, ram, serial, model = inv.CPUModel, fmt.Sprintf("%.0f", inv.MemTotalMB), inv.Serial, strings.TrimSpace(inv.Vendor+" "+inv.Model)
			}
			rows = append(rows, []string{fmt.Sprint(d.ID), clientName(st, d.ClientID), d.Hostname, d.DisplayName, d.Role, d.OS, d.OSVersion,
				fmt.Sprint(d.Online), time.Unix(d.LastSeen, 0).Format(time.RFC3339), d.RemoteIP, cpu, ram, serial, model, securityState(d), d.AgentVersion})
		}
	})
	csvOut(w, "devices.csv", rows)
}

func (s *Server) handlePatchesCSV(w http.ResponseWriter, r *http.Request) {
	client := qInt(r, "client", 0)
	rows := [][]string{{"client", "hostname", "patch_id", "title", "severity", "category", "state", "first_seen", "installed_at", "error"}}
	s.db.View(func(st *store.State) {
		for _, did := range sortedKeys(st.Patches) {
			d := st.Devices[did]
			if d == nil || (client != 0 && d.ClientID != client) {
				continue
			}
			for _, pid := range sortedKeys(st.Patches[did]) {
				p := st.Patches[did][pid]
				inst := ""
				if p.InstalledAt > 0 {
					inst = time.Unix(p.InstalledAt, 0).Format(time.RFC3339)
				}
				rows = append(rows, []string{clientName(st, d.ClientID), d.Hostname, p.ID, p.Title, p.Severity, p.Category, p.State,
					time.Unix(p.FirstSeen, 0).Format(time.RFC3339), inst, p.Error})
			}
		}
	})
	csvOut(w, "patches.csv", rows)
}

func (s *Server) handlePerformanceCSV(w http.ResponseWriter, r *http.Request) {
	client := qInt(r, "client", 0)
	days := qInt(r, "days", 30)
	to := time.Now().Unix()
	from := to - days*86400
	type dv struct {
		id           int64
		client, name string
	}
	var devs []dv
	uptime := map[int64]float64{}
	s.db.View(func(st *store.State) {
		for _, id := range sortedKeys(st.Devices) {
			d := st.Devices[id]
			if client == 0 || d.ClientID == client {
				devs = append(devs, dv{id, clientName(st, d.ClientID), deviceLabel(st, id)})
				uptime[id] = uptimePercent(st, id, from, to)
			}
		}
	})
	rows := [][]string{{"client", "device", "uptime_pct", "avg_cpu", "max_cpu", "avg_mem", "max_mem", "avg_disk", "max_disk", "samples"}}
	for _, d := range devs {
		sm := s.db.Metrics.Summarize(d.id, from, to)
		f := func(v float64) string { return fmt.Sprintf("%.1f", v) }
		rows = append(rows, []string{d.client, d.name, f(uptime[d.id]), f(sm.AvgCPU), f(sm.MaxCPU), f(sm.AvgMem), f(sm.MaxMem), f(sm.AvgDisk), f(sm.MaxDisk), fmt.Sprint(sm.Samples)})
	}
	csvOut(w, "performance.csv", rows)
}

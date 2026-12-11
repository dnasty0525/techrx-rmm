package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"sort"
	"strings"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/store"
)

const sessionTTL = 12 * time.Hour

// bootstrap seeds defaults on first run.
func (s *Server) bootstrap() {
	s.db.Update(func(st *store.State) error {
		set := &st.Settings
		if set.CompanyName == "" {
			set.CompanyName = "My MSP"
		}
		if set.Currency == "" {
			set.Currency = "USD"
		}
		if set.InvoiceDueDays == 0 {
			set.InvoiceDueDays = 15
		}
		if set.MetricsIntervalSec == 0 {
			set.MetricsIntervalSec = 30
		}
		if set.OfflineAfterSec == 0 {
			set.OfflineAfterSec = 120
		}
		if set.TicketSLAHours == 0 {
			set.TicketSLAHours = 24
		}
		if set.SMTPPort == 0 {
			set.SMTPPort = 587
		}
		if set.AIModel == "" {
			set.AIModel = defaultAIModel
		}
		if st.Meta["chat_defaults"] == "" { // one-time defaults for the chat feature
			set.ChatEnabled = true
			set.AIAutoAfterSec = defaultAIAutoWait
			st.Meta["chat_defaults"] = "1"
		}
		if st.Meta["seeded"] == "" {
			seedDefaults(st)
			st.Meta["seeded"] = "1"
		} else {
			syncBuiltinScripts(st)
		}
		return nil
	})
}

func seedDefaults(st *store.State) {
	rules := []store.AlertRule{
		{Name: "High CPU (>90% for 10 min)", Metric: "cpu", Threshold: 90, DurationMin: 10, Severity: "warning", Notify: true},
		{Name: "High memory (>92% for 15 min)", Metric: "mem", Threshold: 92, DurationMin: 15, Severity: "warning", Notify: true},
		{Name: "Disk almost full (>90%)", Metric: "disk", Threshold: 90, DurationMin: 5, Severity: "critical", Notify: true, CreateTicket: true},
		{Name: "Device offline (>15 min)", Metric: "offline", Threshold: 15, Severity: "critical", Notify: true, CreateTicket: true},
		{Name: "Antivirus disabled or outdated", Metric: "av", Severity: "critical", Notify: true, CreateTicket: true},
		{Name: "Firewall disabled", Metric: "firewall", Severity: "warning", Notify: true},
		{Name: "Backup failing (integration)", Metric: "backup", Severity: "critical", Notify: true, CreateTicket: true},
		{Name: "Integration reports critical", Metric: "integration", Severity: "critical", Notify: true, CreateTicket: true},
		{Name: "Critical patches pending > 14 days", Metric: "patches", Threshold: 14, Severity: "warning"},
	}
	for i := range rules {
		r := rules[i]
		r.ID = st.NextID("alert_rule")
		r.Enabled = true
		st.AlertRules[r.ID] = &r
	}
	pid := st.NextID("plan")
	st.Plans[pid] = &store.Plan{ID: pid, Name: "Managed Essentials", BaseMonthly: 0, PerWorkstation: 35, PerServer: 95,
		HourlyRate: 110, IncludedHours: 0, Description: "Monitoring, patching, AV management; labor billed hourly"}
	pid2 := st.NextID("plan")
	st.Plans[pid2] = &store.Plan{ID: pid2, Name: "All-Inclusive", BaseMonthly: 150, PerWorkstation: 75, PerServer: 175,
		HourlyRate: 95, IncludedHours: 4, Description: "Everything in Essentials plus included remote labor"}
	pp := st.NextID("patch_policy")
	st.PatchPolicies[pp] = &store.PatchPolicy{ID: pp, Name: "Weekly - Wednesday 2 AM", AutoApprove: "security",
		Days: [7]bool{false, false, false, true, false, false, false}, Hour: 2, Reboot: false, Enabled: false}
	for _, sc := range builtinScripts() {
		sc := sc
		sc.ID = st.NextID("script")
		sc.Builtin = true
		st.Scripts[sc.ID] = &sc
	}
}

// ---------- setup / login ----------

func (s *Server) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	var n int
	s.db.View(func(st *store.State) { n = len(st.Users) })
	writeJSON(w, 200, map[string]bool{"needs_setup": n == 0})
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	var in struct{ Email, Name, Password, Company string }
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := validateNewUser(in.Email, in.Password); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	hash, _ := hashPassword(in.Password)
	err := s.db.Update(func(st *store.State) error {
		if len(st.Users) > 0 {
			return errors.New("setup already completed")
		}
		id := st.NextID("user")
		st.Users[id] = &store.User{ID: id, Email: strings.ToLower(in.Email), Name: in.Name, Role: store.RoleAdmin, PassHash: hash, Created: time.Now().Unix()}
		if in.Company != "" {
			st.Settings.CompanyName = in.Company
		}
		return nil
	})
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	s.audit(r, "setup", in.Email, "initial admin created")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func validateNewUser(email, pw string) error {
	if _, err := mail.ParseAddress(email); err != nil {
		return errors.New("valid email required")
	}
	if len(pw) < 10 {
		return errors.New("password must be at least 10 characters")
	}
	return nil
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.loginLimiter.allow(clientIP(r)) {
		writeErr(w, 429, "too many attempts, wait a minute")
		return
	}
	var in struct{ Email, Password string }
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var user *store.User
	s.db.View(func(st *store.State) {
		for _, u := range st.Users {
			if strings.EqualFold(u.Email, in.Email) && !u.Disabled {
				c := *u
				user = &c
			}
		}
	})
	if user == nil || !checkPassword(user.PassHash, in.Password) {
		s.db.Update(func(st *store.State) error {
			st.AddAudit(store.AuditEntry{User: in.Email, Action: "login_failed", IP: clientIP(r)})
			return nil
		})
		writeErr(w, 401, "invalid email or password")
		return
	}
	token := randToken(32)
	exp := time.Now().Add(sessionTTL)
	s.db.Update(func(st *store.State) error {
		now := time.Now().Unix()
		for k, ss := range st.Sessions { // prune expired
			if ss.Expires != 0 && ss.Expires < now {
				delete(st.Sessions, k)
			}
		}
		st.Sessions[sha256Hex(token)] = &store.Session{TokenHash: sha256Hex(token), UserID: user.ID, Kind: "session", Created: now, Expires: exp.Unix()}
		st.AddAudit(store.AuditEntry{User: user.Email, Action: "login", IP: clientIP(r)})
		return nil
	})
	http.SetCookie(w, &http.Cookie{Name: "rmm_session", Value: token, Path: "/", HttpOnly: true,
		Secure: !s.cfg.InsecureDev, SameSite: http.SameSiteStrictMode, Expires: exp})
	writeJSON(w, 200, map[string]any{"ok": true, "user": publicUser(*user)})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie("rmm_session"); err == nil {
		s.db.Update(func(st *store.State) error {
			delete(st.Sessions, sha256Hex(c.Value))
			return nil
		})
	}
	http.SetCookie(w, &http.Cookie{Name: "rmm_session", Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func publicUser(u store.User) map[string]any {
	return map[string]any{"id": u.ID, "email": u.Email, "name": u.Name, "role": u.Role, "disabled": u.Disabled, "created": u.Created}
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var company string
	s.db.View(func(st *store.State) { company = st.Settings.CompanyName })
	writeJSON(w, 200, map[string]any{"user": publicUser(u.User), "company": company, "server_version": Version})
}

// ---------- users ----------

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	out := []map[string]any{}
	s.db.View(func(st *store.State) {
		for _, id := range sortedKeys(st.Users) {
			out = append(out, publicUser(*st.Users[id]))
		}
	})
	writeJSON(w, 200, out)
}

// handleDirectory lists active users (names only) for assignment pickers.
func (s *Server) handleDirectory(w http.ResponseWriter, r *http.Request) {
	out := []map[string]any{}
	s.db.View(func(st *store.State) {
		for _, id := range sortedKeys(st.Users) {
			if u := st.Users[id]; !u.Disabled {
				out = append(out, map[string]any{"id": u.ID, "name": u.Name, "email": u.Email})
			}
		}
	})
	writeJSON(w, 200, out)
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var in struct{ Email, Name, Role, Password string }
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := validateNewUser(in.Email, in.Password); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if roleRank[in.Role] == 0 {
		writeErr(w, 400, "role must be admin, tech or readonly")
		return
	}
	hash, _ := hashPassword(in.Password)
	var id int64
	err := s.db.Update(func(st *store.State) error {
		for _, u := range st.Users {
			if strings.EqualFold(u.Email, in.Email) {
				return errors.New("email already exists")
			}
		}
		id = st.NextID("user")
		st.Users[id] = &store.User{ID: id, Email: strings.ToLower(in.Email), Name: in.Name, Role: in.Role, PassHash: hash, Created: time.Now().Unix()}
		return nil
	})
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	s.audit(r, "user_create", in.Email, in.Role)
	writeJSON(w, 201, map[string]int64{"id": id})
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var in struct {
		Name     *string
		Role     *string
		Disabled *bool
		Password *string
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var hash string
	if in.Password != nil {
		if len(*in.Password) < 10 {
			writeErr(w, 400, "password must be at least 10 characters")
			return
		}
		hash, _ = hashPassword(*in.Password)
	}
	err = s.db.Update(func(st *store.State) error {
		u := st.Users[id]
		if u == nil {
			return errors.New("not found")
		}
		if in.Name != nil {
			u.Name = *in.Name
		}
		if in.Role != nil {
			if roleRank[*in.Role] == 0 {
				return errors.New("bad role")
			}
			u.Role = *in.Role
		}
		if in.Disabled != nil {
			u.Disabled = *in.Disabled
		}
		if hash != "" {
			u.PassHash = hash
		}
		if u.Disabled || hash != "" {
			for k, ss := range st.Sessions {
				if ss.UserID == id && ss.Kind == "session" {
					delete(st.Sessions, k)
				}
			}
		}
		return nil
	})
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.audit(r, "user_update", fmt.Sprint(id), "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r, "id")
	if err != nil || id == userFrom(r).ID {
		writeErr(w, 400, "cannot delete this user")
		return
	}
	s.db.Update(func(st *store.State) error {
		delete(st.Users, id)
		for k, ss := range st.Sessions {
			if ss.UserID == id {
				delete(st.Sessions, k)
			}
		}
		return nil
	})
	s.audit(r, "user_delete", fmt.Sprint(id), "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	var in struct{ Current, New string }
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	u := userFrom(r)
	if !checkPassword(u.PassHash, in.Current) {
		writeErr(w, 403, "current password is wrong")
		return
	}
	if len(in.New) < 10 {
		writeErr(w, 400, "password must be at least 10 characters")
		return
	}
	hash, _ := hashPassword(in.New)
	s.db.Update(func(st *store.State) error {
		if x := st.Users[u.ID]; x != nil {
			x.PassHash = hash
		}
		return nil
	})
	s.audit(r, "password_change", u.Email, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---------- API tokens (for the tunnel CLI and automation) ----------

func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	out := []map[string]any{}
	s.db.View(func(st *store.State) {
		for _, ss := range st.Sessions {
			if ss.Kind == "api" && (ss.UserID == u.ID || u.Role == store.RoleAdmin) {
				out = append(out, map[string]any{"id": ss.TokenHash[:16], "name": ss.Name, "created": ss.Created, "user_id": ss.UserID})
			}
		}
	})
	sort.Slice(out, func(i, j int) bool { return out[i]["created"].(int64) > out[j]["created"].(int64) })
	writeJSON(w, 200, out)
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name string }
	readJSON(r, &in)
	if in.Name == "" {
		in.Name = "api token"
	}
	u := userFrom(r)
	tok := "rmm_" + randToken(32)
	s.db.Update(func(st *store.State) error {
		h := sha256Hex(tok)
		st.Sessions[h] = &store.Session{TokenHash: h, UserID: u.ID, Kind: "api", Name: in.Name, Created: time.Now().Unix()}
		return nil
	})
	s.audit(r, "token_create", in.Name, "")
	writeJSON(w, 201, map[string]string{"token": tok, "note": "shown once; store it securely"})
}

func (s *Server) handleDeleteToken(w http.ResponseWriter, r *http.Request) {
	prefix := r.PathValue("hash")
	u := userFrom(r)
	s.db.Update(func(st *store.State) error {
		for k, ss := range st.Sessions {
			if ss.Kind == "api" && strings.HasPrefix(k, prefix) && len(prefix) >= 16 && (ss.UserID == u.ID || u.Role == store.RoleAdmin) {
				delete(st.Sessions, k)
			}
		}
		return nil
	})
	s.audit(r, "token_delete", prefix, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---------- settings / audit ----------

const secretMask = "••••••••"

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	var set store.Settings
	s.db.View(func(st *store.State) { set = st.Settings })
	for _, p := range []*string{&set.SMTPPass, &set.StripeSecretKey, &set.StripeWebhookSecret, &set.PayPalSecret, &set.AnthropicAPIKey} {
		if *p != "" {
			*p = secretMask
		}
	}
	writeJSON(w, 200, set)
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var in store.Settings
	if err := readJSON(r, &in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.db.Update(func(st *store.State) error {
		old := st.Settings
		keep := func(n *string, o string) {
			if *n == secretMask {
				*n = o
			}
		}
		keep(&in.SMTPPass, old.SMTPPass)
		keep(&in.StripeSecretKey, old.StripeSecretKey)
		keep(&in.StripeWebhookSecret, old.StripeWebhookSecret)
		keep(&in.PayPalSecret, old.PayPalSecret)
		keep(&in.AnthropicAPIKey, old.AnthropicAPIKey)
		if in.AIModel == "" {
			in.AIModel = defaultAIModel
		}
		if in.MetricsIntervalSec < 10 {
			in.MetricsIntervalSec = 10
		}
		if in.OfflineAfterSec < 60 {
			in.OfflineAfterSec = 60
		}
		in.PublicURL = strings.TrimRight(in.PublicURL, "/")
		st.Settings = in
		return nil
	})
	s.audit(r, "settings_update", "", "")
	s.hub.broadcastConfig()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	limit := int(qInt(r, "limit", 500))
	var out []store.AuditEntry
	s.db.View(func(st *store.State) {
		n := len(st.Audit)
		for i := n - 1; i >= 0 && len(out) < limit; i-- {
			out = append(out, st.Audit[i])
		}
	})
	if out == nil {
		out = []store.AuditEntry{}
	}
	writeJSON(w, 200, out)
}

// ---------- clients ----------

type clientIn struct {
	Name            string `json:"name"`
	ContactName     string `json:"contact_name"`
	ContactEmail    string `json:"contact_email"`
	Phone           string `json:"phone"`
	BillingEmail    string `json:"billing_email"`
	BillingProvider string `json:"billing_provider"`
	Notes           string `json:"notes"`
	PlanID          int64  `json:"plan_id"`
}

func (s *Server) handleListClients(w http.ResponseWriter, r *http.Request) {
	type row struct {
		store.Client
		Devices int `json:"devices"`
		Online  int `json:"online"`
		Alerts  int `json:"open_alerts"`
		Tickets int `json:"open_tickets"`
	}
	out := []row{}
	s.db.View(func(st *store.State) {
		for _, id := range sortedKeys(st.Clients) {
			c := row{Client: *st.Clients[id]}
			for _, d := range st.Devices {
				if d.ClientID == id {
					c.Devices++
					if d.Online {
						c.Online++
					}
				}
			}
			for _, a := range st.Alerts {
				if a.ClientID == id && a.Status != "resolved" {
					c.Alerts++
				}
			}
			for _, t := range st.Tickets {
				if t.ClientID == id && t.Status != "resolved" && t.Status != "closed" {
					c.Tickets++
				}
			}
			out = append(out, c)
		}
	})
	writeJSON(w, 200, out)
}

func (s *Server) handleCreateClient(w http.ResponseWriter, r *http.Request) {
	var in clientIn
	if err := readJSON(r, &in); err != nil || strings.TrimSpace(in.Name) == "" {
		writeErr(w, 400, "name required")
		return
	}
	var id int64
	s.db.Update(func(st *store.State) error {
		id = st.NextID("client")
		c := &store.Client{ID: id, Created: time.Now().Unix(), EnrollmentKey: "enr_" + randToken(24), PortalKey: randToken(18)}
		applyClient(c, in)
		st.Clients[id] = c
		return nil
	})
	s.audit(r, "client_create", in.Name, "")
	writeJSON(w, 201, map[string]int64{"id": id})
}

func applyClient(c *store.Client, in clientIn) {
	c.Name, c.ContactName, c.ContactEmail, c.Phone = in.Name, in.ContactName, in.ContactEmail, in.Phone
	c.BillingEmail, c.Notes, c.PlanID = in.BillingEmail, in.Notes, in.PlanID
	c.BillingProvider = in.BillingProvider
	if c.BillingProvider == "" {
		c.BillingProvider = "manual"
	}
}

func (s *Server) handleGetClient(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var c *store.Client
	s.db.View(func(st *store.State) {
		if x := st.Clients[id]; x != nil {
			cc := *x
			c = &cc
		}
	})
	if c == nil {
		writeErr(w, 404, "not found")
		return
	}
	if userFrom(r).Role == store.RoleReadOnly {
		c.EnrollmentKey = ""
	}
	writeJSON(w, 200, c)
}

func (s *Server) handleUpdateClient(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var in clientIn
	if err := readJSON(r, &in); err != nil || strings.TrimSpace(in.Name) == "" {
		writeErr(w, 400, "name required")
		return
	}
	err := s.db.Update(func(st *store.State) error {
		c := st.Clients[id]
		if c == nil {
			return errors.New("not found")
		}
		applyClient(c, in)
		return nil
	})
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	s.audit(r, "client_update", in.Name, "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteClient(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	err := s.db.Update(func(st *store.State) error {
		for _, d := range st.Devices {
			if d.ClientID == id {
				return errors.New("client still has devices; remove or move them first")
			}
		}
		delete(st.Clients, id)
		return nil
	})
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	s.audit(r, "client_delete", fmt.Sprint(id), "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleRotateClientKeys(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	s.db.Update(func(st *store.State) error {
		if c := st.Clients[id]; c != nil {
			c.EnrollmentKey = "enr_" + randToken(24)
			c.PortalKey = randToken(18)
		}
		return nil
	})
	s.audit(r, "client_rotate_keys", fmt.Sprint(id), "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) publicBase(r *http.Request) string {
	var pub string
	s.db.View(func(st *store.State) { pub = st.Settings.PublicURL })
	if pub != "" {
		return pub
	}
	scheme := "https"
	if r.TLS == nil && s.cfg.TLSCert == "" {
		scheme = "http"
	}
	if fp := r.Header.Get("X-Forwarded-Proto"); fp != "" {
		scheme = fp
	}
	return scheme + "://" + r.Host
}

func (s *Server) handleInstallCommands(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var key string
	s.db.View(func(st *store.State) {
		if c := st.Clients[id]; c != nil {
			key = c.EnrollmentKey
		}
	})
	if key == "" {
		writeErr(w, 404, "not found")
		return
	}
	base := s.publicBase(r)
	writeJSON(w, 200, map[string]string{
		"server":         base,
		"enrollment_key": key,
		"windows": fmt.Sprintf(`powershell -NoProfile -ExecutionPolicy Bypass -Command "$ErrorActionPreference='Stop'; `+
			`New-Item -ItemType Directory -Force 'C:\Program Files\RMM Agent' | Out-Null; `+
			`Invoke-WebRequest '%s/download/agent/rmm-agent-windows-amd64.exe' -OutFile 'C:\Program Files\RMM Agent\rmm-agent.exe'; `+
			`& 'C:\Program Files\RMM Agent\rmm-agent.exe' install -server '%s' -key '%s'"`, base, base, key),
		// download to /tmp (no root needed); `install` copies itself into /usr/local/bin as root.
		// wget first: it ships with Ubuntu/Debian desktops, where curl often isn't installed
		// (and the curl snap can't write to the real /tmp).
		"linux": fmt.Sprintf(`U=%s/download/agent/rmm-agent-linux-$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/;s/armv7l/arm/;s/armv6l/arm/'); `+
			`{ wget -qO /tmp/rmm-agent "$U" 2>/dev/null || curl -fsSL "$U" -o /tmp/rmm-agent; } && `+
			`chmod +x /tmp/rmm-agent && sudo /tmp/rmm-agent install -server %s -key %s`, base, base, key),
		"macos": fmt.Sprintf(`curl -fsSL %s/download/agent/rmm-agent-darwin-$(uname -m | sed 's/x86_64/amd64/') -o /tmp/rmm-agent && `+
			`chmod +x /tmp/rmm-agent && sudo /tmp/rmm-agent install -server %s -key %s`, base, base, key),
	})
}

func (s *Server) handleAgentDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	allowed := map[string]bool{}
	for _, f := range []string{"rmm-agent-windows-amd64.exe", "rmm-agent-windows-arm64.exe", "rmm-agent-linux-amd64",
		"rmm-agent-linux-arm64", "rmm-agent-linux-arm", "rmm-agent-darwin-amd64", "rmm-agent-darwin-arm64"} {
		allowed[f] = true
	}
	if !allowed[name] || s.cfg.AgentDistDir == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Disposition", "attachment; filename="+name)
	http.ServeFile(w, r, s.cfg.AgentDistDir+"/"+name)
}

// ResetPassword is used by the CLI for account recovery (server stopped).
func ResetPassword(dataDir, email, pw string) error {
	if len(pw) < 10 {
		return errors.New("password must be at least 10 characters")
	}
	db, err := store.Open(dataDir)
	if err != nil {
		return err
	}
	hash, _ := hashPassword(pw)
	found := false
	db.Update(func(st *store.State) error {
		for _, u := range st.Users {
			if strings.EqualFold(u.Email, email) {
				u.PassHash, u.Disabled, found = hash, false, true
			}
		}
		return nil
	})
	if err := db.Close(); err != nil {
		return err
	}
	if !found {
		return errors.New("no user with that email")
	}
	return nil
}

// syncBuiltinScripts updates built-in scripts to the current versions,
// adds new ones and removes retired ones. User scripts are never touched.
func syncBuiltinScripts(st *store.State) {
	retired := map[string]bool{"Install VNC server (TightVNC) for remote desktop": true}
	current := map[string]store.Script{}
	for _, sc := range builtinScripts() {
		current[sc.Name] = sc
	}
	seen := map[string]bool{}
	for id, sc := range st.Scripts {
		if !sc.Builtin {
			continue
		}
		if retired[sc.Name] {
			delete(st.Scripts, id)
			continue
		}
		if cur, ok := current[sc.Name]; ok {
			cur.ID, cur.Builtin = sc.ID, true
			*sc = cur
			seen[sc.Name] = true
		}
	}
	for _, sc := range builtinScripts() {
		if !seen[sc.Name] {
			sc.ID, sc.Builtin = st.NextID("script"), true
			st.Scripts[sc.ID] = &sc
		}
	}
}

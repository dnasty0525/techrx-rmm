// Package server implements the RMM backend: agent hub, REST API, web
// console, schedulers, integrations, ticketing, billing and reporting.
package server

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/integrations"
	"github.com/dnasty0525/techrx-rmm/internal/store"
)

//go:embed web
var webFS embed.FS

type Config struct {
	Listen       string
	DataDir      string
	TLSCert      string
	TLSKey       string
	AgentDistDir string // directory containing built agent binaries for download
	InsecureDev  bool   // allow non-Secure cookies (plain http local testing)
}

type Server struct {
	cfg          Config
	db           *store.DB
	hub          *Hub
	httpS        *http.Server
	reg          *integrations.Registry
	ctx          context.Context
	cancel       context.CancelFunc
	wg           sync.WaitGroup
	loginLimiter *rateLimiter
}

type ctxKey int

const userKey ctxKey = 1

var roleRank = map[string]int{store.RoleReadOnly: 1, store.RoleTech: 2, store.RoleAdmin: 3}

func init() {
	mime.AddExtensionType(".webmanifest", "application/manifest+json")
}

func New(cfg Config) (*Server, error) {
	db, err := store.Open(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{cfg: cfg, db: db, reg: integrations.NewRegistry(), ctx: ctx, cancel: cancel,
		loginLimiter: newRateLimiter(10, time.Minute)}
	s.hub = newHub(s)
	s.bootstrap()
	mux := http.NewServeMux()
	s.routes(mux)
	s.httpS = &http.Server{
		Addr:              cfg.Listen,
		Handler:           s.securityHeaders(mux),
		ReadHeaderTimeout: 15 * time.Second,
	}
	return s, nil
}

// Run starts background workers and serves until ctx is cancelled.
func (s *Server) Run() error {
	s.startWorkers()
	errc := make(chan error, 1)
	go func() {
		var err error
		if s.cfg.TLSCert != "" {
			log.Printf("listening on https://%s", s.cfg.Listen)
			err = s.httpS.ListenAndServeTLS(s.cfg.TLSCert, s.cfg.TLSKey)
		} else {
			log.Printf("listening on http://%s (put a TLS reverse proxy in front for production)", s.cfg.Listen)
			err = s.httpS.ListenAndServe()
		}
		if !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
		close(errc)
	}()
	select {
	case err := <-errc:
		return err
	case <-s.ctx.Done():
		return nil
	}
}

func (s *Server) Shutdown() {
	s.cancel()
	sctx, c := context.WithTimeout(context.Background(), 10*time.Second)
	defer c()
	s.httpS.Shutdown(sctx)
	s.hub.closeAll()
	s.wg.Wait()
	if err := s.db.Close(); err != nil {
		log.Printf("final save failed: %v", err)
	}
}

func (s *Server) DB() *store.DB { return s.db }

func (s *Server) securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		h.ServeHTTP(w, r)
	})
}

func (s *Server) routes(m *http.ServeMux) {
	// static console + bundled noVNC
	sub, _ := fs.Sub(webFS, "web")
	static := http.FileServer(http.FS(sub))
	m.Handle("GET /", static)

	// agent transport + downloads (agent authenticates in-band)
	m.HandleFunc("GET /agent/ws", s.hub.handleAgentWS)
	m.HandleFunc("GET /download/agent/{file}", s.handleAgentDownload)

	// public endpoints
	m.HandleFunc("GET /api/setup", s.handleSetupStatus)
	m.HandleFunc("POST /api/setup", s.handleSetup)
	m.HandleFunc("POST /api/login", s.handleLogin)
	m.HandleFunc("POST /api/logout", s.handleLogout)
	m.HandleFunc("GET /portal/{key}", s.handlePortalPage)
	m.HandleFunc("POST /portal/{key}/tickets", s.handlePortalSubmit)
	m.HandleFunc("GET /portal/{key}/status", s.handlePortalStatus)
	m.HandleFunc("POST /hooks/integration/{id}/{secret}", s.handleIntegrationWebhook)
	m.HandleFunc("POST /hooks/stripe", s.handleStripeWebhook)
	m.HandleFunc("GET /portal/{key}/chat/status", s.handlePortalChatStatus)
	m.HandleFunc("POST /portal/{key}/chat/start", s.handlePortalChatStart)
	m.HandleFunc("POST /portal/{key}/chat/send", s.handlePortalChatSend)
	m.HandleFunc("GET /portal/{key}/chat/poll", s.handlePortalChatPoll)
	m.HandleFunc("POST /portal/{key}/chat/action", s.handlePortalChatAction)

	ro, tech, admin := store.RoleReadOnly, store.RoleTech, store.RoleAdmin
	a := func(pattern, role string, h http.HandlerFunc) { m.Handle(pattern, s.auth(role, h)) }

	a("GET /api/me", ro, s.handleMe)
	a("GET /api/dashboard", ro, s.handleDashboard)

	a("GET /api/directory", ro, s.handleDirectory)
	a("GET /api/users", admin, s.handleListUsers)
	a("POST /api/users", admin, s.handleCreateUser)
	a("PUT /api/users/{id}", admin, s.handleUpdateUser)
	a("DELETE /api/users/{id}", admin, s.handleDeleteUser)
	a("POST /api/me/password", ro, s.handleChangePassword)
	a("GET /api/tokens", ro, s.handleListTokens)
	a("POST /api/tokens", tech, s.handleCreateToken)
	a("DELETE /api/tokens/{hash}", ro, s.handleDeleteToken)

	a("GET /api/settings", admin, s.handleGetSettings)
	a("PUT /api/settings", admin, s.handlePutSettings)
	a("POST /api/settings/test-notify", admin, s.handleTestNotify)
	a("GET /api/audit", admin, s.handleAudit)

	a("GET /api/clients", ro, s.handleListClients)
	a("POST /api/clients", admin, s.handleCreateClient)
	a("GET /api/clients/{id}", ro, s.handleGetClient)
	a("PUT /api/clients/{id}", admin, s.handleUpdateClient)
	a("DELETE /api/clients/{id}", admin, s.handleDeleteClient)
	a("POST /api/clients/{id}/rotate-keys", admin, s.handleRotateClientKeys)
	a("GET /api/clients/{id}/install", tech, s.handleInstallCommands)

	a("GET /api/devices", ro, s.handleListDevices)
	a("GET /api/devices/{id}", ro, s.handleGetDevice)
	a("PUT /api/devices/{id}", tech, s.handleUpdateDevice)
	a("DELETE /api/devices/{id}", admin, s.handleDeleteDevice)
	a("GET /api/devices/{id}/metrics", ro, s.handleDeviceMetrics)
	a("GET /api/devices/{id}/uptime", ro, s.handleDeviceUptime)
	a("POST /api/devices/{id}/actions", tech, s.handleDeviceAction)
	a("GET /api/devices/{id}/terminal", tech, s.handleTerminalWS)
	a("GET /api/devices/{id}/tunnel", tech, s.handleTunnelWS)

	a("GET /api/jobs", ro, s.handleListJobs)
	a("POST /api/jobs", tech, s.handleCreateJobs)
	a("POST /api/agents/update", tech, s.handleUpdateAgents)
	a("GET /api/jobs/{id}", ro, s.handleGetJob)
	a("POST /api/jobs/{id}/cancel", tech, s.handleCancelJob)

	a("GET /api/scripts", ro, s.handleListScripts)
	a("POST /api/scripts", tech, s.handleSaveScript)
	a("PUT /api/scripts/{id}", tech, s.handleSaveScript)
	a("DELETE /api/scripts/{id}", tech, s.handleDeleteScript)

	a("GET /api/patches", ro, s.handleListPatches)
	a("POST /api/patches/state", tech, s.handleSetPatchState)
	a("POST /api/patches/install", tech, s.handleInstallPatches)
	a("POST /api/patches/scan", tech, s.handleScanPatches)
	a("GET /api/patch-policies", ro, s.handleListPatchPolicies)
	a("POST /api/patch-policies", admin, s.handleSavePatchPolicy)
	a("PUT /api/patch-policies/{id}", admin, s.handleSavePatchPolicy)
	a("DELETE /api/patch-policies/{id}", admin, s.handleDeletePatchPolicy)

	a("GET /api/alerts", ro, s.handleListAlerts)
	a("POST /api/alerts/{id}/{action}", tech, s.handleAlertAction)
	a("GET /api/alert-rules", ro, s.handleListAlertRules)
	a("POST /api/alert-rules", admin, s.handleSaveAlertRule)
	a("PUT /api/alert-rules/{id}", admin, s.handleSaveAlertRule)
	a("DELETE /api/alert-rules/{id}", admin, s.handleDeleteAlertRule)

	a("GET /api/integrations/providers", ro, s.handleListProviders)
	a("GET /api/integrations", ro, s.handleListIntegrations)
	a("POST /api/integrations", admin, s.handleSaveIntegration)
	a("PUT /api/integrations/{id}", admin, s.handleSaveIntegration)
	a("DELETE /api/integrations/{id}", admin, s.handleDeleteIntegration)
	a("POST /api/integrations/{id}/sync", tech, s.handleSyncIntegration)
	a("POST /api/integrations/{id}/test", admin, s.handleTestIntegration)
	a("POST /api/integrations/{id}/action", tech, s.handleIntegrationAction)

	a("GET /api/tickets", ro, s.handleListTickets)
	a("POST /api/tickets", tech, s.handleCreateTicket)
	a("GET /api/tickets/{id}", ro, s.handleGetTicket)
	a("PUT /api/tickets/{id}", tech, s.handleUpdateTicket)
	a("POST /api/tickets/{id}/comments", tech, s.handleAddComment)
	a("POST /api/tickets/{id}/time", tech, s.handleAddTime)

	a("GET /api/chats", ro, s.handleListChats)
	a("GET /api/chats/{id}", tech, s.handleGetChat)
	a("POST /api/chats/{id}/messages", tech, s.handleStaffChatMessage)
	a("POST /api/chats/{id}/{action}", tech, s.handleStaffChatAction)
	a("POST /api/settings/test-ai", admin, s.handleTestAI)

	a("GET /api/plans", ro, s.handleListPlans)
	a("POST /api/plans", admin, s.handleSavePlan)
	a("PUT /api/plans/{id}", admin, s.handleSavePlan)
	a("DELETE /api/plans/{id}", admin, s.handleDeletePlan)
	a("GET /api/usage", ro, s.handleUsage)
	a("GET /api/invoices", ro, s.handleListInvoices)
	a("POST /api/invoices/generate", admin, s.handleGenerateInvoices)
	a("GET /api/invoices/{id}", ro, s.handleGetInvoice)
	a("POST /api/invoices/{id}/{action}", admin, s.handleInvoiceAction)
	a("GET /invoices/{id}", ro, s.handleInvoiceHTML)

	a("GET /api/reports/summary", ro, s.handleReportSummary)
	a("GET /api/reports/devices.csv", ro, s.handleDevicesCSV)
	a("GET /api/reports/patches.csv", ro, s.handlePatchesCSV)
	a("GET /api/reports/performance.csv", ro, s.handlePerformanceCSV)
	a("GET /reports/client", ro, s.handleClientReportHTML)
	a("GET /reports/device/{id}", ro, s.handleDeviceReportHTML)
}

// ---------- auth middleware ----------

type authUser struct {
	store.User
	viaToken bool
}

func userFrom(r *http.Request) *authUser {
	u, _ := r.Context().Value(userKey).(*authUser)
	return u
}

func (s *Server) lookupSession(r *http.Request) (*authUser, bool) {
	token, viaBearer := "", false
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		token, viaBearer = strings.TrimPrefix(h, "Bearer "), true
	} else if c, err := r.Cookie("rmm_session"); err == nil {
		token = c.Value
	} else if t := r.URL.Query().Get("access_token"); t != "" && isWebSocket(r) {
		// CLI tunnel client: tokens in the query string only for WS upgrades
		token, viaBearer = t, true
	}
	if token == "" {
		return nil, false
	}
	hash := sha256Hex(token)
	var out *authUser
	now := time.Now().Unix()
	s.db.View(func(st *store.State) {
		sess := st.Sessions[hash]
		if sess == nil || (sess.Expires != 0 && sess.Expires < now) {
			return
		}
		u := st.Users[sess.UserID]
		if u == nil || u.Disabled {
			return
		}
		out = &authUser{User: *u, viaToken: viaBearer}
	})
	return out, out != nil
}

func isWebSocket(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

func (s *Server) auth(minRole string, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, ok := s.lookupSession(r)
		if !ok {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				writeErr(w, http.StatusUnauthorized, "not authenticated")
			} else {
				http.Redirect(w, r, "/#/login", http.StatusFound)
			}
			return
		}
		if roleRank[u.Role] < roleRank[minRole] {
			writeErr(w, http.StatusForbidden, "insufficient role")
			return
		}
		if !u.viaToken {
			if isWebSocket(r) {
				if !s.sameOrigin(r) {
					writeErr(w, http.StatusForbidden, "bad origin")
					return
				}
			} else if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("X-RMM-CSRF") != "1" {
				// custom header can't be set cross-site without a CORS preflight
				writeErr(w, http.StatusForbidden, "missing CSRF header")
				return
			}
		}
		markPresent(u)
		h(w, r.WithContext(context.WithValue(r.Context(), userKey, u)))
	})
}

func (s *Server) sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return false
	}
	ou, err := url.Parse(o)
	if err != nil {
		return false
	}
	if strings.EqualFold(ou.Host, r.Host) {
		return true
	}
	var pub string
	s.db.View(func(st *store.State) { pub = st.Settings.PublicURL })
	if pu, err := url.Parse(pub); err == nil && pub != "" && strings.EqualFold(pu.Host, ou.Host) {
		return true
	}
	return false
}

func (s *Server) audit(r *http.Request, action, target, detail string) {
	user := "system"
	if u := userFrom(r); u != nil {
		user = u.Email
	}
	ip := ""
	if r != nil {
		ip = clientIP(r)
	}
	s.db.Update(func(st *store.State) error {
		st.AddAudit(store.AuditEntry{User: user, Action: action, Target: target, Detail: truncate(detail, 500), IP: ip})
		return nil
	})
}

// ---------- rate limiting for login ----------

type rateLimiter struct {
	mu     sync.Mutex
	hits   map[string][]time.Time
	max    int
	window time.Duration
}

func newRateLimiter(max int, window time.Duration) *rateLimiter {
	return &rateLimiter{hits: map[string][]time.Time{}, max: max, window: window}
}

func (l *rateLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	h := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if now.Sub(t) < l.window {
			h = append(h, t)
		}
	}
	if len(h) >= l.max {
		l.hits[key] = h
		return false
	}
	l.hits[key] = append(h, now)
	return true
}

package store

import "github.com/dnasty0525/techrx-rmm/internal/proto"

// Roles
const (
	RoleAdmin    = "admin"
	RoleTech     = "tech"
	RoleReadOnly = "readonly"
)

type User struct {
	ID       int64  `json:"id"`
	Email    string `json:"email"`
	Name     string `json:"name"`
	Role     string `json:"role"`
	PassHash string `json:"pass_hash"`
	Disabled bool   `json:"disabled"`
	Created  int64  `json:"created"`
}

type Session struct {
	TokenHash string `json:"token_hash"`
	UserID    int64  `json:"user_id"`
	Kind      string `json:"kind"` // session | api
	Name      string `json:"name,omitempty"`
	Created   int64  `json:"created"`
	Expires   int64  `json:"expires"` // 0 = never (api tokens)
}

type Client struct {
	ID               int64  `json:"id"`
	Name             string `json:"name"`
	ContactName      string `json:"contact_name"`
	ContactEmail     string `json:"contact_email"`
	Phone            string `json:"phone"`
	BillingEmail     string `json:"billing_email"`
	PlanID           int64  `json:"plan_id"`
	EnrollmentKey    string `json:"enrollment_key"`
	PortalKey        string `json:"portal_key"`
	StripeCustomerID string `json:"stripe_customer_id"`
	BillingProvider  string `json:"billing_provider"` // stripe | paypal | manual
	Notes            string `json:"notes"`
	Created          int64  `json:"created"`
}

type Device struct {
	ID             int64                      `json:"id"`
	ClientID       int64                      `json:"client_id"`
	AgentID        string                     `json:"agent_id"`
	TokenHash      string                     `json:"token_hash,omitempty"` // stripped before API output
	Hostname       string                     `json:"hostname"`
	DisplayName    string                     `json:"display_name"`
	OS             string                     `json:"os"`
	OSVersion      string                     `json:"os_version"`
	Arch           string                     `json:"arch"`
	AgentVersion   string                     `json:"agent_version"`
	Role           string                     `json:"role"` // workstation | server
	Online         bool                       `json:"online"`
	FirstSeen      int64                      `json:"first_seen"`
	LastSeen       int64                      `json:"last_seen"`
	BootTime       int64                      `json:"boot_time"`
	RemoteIP       string                     `json:"remote_ip"`
	LastMetrics    *proto.Metrics             `json:"last_metrics,omitempty"`
	Inventory      *proto.Inventory           `json:"inventory,omitempty"`
	Security       *proto.SecurityStatus      `json:"security,omitempty"`
	Integrations   map[int64]IntegrationAsset `json:"integrations,omitempty"` // by integration id
	RebootRequired bool                       `json:"reboot_required"`
	LastPatchScan  int64                      `json:"last_patch_scan"`
	Tags           []string                   `json:"tags"`
	Notes          string                     `json:"notes"`
	Billable       bool                       `json:"billable"`
	Maintenance    bool                       `json:"maintenance"` // suppress alerts
}

type UptimeEvent struct {
	DeviceID int64 `json:"device_id"`
	TS       int64 `json:"ts"`
	Online   bool  `json:"online"`
}

// Job statuses
const (
	JobQueued   = "queued"
	JobSent     = "sent"
	JobRunning  = "running"
	JobSuccess  = "success"
	JobFailed   = "failed"
	JobCanceled = "canceled"
	JobTimeout  = "timeout"
)

type Job struct {
	ID         int64             `json:"id"`
	DeviceID   int64             `json:"device_id"`
	ClientID   int64             `json:"client_id"`
	Kind       string            `json:"kind"`
	Shell      string            `json:"shell,omitempty"`
	Script     string            `json:"script,omitempty"`
	ScriptID   int64             `json:"script_id,omitempty"`
	Args       map[string]string `json:"args,omitempty"`
	PatchIDs   []string          `json:"patch_ids,omitempty"`
	Reboot     bool              `json:"reboot,omitempty"`
	TimeoutSec int               `json:"timeout_sec"`
	Status     string            `json:"status"`
	ExitCode   int               `json:"exit_code"`
	Output     string            `json:"output"`
	Error      string            `json:"error,omitempty"`
	CreatedBy  string            `json:"created_by"`
	Created    int64             `json:"created"`
	Started    int64             `json:"started"`
	Finished   int64             `json:"finished"`
	ExpiresAt  int64             `json:"expires_at"` // queued jobs for offline devices expire
}

type Script struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Category    string `json:"category"`
	Shell       string `json:"shell"`
	OS          string `json:"os"` // windows | linux | darwin | any
	Body        string `json:"body"`
	Description string `json:"description"`
	Builtin     bool   `json:"builtin"`
}

// Patch states
const (
	PatchAvailable = "available"
	PatchApproved  = "approved"
	PatchDeclined  = "declined"
	PatchInstalled = "installed"
	PatchFailed    = "failed"
)

type PatchRecord struct {
	DeviceID    int64   `json:"device_id"`
	ID          string  `json:"id"`
	UID         string  `json:"uid"`
	Title       string  `json:"title"`
	Severity    string  `json:"severity"`
	Category    string  `json:"category"`
	SizeMB      float64 `json:"size_mb"`
	Source      string  `json:"source"`
	State       string  `json:"state"`
	Manual      bool    `json:"manual"` // state set by a tech (overrides policy)
	FirstSeen   int64   `json:"first_seen"`
	LastSeen    int64   `json:"last_seen"`
	InstalledAt int64   `json:"installed_at"`
	Error       string  `json:"error,omitempty"`
}

type PatchPolicy struct {
	ID          int64   `json:"id"`
	Name        string  `json:"name"`
	ClientID    int64   `json:"client_id"`    // 0 = all clients
	AutoApprove string  `json:"auto_approve"` // none | critical | security | all
	Days        [7]bool `json:"days"`         // Sunday..Saturday
	Hour        int     `json:"hour"`         // local server hour 0-23
	Reboot      bool    `json:"reboot"`
	Enabled     bool    `json:"enabled"`
	LastRun     int64   `json:"last_run"`
}

type AlertRule struct {
	ID           int64   `json:"id"`
	Name         string  `json:"name"`
	ClientID     int64   `json:"client_id"` // 0 = all
	Metric       string  `json:"metric"`    // cpu | mem | disk | offline | av | firewall | backup | patches | integration
	Threshold    float64 `json:"threshold"`
	DurationMin  int     `json:"duration_min"`
	Severity     string  `json:"severity"` // info | warning | critical
	CreateTicket bool    `json:"create_ticket"`
	Notify       bool    `json:"notify"`
	Enabled      bool    `json:"enabled"`
}

type Alert struct {
	ID       int64  `json:"id"`
	RuleID   int64  `json:"rule_id"`
	DeviceID int64  `json:"device_id"`
	ClientID int64  `json:"client_id"`
	Key      string `json:"key"` // dedupe key
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Message  string `json:"message"`
	Source   string `json:"source"` // rule | integration | webhook
	Status   string `json:"status"` // open | acknowledged | resolved
	TicketID int64  `json:"ticket_id"`
	Created  int64  `json:"created"`
	Updated  int64  `json:"updated"`
	Resolved int64  `json:"resolved"`
}

type IntegrationAsset struct {
	IntegrationID int64             `json:"integration_id"`
	Provider      string            `json:"provider"`
	Category      string            `json:"category"`
	ExternalID    string            `json:"external_id"`
	Hostname      string            `json:"hostname"`
	Name          string            `json:"name"`
	Status        string            `json:"status"` // ok | warning | critical | unknown
	Detail        string            `json:"detail"`
	LastSeen      int64             `json:"last_seen"`
	DeviceID      int64             `json:"device_id"`
	Extra         map[string]string `json:"extra,omitempty"`
}

type Integration struct {
	ID            int64              `json:"id"`
	Provider      string             `json:"provider"`
	Name          string             `json:"name"`
	ClientID      int64              `json:"client_id"`
	Config        map[string]string  `json:"config"`
	Enabled       bool               `json:"enabled"`
	SyncMinutes   int                `json:"sync_minutes"`
	WebhookSecret string             `json:"webhook_secret"`
	LastSync      int64              `json:"last_sync"`
	LastError     string             `json:"last_error"`
	Assets        []IntegrationAsset `json:"assets"`
	Created       int64              `json:"created"`
}

type Ticket struct {
	ID             int64  `json:"id"`
	ClientID       int64  `json:"client_id"`
	DeviceID       int64  `json:"device_id"`
	Subject        string `json:"subject"`
	Body           string `json:"body"`
	Status         string `json:"status"`   // open | in_progress | waiting | resolved | closed
	Priority       string `json:"priority"` // low | normal | high | urgent
	AssigneeID     int64  `json:"assignee_id"`
	Source         string `json:"source"` // portal | alert | tech | webhook
	AlertID        int64  `json:"alert_id"`
	RequesterName  string `json:"requester_name"`
	RequesterEmail string `json:"requester_email"`
	Created        int64  `json:"created"`
	Updated        int64  `json:"updated"`
	DueAt          int64  `json:"due_at"`
	ResolvedAt     int64  `json:"resolved_at"`
}

type TicketComment struct {
	ID       int64  `json:"id"`
	TicketID int64  `json:"ticket_id"`
	Author   string `json:"author"`
	Body     string `json:"body"`
	Internal bool   `json:"internal"`
	Created  int64  `json:"created"`
}

type TimeEntry struct {
	ID        int64  `json:"id"`
	TicketID  int64  `json:"ticket_id"`
	ClientID  int64  `json:"client_id"`
	UserID    int64  `json:"user_id"`
	Minutes   int    `json:"minutes"`
	Billable  bool   `json:"billable"`
	Note      string `json:"note"`
	Date      int64  `json:"date"`
	InvoiceID int64  `json:"invoice_id"`
}

type Plan struct {
	ID             int64   `json:"id"`
	Name           string  `json:"name"`
	BaseMonthly    float64 `json:"base_monthly"`
	PerWorkstation float64 `json:"per_workstation"`
	PerServer      float64 `json:"per_server"`
	HourlyRate     float64 `json:"hourly_rate"`
	IncludedHours  float64 `json:"included_hours"`
	Description    string  `json:"description"`
}

// UsageDay records billable devices seen per client per day.
type UsageDay struct {
	ClientID     int64  `json:"client_id"`
	Day          string `json:"day"` // YYYY-MM-DD
	Workstations int    `json:"workstations"`
	Servers      int    `json:"servers"`
}

type InvoiceLine struct {
	Description string  `json:"description"`
	Qty         float64 `json:"qty"`
	Unit        float64 `json:"unit"`
	Amount      float64 `json:"amount"`
}

type Invoice struct {
	ID          int64         `json:"id"`
	Number      string        `json:"number"`
	ClientID    int64         `json:"client_id"`
	PeriodStart string        `json:"period_start"`
	PeriodEnd   string        `json:"period_end"`
	Lines       []InvoiceLine `json:"lines"`
	Subtotal    float64       `json:"subtotal"`
	Tax         float64       `json:"tax"`
	Total       float64       `json:"total"`
	Currency    string        `json:"currency"`
	Status      string        `json:"status"` // draft | sent | paid | void
	Provider    string        `json:"provider"`
	ExternalID  string        `json:"external_id"`
	ExternalURL string        `json:"external_url"`
	Created     int64         `json:"created"`
	DueAt       int64         `json:"due_at"`
	PaidAt      int64         `json:"paid_at"`
	Error       string        `json:"error,omitempty"`
}

type AuditEntry struct {
	ID     int64  `json:"id"`
	TS     int64  `json:"ts"`
	User   string `json:"user"`
	Action string `json:"action"`
	Target string `json:"target"`
	Detail string `json:"detail"`
	IP     string `json:"ip"`
}

type Settings struct {
	CompanyName         string  `json:"company_name"`
	PublicURL           string  `json:"public_url"`
	SMTPHost            string  `json:"smtp_host"`
	SMTPPort            int     `json:"smtp_port"`
	SMTPUser            string  `json:"smtp_user"`
	SMTPPass            string  `json:"smtp_pass"`
	SMTPFrom            string  `json:"smtp_from"`
	AlertEmails         string  `json:"alert_emails"`
	AlertWebhookURL     string  `json:"alert_webhook_url"`
	StripeSecretKey     string  `json:"stripe_secret_key"`
	StripeWebhookSecret string  `json:"stripe_webhook_secret"`
	PayPalClientID      string  `json:"paypal_client_id"`
	PayPalSecret        string  `json:"paypal_secret"`
	PayPalSandbox       bool    `json:"paypal_sandbox"`
	Currency            string  `json:"currency"`
	TaxPercent          float64 `json:"tax_percent"`
	InvoiceDueDays      int     `json:"invoice_due_days"`
	AutoInvoice         bool    `json:"auto_invoice"`
	AutoSendInvoices    bool    `json:"auto_send_invoices"`
	MetricsIntervalSec  int     `json:"metrics_interval_sec"`
	AutoUpdateAgents    bool    `json:"auto_update_agents"`
	ChatEnabled         bool    `json:"chat_enabled"`
	AIEnabled           bool    `json:"ai_enabled"`
	AnthropicAPIKey     string  `json:"anthropic_api_key"`
	AIModel             string  `json:"ai_model"`
	AIAutoAfterSec      int     `json:"ai_auto_after_sec"` // AI takes over if no tech replies within N seconds (0 = only on request)
	AIInstructions      string  `json:"ai_instructions"`   // business hours, phone number, policies...
	OfflineAfterSec     int     `json:"offline_after_sec"`
	TicketSLAHours      int     `json:"ticket_sla_hours"`
}

// ChatSession is a live chat started from a client portal.
type ChatSession struct {
	ID             int64  `json:"id"`
	ClientID       int64  `json:"client_id"`
	TokenHash      string `json:"token_hash,omitempty"` // visitor's secret; stripped from API output
	VisitorName    string `json:"visitor_name"`
	VisitorEmail   string `json:"visitor_email"`
	Computer       string `json:"computer"`
	DeviceID       int64  `json:"device_id"`
	Status         string `json:"status"` // open | closed
	Mode           string `json:"mode"`   // human | ai
	AssignedUserID int64  `json:"assigned_user_id"`
	TicketID       int64  `json:"ticket_id"`
	Created        int64  `json:"created"`
	Updated        int64  `json:"updated"`
	LastVisitorAt  int64  `json:"last_visitor_at"`
	LastStaffAt    int64  `json:"last_staff_at"` // staff or AI reply
	StaffSeenID    int64  `json:"staff_seen_id"` // last message id a tech has viewed
	AIBusy         bool   `json:"ai_busy"`
	HumanRequested bool   `json:"human_requested"` // visitor asked for a person; AI won't take over again
}

type ChatMessage struct {
	ID        int64  `json:"id"`
	SessionID int64  `json:"session_id"`
	From      string `json:"from"` // visitor | staff | ai | system
	Author    string `json:"author"`
	Body      string `json:"body"`
	Created   int64  `json:"created"`
}

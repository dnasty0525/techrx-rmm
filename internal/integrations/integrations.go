// Package integrations is the plug-in framework for third-party security,
// firewall and backup products.
//
// Three integration styles are supported:
//
//  1. API pull  — a Provider with Sync() polls the vendor's cloud/console API
//     and returns per-asset health (Bitdefender, Malwarebytes, Acronis, Veeam,
//     Backblaze B2, OPNsense ...).
//  2. Agent hooks — the RMM agent detects products locally (Windows Security
//     Center, Defender, Windows Firewall, ufw/firewalld, macOS firewall, and
//     known backup/AV services). These need no provider; results arrive with
//     the agent's security report.
//  3. Inbound webhooks — any product that can POST JSON (UTM appliances,
//     backup software, monitoring tools) reports into
//     /hooks/integration/{id}/{secret}.
//
// To add a vendor: implement Provider in a new file and call Register in an
// init() function. Nothing else in the server needs to change.
package integrations

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Status values (worst wins when rolling up).
const (
	OK       = "ok"
	Warning  = "warning"
	Critical = "critical"
	Unknown  = "unknown"
)

// Field describes one configuration input shown in the console.
type Field struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Secret      bool   `json:"secret"`
	Required    bool   `json:"required"`
	Placeholder string `json:"placeholder,omitempty"`
	Help        string `json:"help,omitempty"`
}

// Action is an optional remote operation (e.g. "start scan").
type Action struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

type Meta struct {
	Key         string   `json:"key"`
	Name        string   `json:"name"`
	Category    string   `json:"category"` // antivirus | firewall | backup | other
	Style       string   `json:"style"`    // api | webhook
	Description string   `json:"description"`
	Fields      []Field  `json:"fields"`
	Actions     []Action `json:"actions,omitempty"`
	DocsURL     string   `json:"docs_url,omitempty"`
}

// Asset is one protected thing reported by a vendor (endpoint, job, bucket,
// appliance). Hostname is used to match it to an RMM device.
type Asset struct {
	ExternalID string            `json:"external_id"`
	Hostname   string            `json:"hostname"`
	Name       string            `json:"name"`
	Status     string            `json:"status"`
	Detail     string            `json:"detail"`
	LastSeen   int64             `json:"last_seen"`
	Extra      map[string]string `json:"extra,omitempty"`
}

type Provider interface {
	Meta() Meta
	// Sync pulls current asset health. cfg holds the user's field values.
	Sync(ctx context.Context, cfg map[string]string) ([]Asset, error)
}

// Actioner is implemented by providers that support remote actions.
type Actioner interface {
	RunAction(ctx context.Context, cfg map[string]string, action, externalID string) (string, error)
}

// WebhookParser lets a provider interpret inbound webhook payloads.
type WebhookParser interface {
	ParseWebhook(body []byte) ([]Asset, error)
}

type Registry struct {
	mu        sync.RWMutex
	providers map[string]Provider
}

var defaultProviders []Provider

// Register adds a provider to every new registry (call from init()).
func Register(p Provider) { defaultProviders = append(defaultProviders, p) }

func NewRegistry() *Registry {
	r := &Registry{providers: map[string]Provider{}}
	for _, p := range defaultProviders {
		r.providers[p.Meta().Key] = p
	}
	return r
}

func (r *Registry) Get(key string) (Provider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.providers[key]
	return p, ok
}

func (r *Registry) List() []Meta {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Meta, 0, len(r.providers))
	for _, p := range r.providers {
		out = append(out, p.Meta())
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Category != out[j].Category {
			return out[i].Category < out[j].Category
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Validate checks required fields.
func Validate(m Meta, cfg map[string]string) error {
	for _, f := range m.Fields {
		if f.Required && strings.TrimSpace(cfg[f.Key]) == "" {
			return fmt.Errorf("%s is required", f.Label)
		}
	}
	return nil
}

// ---------- shared HTTP helpers for providers ----------

var client = &http.Client{Timeout: 45 * time.Second}

type reqOpt func(*http.Request)

func withHeader(k, v string) reqOpt { return func(r *http.Request) { r.Header.Set(k, v) } }
func withBasic(u, p string) reqOpt  { return func(r *http.Request) { r.SetBasicAuth(u, p) } }
func withBearer(t string) reqOpt    { return withHeader("Authorization", "Bearer "+t) }

func doJSON(ctx context.Context, method, url string, body any, out any, opts ...reqOpt) error {
	var rdr io.Reader
	ctype := ""
	switch b := body.(type) {
	case nil:
	case string: // form-encoded
		rdr, ctype = strings.NewReader(b), "application/x-www-form-urlencoded"
	default:
		buf, err := json.Marshal(b)
		if err != nil {
			return err
		}
		rdr, ctype = bytes.NewReader(buf), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return err
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	req.Header.Set("Accept", "application/json")
	for _, o := range opts {
		o(req)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: HTTP %d: %s", method, url, resp.StatusCode, truncate(string(data), 300))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decoding response from %s: %w", url, err)
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// str extracts a string from loosely-typed JSON (vendor payloads vary).
func str(m map[string]any, keys ...string) string {
	for _, k := range keys {
		cur := any(m)
		for _, part := range strings.Split(k, ".") {
			mm, ok := cur.(map[string]any)
			if !ok {
				cur = nil
				break
			}
			cur = mm[part]
		}
		switch v := cur.(type) {
		case string:
			if v != "" {
				return v
			}
		case float64:
			return fmt.Sprint(v)
		case bool:
			return fmt.Sprint(v)
		}
	}
	return ""
}

func boolean(m map[string]any, key string) (bool, bool) {
	cur := any(m)
	for _, part := range strings.Split(key, ".") {
		mm, ok := cur.(map[string]any)
		if !ok {
			return false, false
		}
		cur = mm[part]
	}
	switch v := cur.(type) {
	case bool:
		return v, true
	case float64:
		return v != 0, true
	}
	return false, false
}

func parseTime(s string) int64 {
	if s == "" {
		return 0
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Unix()
		}
	}
	return 0
}

func shortHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if i := strings.IndexByte(h, '.'); i > 0 {
		h = h[:i]
	}
	return h
}

// ShortHost normalizes a hostname for matching (exported for the server).
func ShortHost(h string) string { return shortHost(h) }

func worst(a, b string) string {
	rank := map[string]int{Unknown: 0, OK: 1, Warning: 2, Critical: 3}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// Package store is an embedded, dependency-free datastore. All records live
// in memory behind a single RW lock and are snapshotted atomically to a JSON
// file (state.json) whenever they change. Time-series metrics are kept in a
// separate compact store (see metrics.go).
//
// This comfortably handles a small/medium MSP (low thousands of endpoints).
// Everything goes through View/Update, so swapping in SQLite/Postgres later
// means reimplementing this package only.
package store

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	maxAudit   = 20000
	maxUptime  = 200000
	maxJobs    = 20000
	maxAlerts  = 20000
	maxJobText = 256 << 10
)

// State is the full persisted dataset.
type State struct {
	Seq            map[string]int64                  `json:"seq"`
	Users          map[int64]*User                   `json:"users"`
	Sessions       map[string]*Session               `json:"sessions"`
	Clients        map[int64]*Client                 `json:"clients"`
	Devices        map[int64]*Device                 `json:"devices"`
	UptimeEvents   []UptimeEvent                     `json:"uptime_events"`
	Jobs           map[int64]*Job                    `json:"jobs"`
	Scripts        map[int64]*Script                 `json:"scripts"`
	Patches        map[int64]map[string]*PatchRecord `json:"patches"` // device -> patch id
	PatchPolicies  map[int64]*PatchPolicy            `json:"patch_policies"`
	AlertRules     map[int64]*AlertRule              `json:"alert_rules"`
	Alerts         map[int64]*Alert                  `json:"alerts"`
	Integrations   map[int64]*Integration            `json:"integrations"`
	Tickets        map[int64]*Ticket                 `json:"tickets"`
	TicketComments map[int64]*TicketComment          `json:"ticket_comments"`
	TimeEntries    map[int64]*TimeEntry              `json:"time_entries"`
	Plans          map[int64]*Plan                   `json:"plans"`
	Usage          map[string]*UsageDay              `json:"usage"` // "client:day"
	Invoices       map[int64]*Invoice                `json:"invoices"`
	ChatSessions   map[int64]*ChatSession            `json:"chat_sessions"`
	ChatMessages   map[int64]*ChatMessage            `json:"chat_messages"`
	Audit          []AuditEntry                      `json:"audit"`
	Settings       Settings                          `json:"settings"`
	Meta           map[string]string                 `json:"meta"`
}

func newState() *State {
	return &State{
		Seq: map[string]int64{}, Users: map[int64]*User{}, Sessions: map[string]*Session{},
		Clients: map[int64]*Client{}, Devices: map[int64]*Device{}, Jobs: map[int64]*Job{},
		Scripts: map[int64]*Script{}, Patches: map[int64]map[string]*PatchRecord{},
		PatchPolicies: map[int64]*PatchPolicy{}, AlertRules: map[int64]*AlertRule{},
		Alerts: map[int64]*Alert{}, Integrations: map[int64]*Integration{}, Tickets: map[int64]*Ticket{},
		TicketComments: map[int64]*TicketComment{}, TimeEntries: map[int64]*TimeEntry{},
		Plans: map[int64]*Plan{}, Usage: map[string]*UsageDay{}, Invoices: map[int64]*Invoice{},
		Meta: map[string]string{}, ChatSessions: map[int64]*ChatSession{}, ChatMessages: map[int64]*ChatMessage{},
	}
}

// NextID allocates a monotonically increasing id for a table.
func (s *State) NextID(table string) int64 {
	s.Seq[table]++
	return s.Seq[table]
}

// AddAudit appends to the audit log, trimming the oldest entries.
func (s *State) AddAudit(e AuditEntry) {
	e.ID = s.NextID("audit")
	if e.TS == 0 {
		e.TS = time.Now().Unix()
	}
	s.Audit = append(s.Audit, e)
	if len(s.Audit) > maxAudit {
		s.Audit = append([]AuditEntry(nil), s.Audit[len(s.Audit)-maxAudit:]...)
	}
}

func (s *State) AddUptime(e UptimeEvent) {
	s.UptimeEvents = append(s.UptimeEvents, e)
	if len(s.UptimeEvents) > maxUptime {
		s.UptimeEvents = append([]UptimeEvent(nil), s.UptimeEvents[len(s.UptimeEvents)-maxUptime:]...)
	}
}

// TrimJobOutput keeps job output bounded.
func TrimJobOutput(s string) string {
	if len(s) > maxJobText {
		return s[:maxJobText/2] + "\n... [output truncated] ...\n" + s[len(s)-maxJobText/2:]
	}
	return s
}

// DB wraps State with locking and persistence.
type DB struct {
	mu      sync.RWMutex
	st      *State
	dir     string
	dirty   bool
	saveMu  sync.Mutex
	Metrics *MetricStore
	stop    chan struct{}
	wg      sync.WaitGroup
}

// Open loads (or creates) the datastore in dir.
func Open(dir string) (*DB, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	db := &DB{st: newState(), dir: dir, stop: make(chan struct{})}
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	switch {
	case err == nil:
		st := newState()
		if err := json.Unmarshal(b, st); err != nil {
			return nil, fmt.Errorf("state.json corrupt: %w (a backup is kept as state.json.bak)", err)
		}
		fillNilMaps(st)
		db.st = st
	case os.IsNotExist(err):
	default:
		return nil, err
	}
	db.Metrics, err = OpenMetrics(filepath.Join(dir, "metrics.gob"))
	if err != nil {
		return nil, err
	}
	db.wg.Add(1)
	go db.flushLoop()
	return db, nil
}

func fillNilMaps(s *State) {
	n := newState()
	if s.Seq == nil {
		s.Seq = n.Seq
	}
	if s.Users == nil {
		s.Users = n.Users
	}
	if s.Sessions == nil {
		s.Sessions = n.Sessions
	}
	if s.Clients == nil {
		s.Clients = n.Clients
	}
	if s.Devices == nil {
		s.Devices = n.Devices
	}
	if s.Jobs == nil {
		s.Jobs = n.Jobs
	}
	if s.Scripts == nil {
		s.Scripts = n.Scripts
	}
	if s.Patches == nil {
		s.Patches = n.Patches
	}
	if s.PatchPolicies == nil {
		s.PatchPolicies = n.PatchPolicies
	}
	if s.AlertRules == nil {
		s.AlertRules = n.AlertRules
	}
	if s.Alerts == nil {
		s.Alerts = n.Alerts
	}
	if s.Integrations == nil {
		s.Integrations = n.Integrations
	}
	if s.Tickets == nil {
		s.Tickets = n.Tickets
	}
	if s.TicketComments == nil {
		s.TicketComments = n.TicketComments
	}
	if s.TimeEntries == nil {
		s.TimeEntries = n.TimeEntries
	}
	if s.Plans == nil {
		s.Plans = n.Plans
	}
	if s.Usage == nil {
		s.Usage = n.Usage
	}
	if s.Invoices == nil {
		s.Invoices = n.Invoices
	}
	if s.Meta == nil {
		s.Meta = n.Meta
	}
	if s.ChatSessions == nil {
		s.ChatSessions = n.ChatSessions
	}
	if s.ChatMessages == nil {
		s.ChatMessages = n.ChatMessages
	}
}

// View runs fn with a read lock. fn must not retain pointers past return
// without copying.
func (db *DB) View(fn func(s *State)) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	fn(db.st)
}

// Update runs fn with the write lock and schedules a save.
func (db *DB) Update(fn func(s *State) error) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if err := fn(db.st); err != nil {
		return err
	}
	db.dirty = true
	return nil
}

func (db *DB) flushLoop() {
	defer db.wg.Done()
	t := time.NewTicker(10 * time.Second)
	mt := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	defer mt.Stop()
	for {
		select {
		case <-t.C:
			if err := db.Save(false); err != nil {
				log.Printf("store: save failed: %v", err)
			}
		case <-mt.C:
			if err := db.Metrics.Save(); err != nil {
				log.Printf("store: metrics save failed: %v", err)
			}
		case <-db.stop:
			return
		}
	}
}

// Save writes state.json atomically if dirty (or always when force).
func (db *DB) Save(force bool) error {
	db.saveMu.Lock()
	defer db.saveMu.Unlock()
	db.mu.Lock()
	if !db.dirty && !force {
		db.mu.Unlock()
		return nil
	}
	b, err := json.Marshal(db.st)
	db.dirty = false
	db.mu.Unlock()
	if err != nil {
		return err
	}
	path := filepath.Join(db.dir, "state.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		_ = copyFile(path, path+".bak")
	}
	return os.Rename(tmp, path)
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o600)
}

// Close flushes everything to disk.
func (db *DB) Close() error {
	close(db.stop)
	db.wg.Wait()
	if err := db.Metrics.Save(); err != nil {
		log.Printf("store: metrics save failed: %v", err)
	}
	return db.Save(true)
}

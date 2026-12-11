// Package proto defines the wire protocol between agents and the server.
//
// Control messages are JSON text frames: {"type": "...", "id": "...", "data": {...}}.
// Bulk streams (terminal I/O, TCP tunnels) use binary frames:
//
//	[1 byte kind][8 byte channel id, big-endian][payload]
package proto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"time"
)

const Version = "1.0.0"

// Message types.
const (
	// agent -> server
	THello      = "hello"       // first message: AgentHello
	TMetrics    = "metrics"     // Metrics sample
	TInventory  = "inventory"   // Inventory
	TJobOutput  = "job_output"  // JobOutput (streamed chunks)
	TJobResult  = "job_result"  // JobResult (final)
	TSecurity   = "security"    // SecurityStatus
	TPatchList  = "patch_list"  // PatchList
	TTermClosed = "term_closed" // ChannelRef
	TTunnelErr  = "tunnel_err"  // ChannelRef with Error

	// server -> agent
	TWelcome     = "welcome"      // Welcome (device token on first enrollment)
	TJob         = "job"          // Job
	TJobCancel   = "job_cancel"   // {"id": job id}
	TTermOpen    = "term_open"    // TermOpen
	TTermClose   = "term_close"   // ChannelRef
	TTunnelOpen  = "tunnel_open"  // TunnelOpen
	TTunnelClose = "tunnel_close" // ChannelRef
	TConfig      = "config"       // AgentConfig
)

// Binary frame kinds.
const (
	BTermData   byte = 1
	BTunnelData byte = 2
	BTunnelEOF  byte = 3
)

// Job kinds.
const (
	JobScript       = "script"
	JobInstall      = "install"
	JobPatchScan    = "patch_scan"
	JobPatchInstall = "patch_install"
	JobInventory    = "inventory"
	JobSecurityScan = "security_scan"
	JobReboot       = "reboot"
	JobUpdateAgent  = "update_agent" // Args: file, sha256, version
)

type Envelope struct {
	Type string          `json:"type"`
	ID   string          `json:"id,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

func Encode(typ, id string, v any) ([]byte, error) {
	var raw json.RawMessage
	if v != nil {
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	return json.Marshal(Envelope{Type: typ, ID: id, Data: raw})
}

func EncodeBinary(kind byte, ch uint64, payload []byte) []byte {
	b := make([]byte, 9+len(payload))
	b[0] = kind
	binary.BigEndian.PutUint64(b[1:9], ch)
	copy(b[9:], payload)
	return b
}

func DecodeBinary(b []byte) (kind byte, ch uint64, payload []byte, err error) {
	if len(b) < 9 {
		return 0, 0, nil, errors.New("short binary frame")
	}
	return b[0], binary.BigEndian.Uint64(b[1:9]), b[9:], nil
}

type AgentHello struct {
	DeviceToken   string `json:"device_token,omitempty"`
	EnrollmentKey string `json:"enrollment_key,omitempty"`
	AgentID       string `json:"agent_id"` // stable random id stored by the agent
	Hostname      string `json:"hostname"`
	OS            string `json:"os"`
	OSVersion     string `json:"os_version"`
	Arch          string `json:"arch"`
	AgentVersion  string `json:"agent_version"`
	BootTime      int64  `json:"boot_time"`
}

type Welcome struct {
	DeviceID    int64       `json:"device_id"`
	DeviceToken string      `json:"device_token,omitempty"`
	Config      AgentConfig `json:"config"`
}

type AgentConfig struct {
	MetricsIntervalSec  int `json:"metrics_interval_sec"`
	SecurityIntervalMin int `json:"security_interval_min"`
	InventoryIntervalHr int `json:"inventory_interval_hr"`
}

type DiskUsage struct {
	Mount   string  `json:"mount"`
	TotalGB float64 `json:"total_gb"`
	UsedGB  float64 `json:"used_gb"`
	Percent float64 `json:"percent"`
}

type Metrics struct {
	TS         int64       `json:"ts"`
	CPU        float64     `json:"cpu"`
	MemPercent float64     `json:"mem"`
	MemTotalMB float64     `json:"mem_total_mb"`
	Disks      []DiskUsage `json:"disks"`
	UptimeSec  int64       `json:"uptime_sec"`
	LoggedUser string      `json:"logged_user,omitempty"`
}

type Software struct {
	Name      string `json:"name"`
	Version   string `json:"version,omitempty"`
	Publisher string `json:"publisher,omitempty"`
}

type Inventory struct {
	Hostname   string            `json:"hostname"`
	OS         string            `json:"os"`
	OSVersion  string            `json:"os_version"`
	Arch       string            `json:"arch"`
	CPUModel   string            `json:"cpu_model"`
	CPUCores   int               `json:"cpu_cores"`
	MemTotalMB float64           `json:"mem_total_mb"`
	Serial     string            `json:"serial,omitempty"`
	Model      string            `json:"model,omitempty"`
	Vendor     string            `json:"vendor,omitempty"`
	IPs        []string          `json:"ips"`
	MACs       []string          `json:"macs"`
	Disks      []DiskUsage       `json:"disks"`
	Software   []Software        `json:"software"`
	Extra      map[string]string `json:"extra,omitempty"`
	Collected  int64             `json:"collected"`
}

type Job struct {
	ID         int64             `json:"id"`
	Kind       string            `json:"kind"`
	Shell      string            `json:"shell,omitempty"` // powershell, cmd, bash, sh, python
	Script     string            `json:"script,omitempty"`
	Args       map[string]string `json:"args,omitempty"`
	PatchIDs   []string          `json:"patch_ids,omitempty"`
	Reboot     bool              `json:"reboot,omitempty"`
	TimeoutSec int               `json:"timeout_sec,omitempty"`
}

type JobOutput struct {
	JobID int64  `json:"job_id"`
	Chunk string `json:"chunk"`
}

type JobResult struct {
	JobID    int64  `json:"job_id"`
	ExitCode int    `json:"exit_code"`
	Output   string `json:"output"`
	Error    string `json:"error,omitempty"`
	Started  int64  `json:"started"`
	Finished int64  `json:"finished"`
}

type Patch struct {
	ID       string  `json:"id"`  // KB number / package name / label
	UID      string  `json:"uid"` // Windows Update ID; same as ID elsewhere
	Title    string  `json:"title"`
	Severity string  `json:"severity,omitempty"`
	Category string  `json:"category,omitempty"`
	SizeMB   float64 `json:"size_mb,omitempty"`
	Source   string  `json:"source"` // windows_update, apt, dnf, softwareupdate, winget
}

type PatchList struct {
	JobID          int64   `json:"job_id,omitempty"`
	Patches        []Patch `json:"patches"`
	Scanned        int64   `json:"scanned"`
	RebootRequired bool    `json:"reboot_required"`
}

// SecurityProduct is one AV / firewall / backup product observed locally.
type SecurityProduct struct {
	Category  string `json:"category"` // antivirus, firewall, backup
	Name      string `json:"name"`
	Enabled   bool   `json:"enabled"`
	UpToDate  *bool  `json:"up_to_date,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Source    string `json:"source"` // which agent hook produced it
	LastEvent int64  `json:"last_event,omitempty"`
}

type SecurityStatus struct {
	Products  []SecurityProduct `json:"products"`
	Collected int64             `json:"collected"`
}

type TermOpen struct {
	Channel uint64 `json:"channel"`
	Shell   string `json:"shell,omitempty"`
}

type TunnelOpen struct {
	Channel uint64 `json:"channel"`
	Port    int    `json:"port"`
	Host    string `json:"host,omitempty"` // defaults to 127.0.0.1; LAN hosts allowed for jump use
}

type ChannelRef struct {
	Channel uint64 `json:"channel"`
	Error   string `json:"error,omitempty"`
}

func Now() int64 { return time.Now().Unix() }

// Package agent implements the cross-platform RMM endpoint agent.
package agent

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/proto"
	"github.com/dnasty0525/techrx-rmm/internal/ws"
)

// Version is overridden at build time: -ldflags "-X github.com/dnasty0525/techrx-rmm/internal/agent.Version=v1.2.3"
var Version = "dev"

// Config is persisted next to the agent (see ConfigPath).
type Config struct {
	Server        string `json:"server"`
	EnrollmentKey string `json:"enrollment_key,omitempty"`
	DeviceToken   string `json:"device_token,omitempty"`
	AgentID       string `json:"agent_id"`
	CAFile        string `json:"ca_file,omitempty"` // trust a private CA
	// AllowPublicTunnels permits tunnels to non-private addresses (off by
	// default so a compromised console can't use agents as open proxies).
	AllowPublicTunnels bool `json:"allow_public_tunnels,omitempty"`
}

func ConfigDir() string {
	switch runtime.GOOS {
	case "windows":
		pd := os.Getenv("ProgramData")
		if pd == "" {
			pd = `C:\ProgramData`
		}
		return filepath.Join(pd, "RMMAgent")
	case "darwin":
		return "/Library/Application Support/RMMAgent"
	}
	return "/etc/rmm-agent"
}

func ConfigPath() string { return filepath.Join(ConfigDir(), "agent.json") }

func LoadConfig() (*Config, error) {
	b, err := os.ReadFile(ConfigPath())
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) Save() error {
	if err := os.MkdirAll(ConfigDir(), 0o700); err != nil {
		return err
	}
	if c.AgentID == "" {
		b := make([]byte, 16)
		rand.Read(b)
		c.AgentID = hex.EncodeToString(b)
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := ConfigPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, ConfigPath())
}

func (c *Config) tlsConfig() (*tls.Config, error) {
	if c.CAFile == "" {
		return nil, nil
	}
	pem, err := os.ReadFile(c.CAFile)
	if err != nil {
		return nil, err
	}
	pool, _ := x509.SystemCertPool()
	if pool == nil {
		pool = x509.NewCertPool()
	}
	pool.AppendCertsFromPEM(pem)
	return &tls.Config{RootCAs: pool}, nil
}

func wsURL(server, path string) (string, error) {
	u, err := url.Parse(strings.TrimRight(server, "/"))
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("server URL must start with https:// (got %q)", server)
	}
	u.Path += path
	return u.String(), nil
}

// Agent is one running agent instance.
type Agent struct {
	cfg    *Config
	conn   *ws.Conn
	connMu sync.RWMutex

	intervals proto.AgentConfig
	ivMu      sync.Mutex

	jobsMu sync.Mutex
	jobs   map[int64]context.CancelFunc

	chMu    sync.Mutex
	terms   map[uint64]*termSession
	tunnels map[uint64]*tunnelConn

	sampler *cpuSampler
}

func New(cfg *Config) *Agent {
	return &Agent{cfg: cfg, jobs: map[int64]context.CancelFunc{}, terms: map[uint64]*termSession{},
		tunnels: map[uint64]*tunnelConn{}, sampler: newCPUSampler(),
		intervals: proto.AgentConfig{MetricsIntervalSec: 30, SecurityIntervalMin: 60, InventoryIntervalHr: 12}}
}

func (a *Agent) send(typ string, v any) error {
	b, err := proto.Encode(typ, "", v)
	if err != nil {
		return err
	}
	a.connMu.RLock()
	c := a.conn
	a.connMu.RUnlock()
	if c == nil {
		return errors.New("not connected")
	}
	return c.WriteText(b)
}

func (a *Agent) sendBinary(b []byte) error {
	a.connMu.RLock()
	c := a.conn
	a.connMu.RUnlock()
	if c == nil {
		return errors.New("not connected")
	}
	return c.WriteBinary(b)
}

// Run connects forever with exponential backoff.
func (a *Agent) Run(ctx context.Context) {
	backoff := 2 * time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := a.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			backoff = 2 * time.Second
		}
		j, _ := rand.Int(rand.Reader, big.NewInt(int64(backoff/2)+1))
		wait := backoff + time.Duration(j.Int64())
		log.Printf("disconnected: %v — retrying in %s", err, wait.Round(time.Second))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if backoff < 60*time.Second {
			backoff *= 2
		}
	}
}

func (a *Agent) session(ctx context.Context) error {
	u, err := wsURL(a.cfg.Server, "/agent/ws")
	if err != nil {
		return err
	}
	tc, err := a.cfg.tlsConfig()
	if err != nil {
		return err
	}
	conn, err := ws.Dial(u, ws.DialOptions{TLSConfig: tc})
	if err != nil {
		return err
	}
	defer conn.Close()

	host, _ := os.Hostname()
	osName, osVer := osInfo()
	hello := proto.AgentHello{DeviceToken: a.cfg.DeviceToken, EnrollmentKey: a.cfg.EnrollmentKey, AgentID: a.cfg.AgentID,
		Hostname: host, OS: runtime.GOOS, OSVersion: strings.TrimSpace(osName + " " + osVer), Arch: runtime.GOARCH,
		AgentVersion: Version, BootTime: bootTime()}
	b, _ := proto.Encode(proto.THello, "", hello)
	if err := conn.WriteText(b); err != nil {
		return err
	}
	conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	_, msg, err := conn.ReadMessage()
	if err != nil {
		return err
	}
	var env proto.Envelope
	if err := json.Unmarshal(msg, &env); err != nil {
		return err
	}
	if env.Type != proto.TWelcome {
		var e struct{ Error string }
		json.Unmarshal(env.Data, &e)
		return fmt.Errorf("server refused agent: %s", e.Error)
	}
	var wel proto.Welcome
	json.Unmarshal(env.Data, &wel)
	if wel.DeviceToken != "" {
		a.cfg.DeviceToken = wel.DeviceToken
		a.cfg.EnrollmentKey = "" // single use per device; token from now on
		if err := a.cfg.Save(); err != nil {
			log.Printf("warning: could not save device token: %v", err)
		}
		log.Printf("enrolled as device #%d", wel.DeviceID)
	}
	a.setIntervals(wel.Config)
	log.Printf("connected to %s as device #%d", a.cfg.Server, wel.DeviceID)

	a.connMu.Lock()
	a.conn = conn
	a.connMu.Unlock()
	sctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		a.connMu.Lock()
		a.conn = nil
		a.connMu.Unlock()
		a.closeAllChannels()
	}()
	go a.reporters(sctx)

	for {
		conn.SetReadDeadline(time.Now().Add(3 * time.Minute))
		op, msg, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		if op == ws.OpBinary {
			a.handleBinary(msg)
			continue
		}
		var env proto.Envelope
		if json.Unmarshal(msg, &env) != nil {
			continue
		}
		a.handleMessage(sctx, env)
	}
}

func (a *Agent) setIntervals(c proto.AgentConfig) {
	a.ivMu.Lock()
	defer a.ivMu.Unlock()
	if c.MetricsIntervalSec >= 10 {
		a.intervals.MetricsIntervalSec = c.MetricsIntervalSec
	}
	if c.SecurityIntervalMin >= 5 {
		a.intervals.SecurityIntervalMin = c.SecurityIntervalMin
	}
	if c.InventoryIntervalHr >= 1 {
		a.intervals.InventoryIntervalHr = c.InventoryIntervalHr
	}
}

func (a *Agent) getIntervals() proto.AgentConfig {
	a.ivMu.Lock()
	defer a.ivMu.Unlock()
	return a.intervals
}

// reporters pushes metrics, inventory and security status periodically.
func (a *Agent) reporters(ctx context.Context) {
	a.sendMetrics()
	go func() { // first inventory/security shortly after connect
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
		a.sendInventory()
		a.sendSecurity()
	}()
	iv := a.getIntervals()
	mt := time.NewTicker(time.Duration(iv.MetricsIntervalSec) * time.Second)
	st := time.NewTicker(time.Duration(iv.SecurityIntervalMin) * time.Minute)
	it := time.NewTicker(time.Duration(iv.InventoryIntervalHr) * time.Hour)
	defer mt.Stop()
	defer st.Stop()
	defer it.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-mt.C:
			a.sendMetrics()
			if n := a.getIntervals(); n != iv { // config changed on server
				iv = n
				mt.Reset(time.Duration(iv.MetricsIntervalSec) * time.Second)
				st.Reset(time.Duration(iv.SecurityIntervalMin) * time.Minute)
				it.Reset(time.Duration(iv.InventoryIntervalHr) * time.Hour)
			}
		case <-st.C:
			a.sendSecurity()
		case <-it.C:
			a.sendInventory()
		}
	}
}

func (a *Agent) sendMetrics() {
	m := collectMetrics(a.sampler)
	m.TS = time.Now().Unix()
	if err := a.send(proto.TMetrics, m); err != nil {
		log.Printf("metrics: %v", err)
	}
}

func (a *Agent) sendInventory() {
	inv := collectInventory()
	inv.Collected = time.Now().Unix()
	a.send(proto.TInventory, inv)
}

func (a *Agent) sendSecurity() {
	s := proto.SecurityStatus{Products: collectSecurity(), Collected: time.Now().Unix()}
	a.send(proto.TSecurity, s)
}

func (a *Agent) handleMessage(ctx context.Context, env proto.Envelope) {
	switch env.Type {
	case proto.TJob:
		var j proto.Job
		if json.Unmarshal(env.Data, &j) == nil {
			go a.runJob(ctx, j)
		}
	case proto.TJobCancel:
		var c struct{ ID int64 }
		json.Unmarshal(env.Data, &c)
		a.jobsMu.Lock()
		if cancel := a.jobs[c.ID]; cancel != nil {
			cancel()
		}
		a.jobsMu.Unlock()
	case proto.TConfig:
		var c proto.AgentConfig
		if json.Unmarshal(env.Data, &c) == nil {
			a.setIntervals(c)
		}
	case proto.TTermOpen:
		var t proto.TermOpen
		if json.Unmarshal(env.Data, &t) == nil {
			go a.openTerminal(t)
		}
	case proto.TTermClose:
		var r proto.ChannelRef
		json.Unmarshal(env.Data, &r)
		a.closeTerminal(r.Channel)
	case proto.TTunnelOpen:
		var t proto.TunnelOpen
		if json.Unmarshal(env.Data, &t) == nil {
			a.registerTunnel(t.Channel)
			go a.openTunnel(t)
		}
	case proto.TTunnelClose:
		var r proto.ChannelRef
		json.Unmarshal(env.Data, &r)
		a.closeTunnel(r.Channel)
	}
}

func (a *Agent) handleBinary(msg []byte) {
	kind, ch, payload, err := proto.DecodeBinary(msg)
	if err != nil {
		return
	}
	switch kind {
	case proto.BTermData:
		a.chMu.Lock()
		t := a.terms[ch]
		a.chMu.Unlock()
		if t != nil {
			t.write(payload)
		}
	case proto.BTunnelData:
		a.chMu.Lock()
		t := a.tunnels[ch]
		a.chMu.Unlock()
		if t != nil {
			t.write(payload)
		}
	}
}

func (a *Agent) closeAllChannels() {
	a.chMu.Lock()
	terms, tunnels := a.terms, a.tunnels
	a.terms, a.tunnels = map[uint64]*termSession{}, map[uint64]*tunnelConn{}
	a.chMu.Unlock()
	for _, t := range terms {
		t.close()
	}
	for _, t := range tunnels {
		t.close()
	}
}

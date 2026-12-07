package server

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/proto"
	"github.com/dnasty0525/techrx-rmm/internal/store"
	"github.com/dnasty0525/techrx-rmm/internal/ws"
)

type agentConn struct {
	deviceID int64
	clientID int64
	conn     *ws.Conn
}

// relay links a console-side WebSocket (terminal or tunnel) to a channel on
// an agent connection.
type relay struct {
	deviceID int64
	kind     string // term | tunnel
	peer     *ws.Conn
	opened   chan error
}

type Hub struct {
	s      *Server
	mu     sync.RWMutex
	agents map[int64]*agentConn
	chans  map[uint64]*relay
	nextCh atomic.Uint64
}

func newHub(s *Server) *Hub {
	h := &Hub{s: s, agents: map[int64]*agentConn{}, chans: map[uint64]*relay{}}
	h.nextCh.Store(uint64(time.Now().UnixNano()))
	return h
}

func (h *Hub) isOnline(id int64) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.agents[id] != nil
}

func (h *Hub) send(deviceID int64, typ, id string, v any) error {
	h.mu.RLock()
	a := h.agents[deviceID]
	h.mu.RUnlock()
	if a == nil {
		return errors.New("device offline")
	}
	b, err := proto.Encode(typ, id, v)
	if err != nil {
		return err
	}
	return a.conn.WriteText(b)
}

func (h *Hub) sendBinary(deviceID int64, b []byte) error {
	h.mu.RLock()
	a := h.agents[deviceID]
	h.mu.RUnlock()
	if a == nil {
		return errors.New("device offline")
	}
	return a.conn.WriteBinary(b)
}

func (h *Hub) closeAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, a := range h.agents {
		a.conn.Close()
	}
	for _, r := range h.chans {
		r.peer.Close()
	}
}

func (h *Hub) agentConfig() proto.AgentConfig {
	var c proto.AgentConfig
	h.s.db.View(func(st *store.State) {
		c = proto.AgentConfig{MetricsIntervalSec: st.Settings.MetricsIntervalSec, SecurityIntervalMin: 60, InventoryIntervalHr: 12}
	})
	return c
}

func (h *Hub) broadcastConfig() {
	cfg := h.agentConfig()
	h.mu.RLock()
	ids := make([]int64, 0, len(h.agents))
	for id := range h.agents {
		ids = append(ids, id)
	}
	h.mu.RUnlock()
	for _, id := range ids {
		h.send(id, proto.TConfig, "", cfg)
	}
}

// handleAgentWS authenticates an agent and runs its read loop.
func (h *Hub) handleAgentWS(w http.ResponseWriter, r *http.Request) {
	c, err := ws.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	c.SetReadDeadline(time.Now().Add(30 * time.Second))
	op, msg, err := c.ReadMessage()
	if err != nil || op != ws.OpText {
		c.Close()
		return
	}
	var env proto.Envelope
	var hello proto.AgentHello
	if json.Unmarshal(msg, &env) != nil || env.Type != proto.THello || json.Unmarshal(env.Data, &hello) != nil {
		c.Close()
		return
	}
	deviceID, clientID, newToken, err := h.authenticate(hello, clientIP(r))
	if err != nil {
		log.Printf("agent auth failed from %s (%s): %v", clientIP(r), hello.Hostname, err)
		b, _ := proto.Encode("error", "", map[string]string{"error": err.Error()})
		c.WriteText(b)
		c.Close()
		return
	}
	ac := &agentConn{deviceID: deviceID, clientID: clientID, conn: c}
	h.mu.Lock()
	if old := h.agents[deviceID]; old != nil {
		old.conn.Close() // duplicate connection: newest wins
	}
	h.agents[deviceID] = ac
	h.mu.Unlock()

	welcome, _ := proto.Encode(proto.TWelcome, "", proto.Welcome{DeviceID: deviceID, DeviceToken: newToken, Config: h.agentConfig()})
	c.WriteText(welcome)
	h.setOnline(deviceID, true)
	h.dispatchQueued(deviceID)

	defer func() {
		h.mu.Lock()
		if h.agents[deviceID] == ac {
			delete(h.agents, deviceID)
			h.mu.Unlock()
			h.setOnline(deviceID, false)
		} else {
			h.mu.Unlock()
		}
		h.closeDeviceChannels(deviceID)
	}()

	for {
		c.SetReadDeadline(time.Now().Add(3 * time.Minute))
		op, msg, err := c.ReadMessage()
		if err != nil {
			return
		}
		if op == ws.OpBinary {
			h.handleAgentBinary(deviceID, msg)
			continue
		}
		h.s.db.Update(func(st *store.State) error {
			if d := st.Devices[deviceID]; d != nil {
				d.LastSeen = time.Now().Unix()
			}
			return nil
		})
		var env proto.Envelope
		if json.Unmarshal(msg, &env) != nil {
			continue
		}
		h.handleAgentMessage(deviceID, env)
	}
}

func (h *Hub) authenticate(hello proto.AgentHello, ip string) (deviceID, clientID int64, newToken string, err error) {
	now := time.Now().Unix()
	err = h.s.db.Update(func(st *store.State) error {
		var dev *store.Device
		if hello.DeviceToken != "" {
			th := sha256Hex(hello.DeviceToken)
			for _, d := range st.Devices {
				if d.TokenHash != "" && constEq(d.TokenHash, th) {
					dev = d
					break
				}
			}
			if dev == nil && hello.EnrollmentKey == "" {
				return errors.New("unknown device token (device deleted?) — reinstall with an enrollment key")
			}
		}
		if dev == nil {
			if hello.EnrollmentKey == "" {
				return errors.New("no credentials")
			}
			var client *store.Client
			for _, c := range st.Clients {
				if constEq(c.EnrollmentKey, hello.EnrollmentKey) {
					client = c
					break
				}
			}
			if client == nil {
				return errors.New("invalid enrollment key")
			}
			// re-enrollment of the same machine keeps its history
			for _, d := range st.Devices {
				if d.ClientID == client.ID && hello.AgentID != "" && d.AgentID == hello.AgentID {
					dev = d
				}
			}
			if dev == nil {
				id := st.NextID("device")
				role := "workstation"
				if strings.Contains(strings.ToLower(hello.OSVersion), "server") {
					role = "server"
				}
				dev = &store.Device{ID: id, ClientID: client.ID, FirstSeen: now, Billable: true, Role: role}
				st.Devices[id] = dev
				st.AddAudit(store.AuditEntry{User: "agent", Action: "device_enrolled", Target: hello.Hostname, IP: ip})
			}
			newToken = "dev_" + randToken(32)
			dev.TokenHash = sha256Hex(newToken)
		}
		dev.AgentID = hello.AgentID
		dev.Hostname = hello.Hostname
		dev.OS, dev.OSVersion, dev.Arch = hello.OS, hello.OSVersion, hello.Arch
		dev.AgentVersion = hello.AgentVersion
		dev.BootTime = hello.BootTime
		dev.RemoteIP = ip
		dev.LastSeen = now
		deviceID, clientID = dev.ID, dev.ClientID
		return nil
	})
	return
}

func (h *Hub) setOnline(deviceID int64, online bool) {
	h.s.db.Update(func(st *store.State) error {
		d := st.Devices[deviceID]
		if d == nil || d.Online == online {
			return nil
		}
		d.Online = online
		st.AddUptime(store.UptimeEvent{DeviceID: deviceID, TS: time.Now().Unix(), Online: online})
		return nil
	})
}

func (h *Hub) handleAgentMessage(deviceID int64, env proto.Envelope) {
	switch env.Type {
	case proto.TMetrics:
		var m proto.Metrics
		if json.Unmarshal(env.Data, &m) != nil {
			return
		}
		if m.TS == 0 || m.TS > time.Now().Unix()+300 {
			m.TS = time.Now().Unix()
		}
		maxDisk := 0.0
		for _, d := range m.Disks {
			if d.Percent > maxDisk {
				maxDisk = d.Percent
			}
		}
		h.s.db.Metrics.Add(deviceID, m.TS, m.CPU, m.MemPercent, maxDisk)
		h.s.db.Update(func(st *store.State) error {
			if d := st.Devices[deviceID]; d != nil {
				d.LastMetrics = &m
			}
			return nil
		})
	case proto.TInventory:
		var inv proto.Inventory
		if json.Unmarshal(env.Data, &inv) != nil {
			return
		}
		h.s.db.Update(func(st *store.State) error {
			if d := st.Devices[deviceID]; d != nil {
				d.Inventory = &inv
			}
			return nil
		})
	case proto.TSecurity:
		var sec proto.SecurityStatus
		if json.Unmarshal(env.Data, &sec) != nil {
			return
		}
		h.s.db.Update(func(st *store.State) error {
			if d := st.Devices[deviceID]; d != nil {
				d.Security = &sec
			}
			return nil
		})
	case proto.TPatchList:
		var pl proto.PatchList
		if json.Unmarshal(env.Data, &pl) == nil {
			h.s.applyPatchList(deviceID, pl)
		}
	case proto.TJobOutput:
		var o proto.JobOutput
		if json.Unmarshal(env.Data, &o) != nil {
			return
		}
		h.s.db.Update(func(st *store.State) error {
			if j := st.Jobs[o.JobID]; j != nil && j.DeviceID == deviceID {
				if j.Status == store.JobSent {
					j.Status = store.JobRunning
				}
				j.Output = store.TrimJobOutput(j.Output + o.Chunk)
			}
			return nil
		})
	case proto.TJobResult:
		var res proto.JobResult
		if json.Unmarshal(env.Data, &res) == nil {
			h.s.finishJob(deviceID, res)
		}
	case proto.TTermClosed, proto.TTunnelErr:
		var ref proto.ChannelRef
		if json.Unmarshal(env.Data, &ref) != nil {
			return
		}
		h.mu.Lock()
		r := h.chans[ref.Channel]
		if r != nil && r.deviceID == deviceID {
			delete(h.chans, ref.Channel)
		} else {
			r = nil
		}
		h.mu.Unlock()
		if r != nil {
			select {
			case r.opened <- errors.New(ref.Error):
			default:
			}
			if r.kind == "term" && ref.Error != "" {
				r.peer.WriteText([]byte("\r\n[session ended: " + ref.Error + "]\r\n"))
			}
			r.peer.Close()
		}
	}
}

func (h *Hub) handleAgentBinary(deviceID int64, msg []byte) {
	kind, ch, payload, err := proto.DecodeBinary(msg)
	if err != nil {
		return
	}
	h.mu.RLock()
	r := h.chans[ch]
	h.mu.RUnlock()
	if r == nil || r.deviceID != deviceID {
		return
	}
	switch kind {
	case proto.BTermData:
		r.peer.WriteText([]byte(strings.ToValidUTF8(string(payload), "?")))
	case proto.BTunnelData:
		select {
		case r.opened <- nil: // first data proves the tunnel is up
		default:
		}
		r.peer.WriteBinary(payload)
	case proto.BTunnelEOF:
		r.peer.Close()
	}
}

func (h *Hub) closeDeviceChannels(deviceID int64) {
	h.mu.Lock()
	var peers []*ws.Conn
	for id, r := range h.chans {
		if r.deviceID == deviceID {
			peers = append(peers, r.peer)
			delete(h.chans, id)
		}
	}
	h.mu.Unlock()
	for _, p := range peers {
		p.Close()
	}
}

// runRelay pumps a console-side websocket into an agent channel until
// either side closes.
func (h *Hub) runRelay(r *relay, ch uint64, dataKind byte, closeType string) {
	defer func() {
		h.mu.Lock()
		delete(h.chans, ch)
		h.mu.Unlock()
		h.send(r.deviceID, closeType, "", proto.ChannelRef{Channel: ch})
		r.peer.Close()
	}()
	for {
		r.peer.SetReadDeadline(time.Now().Add(30 * time.Minute))
		_, msg, err := r.peer.ReadMessage()
		if err != nil {
			return
		}
		if err := h.sendBinary(r.deviceID, proto.EncodeBinary(dataKind, ch, msg)); err != nil {
			return
		}
	}
}

func (h *Hub) openChannel(deviceID int64, kind string, peer *ws.Conn) (uint64, *relay) {
	ch := h.nextCh.Add(1)
	r := &relay{deviceID: deviceID, kind: kind, peer: peer, opened: make(chan error, 1)}
	h.mu.Lock()
	h.chans[ch] = r
	h.mu.Unlock()
	return ch, r
}

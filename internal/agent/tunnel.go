package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/proto"
	"github.com/dnasty0525/techrx-rmm/internal/ws"
)

// tunnelConn buffers bytes that arrive before the TCP dial completes
// (RDP and SSH clients speak first).
type tunnelConn struct {
	ch      uint64
	mu      sync.Mutex
	conn    net.Conn
	pending [][]byte
	size    int
	closed  bool
}

func (t *tunnelConn) write(b []byte) {
	t.mu.Lock()
	if t.conn == nil {
		if !t.closed && t.size < 4<<20 {
			t.pending = append(t.pending, append([]byte(nil), b...))
			t.size += len(b)
		}
		t.mu.Unlock()
		return
	}
	c := t.conn
	t.mu.Unlock()
	c.SetWriteDeadline(time.Now().Add(30 * time.Second))
	if _, err := c.Write(b); err != nil {
		c.Close()
	}
}

func (t *tunnelConn) attach(c net.Conn) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		c.Close()
		return errors.New("closed before connect")
	}
	for _, p := range t.pending {
		if _, err := c.Write(p); err != nil {
			c.Close()
			return err
		}
	}
	t.pending, t.conn = nil, c
	return nil
}

func (t *tunnelConn) close() {
	t.mu.Lock()
	t.closed = true
	c := t.conn
	t.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

// registerTunnel must run synchronously in the read loop so that data
// frames following tunnel_open always find their channel.
func (a *Agent) registerTunnel(ch uint64) {
	a.chMu.Lock()
	a.tunnels[ch] = &tunnelConn{ch: ch}
	a.chMu.Unlock()
}

func allowedTunnelIP(ip net.IP, allowPublic bool) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return true
	}
	return allowPublic
}

// openTunnel connects the channel to host:port as seen from this device.
// Used for VNC/RDP/SSH and for reaching LAN gear (firewall web UIs,
// printers, NAS) through the agent.
func (a *Agent) openTunnel(t proto.TunnelOpen) {
	host := t.Host
	if host == "" {
		host = "127.0.0.1"
	}
	a.chMu.Lock()
	tc := a.tunnels[t.Channel]
	a.chMu.Unlock()
	if tc == nil {
		return
	}
	fail := func(err error) {
		a.chMu.Lock()
		delete(a.tunnels, t.Channel)
		a.chMu.Unlock()
		tc.close()
		a.send(proto.TTunnelErr, proto.ChannelRef{Channel: t.Channel, Error: err.Error()})
	}
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		fail(fmt.Errorf("resolve %s: %v", host, err))
		return
	}
	if !allowedTunnelIP(ips[0], a.cfg.AllowPublicTunnels) {
		fail(errors.New("tunnels to public addresses are disabled on this agent"))
		return
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(ips[0].String(), strconv.Itoa(t.Port)), 10*time.Second)
	if err != nil {
		fail(err)
		return
	}
	if err := tc.attach(conn); err != nil {
		fail(err)
		return
	}
	log.Printf("tunnel %d -> %s:%d opened", t.Channel, host, t.Port)
	buf := make([]byte, 32<<10)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			if a.sendBinary(proto.EncodeBinary(proto.BTunnelData, t.Channel, buf[:n])) != nil {
				break
			}
		}
		if err != nil {
			break
		}
	}
	conn.Close()
	a.chMu.Lock()
	delete(a.tunnels, t.Channel)
	a.chMu.Unlock()
	a.sendBinary(proto.EncodeBinary(proto.BTunnelEOF, t.Channel, nil))
	log.Printf("tunnel %d closed", t.Channel)
}

func (a *Agent) closeTunnel(ch uint64) {
	a.chMu.Lock()
	t := a.tunnels[ch]
	a.chMu.Unlock()
	if t != nil {
		t.close()
	}
}

// ConnectOptions configures the technician-side port forwarder.
type ConnectOptions struct {
	Server   string
	Token    string
	DeviceID int64
	Port     int
	Host     string // remote host as seen from the device (default loopback)
	Local    string // local listen address
	Launch   bool   // start mstsc / open vnc client automatically
	CAFile   string
}

// Connect listens locally and forwards every accepted connection through
// the RMM server to the device. Run on the technician's PC:
//
//	rmm-agent connect -server https://rmm.example.com -token rmm_... -device 12 -port 3389
func Connect(ctx context.Context, o ConnectOptions) error {
	base, err := wsURL(o.Server, fmt.Sprintf("/api/devices/%d/tunnel", o.DeviceID))
	if err != nil {
		return err
	}
	q := url.Values{"port": {strconv.Itoa(o.Port)}}
	if o.Host != "" {
		q.Set("host", o.Host)
	}
	target := base + "?" + q.Encode()
	cfg := &Config{CAFile: o.CAFile}
	tc, err := cfg.tlsConfig()
	if err != nil {
		return err
	}
	if o.Local == "" {
		o.Local = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", o.Local)
	if err != nil {
		return err
	}
	defer ln.Close()
	addr := ln.Addr().String()
	fmt.Printf("Forwarding %s -> device %d port %d. Press Ctrl+C to stop.\n", addr, o.DeviceID, o.Port)
	if o.Launch {
		launchClient(o.Port, addr)
	}
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go func(c net.Conn) {
			defer c.Close()
			w, err := ws.Dial(target, ws.DialOptions{TLSConfig: tc, Header: http.Header{"Authorization": {"Bearer " + o.Token}}})
			if err != nil {
				fmt.Println("tunnel error:", err)
				return
			}
			defer w.Close()
			go func() {
				for {
					_, msg, err := w.ReadMessage()
					if err != nil {
						c.Close()
						return
					}
					if _, err := c.Write(msg); err != nil {
						return
					}
				}
			}()
			buf := make([]byte, 32<<10)
			for {
				n, err := c.Read(buf)
				if n > 0 {
					if w.WriteBinary(buf[:n]) != nil {
						return
					}
				}
				if err == io.EOF || err != nil {
					return
				}
			}
		}(c)
	}
}

func launchClient(port int, addr string) {
	switch {
	case port == 3389 && runtime.GOOS == "windows":
		exec.Command("mstsc.exe", "/v:"+addr).Start()
	case port == 3389 && runtime.GOOS == "darwin":
		exec.Command("open", "rdp://full%20address=s:"+addr).Start()
	case port == 5900 && runtime.GOOS == "darwin":
		exec.Command("open", "vnc://"+addr).Start()
	}
}

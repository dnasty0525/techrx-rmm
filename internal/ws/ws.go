// Package ws is a small, dependency-free RFC 6455 WebSocket implementation
// covering what the RMM needs: server upgrade, client dial (ws/wss),
// text/binary messages, fragmentation, ping/pong and close.
package ws

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	OpContinuation = 0x0
	OpText         = 0x1
	OpBinary       = 0x2
	OpClose        = 0x8
	OpPing         = 0x9
	OpPong         = 0xA
)

const magicGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// DefaultMaxMessage caps a single assembled message (16 MiB).
const DefaultMaxMessage = 16 << 20

var ErrClosed = errors.New("websocket: closed")

// Conn is a WebSocket connection. Reads must come from one goroutine;
// writes are safe from many goroutines.
type Conn struct {
	conn       net.Conn
	br         *bufio.Reader
	isClient   bool
	wmu        sync.Mutex
	closeOnce  sync.Once
	closed     chan struct{}
	MaxMessage int64
	Subproto   string
}

func acceptKey(key string) string {
	h := sha1.New()
	h.Write([]byte(key + magicGUID))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// Upgrade performs the server side handshake. checkOrigin may be nil to
// accept any origin (used for agents, which send no Origin header).
func Upgrade(w http.ResponseWriter, r *http.Request, checkOrigin func(*http.Request) bool) (*Conn, error) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
		!headerContains(r.Header.Get("Connection"), "upgrade") {
		http.Error(w, "websocket upgrade required", http.StatusBadRequest)
		return nil, errors.New("websocket: not an upgrade request")
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		http.Error(w, "unsupported websocket version", http.StatusBadRequest)
		return nil, errors.New("websocket: bad version")
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		http.Error(w, "missing key", http.StatusBadRequest)
		return nil, errors.New("websocket: missing key")
	}
	if checkOrigin != nil && !checkOrigin(r) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return nil, errors.New("websocket: origin rejected")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return nil, errors.New("websocket: hijack unsupported")
	}
	nc, brw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	// noVNC asks for the "binary" subprotocol; echo it back when offered.
	sub := ""
	for _, p := range strings.Split(r.Header.Get("Sec-WebSocket-Protocol"), ",") {
		if strings.TrimSpace(p) == "binary" {
			sub = "binary"
		}
	}
	resp := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + acceptKey(key) + "\r\n"
	if sub != "" {
		resp += "Sec-WebSocket-Protocol: " + sub + "\r\n"
	}
	resp += "\r\n"
	if _, err := nc.Write([]byte(resp)); err != nil {
		nc.Close()
		return nil, err
	}
	return newConn(nc, brw.Reader, false, sub), nil
}

func headerContains(h, token string) bool {
	for _, p := range strings.Split(h, ",") {
		if strings.EqualFold(strings.TrimSpace(p), token) {
			return true
		}
	}
	return false
}

func newConn(nc net.Conn, br *bufio.Reader, client bool, sub string) *Conn {
	if br == nil {
		br = bufio.NewReaderSize(nc, 64<<10)
	}
	return &Conn{conn: nc, br: br, isClient: client, closed: make(chan struct{}), MaxMessage: DefaultMaxMessage, Subproto: sub}
}

// DialOptions configures Dial.
type DialOptions struct {
	Header    http.Header
	TLSConfig *tls.Config
	Timeout   time.Duration
}

// Dial connects to a ws:// or wss:// URL. HTTPS_PROXY is honoured for wss.
func Dial(rawURL string, opt DialOptions) (*Conn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if opt.Timeout == 0 {
		opt.Timeout = 20 * time.Second
	}
	host := u.Host
	secure := false
	switch u.Scheme {
	case "ws", "http":
		if u.Port() == "" {
			host += ":80"
		}
	case "wss", "https":
		secure = true
		if u.Port() == "" {
			host += ":443"
		}
	default:
		return nil, fmt.Errorf("websocket: unsupported scheme %q", u.Scheme)
	}
	d := net.Dialer{Timeout: opt.Timeout}
	nc, err := dialMaybeProxy(&d, u, host, secure)
	if err != nil {
		return nil, err
	}
	if secure {
		cfg := opt.TLSConfig
		if cfg == nil {
			cfg = &tls.Config{}
		} else {
			cfg = cfg.Clone()
		}
		if cfg.ServerName == "" {
			cfg.ServerName = u.Hostname()
		}
		tc := tls.Client(nc, cfg)
		tc.SetDeadline(time.Now().Add(opt.Timeout))
		if err := tc.Handshake(); err != nil {
			nc.Close()
			return nil, err
		}
		tc.SetDeadline(time.Time{})
		nc = tc
	}
	keyb := make([]byte, 16)
	rand.Read(keyb)
	key := base64.StdEncoding.EncodeToString(keyb)
	path := u.RequestURI()
	var sb strings.Builder
	fmt.Fprintf(&sb, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n", path, u.Host, key)
	for k, vs := range opt.Header {
		for _, v := range vs {
			fmt.Fprintf(&sb, "%s: %s\r\n", k, v)
		}
	}
	sb.WriteString("\r\n")
	nc.SetDeadline(time.Now().Add(opt.Timeout))
	if _, err := nc.Write([]byte(sb.String())); err != nil {
		nc.Close()
		return nil, err
	}
	br := bufio.NewReaderSize(nc, 64<<10)
	resp, err := http.ReadResponse(br, &http.Request{Method: "GET"})
	if err != nil {
		nc.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		nc.Close()
		return nil, fmt.Errorf("websocket: handshake status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if resp.Header.Get("Sec-WebSocket-Accept") != acceptKey(key) {
		nc.Close()
		return nil, errors.New("websocket: bad accept key")
	}
	nc.SetDeadline(time.Time{})
	return newConn(nc, br, true, resp.Header.Get("Sec-WebSocket-Protocol")), nil
}

func dialMaybeProxy(d *net.Dialer, u *url.URL, host string, secure bool) (net.Conn, error) {
	probe := &http.Request{URL: &url.URL{Scheme: "https", Host: host}}
	if !secure {
		probe.URL.Scheme = "http"
	}
	proxyURL, _ := http.ProxyFromEnvironment(probe)
	if proxyURL == nil {
		return d.Dial("tcp", host)
	}
	nc, err := d.Dial("tcp", proxyURL.Host)
	if err != nil {
		return nil, err
	}
	req := "CONNECT " + host + " HTTP/1.1\r\nHost: " + host + "\r\n"
	if proxyURL.User != nil {
		pw, _ := proxyURL.User.Password()
		req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(proxyURL.User.Username()+":"+pw)) + "\r\n"
	}
	req += "\r\n"
	if _, err := nc.Write([]byte(req)); err != nil {
		nc.Close()
		return nil, err
	}
	br := bufio.NewReader(nc)
	resp, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"})
	if err != nil || resp.StatusCode != 200 {
		nc.Close()
		if err == nil {
			err = fmt.Errorf("proxy CONNECT failed: %s", resp.Status)
		}
		return nil, err
	}
	return nc, nil
}

// ReadMessage returns the next complete data message (text or binary),
// transparently answering pings and handling close.
func (c *Conn) ReadMessage() (op int, data []byte, err error) {
	var msgOp int
	var buf []byte
	for {
		fin, opcode, payload, err := c.readFrame()
		if err != nil {
			c.Close()
			return 0, nil, err
		}
		switch opcode {
		case OpPing:
			c.writeFrame(OpPong, payload)
			continue
		case OpPong:
			continue
		case OpClose:
			c.writeFrame(OpClose, payload)
			c.Close()
			return 0, nil, io.EOF
		case OpText, OpBinary:
			msgOp = opcode
			buf = append(buf[:0], payload...)
		case OpContinuation:
			if msgOp == 0 {
				c.Close()
				return 0, nil, errors.New("websocket: unexpected continuation")
			}
			buf = append(buf, payload...)
		default:
			c.Close()
			return 0, nil, fmt.Errorf("websocket: bad opcode %d", opcode)
		}
		if int64(len(buf)) > c.MaxMessage {
			c.Close()
			return 0, nil, errors.New("websocket: message too large")
		}
		if fin {
			return msgOp, buf, nil
		}
	}
}

func (c *Conn) readFrame() (fin bool, op int, payload []byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(c.br, h[:]); err != nil {
		return
	}
	fin = h[0]&0x80 != 0
	op = int(h[0] & 0x0F)
	masked := h[1]&0x80 != 0
	n := int64(h[1] & 0x7F)
	switch n {
	case 126:
		var b [2]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return
		}
		n = int64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return
		}
		n = int64(binary.BigEndian.Uint64(b[:]))
	}
	if n > c.MaxMessage || n < 0 {
		err = errors.New("websocket: frame too large")
		return
	}
	var mask [4]byte
	if masked {
		if _, err = io.ReadFull(c.br, mask[:]); err != nil {
			return
		}
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return
}

func (c *Conn) writeFrame(op int, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	select {
	case <-c.closed:
		return ErrClosed
	default:
	}
	hdr := make([]byte, 0, 14)
	hdr = append(hdr, 0x80|byte(op))
	maskBit := byte(0)
	if c.isClient {
		maskBit = 0x80
	}
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, maskBit|byte(n))
	case n <= 0xFFFF:
		hdr = append(hdr, maskBit|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, maskBit|127)
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(n))
		hdr = append(hdr, b[:]...)
	}
	out := payload
	if c.isClient {
		var mask [4]byte
		rand.Read(mask[:])
		hdr = append(hdr, mask[:]...)
		out = make([]byte, n)
		for i := range payload {
			out[i] = payload[i] ^ mask[i%4]
		}
	}
	c.conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	if _, err := c.conn.Write(append(hdr, out...)); err != nil {
		return err
	}
	return nil
}

func (c *Conn) WriteText(b []byte) error   { return c.writeFrame(OpText, b) }
func (c *Conn) WriteBinary(b []byte) error { return c.writeFrame(OpBinary, b) }
func (c *Conn) Ping() error                { return c.writeFrame(OpPing, nil) }

// SetReadDeadline sets the deadline for the next read.
func (c *Conn) SetReadDeadline(t time.Time) error { return c.conn.SetReadDeadline(t) }

// RemoteAddr returns the peer address.
func (c *Conn) RemoteAddr() net.Addr { return c.conn.RemoteAddr() }

// Done is closed when the connection is closed.
func (c *Conn) Done() <-chan struct{} { return c.closed }

// Close sends a close frame (best effort) and closes the socket.
func (c *Conn) Close() error {
	c.closeOnce.Do(func() {
		c.wmu.Lock()
		c.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
		hdr := []byte{0x80 | OpClose, 0}
		if c.isClient {
			hdr = []byte{0x80 | OpClose, 0x80, 0, 0, 0, 0}
		}
		c.conn.Write(hdr)
		close(c.closed)
		c.wmu.Unlock()
		c.conn.Close()
	})
	return nil
}

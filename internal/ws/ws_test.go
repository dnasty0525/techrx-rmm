package ws

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			op, msg, err := c.ReadMessage()
			if err != nil {
				return
			}
			if op == OpText {
				c.WriteText(msg)
			} else {
				c.WriteBinary(msg)
			}
		}
	}))
	defer srv.Close()
	c, err := Dial("ws"+strings.TrimPrefix(srv.URL, "http"), DialOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, size := range []int{0, 5, 125, 126, 65535, 65536, 1 << 20} {
		payload := bytes.Repeat([]byte{byte(size)}, size)
		if err := c.WriteBinary(payload); err != nil {
			t.Fatal(err)
		}
		op, got, err := c.ReadMessage()
		if err != nil || op != OpBinary || !bytes.Equal(got, payload) {
			t.Fatalf("size %d: op=%d err=%v equal=%v", size, op, err, bytes.Equal(got, payload))
		}
	}
	c.WriteText([]byte("héllo"))
	if op, got, _ := c.ReadMessage(); op != OpText || string(got) != "héllo" {
		t.Fatalf("text echo failed: %q", got)
	}
}

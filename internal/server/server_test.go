package server

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/store"
)

func TestPasswordHash(t *testing.T) {
	h, err := hashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !checkPassword(h, "correct horse battery") || checkPassword(h, "wrong password") {
		t.Fatal("password verification broken")
	}
	if checkPassword("garbage", "x") {
		t.Fatal("malformed hash accepted")
	}
}

func TestStripeSignature(t *testing.T) {
	secret, body := "whsec_test", []byte(`{"type":"invoice.paid"}`)
	now := time.Now()
	ts := strconv.FormatInt(now.Unix(), 10)
	sig := hmacSHA256Hex([]byte(secret), []byte(ts+"."+string(body)))
	if !verifyStripeSig(secret, fmt.Sprintf("t=%s,v1=%s", ts, sig), body, now) {
		t.Fatal("valid signature rejected")
	}
	if verifyStripeSig(secret, fmt.Sprintf("t=%s,v1=%s", ts, sig), []byte("tampered"), now) {
		t.Fatal("tampered body accepted")
	}
	if verifyStripeSig(secret, fmt.Sprintf("t=%s,v1=%s", ts, sig), body, now.Add(10*time.Minute)) {
		t.Fatal("replayed signature accepted")
	}
}

func TestUptimePercent(t *testing.T) {
	st := &store.State{Devices: map[int64]*store.Device{1: {ID: 1, FirstSeen: 0}}}
	// online 0-100, offline 100-150, online 150-200 => 150/200 = 75%
	st.UptimeEvents = []store.UptimeEvent{{DeviceID: 1, TS: 0, Online: true}, {DeviceID: 1, TS: 100, Online: false}, {DeviceID: 1, TS: 150, Online: true}}
	if got := uptimePercent(st, 1, 0, 200); got < 74.9 || got > 75.1 {
		t.Fatalf("uptime = %v, want 75", got)
	}
}

func TestAutoApprove(t *testing.T) {
	cases := []struct {
		mode string
		p    store.PatchRecord
		want bool
	}{
		{"security", store.PatchRecord{Severity: "Critical"}, true},
		{"security", store.PatchRecord{Category: "security"}, true},
		{"security", store.PatchRecord{Category: "Feature Packs"}, false},
		{"critical", store.PatchRecord{Severity: "Important"}, false},
		{"none", store.PatchRecord{Severity: "Critical"}, false},
		{"all", store.PatchRecord{}, true},
	}
	for _, c := range cases {
		if got := autoApproves(c.mode, &c.p); got != c.want {
			t.Errorf("autoApproves(%s,%+v) = %v", c.mode, c.p, got)
		}
	}
}

func TestPlanLines(t *testing.T) {
	p := &store.Plan{Name: "P", BaseMonthly: 100, PerWorkstation: 10, PerServer: 50, HourlyRate: 100, IncludedHours: 2}
	total := 0.0
	for _, l := range planLines(p, 5, 1, 3.5) {
		total += l.Amount
	}
	// 100 + 50 + 50 + 1.5h*100
	if total != 350 {
		t.Fatalf("total = %v, want 350", total)
	}
}

package integrations

import "testing"

func TestWebhookParse(t *testing.T) {
	w := webhook{key: "x", category: "backup"}
	a, err := w.ParseWebhook([]byte(`[{"host":"PC-1","result":"Failed","description":"job failed"},{"device":"pc-2","level":"success"}]`))
	if err != nil || len(a) != 2 {
		t.Fatal(err, a)
	}
	if a[0].Status != Critical || a[0].Hostname != "PC-1" || a[0].Detail != "job failed" || a[1].Status != OK {
		t.Fatalf("unexpected: %+v", a)
	}
	if _, err := w.ParseWebhook([]byte("not json")); err == nil {
		t.Fatal("expected error")
	}
}

func TestShortHost(t *testing.T) {
	if ShortHost(" PC-01.corp.local ") != "pc-01" {
		t.Fatal(ShortHost("PC-01.corp.local"))
	}
}

func TestRegistry(t *testing.T) {
	r := NewRegistry()
	for _, k := range []string{"bitdefender", "malwarebytes", "acronis", "veeam", "backblaze_b2", "opnsense", "webhook_backup"} {
		if _, ok := r.Get(k); !ok {
			t.Errorf("provider %s not registered", k)
		}
	}
}

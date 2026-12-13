package notify

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestWebhookNotify webhook channel: POST JSON (title/detail/time) to the target URL
func TestWebhookNotify(t *testing.T) {
	got := make(chan map[string]string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]string
		_ = json.NewDecoder(r.Body).Decode(&m)
		got <- m
		w.WriteHeader(200)
	}))
	defer srv.Close()

	w := NewWebhookNotifier(srv.URL)
	if w == nil {
		t.Fatal("non-empty URL should construct successfully")
	}
	w.Notify("Reconciliation difference alert", "chain=100 ledger=90")

	select {
	case m := <-got:
		if m["title"] != "Reconciliation difference alert" || m["detail"] != "chain=100 ledger=90" {
			t.Fatalf("webhook payload mismatch: %v", m)
		}
		if _, err := time.Parse("2006-01-02 15:04:05", m["time"]); err != nil {
			t.Fatalf("unexpected time format: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("webhook did not receive the notification")
	}
}

// TestBuildEmptyWebhook empty webhook: Build returns only the log channel and does not panic
func TestBuildEmptyWebhook(t *testing.T) {
	n := Build("")
	n.Notify("title", "content") // log only; passes as long as it does not crash
}

// TestNewWebhookNotifierEmptyURL empty URL returns nil (callers skip it automatically via Multi)
func TestNewWebhookNotifierEmptyURL(t *testing.T) {
	if NewWebhookNotifier("") != nil {
		t.Fatal("empty URL should return nil")
	}
}

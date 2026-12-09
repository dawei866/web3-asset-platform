package notify

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestWebhookNotify webhook 通道：POST JSON（title/detail/time）到目标地址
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
		t.Fatal("URL 非空应构造成功")
	}
	w.Notify("对账差异告警", "链=100 账=90")

	select {
	case m := <-got:
		if m["title"] != "对账差异告警" || m["detail"] != "链=100 账=90" {
			t.Fatalf("webhook 内容不符: %v", m)
		}
		if _, err := time.Parse("2006-01-02 15:04:05", m["time"]); err != nil {
			t.Fatalf("时间格式不符: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("webhook 未收到通知")
	}
}

// TestBuildEmptyWebhook webhook 为空：Build 仅返回日志通道，不 panic
func TestBuildEmptyWebhook(t *testing.T) {
	n := Build("")
	n.Notify("标题", "内容") // 仅日志，无崩溃即通过
}

// TestNewWebhookNotifierEmptyURL URL 为空返回 nil（调用方用 Multi 自动跳过）
func TestNewWebhookNotifierEmptyURL(t *testing.T) {
	if NewWebhookNotifier("") != nil {
		t.Fatal("空 URL 应返回 nil")
	}
}

// Package notify 告警通知：业务告警外发底座（可观测需求）。
// 默认仅进程日志；配置 webhook_url 后差异/回滚/超时等告警自动 POST JSON 到指定渠道。
package notify

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"time"
)

// Notifier 告警通知接口（可扩展邮件/IM等实现）
type Notifier interface {
	Notify(title, detail string)
}

// Multi 多通道聚合通知
type Multi []Notifier

func (m Multi) Notify(title, detail string) {
	for _, n := range m {
		n.Notify(title, detail)
	}
}

// LoggerNotifier 默认实现：仅进程日志
type LoggerNotifier struct{}

func (LoggerNotifier) Notify(title, detail string) {
	log.Printf("[notify] %s: %s", title, detail)
}

// WebhookNotifier HTTP POST JSON 通知（飞书/钉钉/自建网关均可）
type WebhookNotifier struct {
	URL    string
	Client *http.Client
}

// NewWebhookNotifier 构造（url 为空返回 nil，调用方用 Multi 自动跳过）
func NewWebhookNotifier(url string) *WebhookNotifier {
	if url == "" {
		return nil
	}
	return &WebhookNotifier{URL: url, Client: &http.Client{Timeout: 5 * time.Second}}
}

func (w *WebhookNotifier) Notify(title, detail string) {
	body, _ := json.Marshal(map[string]string{
		"title": title,
		"detail": detail,
		"time":   time.Now().Format("2006-01-02 15:04:05"),
	})
	resp, err := w.Client.Post(w.URL, "application/json", bytes.NewReader(body))
	if err != nil {
		log.Printf("[notify][webhook] 发送失败: %v", err)
		return
	}
	_ = resp.Body.Close()
}

// Build 组装通知链：日志 + 可选 webhook
func Build(webhookURL string) Notifier {
	m := Multi{LoggerNotifier{}}
	if w := NewWebhookNotifier(webhookURL); w != nil {
		m = append(m, w)
	}
	return m
}

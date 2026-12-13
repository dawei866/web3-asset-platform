// Package notify provides alert notifications: the base for sending business alerts (observability requirement).
// By default only process logs are used; once webhook_url is configured, alerts such as
// differences/rollbacks/timeouts are automatically POSTed as JSON to the configured channel.
package notify

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"time"
)

// Notifier is the alert notification interface (extensible to email/IM implementations).
type Notifier interface {
	Notify(title, detail string)
}

// Multi aggregates notifications across multiple channels.
type Multi []Notifier

func (m Multi) Notify(title, detail string) {
	for _, n := range m {
		n.Notify(title, detail)
	}
}

// LoggerNotifier is the default implementation: process log only.
type LoggerNotifier struct{}

func (LoggerNotifier) Notify(title, detail string) {
	log.Printf("[notify] %s: %s", title, detail)
}

// WebhookNotifier sends notifications via HTTP POST JSON (works with Feishu/DingTalk/self-hosted gateways).
type WebhookNotifier struct {
	URL    string
	Client *http.Client
}

// NewWebhookNotifier constructs a notifier (returns nil when url is empty; Multi skips nil entries automatically).
func NewWebhookNotifier(url string) *WebhookNotifier {
	if url == "" {
		return nil
	}
	return &WebhookNotifier{URL: url, Client: &http.Client{Timeout: 5 * time.Second}}
}

func (w *WebhookNotifier) Notify(title, detail string) {
	body, _ := json.Marshal(map[string]string{
		"title":  title,
		"detail": detail,
		"time":   time.Now().Format("2006-01-02 15:04:05"),
	})
	resp, err := w.Client.Post(w.URL, "application/json", bytes.NewReader(body))
	if err != nil {
		log.Printf("[notify][webhook] send failed: %v", err)
		return
	}
	_ = resp.Body.Close()
}

// Build assembles the notification chain: log + optional webhook.
func Build(webhookURL string) Notifier {
	m := Multi{LoggerNotifier{}}
	if w := NewWebhookNotifier(webhookURL); w != nil {
		m = append(m, w)
	}
	return m
}

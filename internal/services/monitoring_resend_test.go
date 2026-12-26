package services

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cogitor-iot-platform/internal/config"
	"cogitor-iot-platform/internal/models"
)

const alertTestKey = "re_test_0123456789abcdef0123456789"

func alertEmailChannel(t *testing.T, p *Platform) monitorStoredChannel {
	t.Helper()
	c, err := p.SaveMonitorChannel(1, 0, models.NotificationChannelInput{NotificationChannel: models.NotificationChannel{
		Name: "Operations mail", Kind: "email", Destination: "oncall@example.com", Enabled: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if c.HasSecret || c.Kind != "email" {
		t.Fatalf("email channel: %+v", c)
	}
	return alertStoredChannel(t, p, c.ID)
}

func alertStoredChannel(t *testing.T, p *Platform, id int64) monitorStoredChannel {
	t.Helper()
	c, err := scanMonitorChannel(p.DB.QueryRow(`SELECT `+monitorChannelColumns+` FROM monitoring_channels WHERE id=?`, id))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func alertResendCfg() config.EmailConfig {
	return config.EmailConfig{Mode: "resend", ResendAPIKey: alertTestKey, ResendFrom: "Cogitor IoT <alerts@example.com>"}
}

// An email channel names only a recipient: the key, the sender and the transport
// all come from the platform mail configuration.
func TestMonitorEmailChannelValidation(t *testing.T) {
	p, _, _ := alertFixture(t)
	alertEmailChannel(t, p)
	for _, input := range []models.NotificationChannelInput{
		{NotificationChannel: models.NotificationChannel{Name: "Mail", Kind: "resend", Destination: "oncall@example.com"}},
		{NotificationChannel: models.NotificationChannel{Name: "Mail", Kind: "resend", Destination: "oncall@example.com"}, Secret: alertTestKey},
		{NotificationChannel: models.NotificationChannel{Name: "Mail", Kind: "email", Destination: "oncall@example.com"}, Secret: alertTestKey},
		{NotificationChannel: models.NotificationChannel{Name: "Mail", Kind: "email", Destination: "a@example.com, b@example.com"}},
		{NotificationChannel: models.NotificationChannel{Name: "Mail", Kind: "email", Destination: "oncall@example.com\r\nX: y"}},
	} {
		if _, err := p.SaveMonitorChannel(1, 0, input); !errors.Is(err, ErrMonitorInvalid) {
			t.Fatalf("bad channel accepted: %+v, %v", input, err)
		}
	}
	// Switching the confirmed channel to Telegram needs a bot token; switching it
	// back clears the stored secret.
	tg, err := p.SaveMonitorChannel(1, 1, models.NotificationChannelInput{
		NotificationChannel: models.NotificationChannel{Name: "Operations mail", Kind: "telegram", Destination: "-123", Enabled: true}, Secret: "123456789:AA_fake_token_for_tests_only_xx"})
	if err != nil || !tg.HasSecret {
		t.Fatalf("switch to telegram: %v %+v", err, tg)
	}
	if _, err := p.SaveMonitorChannel(1, 1, models.NotificationChannelInput{NotificationChannel: models.NotificationChannel{Name: "Operations mail", Kind: "telegram", Destination: "-123", Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	mail, err := p.SaveMonitorChannel(1, 1, models.NotificationChannelInput{NotificationChannel: models.NotificationChannel{Name: "Operations mail", Kind: "email", Destination: "oncall@example.com", Enabled: true}})
	if err != nil || mail.HasSecret {
		t.Fatalf("switch to email: %v %+v", err, mail)
	}
	if got := alertStoredChannel(t, p, 1); got.ciphertext != "" {
		t.Fatal("kind switch kept the Telegram token")
	}
}

// The Resend transport is used because EMAIL_MODE=resend is configured, not
// because the channel says so. Alerts carry the outbox row as idempotency key;
// the explicit test action carries none so it always delivers.
func TestMonitorEmailAlertFollowsResendConfig(t *testing.T) {
	const subject, text = "[Cogitor IoT] firing: Temperature", "Temperature\nState: firing\n\ntoo hot\n"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" ||
			r.Header.Get("Authorization") != "Bearer "+alertTestKey || r.Header.Get("User-Agent") == "" {
			t.Error("invalid request headers")
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		to, _ := payload["to"].([]any)
		if payload["from"] != "Cogitor IoT <alerts@example.com>" || len(to) != 1 || to[0] != "oncall@example.com" {
			t.Errorf("payload: %+v", payload)
		}
		if html, _ := payload["html"].(string); html == "" {
			t.Error("html part missing")
		}
		switch payload["subject"] {
		case subject:
			if payload["text"] != text {
				t.Errorf("text: %v", payload["text"])
			}
			if got := r.Header.Get("Idempotency-Key"); got != "cogitor-monitoring-7" {
				t.Errorf("outbox alert idempotency key = %q", got)
			}
		case "[Cogitor IoT] test: Notification channel test":
			if got := r.Header.Get("Idempotency-Key"); got != "" {
				t.Errorf("test alert carried idempotency key %q", got)
			}
		default:
			t.Errorf("unexpected subject %v", payload["subject"])
		}
		_, _ = io.WriteString(w, `{"id":"0f5a4c17-9d19-4bdb-9a6f-1c46a2b8b1c2"}`)
	}))
	defer server.Close()
	p, _, _ := alertFixture(t)
	p.Cfg.Email = alertResendCfg()
	local, _ := url.Parse(server.URL)
	p.alertTransport = alertRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "api.resend.com" || r.URL.Path != "/emails" {
			t.Fatal("non-fixed Resend endpoint")
		}
		clone := r.Clone(r.Context())
		u := *r.URL
		clone.URL = &u
		clone.URL.Scheme = local.Scheme
		clone.URL.Host = local.Host
		return server.Client().Transport.RoundTrip(clone)
	})
	c := alertEmailChannel(t, p)

	err := p.sendMonitorNotification(context.Background(), c, "Temperature", "firing", "too hot", "cogitor-monitoring-7")
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d", requests.Load())
	}
	if err := p.sendMonitorNotification(context.Background(), c, "Notification channel test", "test", "message", ""); err != nil {
		t.Fatal(err)
	}

	// A delivery that cannot be sent never discloses the recipient or the key.
	p.Cfg.Email.ResendAPIKey = "bad key"
	err = p.sendMonitorNotification(context.Background(), c, "Temperature", "firing", "too hot", "cogitor-monitoring-7")
	var safe *monitorSendError
	if !errors.As(err, &safe) || !safe.permanent || safe.message != "invalid Resend configuration" || strings.Contains(err.Error(), alertTestKey) {
		t.Fatalf("error=%+v", err)
	}
	if requests.Load() != 2 {
		t.Fatalf("malformed configuration reached the network: %d", requests.Load())
	}
}

func TestMonitorEmailAlertResendErrorMapping(t *testing.T) {
	const recipient = "oncall@example.com"
	for _, tc := range []struct {
		name              string
		status            int
		body              string
		retry             string
		wantOK, permanent bool
		delay             time.Duration
		reason            string
	}{
		{"ok", 200, `{"id":"0f5a4c17-9d19-4bdb-9a6f-1c46a2b8b1c2"}`, "", true, false, 0, ""},
		{"missing-key", 401, `{"name":"missing_api_key","message":"` + alertTestKey + `"}`, "", false, true, 0, "Resend API key was not accepted"},
		{"restricted", 403, `{"name":"restricted_api_key"}`, "", false, true, 0, "Resend API key may not send email"},
		{"unverified-sender", 422, `{"name":"validation_error"}`, "", false, true, 0, "Resend rejected the sender or the message"},
		{"rate-limit", 429, `{"name":"rate_limit_exceeded"}`, "30", false, false, 30 * time.Second, "Resend rate limit exceeded"},
		{"quota", 403, `{"name":"daily_quota_exceeded"}`, "", false, true, 0, "Resend daily quota exceeded"},
		{"http-error", 503, `{"name":"application_error"}`, "90000", false, false, 24 * time.Hour, "Resend did not accept the notification"},
		{"unknown-name", 500, `{"name":"` + alertTestKey + `"}`, "", false, false, 0, "Resend notification rejected"},
		{"bad-json", 500, `not json`, "", false, false, 0, "Resend notification rejected"},
		{"oversized", 500, `{"name":"application_error","padding":"` + strings.Repeat("x", 70*1024) + `"}`, "", false, false, 0, "Resend notification rejected"},
		{"redirect", 308, `{"id":"0f5a4c17-9d19-4bdb-9a6f-1c46a2b8b1c2"}`, "", false, false, 0, "Resend notification rejected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _, _ := alertFixture(t)
			p.Cfg.Email = alertResendCfg()
			c := alertEmailChannel(t, p)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if got := r.Header.Get("Idempotency-Key"); got != "cogitor-monitoring-7" {
					t.Errorf("idempotency key = %q", got)
				}
				w.Header().Set("Retry-After", tc.retry)
				w.Header().Set("Location", "https://never-follow.invalid/leak")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			local, _ := url.Parse(server.URL)
			p.alertTransport = alertRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				clone := r.Clone(r.Context())
				u := *r.URL
				clone.URL = &u
				clone.URL.Scheme = local.Scheme
				clone.URL.Host = local.Host
				return server.Client().Transport.RoundTrip(clone)
			})
			err := p.sendMonitorNotification(context.Background(), c, "Temperature alert", "firing", "too hot", "cogitor-monitoring-7")
			if tc.wantOK {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				var safe *monitorSendError
				if !errors.As(err, &safe) || safe.permanent != tc.permanent || safe.retryAfter != tc.delay || safe.message != tc.reason {
					t.Fatalf("error=%+v", err)
				}
				if strings.Contains(err.Error(), alertTestKey) || strings.Contains(err.Error(), recipient) {
					t.Fatal("key or recipient leaked into the delivery history")
				}
			}
			if requests.Load() != 1 {
				t.Fatal("redirect followed or unexpected request")
			}
		})
	}
}

// Log mode and an unfinished Resend setup must never report an alert as sent,
// and must not touch the network.
func TestMonitorEmailAlertWithoutTransportFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  config.EmailConfig
	}{
		{"log mode", config.EmailConfig{Mode: "log", ResendAPIKey: alertTestKey, ResendFrom: "alerts@example.com"}},
		{"resend without key", config.EmailConfig{Mode: "resend", ResendFrom: "alerts@example.com"}},
		{"resend without from", config.EmailConfig{Mode: "resend", ResendAPIKey: alertTestKey}},
		{"smtp without port", config.EmailConfig{Mode: "smtp", SMTPHost: "127.0.0.1", SMTPFrom: "alerts@example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _, _ := alertFixture(t)
			p.Cfg.Email = tc.cfg
			c := alertEmailChannel(t, p)
			p.alertTransport = alertRoundTripFunc(func(*http.Request) (*http.Response, error) {
				t.Fatal("request issued")
				return nil, nil
			})
			err := p.sendMonitorNotification(context.Background(), c, "Temperature alert", "firing", "too hot", "cogitor-monitoring-7")
			var safe *monitorSendError
			if !errors.As(err, &safe) || safe.permanent {
				t.Fatalf("error=%+v", err)
			}
		})
	}
}

func TestMonitorEmailAlertResendCancellation(t *testing.T) {
	p, _, _ := alertFixture(t)
	p.Cfg.Email = alertResendCfg()
	c := alertEmailChannel(t, p)
	ctx, cancel := context.WithCancel(context.Background())
	entered := make(chan struct{})
	p.alertTransport = alertRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	done := make(chan error, 1)
	go func() {
		done <- p.sendMonitorNotification(ctx, c, "Temperature", "firing", "too hot", "")
	}()
	<-entered
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancel succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("HTTP ignored cancel")
	}
}

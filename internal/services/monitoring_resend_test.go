package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cogitor-iot-platform/internal/models"
)

const alertTestKey = "re_test_0123456789abcdef0123456789"

func alertResendChannel(t *testing.T, p *Platform) *models.NotificationChannel {
	t.Helper()
	c, err := p.SaveMonitorChannel(1, 0, models.NotificationChannelInput{
		NotificationChannel: models.NotificationChannel{
			Name: "Operations mail", Kind: "resend", Destination: "oncall@example.com",
			Sender: "Cogitor IoT <alerts@example.com>", Enabled: true,
		}, Secret: alertTestKey})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func alertStoredChannel(t *testing.T, p *Platform, id int64) monitorStoredChannel {
	t.Helper()
	c, err := scanMonitorChannel(p.DB.QueryRow(`SELECT `+monitorChannelColumns+` FROM monitoring_channels WHERE id=?`, id))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMonitorResendChannelValidationAndSecretStorage(t *testing.T) {
	p, _, _ := alertFixture(t)
	c := alertResendChannel(t, p)
	if !c.HasSecret || c.Sender != "Cogitor IoT <alerts@example.com>" {
		t.Fatalf("channel: %+v", c)
	}
	stored := alertStoredChannel(t, p, c.ID)
	if !strings.HasPrefix(stored.ciphertext, "v1:") || strings.Contains(stored.ciphertext, alertTestKey) {
		t.Fatal("API key not encrypted")
	}
	// The key shares the envelope that predates Resend, so decryption must not
	// reject it for not looking like a Telegram token.
	if plain, err := p.decryptMonitorSecret(stored); err != nil || plain != alertTestKey {
		t.Fatalf("decrypt: %v", err)
	}
	raw, _ := json.Marshal(c)
	if strings.Contains(string(raw), alertTestKey) || strings.Contains(string(raw), "ciphertext") || strings.Contains(string(raw), `"secret"`) {
		t.Fatalf("secret exposed: %s", raw)
	}
	if _, err := p.SaveMonitorChannel(1, c.ID, models.NotificationChannelInput{NotificationChannel: *c}); err != nil {
		t.Fatal(err)
	}
	if after := alertStoredChannel(t, p, c.ID); after.ciphertext != stored.ciphertext {
		t.Fatal("blank secret rotated the API key")
	}
	// Changing the kind drops both the sender and the stored key.
	moved := *c
	moved.Kind = "email"
	saved, err := p.SaveMonitorChannel(1, c.ID, models.NotificationChannelInput{NotificationChannel: moved})
	if err != nil || saved.Sender != "" {
		t.Fatalf("kind switch: %v %+v", err, saved)
	}
	if after := alertStoredChannel(t, p, c.ID); after.ciphertext != "" {
		t.Fatal("kind switch kept the API key")
	}
	// Switching back needs a fresh key instead of reviving dead ciphertext.
	if _, err := p.SaveMonitorChannel(1, c.ID, models.NotificationChannelInput{NotificationChannel: *c}); !errors.Is(err, ErrMonitorInvalid) {
		t.Fatalf("resend without a key: %v", err)
	}

	for _, input := range []models.NotificationChannelInput{
		{NotificationChannel: models.NotificationChannel{Name: "Ops", Kind: "resend", Destination: "oncall@example.com"}},
		{NotificationChannel: models.NotificationChannel{Name: "Ops", Kind: "resend", Destination: "oncall@example.com", Sender: "not-an-address"}},
		{NotificationChannel: models.NotificationChannel{Name: "Ops", Kind: "resend", Destination: "oncall@example.com", Sender: "a@example.com, b@example.com"}},
		{NotificationChannel: models.NotificationChannel{Name: "Ops", Kind: "resend", Destination: "oncall@example.com", Sender: "a@example.com\r\nBcc: b@example.com"}},
		{NotificationChannel: models.NotificationChannel{Name: "Ops", Kind: "resend", Destination: "a@example.com, b@example.com", Sender: "c@example.com"}},
		{NotificationChannel: models.NotificationChannel{Name: "Ops", Kind: "resend", Destination: "oncall@example.com\r\nX: y", Sender: "c@example.com"}},
		{NotificationChannel: models.NotificationChannel{Name: "Ops", Kind: "resend", Destination: "oncall@example.com", Sender: "c@example.com"}, Secret: "short"},
		{NotificationChannel: models.NotificationChannel{Name: "Ops", Kind: "resend", Destination: "oncall@example.com", Sender: "c@example.com"}, Secret: "re key with spaces"},
		{NotificationChannel: models.NotificationChannel{Name: "Ops", Kind: "resend", Destination: "oncall@example.com", Sender: "c@example.com"}, Secret: alertTestKey + "!!!"},
	} {
		if _, err := p.SaveMonitorChannel(1, 0, input); !errors.Is(err, ErrMonitorInvalid) {
			t.Fatalf("bad Resend channel accepted: %+v, %v", input, err)
		}
	}
	// A missing encryption key cannot be worked around by storing a Resend key.
	key := p.Cfg.Auth.JWTSecret
	p.Cfg.Auth.JWTSecret = ""
	if _, err := p.SaveMonitorChannel(1, 0, models.NotificationChannelInput{
		NotificationChannel: models.NotificationChannel{Name: "Ops", Kind: "resend", Destination: "a@example.com", Sender: "b@example.com"},
		Secret:              alertTestKey}); !errors.Is(err, ErrMonitorInvalid) {
		t.Fatalf("resend without a cipher key: %v", err)
	}
	p.Cfg.Auth.JWTSecret = key
}

func TestMonitorResendSecretUnavailableIsPermanent(t *testing.T) {
	p, _, _ := alertFixture(t)
	c := alertResendChannel(t, p)
	stored := alertStoredChannel(t, p, c.ID)
	stored.ciphertext = ""
	stored.HasSecret = true
	// An undecryptable secret must fail closed, without any network attempt.
	err := p.sendMonitorNotification(context.Background(), stored, "Temperature alert", "firing", "too hot", "cogitor-monitoring-1")
	var safe *monitorSendError
	if !errors.As(err, &safe) || !safe.permanent || strings.Contains(err.Error(), alertTestKey) {
		t.Fatalf("error=%+v", err)
	}
}

func TestMonitorResendLocalHTTPTransport(t *testing.T) {
	const sender, recipient = "Cogitor IoT <alerts@example.com>", "oncall@example.com"
	subject, text, htmlBody := "[Cogitor IoT] firing: Temperature", "Temperature\nState: firing\n\n", "<p>alert</p>"
	for _, tc := range []struct {
		name              string
		status            int
		body              string
		retry             string
		dedupe            string
		wantOK, permanent bool
		delay             time.Duration
		reason            string
	}{
		{"ok", 200, `{"id":"0f5a4c17-9d19-4bdb-9a6f-1c46a2b8b1c2"}`, "", "cogitor-monitoring-7", true, false, 0, ""},
		{"missing-key", 401, `{"name":"missing_api_key","message":"` + alertTestKey + `"}`, "", "", false, true, 0, "Resend API key was not accepted"},
		{"restricted", 403, `{"name":"restricted_api_key"}`, "", "cogitor-monitoring-8", false, true, 0, "Resend API key may not send email"},
		{"unverified-sender", 422, `{"name":"validation_error"}`, "", "", false, true, 0, "Resend rejected the sender or the message"},
		{"rate-limit", 429, `{"name":"rate_limit_exceeded"}`, "30", "cogitor-monitoring-9", false, false, 30 * time.Second, "Resend rate limit exceeded"},
		{"quota", 403, `{"name":"daily_quota_exceeded"}`, "", "", false, true, 0, "Resend daily quota exceeded"},
		{"http-error", 503, `{"name":"application_error"}`, "90000", "", false, false, 24 * time.Hour, "Resend did not accept the notification"},
		{"unknown-name", 500, `{"name":"` + alertTestKey + `"}`, "", "", false, false, 0, "Resend notification rejected"},
		{"bad-json", 500, `not json`, "", "", false, false, 0, "Resend notification rejected"},
		{"oversized", 500, `{"name":"application_error","padding":"` + strings.Repeat("x", 70*1024) + `"}`, "", "", false, false, 0, "Resend notification rejected"},
		{"redirect", 308, `{"id":"0f5a4c17-9d19-4bdb-9a6f-1c46a2b8b1c2"}`, "", "", false, false, 0, "Resend notification rejected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
				if payload["from"] != sender || len(to) != 1 || to[0] != recipient ||
					payload["subject"] != subject || payload["text"] != text || payload["html"] != htmlBody {
					t.Errorf("payload: %+v", payload)
				}
				w.Header().Set("Retry-After", tc.retry)
				w.Header().Set("Location", "https://never-follow.invalid/leak")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			local, _ := url.Parse(server.URL)
			transport := alertRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Scheme != "https" || r.URL.Host != "api.resend.com" || r.URL.Path != "/emails" {
					t.Fatal("non-fixed Resend endpoint")
				}
				if got := r.Header.Get("Idempotency-Key"); got != tc.dedupe {
					t.Errorf("idempotency key = %q, want %q", got, tc.dedupe)
				}
				clone := r.Clone(r.Context())
				u := *r.URL
				clone.URL = &u
				clone.URL.Scheme = local.Scheme
				clone.URL.Host = local.Host
				return server.Client().Transport.RoundTrip(clone)
			})
			err := sendMonitorResend(context.Background(), transport, alertTestKey, sender, recipient, subject, text, htmlBody, tc.dedupe)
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

	// Malformed configuration fails before any request is issued.
	never := alertRoundTripFunc(func(*http.Request) (*http.Response, error) { t.Fatal("request issued"); return nil, nil })
	badKey := sendMonitorResend(context.Background(), never, "bad key", sender, recipient, subject, text, htmlBody, "")
	if !errors.As(badKey, new(*monitorSendError)) || !badKey.(*monitorSendError).permanent {
		t.Fatalf("invalid API key accepted: %v", badKey)
	}
	injected := sendMonitorResend(context.Background(), never, alertTestKey, "a@example.com\r\nX: y", recipient, subject, text, htmlBody, "")
	if !errors.As(injected, new(*monitorSendError)) || !injected.(*monitorSendError).permanent {
		t.Fatalf("address injection accepted: %v", injected)
	}
	transport := alertRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("URL %s headers %v", r.URL, r.Header)
	})
	if err := sendMonitorResend(context.Background(), transport, alertTestKey, sender, recipient, subject, text, htmlBody, "cogitor-monitoring-1"); err == nil || strings.Contains(err.Error(), alertTestKey) {
		t.Fatalf("API key leaked: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	entered := make(chan struct{})
	transport = alertRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	done := make(chan error, 1)
	go func() {
		done <- sendMonitorResend(ctx, transport, alertTestKey, sender, recipient, subject, text, htmlBody, "")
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

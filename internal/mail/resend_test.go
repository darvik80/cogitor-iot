package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"

	"cogitor-iot-platform/internal/config"
)

const resendTestKey = "re_test_0123456789abcdef0123456789"

// recordingTransport answers with canned responses and keeps the last request.
type recordingTransport struct {
	status  int
	body    string
	bodyOut []byte
	request *http.Request
	calls   int
}

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.calls++
	r.request = req.Clone(req.Context())
	r.bodyOut, _ = io.ReadAll(req.Body)
	status := r.status
	if status == 0 {
		status = http.StatusCreated
	}
	resp := &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(r.body))}
	if resp.StatusCode >= 400 {
		resp.Header.Set("Retry-After", "30")
	}
	return resp, nil
}

func resendSender(mode, key, from string, transport http.RoundTripper) (*Sender, *bytes.Buffer) {
	logs := &bytes.Buffer{}
	return &Sender{
		Cfg: config.Config{Email: config.EmailConfig{
			Mode: mode, ResendAPIKey: key, ResendFrom: from,
			SMTPHost: "smtp.ignored.example", SMTPPort: 587, SMTPFrom: "smtp@ignored.example",
		}, Platform: config.PlatformConfig{PublicBaseURL: "https://iot.example"}},
		Log:       slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Transport: transport,
	}, logs
}

func decodeResendBody(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("json body: %v: %s", err, raw)
	}
	return payload
}

// Account mail must follow the configured transport: an invitation carries the
// same button and fallback link through Resend as it does through SMTP.
func TestSenderInvitationAndVerificationUseResend(t *testing.T) {
	const link = "https://iot.example/invite/AbC123"
	cases := []struct {
		name    string
		to      string
		subject string
		send    func(*Sender) error
	}{
		{"invitation", "new@example.com", "Invitation to join Main", func(s *Sender) error {
			return s.SendInvitation("new@example.com", "Main", "viewer", link)
		}},
		{"verification", "new@example.com", "Confirm your Cogitor IoT account", func(s *Sender) error {
			return s.SendVerification("new@example.com", "alice", link)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			transport := &recordingTransport{}
			s, _ := resendSender("resend", resendTestKey, "Cogitor IoT <alerts@iot.example>", transport)
			if err := c.send(s); err != nil {
				t.Fatal(err)
			}
			if transport.calls != 1 {
				t.Fatalf("calls = %d", transport.calls)
			}
			if transport.request.Method != http.MethodPost || transport.request.URL.String() != "https://api.resend.com/emails" {
				t.Fatalf("request = %s %s", transport.request.Method, transport.request.URL)
			}
			if got := transport.request.Header.Get("Authorization"); got != "Bearer "+resendTestKey {
				t.Fatalf("authorization = %q", got)
			}
			if transport.request.Header.Get("User-Agent") == "" {
				t.Fatal("Resend rejects a request without User-Agent")
			}
			if transport.request.Header.Get("Idempotency-Key") != "" {
				t.Fatal("account mail must stay resendable")
			}
			payload := decodeResendBody(t, transport.bodyOut)
			if payload["from"] != "Cogitor IoT <alerts@iot.example>" {
				t.Fatalf("from = %v", payload["from"])
			}
			if payload["subject"] != c.subject {
				t.Fatalf("subject = %v", payload["subject"])
			}
			if to, ok := payload["to"].([]any); !ok || len(to) != 1 || to[0] != c.to {
				t.Fatalf("to = %v", payload["to"])
			}
			text, _ := payload["text"].(string)
			html, _ := payload["html"].(string)
			if !strings.Contains(text, link) || !strings.Contains(html, link) {
				t.Fatalf("link missing: text=%q html=%q", text, html)
			}
			if html == "" {
				t.Fatal("html part must be sent too")
			}
			if c.name == "invitation" && !strings.Contains(html, "Accept invitation") {
				t.Fatalf("invitation button missing from html: %q", html)
			}
			if strings.Contains(string(transport.bodyOut), resendTestKey) {
				t.Fatal("API key travelled in the body")
			}
		})
	}
}

// Alert mail follows the same transport switch as account mail: EMAIL_MODE=resend
// posts the alert to the API, carrying the outbox row's idempotency key, while the
// explicit test action (no key) must deliver every time.
func TestSendAlertUsesResendAndIdempotency(t *testing.T) {
	transport := &recordingTransport{}
	s, _ := resendSender("resend", resendTestKey, "Cogitor IoT <alerts@iot.example>", transport)
	if err := s.SendAlert(context.Background(), "oncall@iot.example", "Temperature", "firing", "too hot", "cogitor-monitoring-7"); err != nil {
		t.Fatal(err)
	}
	if transport.calls != 1 {
		t.Fatalf("calls = %d", transport.calls)
	}
	if got := transport.request.Header.Get("Idempotency-Key"); got != "cogitor-monitoring-7" {
		t.Fatalf("idempotency = %q", got)
	}
	if got := transport.request.Header.Get("Authorization"); got != "Bearer "+resendTestKey {
		t.Fatalf("authorization = %q", got)
	}
	payload := decodeResendBody(t, transport.bodyOut)
	if payload["from"] != "Cogitor IoT <alerts@iot.example>" || payload["subject"] != "[Cogitor IoT] firing: Temperature" {
		t.Fatalf("payload = %+v", payload)
	}
	if to, ok := payload["to"].([]any); !ok || len(to) != 1 || to[0] != "oncall@iot.example" {
		t.Fatalf("to = %v", payload["to"])
	}
	if text, _ := payload["text"].(string); text != "Temperature\nState: firing\n\ntoo hot\n" {
		t.Fatalf("text = %q", text)
	}
	if html, _ := payload["html"].(string); html == "" {
		t.Fatal("html part missing")
	}

	tested := &recordingTransport{}
	s, _ = resendSender("resend", resendTestKey, "Cogitor IoT <alerts@iot.example>", tested)
	if err := s.SendAlert(context.Background(), "oncall@iot.example", "Notification channel test", "test", "message", ""); err != nil {
		t.Fatal(err)
	}
	if got := tested.request.Header.Get("Idempotency-Key"); got != "" {
		t.Fatalf("test alert carried idempotency key %q", got)
	}

	// Half-configured Resend degrades to log, and log mode must fail the alert
	// instead of reporting a delivery that never left the host.
	broken := &recordingTransport{}
	s, _ = resendSender("resend", "", "Cogitor IoT <alerts@iot.example>", broken)
	if err := s.SendAlert(context.Background(), "oncall@iot.example", "Temperature", "firing", "too hot", "cogitor-monitoring-7"); err == nil {
		t.Fatal("log mode delivered alert")
	}
	if broken.calls != 0 {
		t.Fatalf("network calls = %d", broken.calls)
	}
}

// A rejected send reports the provider's machine-readable name only, never the
// key, and the platform log stays free of the credential too.
func TestSenderResendFailureIsSafe(t *testing.T) {
	transport := &recordingTransport{status: http.StatusForbidden, body: `{"name":"restricted_api_key"}`}
	s, logs := resendSender("resend", resendTestKey, "alerts@iot.example", transport)
	err := s.SendInvitation("new@example.com", "Main", "viewer", "https://iot.example/invite/x")
	if err == nil {
		t.Fatal("rejected send reported success")
	}
	if err.Error() != "Resend API key may not send email" {
		t.Fatalf("err = %q", err)
	}
	for _, leak := range []string{resendTestKey, "smtp.ignored.example"} {
		if strings.Contains(err.Error(), leak) || strings.Contains(logs.String(), leak) {
			t.Fatalf("leaked %q in %v / %s", leak, err, logs)
		}
	}
	if !strings.Contains(logs.String(), "provider=resend") {
		t.Fatalf("failure log must name the transport: %s", logs)
	}
}

// log is an explicit kill switch, and an unfinished Resend setup must not reach
// the network or fall through to an SMTP relay the operator did not configure.
func TestSenderResendDisabledCases(t *testing.T) {
	cases := []struct{ name, mode, key, from string }{
		{"log mode", "log", resendTestKey, "alerts@iot.example"},
		{"missing key", "resend", "", "alerts@iot.example"},
		{"missing from", "resend", resendTestKey, ""},
		{"whitespace only", "RESEND", " ", "  "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			transport := &recordingTransport{}
			s, logs := resendSender(c.mode, c.key, c.from, transport)
			if err := s.SendInvitation("new@example.com", "Main", "viewer", "https://iot.example/invite/x"); err != nil {
				t.Fatal(err)
			}
			if transport.calls != 0 {
				t.Fatalf("network calls = %d", transport.calls)
			}
			if !strings.Contains(logs.String(), "email (log mode)") {
				t.Fatalf("expected log-mode output: %s", logs)
			}
		})
	}
}

// Selecting smtp must not silently use the API even when its credentials are
// present, and the failure log has to name the relay that was tried.
func TestSenderSMTPPathIgnoresResendTransport(t *testing.T) {
	transport := &recordingTransport{}
	logs := &bytes.Buffer{}
	// A listener closed again gives an instantly refused address, so the assertion
	// cannot hang on DNS or a connect timeout.
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := closed.Addr().(*net.TCPAddr)
	_ = closed.Close()
	s := &Sender{
		Cfg: config.Config{Email: config.EmailConfig{
			Mode: "smtp", ResendAPIKey: resendTestKey, ResendFrom: "alerts@iot.example",
			SMTPHost: "127.0.0.1", SMTPPort: addr.Port, SMTPFrom: "smtp@iot.example",
		}},
		Log:       slog.New(slog.NewTextHandler(logs, nil)),
		Transport: transport,
	}
	if err := s.SendInvitation("new@example.com", "Main", "viewer", "https://iot.example/invite/x"); err == nil {
		t.Fatal("refused SMTP host reported success")
	}
	if transport.calls != 0 {
		t.Fatalf("resend calls = %d", transport.calls)
	}
	if !strings.Contains(logs.String(), "host=127.0.0.1") {
		t.Fatalf("smtp failure must log the relay: %s", logs)
	}
}

func TestValidResendAPIKey(t *testing.T) {
	for _, key := range []string{"re_test_0123456789abcdef0123456789", "ABCDEFGHIJKLMNOP"} {
		if !ValidResendAPIKey(key) {
			t.Errorf("rejected %q", key)
		}
	}
	for _, key := range []string{"", "   ", "short", strings.Repeat("a", 257), "re_key with space", "re_key\n", `{"key":"x"}`} {
		if ValidResendAPIKey(key) {
			t.Errorf("accepted %q", key)
		}
	}
}

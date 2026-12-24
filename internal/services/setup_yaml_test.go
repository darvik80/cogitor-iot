package services

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cogitor-iot-platform/internal/config"
)

func TestMarshalConfigYAMLRoundTrip(t *testing.T) {
	cfg := config.Config{
		Database: config.DatabaseConfig{Driver: "sqlite", DSN: "/opt/iot-platform/lib/platform.db"},
		Auth:     config.AuthConfig{JWTSecret: "secret-value"},
		Platform: config.PlatformConfig{PublicBaseURL: "https://iot.example", BrokerHostPublic: "mqtt.example"},
		Email: config.EmailConfig{
			SMTPHost: "smtp.example",
			SMTPPort: 465,
			SMTPUser: "bot",
			SMTPPass: "pw",
			SMTPFrom: "noreply@example",
			Mode:     "smtp",
		},
		MQTT: config.MQTTConfig{Addr: ":1883", WSAddr: ":8083"},
	}
	raw, err := marshalConfigYAML(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte{'\t'}) {
		t.Fatalf("generated yaml contains tabs:\n%s", raw)
	}
	if !bytes.Contains(raw, []byte("\n  driver:")) {
		t.Fatalf("expected 2-space indent:\n%s", raw)
	}
	if !bytes.Contains(raw, []byte("mode: smtp")) {
		t.Fatalf("missing email.mode:\n%s", raw)
	}

	keys := []string{
		"EMAIL_MODE", "EMAIL_SMTP_HOST", "SMTP_HOST", "EMAIL_SMTP_PORT", "SMTP_PORT",
		"DATABASE_DRIVER", "DATABASE_DSN", "AUTH_JWT_SECRET", "JWT_SECRET",
	}
	for _, k := range keys {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	path := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := config.LoadYAMLFile(path, true); !ok || err != nil {
		t.Fatalf("load generated yaml: ok=%v err=%v", ok, err)
	}
	got := config.Load()
	if got.Email.EffectiveMode() != "smtp" {
		t.Fatalf("effective mode=%q (mode=%q host=%q)", got.Email.EffectiveMode(), got.Email.Mode, got.Email.SMTPHost)
	}
	if got.Email.SMTPHost != "smtp.example" || got.Database.Driver != "sqlite" {
		t.Fatalf("host=%q driver=%q", got.Email.SMTPHost, got.Database.Driver)
	}
}

func TestMarshalConfigYAMLInfersSMTPMode(t *testing.T) {
	raw, err := marshalConfigYAML(config.Config{
		Email: config.EmailConfig{SMTPHost: "smtp.example", SMTPPort: 587},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "mode: smtp") {
		t.Fatalf("host without mode must write mode: smtp:\n%s", raw)
	}
}

// The wizard's SMTP step must not move account mail off a Resend transport the
// operator chose, and an empty step still means log.
func TestEmailModeKeepsResend(t *testing.T) {
	cases := []struct{ host, configured, want string }{
		{"", "", "log"},
		{"smtp.example", "", "smtp"},
		{"smtp.example", "resend", "resend"},
		{"", " resend ", "resend"},
		{"smtp.example", "smtp", "smtp"},
		{"", "log", "log"},
	}
	for _, c := range cases {
		if got := emailMode(c.host, c.configured); got != c.want {
			t.Errorf("host=%q configured=%q → %q want %q", c.host, c.configured, got, c.want)
		}
	}
}

// The wizard writes config.yml from scratch, so a Resend transport configured
// before it ran must survive the rewrite and still be readable after a restart.
func TestMarshalConfigYAMLPreservesResend(t *testing.T) {
	for _, k := range []string{"EMAIL_MODE", "EMAIL_RESEND_API_KEY", "EMAIL_RESEND_FROM", "RESEND_API_KEY", "RESEND_FROM", "SMTP_HOST", "SMTP_PORT", "EMAIL_SMTP_HOST"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	raw, err := marshalConfigYAML(config.Config{
		Database: config.DatabaseConfig{Driver: "sqlite", DSN: "data/platform.db"},
		Email: config.EmailConfig{
			Mode:         "resend",
			ResendAPIKey: "re_wizard_0123456789abcdef",
			ResendFrom:   "Cogitor IoT <alerts@example.com>",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{"mode: resend", "resend_api_key: re_wizard_0123456789abcdef", `resend_from: Cogitor IoT <alerts@example.com>`} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "smtp_port:") {
		t.Fatalf("an unused SMTP port must not be written:\n%s", text)
	}

	path := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := config.LoadYAMLFile(path, true); !ok || err != nil {
		t.Fatalf("load generated yaml: ok=%v err=%v", ok, err)
	}
	got := config.Load().Email
	if got.EffectiveMode() != "resend" || got.ResendAPIKey != "re_wizard_0123456789abcdef" || got.ResendFrom != "Cogitor IoT <alerts@example.com>" {
		t.Fatalf("round trip: %+v", got)
	}
}

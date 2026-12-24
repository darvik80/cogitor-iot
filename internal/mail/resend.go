package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The endpoint is not configurable and the API key travels in a header, so it
// cannot end up in a URL, an access log or a stored delivery error.
const resendEndpoint = "https://api.resend.com/emails"

const resendUserAgent = "cogitor-iot-platform"

// Resend keys are printed as "re_" plus 32 token characters. The prefix is not
// required: a format change must not lock an operator out of their channel, while
// the character class still rejects pasted JSON, URLs or whitespace.
var resendAPIKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_\-]{16,256}$`)

// ValidResendAPIKey reports whether a secret is shaped like a Resend API key.
// Surrounding whitespace is rejected, not repaired: the same string is what
// later travels in the Authorization header.
func ValidResendAPIKey(key string) bool {
	return resendAPIKeyPattern.MatchString(key)
}

// resendReasons maps the machine-readable error names Resend returns to copy
// that is safe to persist. The response body is untrusted and is never stored.
var resendReasons = map[string]string{
	"missing_api_key":        "Resend API key was not accepted",
	"validation_error":       "Resend rejected the sender or the message",
	"restricted_api_key":     "Resend API key may not send email",
	"suspended_api_key":      "Resend API key is suspended",
	"daily_quota_exceeded":   "Resend daily quota exceeded",
	"monthly_quota_exceeded": "Resend monthly quota exceeded",
	"rate_limit_exceeded":    "Resend rate limit exceeded",
	"application_error":      "Resend did not accept the notification",
}

// ResendError is a rejection whose Reason is fixed, non-reflective copy. Callers
// may persist or log it; Permanent failures are not worth retrying.
type ResendError struct {
	Reason     string
	Permanent  bool
	RetryAfter time.Duration
}

func (e *ResendError) Error() string { return e.Reason }

// ResendRequest is a single message. Idempotency is optional: when set, a retry
// after an ambiguous timeout cannot deliver a second copy.
type ResendRequest struct {
	APIKey      string
	From        string
	To          string
	Subject     string
	Text        string
	HTML        string
	Idempotency string
}

// SendResend posts one message to the Resend email API. transport is only a test
// seam; production always uses the standard transport, with redirects refused so
// the bearer key never reaches another host.
func SendResend(ctx context.Context, transport http.RoundTripper, r ResendRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !ValidResendAPIKey(r.APIKey) {
		return &ResendError{Reason: "invalid Resend configuration", Permanent: true}
	}
	if strings.ContainsAny(r.From+r.To, "\r\n") {
		return &ResendError{Reason: "invalid Resend addresses", Permanent: true}
	}
	var body bytes.Buffer
	if err := json.NewEncoder(&body).Encode(map[string]any{
		"from": r.From, "to": []string{r.To}, "subject": r.Subject, "text": r.Text, "html": r.HTML,
	}); err != nil {
		return &ResendError{Reason: "notification encoding failed", Permanent: true}
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, resendEndpoint, &body)
	if err != nil {
		return &ResendError{Reason: "Resend request failed"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.APIKey)
	// The API answers 403 to a request without a User-Agent.
	req.Header.Set("User-Agent", resendUserAgent)
	if r.Idempotency != "" {
		req.Header.Set("Idempotency-Key", r.Idempotency)
	}
	client := &http.Client{Timeout: 15 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return &ResendError{Reason: "Resend request failed"}
	}
	defer resp.Body.Close()
	payload, readErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024+1))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	reason := "Resend notification rejected"
	if readErr == nil && len(payload) <= 64*1024 {
		var failure struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(payload, &failure) == nil {
			if mapped, ok := resendReasons[failure.Name]; ok {
				reason = mapped
			}
		}
	}
	code := resp.StatusCode
	return &ResendError{
		Reason:     reason,
		Permanent:  code >= 400 && code < 500 && code != 408 && code != 429,
		RetryAfter: RetryAfter(resp.Header.Get("Retry-After"), time.Now()),
	}
}

// RetryAfter clamps a provider's Retry-After hint to the platform's retry
// horizon. Telegram and Resend deliveries share it so a hostile header cannot
// park an outbox row forever.
func RetryAfter(raw string, now time.Time) time.Duration {
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil && seconds > 0 {
		return time.Duration(min(seconds, int64(86400))) * time.Second
	}
	if date, err := http.ParseTime(raw); err == nil && date.After(now) {
		return min(date.Sub(now), 24*time.Hour)
	}
	return 0
}

package dispatch

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Webhook posts a JSON payload to a T3 Code webhook trigger
// (POST /api/hooks/<hookId>/<token>).
type Webhook struct {
	URL             string
	Secret          string
	SignatureHeader string
	Headers         map[string]string
	UserAgent       string
	Client          *http.Client
}

// NewWebhook creates a webhook dispatcher.
func NewWebhook(rawURL, secret, signatureHeader string, headers map[string]string, timeout time.Duration, userAgent string) (*Webhook, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid webhook URL %q", Redact(rawURL))
	}
	return &Webhook{
		URL:             rawURL,
		Secret:          secret,
		SignatureHeader: signatureHeader,
		Headers:         headers,
		UserAgent:       userAgent,
		Client:          &http.Client{Timeout: timeout},
	}, nil
}

// Name implements Dispatcher.
func (w *Webhook) Name() string { return "webhook" }

// Payload builds the JSON body sent to the webhook. Its keys mirror the
// template data, so {{body.issue.number}} works in T3 Code task prompts.
func Payload(req Request) map[string]any {
	body := map[string]any{
		"event":       "t3aw.dispatch",
		"dispatch_id": req.DispatchID,
		"prompt":      req.Prompt,
		"title":       req.Title,
	}
	if req.Branch != "" {
		body["branch"] = req.Branch
	}
	for k, v := range req.Data {
		body[k] = v
	}
	return body
}

// Dispatch implements Dispatcher.
func (w *Webhook) Dispatch(ctx context.Context, req Request) (Session, error) {
	raw, err := json.Marshal(Payload(req))
	if err != nil {
		return Session{}, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(raw))
	if err != nil {
		return Session{}, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("User-Agent", w.UserAgent)
	hreq.Header.Set("X-T3AW-Event", "dispatch")
	hreq.Header.Set("X-T3AW-Dispatch-Id", req.DispatchID)
	for k, v := range w.Headers {
		hreq.Header.Set(k, v)
	}
	if w.Secret != "" {
		hreq.Header.Set(w.SignatureHeader, Sign(w.Secret, raw))
	}
	resp, err := w.Client.Do(hreq)
	if err != nil {
		return Session{}, fmt.Errorf("webhook %s: %w", Redact(w.URL), stripURL(err))
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))

	var parsed struct {
		DeliveryID string `json:"deliveryId"`
		Error      string `json:"error"`
	}
	_ = json.Unmarshal(respBody, &parsed)
	outcome := resp.Header.Get("X-T3-Hook-Outcome")

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		err := fmt.Errorf("webhook returned HTTP %d: %s", resp.StatusCode, explain(resp.StatusCode, parsed.Error, respBody))
		switch resp.StatusCode {
		case http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict:
			return Session{}, &ConfigError{Err: err, Hint: "check the webhook URL, the signing secret and that the T3 Code task is enabled"}
		}
		return Session{}, err
	}
	switch outcome {
	case "", "accepted":
		return Session{ID: parsed.DeliveryID}, nil
	case "duplicate", "coalesced":
		// T3 Code already has a run for this dispatch id.
		return Session{ID: parsed.DeliveryID, Note: "T3 Code reported a " + outcome + " delivery"}, nil
	case "filtered":
		return Session{}, &ConfigError{Err: errors.New("T3 Code accepted the request but its webhook filters did not match, so no session started"), Hint: "remove or adjust the filters of the T3 Code task"}
	case "prompt_too_long":
		return Session{}, fmt.Errorf("T3 Code rejected the filled-in prompt as too long")
	default:
		return Session{}, fmt.Errorf("T3 Code did not start a session (outcome %q)", outcome)
	}
}

func explain(status int, code string, body []byte) string {
	switch status {
	case http.StatusNotFound:
		return "hook not found (check the webhook URL)"
	case http.StatusUnauthorized:
		return "invalid signature (check the secret and the signature settings of the T3 task)"
	case http.StatusConflict:
		return "the scheduled task is disabled"
	case http.StatusForbidden:
		return "blocked by policy"
	case http.StatusTooManyRequests:
		return "rate limited by T3 Code"
	}
	if code != "" {
		return code
	}
	s := strings.TrimSpace(string(body))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// Sign returns "sha256=<hex hmac>" of body.
func Sign(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// Redact hides the secret token in a T3 Code webhook URL.
func Redact(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid url>"
	}
	parts := strings.Split(u.Path, "/")
	if len(parts) > 1 {
		parts[len(parts)-1] = "***"
	}
	return u.Scheme + "://" + u.Host + strings.Join(parts, "/")
}

// stripURL removes the request URL (which contains the token) from
// *url.Error values.
func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

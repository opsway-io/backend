// Package pager delivers SMS and voice notifications.
package pager

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Pager sends SMS messages and places voice calls.
type Pager interface {
	SendSMS(ctx context.Context, to, body string) error
	Call(ctx context.Context, to, message string) error
}

// ErrNotConfigured is returned when no SMS/voice provider is set up.
var ErrNotConfigured = errors.New("pager: SMS/voice delivery is not configured")

// Twilio sends through the Twilio REST API.
type Twilio struct {
	AccountSID string
	AuthToken  string
	From       string
	BaseURL    string // defaults to https://api.twilio.com
	HTTPClient *http.Client
}

// NewTwilio returns a Twilio pager, or nil when any credential is missing.
func NewTwilio(accountSID, authToken, from string) *Twilio {
	if strings.TrimSpace(accountSID) == "" || strings.TrimSpace(authToken) == "" || strings.TrimSpace(from) == "" {
		return nil
	}
	return &Twilio{AccountSID: accountSID, AuthToken: authToken, From: from}
}

func (t *Twilio) post(ctx context.Context, resource string, form url.Values) error {
	base := t.BaseURL
	if base == "" {
		base = "https://api.twilio.com"
	}
	client := t.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	endpoint := fmt.Sprintf("%s/2010-04-01/Accounts/%s/%s.json", strings.TrimRight(base, "/"), url.PathEscape(t.AccountSID), resource)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.SetBasicAuth(t.AccountSID, t.AuthToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("pager: twilio %s returned %d", resource, resp.StatusCode)
	}
	return nil
}

// SendSMS sends body to the E.164 number to.
func (t *Twilio) SendSMS(ctx context.Context, to, body string) error {
	if t == nil {
		return ErrNotConfigured
	}
	if len(body) > 1500 {
		body = body[:1500]
	}
	return t.post(ctx, "Messages", url.Values{"To": {to}, "From": {t.From}, "Body": {body}})
}

// Call places a voice call that reads message aloud.
func (t *Twilio) Call(ctx context.Context, to, message string) error {
	if t == nil {
		return ErrNotConfigured
	}
	var escaped strings.Builder
	_ = xml.EscapeText(&escaped, []byte(message))
	twiml := fmt.Sprintf("<Response><Say>%s</Say></Response>", escaped.String())
	return t.post(ctx, "Calls", url.Values{"To": {to}, "From": {t.From}, "Twiml": {twiml}})
}

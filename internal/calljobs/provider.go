package calljobs

import (
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // Twilio signs webhooks with HMAC-SHA1 by design.
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// CallRequest is one outbound voice call.
type CallRequest struct {
	To       string
	TwiMLURL string
	JobID    string
}

// Provider places calls and authenticates their callbacks. Implementations
// must fail closed when unconfigured.
type Provider interface {
	Name() string
	PlaceCall(ctx context.Context, req CallRequest) (providerCallID string, err error)
	ValidateWebhook(url string, params map[string]string, signature string) error
}

// TwilioConfig mirrors the Twilio voice credentials. Endpoint overrides the
// REST base for tests.
type TwilioConfig struct {
	AccountSID string
	AuthToken  string
	FromNumber string
	Endpoint   string
	Client     *http.Client
}

// TwilioProvider is the Twilio-compatible voice provider. With no
// credentials it is a stub that fails closed: no call is ever faked.
type TwilioProvider struct {
	cfg    TwilioConfig
	client *http.Client
}

func NewTwilioProvider(cfg TwilioConfig) *TwilioProvider {
	client := cfg.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return &TwilioProvider{cfg: cfg, client: client}
}

func (p *TwilioProvider) Name() string { return "twilio" }

func (p *TwilioProvider) Configured() bool {
	return p.cfg.AccountSID != "" && p.cfg.AuthToken != "" && p.cfg.FromNumber != ""
}

func (p *TwilioProvider) PlaceCall(ctx context.Context, req CallRequest) (string, error) {
	if !p.Configured() {
		return "", ErrProviderNotConfigured
	}
	to, err := e164(req.To)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(req.TwiMLURL) == "" {
		return "", fmt.Errorf("%w: TwiML URL required", ErrProviderNotConfigured)
	}

	endpoint := p.cfg.Endpoint
	if endpoint == "" {
		endpoint = fmt.Sprintf("https://api.twilio.com/2010-04-01/Accounts/%s/Calls.json", p.cfg.AccountSID)
	}
	data := url.Values{}
	data.Set("To", to)
	data.Set("From", p.cfg.FromNumber)
	data.Set("Url", req.TwiMLURL)
	// Status events come back to the same webhook that serves the TwiML.
	data.Set("StatusCallback", req.TwiMLURL)
	data.Set("StatusCallbackEvent", "ringing answered completed")

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(data.Encode()))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	httpReq.SetBasicAuth(p.cfg.AccountSID, p.cfg.AuthToken)

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("twilio voice: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("twilio voice returned status %d: %s", resp.StatusCode, truncateBody(body))
	}
	var out struct {
		SID string `json:"sid"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("twilio voice: decode response: %w", err)
	}
	if out.SID == "" {
		return "", fmt.Errorf("twilio voice: response has no call sid")
	}
	return out.SID, nil
}

func (p *TwilioProvider) ValidateWebhook(webhookURL string, params map[string]string, signature string) error {
	if p.cfg.AuthToken == "" {
		return ErrProviderNotConfigured
	}
	if signature == "" || !validateTwilioSignature(p.cfg.AuthToken, webhookURL, params, signature) {
		return ErrInvalidWebhookSignature
	}
	return nil
}

func validateTwilioSignature(authToken, webhookURL string, params map[string]string, signature string) bool {
	return hmac.Equal(
		[]byte(SignTwilioWebhook(authToken, webhookURL, params)),
		[]byte(signature))
}

// SignTwilioWebhook implements Twilio's scheme: HMAC-SHA1 over the full URL
// followed by each POST parameter name+value in sorted order, base64. Exported
// for integrations and tests that need a valid X-Twilio-Signature.
func SignTwilioWebhook(authToken, webhookURL string, params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(webhookURL)
	for _, k := range keys {
		b.WriteString(k)
		b.WriteString(params[k])
	}
	mac := hmac.New(sha1.New, []byte(authToken)) //nolint:gosec // Twilio's scheme.
	mac.Write([]byte(b.String()))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func e164(phone string) (string, error) {
	phone = strings.TrimSpace(phone)
	if len(phone) < 2 || !strings.HasPrefix(phone, "+") {
		return "", fmt.Errorf("phone must be in E.164 format with leading '+', got %q", phone)
	}
	for _, r := range phone[1:] {
		if r < '0' || r > '9' {
			return "", fmt.Errorf("phone must contain only digits after '+', got %q", phone)
		}
	}
	return phone, nil
}

func truncateBody(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		return s[:200] + "..."
	}
	return s
}

// unconfiguredProvider is the default: it never pretends a call happened.
type unconfiguredProvider struct{}

func (unconfiguredProvider) Name() string { return "" }

func (unconfiguredProvider) PlaceCall(context.Context, CallRequest) (string, error) {
	return "", ErrProviderNotConfigured
}

func (unconfiguredProvider) ValidateWebhook(string, map[string]string, string) error {
	return ErrProviderNotConfigured
}

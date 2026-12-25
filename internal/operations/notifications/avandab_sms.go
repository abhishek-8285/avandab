package notifications

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const avandabSMSDefaultBaseURL = "https://sms.avandab.com"

// AvandabSMSConfig holds settings for the self-hosted sms.avandab.com gateway
// (Android SIM via Termux:API REST service).
type AvandabSMSConfig struct {
	BaseURL string // optional; defaults to https://sms.avandab.com
	APIKey  string // required; sent as Authorization: Bearer <key>
	SimSlot string // optional; "0" or "1" for dual-SIM devices (omitted when empty)
}

// AvandabSMSSender delivers SMS through https://sms.avandab.com/v1/sms.
type AvandabSMSSender struct {
	cfg      AvandabSMSConfig
	endpoint string
	client   *http.Client
}

// NewAvandabSMSSender builds an SMS sender targeting sms.avandab.com (or an
// overridden base/full URL in tests and self-hosted setups).
func NewAvandabSMSSender(cfg AvandabSMSConfig) *AvandabSMSSender {
	base := strings.TrimSpace(cfg.BaseURL)
	if base == "" {
		base = avandabSMSDefaultBaseURL
	}
	base = strings.TrimRight(base, "/")
	endpoint := base
	if !strings.HasSuffix(endpoint, "/v1/sms") {
		endpoint = base + "/v1/sms"
	}
	return &AvandabSMSSender{
		cfg:      cfg,
		endpoint: endpoint,
		client:   &http.Client{Timeout: 20 * time.Second},
	}
}

func (s *AvandabSMSSender) Configured() bool {
	return strings.TrimSpace(s.cfg.APIKey) != ""
}

type avandabSMSRequest struct {
	To             string `json:"to"`
	Text           string `json:"text"`
	SimSlot        *int   `json:"sim_slot,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

type avandabSMSResponse struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// Send delivers one SMS message without an explicit idempotency key.
func (s *AvandabSMSSender) Send(ctx context.Context, to, message string) error {
	return s.SendWithKey(ctx, to, message, "")
}

// SendWithKey delivers one SMS message with an optional idempotency key so
// retries (e.g. from comm_outbox) never send duplicate texts.
func (s *AvandabSMSSender) SendWithKey(ctx context.Context, to, message, idempotencyKey string) error {
	if !s.Configured() {
		return ErrSMSNotConfigured
	}
	recipient := strings.TrimSpace(to)
	if recipient == "" {
		return fmt.Errorf("avandab sms: phone required")
	}
	if strings.TrimSpace(message) == "" {
		return fmt.Errorf("avandab sms: message text required")
	}
	if utf8.RuneCountInString(message) > 1600 {
		return fmt.Errorf("avandab sms: message exceeds 1600 character limit")
	}

	reqBody := avandabSMSRequest{
		To:   recipient,
		Text: message,
	}
	if rawSlot := strings.TrimSpace(s.cfg.SimSlot); rawSlot != "" {
		slot, err := strconv.Atoi(rawSlot)
		if err != nil || slot < 0 {
			return fmt.Errorf("avandab sms: invalid SMS_GATEWAY_SIM_SLOT %q (must be a non-negative integer)", rawSlot)
		}
		reqBody.SimSlot = &slot
	}
	if key := sanitizeIdempotencyKey(idempotencyKey); key != "" {
		reqBody.IdempotencyKey = key
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(payload)) //nolint:gosec // G704: endpoint is operator-configured SMS gateway URL, never request input
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(s.cfg.APIKey))
	if reqBody.IdempotencyKey != "" {
		req.Header.Set("Idempotency-Key", reqBody.IdempotencyKey)
	}

	resp, err := s.client.Do(req) //nolint:gosec // G704: endpoint is operator-configured SMS gateway URL, never request input
	if err != nil {
		return fmt.Errorf("avandab sms: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	var out avandabSMSResponse
	decodeErr := json.Unmarshal(body, &out)

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		detail := truncateBody(body)
		if decodeErr == nil && out.Error != nil && (out.Error.Code != "" || out.Error.Message != "") {
			detail = strings.TrimSpace(out.Error.Code + ": " + out.Error.Message)
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
				return fmt.Errorf("avandab sms gateway returned status 429 (retry-after %ss): %s", ra, detail)
			}
		}
		return fmt.Errorf("avandab sms gateway returned status %d: %s", resp.StatusCode, detail)
	}

	if decodeErr != nil || (out.ID == "" && !strings.EqualFold(out.Status, "sent")) {
		return fmt.Errorf("avandab sms gateway returned unrecognized status %d body: %s", resp.StatusCode, truncateBody(body))
	}
	return nil
}

// sanitizeIdempotencyKey restricts keys to the gateway's [A-Za-z0-9_.:-]{1,128}
// contract so malformed caller IDs cannot trigger 400 invalid_idempotency_key.
func sanitizeIdempotencyKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '_' || r == '.' || r == ':' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
		if b.Len() >= 128 {
			break
		}
	}
	return b.String()
}

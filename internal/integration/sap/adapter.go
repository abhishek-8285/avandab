// Package sap implements the SAP integration sync slice: a tenant-scoped
// sync state machine, idempotent message log, mapping upsert and a
// config-driven SAP adapter that fails closed when unconfigured.
package sap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// AdapterName is the adapter value stored in integration_sync_states and
// accounting_sync_log for this integration.
const AdapterName = "sap"

// ErrNotConfigured is returned whenever the SAP adapter has no usable
// endpoint/key or is disabled. It is never masked as a successful sync.
var ErrNotConfigured = errors.New("sap adapter not configured")

// Config holds the SAP connection settings. All three values are required
// before the adapter will talk to SAP.
type Config struct {
	Endpoint string
	APIKey   string
	Enabled  bool
}

// Configured reports whether the adapter has everything it needs to run.
func (c Config) Configured() bool {
	return c.Enabled && strings.TrimSpace(c.Endpoint) != "" && strings.TrimSpace(c.APIKey) != ""
}

// OutboundMessage is one message to push to SAP. IdempotencyKey is sent to
// SAP so a retry of the same message is deduplicated on the far side too.
type OutboundMessage struct {
	EntityType     string
	EntityID       string
	IdempotencyKey string
	Payload        json.RawMessage
}

// PushResult is SAP's acknowledgement of an outbound message.
type PushResult struct {
	ExternalID string
	MessageID  string
	Status     string
}

// InboundMessage is one message pulled from SAP. MessageID is SAP's
// idempotency identity for the message.
type InboundMessage struct {
	MessageID    string
	EntityType   string
	EntityID     string
	ExternalID   string
	ExternalType string
	Payload      json.RawMessage
}

// PullPage is one incremental pull page.
type PullPage struct {
	Messages   []InboundMessage
	NextCursor string
}

// Adapter is the provider seam. Implementations must fail closed: an
// unconfigured adapter returns an error, never an empty successful result.
type Adapter interface {
	Name() string
	Push(ctx context.Context, msg OutboundMessage) (PushResult, error)
	Pull(ctx context.Context, entity, cursor string) (PullPage, error)
}

// ConfiguredReporter is implemented by adapters that can report readiness.
type ConfiguredReporter interface {
	Configured() bool
}

// SAPAdapter talks to SAP over HTTP. It has no mock path: unconfigured means
// error, so a demo can never look like a real SAP sync.
type SAPAdapter struct {
	cfg  Config
	http *http.Client
}

// NewSAPAdapter builds an adapter for cfg.
func NewSAPAdapter(cfg Config) *SAPAdapter {
	return &SAPAdapter{cfg: cfg, http: &http.Client{Timeout: 15 * time.Second}}
}

// Name identifies the adapter.
func (a *SAPAdapter) Name() string { return AdapterName }

// Configured reports whether the adapter is ready to talk to SAP.
func (a *SAPAdapter) Configured() bool { return a.cfg.Configured() }

func (a *SAPAdapter) endpoint(entity string) string {
	base := strings.TrimRight(strings.TrimSpace(a.cfg.Endpoint), "/")
	return base + "/api/v1/sap/sync/" + url.PathEscape(entity)
}

func (a *SAPAdapter) do(ctx context.Context, method, target string, body io.Reader) ([]byte, error) {
	if !a.cfg.Configured() {
		return nil, ErrNotConfigured
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("sap_unavailable: build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-API-Key", a.cfg.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	cl := a.http
	if cl == nil {
		cl = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := cl.Do(req)
	if err != nil {
		return nil, fmt.Errorf("sap_unavailable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("sap_unavailable: status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

// Push sends one outbound message to SAP.
func (a *SAPAdapter) Push(ctx context.Context, msg OutboundMessage) (PushResult, error) {
	if msg.IdempotencyKey == "" {
		return PushResult{}, errors.New("sap_bad_request: idempotency key is required")
	}
	body, err := json.Marshal(map[string]any{
		"idempotency_key": msg.IdempotencyKey,
		"entity_type":     msg.EntityType,
		"entity_id":       msg.EntityID,
		"payload":         msg.Payload,
	})
	if err != nil {
		return PushResult{}, fmt.Errorf("sap_bad_request: encode payload: %w", err)
	}
	raw, err := a.do(ctx, http.MethodPost, a.endpoint(msg.EntityType), bytes.NewReader(body))
	if err != nil {
		return PushResult{}, err
	}
	var out struct {
		ExternalID string `json:"external_id"`
		MessageID  string `json:"message_id"`
		Status     string `json:"status"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return PushResult{}, fmt.Errorf("sap_bad_response: %w", err)
	}
	if out.ExternalID == "" {
		return PushResult{}, errors.New("sap_bad_response: SAP returned no external_id")
	}
	if out.Status == "" {
		out.Status = "acked"
	}
	return PushResult{ExternalID: out.ExternalID, MessageID: out.MessageID, Status: out.Status}, nil
}

// Pull fetches one incremental page from SAP.
func (a *SAPAdapter) Pull(ctx context.Context, entity, cursor string) (PullPage, error) {
	target := a.endpoint(entity)
	if cursor != "" {
		target += "?cursor=" + url.QueryEscape(cursor)
	}
	raw, err := a.do(ctx, http.MethodGet, target, nil)
	if err != nil {
		return PullPage{}, err
	}
	var out struct {
		Messages []struct {
			MessageID    string          `json:"message_id"`
			EntityType   string          `json:"entity_type"`
			EntityID     string          `json:"entity_id"`
			ExternalID   string          `json:"external_id"`
			ExternalType string          `json:"external_type"`
			Payload      json.RawMessage `json:"payload"`
		} `json:"messages"`
		NextCursor string `json:"next_cursor"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return PullPage{}, fmt.Errorf("sap_bad_response: %w", err)
	}
	page := PullPage{NextCursor: out.NextCursor, Messages: make([]InboundMessage, 0, len(out.Messages))}
	for _, m := range out.Messages {
		page.Messages = append(page.Messages, InboundMessage{
			MessageID:    m.MessageID,
			EntityType:   m.EntityType,
			EntityID:     m.EntityID,
			ExternalID:   m.ExternalID,
			ExternalType: m.ExternalType,
			Payload:      m.Payload,
		})
	}
	return page, nil
}

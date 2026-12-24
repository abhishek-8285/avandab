// Package ocr provides receipt amount extraction (Spec 22 §2.7, §6).
// Provider is selected by OCR_PROVIDER: mock (default, non-verifying
// placeholder), http (POST image ref to OCR_HTTP_URL), alibaba (Alibaba Cloud
// OCR), tesseract falls back to mock until a local binary integration is
// justified — no external calls unless explicitly configured.
package ocr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// Config holds the adapter settings read from env.
type Config struct {
	Provider               string // mock | tesseract | http | alibaba
	HTTPURL                string
	HTTPKey                string
	AlibabaRegionID        string
	AlibabaAccessKeyID     string
	AlibabaAccessKeySecret string
}

// Result is one extraction outcome.
type Result struct {
	Amount     float64
	Confidence float64 // 0..1
}

// Client extracts an amount + confidence from a receipt reference
// (URL or storage path already on file server-side).
type Client interface {
	Extract(ctx context.Context, imageRef string) (Result, error)
}

// NewClient returns the configured provider; unknown/empty → mock.
func NewClient(cfg Config, logger *slog.Logger) Client {
	if logger == nil {
		logger = slog.Default()
	}
	switch strings.ToLower(cfg.Provider) {
	case "http":
		if cfg.HTTPURL == "" {
			logger.Warn("OCR_PROVIDER=http but OCR_HTTP_URL empty — using mock, which cannot verify expenses")
			return NewMockClient()
		}
		return &httpClient{cfg: cfg, client: &http.Client{Timeout: 15 * time.Second}}
	case "alibaba":
		if cfg.AlibabaAccessKeyID == "" || cfg.AlibabaAccessKeySecret == "" {
			logger.Warn("OCR_PROVIDER=alibaba but credentials empty — using mock, which cannot verify expenses")
			return NewMockClient()
		}
		return newAlibabaClient(cfg, logger)
	case "tesseract":
		logger.Warn("tesseract provider not implemented yet — using mock, which cannot verify expenses (Spec 22 §11 open item)")
		return NewMockClient()
	default:
		logger.Warn("no OCR provider configured — mock cannot verify expenses; set OCR_PROVIDER=http")
		return NewMockClient()
	}
}

// ErrMockNoExtraction is returned by the mock provider: it has no receipt
// text, so it must never produce an amount that could verify a claim.
var ErrMockNoExtraction = errors.New("ocr mock provider: no extraction")

// ErrNotConfigured reports that no provider able to return receipt text is
// configured. Callers must answer 503 (or an honest error) — never fake text.
var ErrNotConfigured = errors.New("ocr: receipt text extraction is not configured")

// TextExtractor is the optional text capability of a provider: raw receipt
// text instead of only the parsed amount.
type TextExtractor interface {
	ExtractText(ctx context.Context, imageRef string) (string, error)
}

// ExtractText returns the raw text recognized in imageRef via c. It fails
// closed: unknown or amount-only providers get ErrNotConfigured instead of
// invented text.
func ExtractText(ctx context.Context, c Client, imageRef string) (string, error) {
	if c == nil {
		return "", ErrNotConfigured
	}
	te, ok := c.(TextExtractor)
	if !ok {
		return "", ErrNotConfigured
	}
	return te.ExtractText(ctx, imageRef)
}

// MockClient is a non-verifying placeholder; Extract always fails.
type MockClient struct{}

func NewMockClient() *MockClient { return &MockClient{} }

func (m *MockClient) Extract(ctx context.Context, imageRef string) (Result, error) {
	return Result{}, ErrMockNoExtraction
}

func (m *MockClient) ExtractText(ctx context.Context, imageRef string) (string, error) {
	return "", ErrMockNoExtraction
}

// httpClient posts {image_ref} and expects {"amount":…,"confidence":…}.
type httpClient struct {
	cfg    Config
	client *http.Client
}

func (h *httpClient) Extract(ctx context.Context, imageRef string) (Result, error) {
	var out struct {
		Amount     float64 `json:"amount"`
		Confidence float64 `json:"confidence"`
	}
	if err := h.post(ctx, imageRef, &out); err != nil {
		return Result{}, err
	}
	if out.Confidence <= 0 || out.Confidence > 1 {
		return Result{}, fmt.Errorf("ocr confidence out of range: %f", out.Confidence)
	}
	return Result{Amount: out.Amount, Confidence: out.Confidence}, nil
}

// ExtractText asks the same endpoint for raw receipt text. The amount-only
// contract has no text field, so empty text is reported as unconfigured
// rather than invented.
func (h *httpClient) ExtractText(ctx context.Context, imageRef string) (string, error) {
	var out struct {
		Text string `json:"text"`
	}
	if err := h.post(ctx, imageRef, &out); err != nil {
		return "", err
	}
	if strings.TrimSpace(out.Text) == "" {
		return "", ErrNotConfigured
	}
	return out.Text, nil
}

func (h *httpClient) post(ctx context.Context, imageRef string, out any) error {
	if imageRef == "" {
		return fmt.Errorf("no receipt on file")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		h.cfg.HTTPURL, strings.NewReader(`{"image_ref":`+quote(imageRef)+`}`))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if h.cfg.HTTPKey != "" {
		req.Header.Set("Authorization", "Bearer "+h.cfg.HTTPKey)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return fmt.Errorf("ocr endpoint unreachable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("ocr endpoint returned status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("ocr endpoint bad JSON: %w", err)
	}
	return nil
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

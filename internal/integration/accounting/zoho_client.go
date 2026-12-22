package accounting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Zoho Books endpoints (India data centre). Both are overridable through
// Config.Endpoint / Config.TokenURL for tests and other regions.
const (
	defaultZohoAPIBase    = "https://www.zohoapis.in/books/v3"
	defaultZohoTokenURL   = "https://accounts.zoho.in/oauth/v2/token"
	placeholderEndpoint   = "https://api.accounting.example.com"
	zohoTokenSafetyMargin = 30 * time.Second
)

// ErrZohoNotConfigured is returned by the live Zoho path when OAuth
// credentials are missing. It is never masked as a successful sync.
var ErrZohoNotConfigured = errors.New("zoho books not configured: client id, client secret and refresh token are required")

type zohoClient struct {
	cfg  Config
	http *http.Client

	mu          sync.Mutex
	accessToken string
	tokenExpiry time.Time
}

func (c *zohoClient) httpClient() *http.Client {
	if c.http != nil {
		return c.http
	}
	return &http.Client{Timeout: 15 * time.Second}
}

func (c *zohoClient) apiBase() string {
	e := strings.TrimRight(strings.TrimSpace(c.cfg.Endpoint), "/")
	if e == "" || e == placeholderEndpoint {
		return defaultZohoAPIBase
	}
	return e
}

// token returns a cached OAuth access token, refreshing it from the refresh
// token when needed. Missing credentials fail closed before any HTTP call.
func (c *zohoClient) token(ctx context.Context) (string, error) {
	if c.cfg.ClientID == "" || c.cfg.ClientSecret == "" || c.cfg.RefreshToken == "" {
		return "", ErrZohoNotConfigured
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.accessToken != "" && time.Now().Before(c.tokenExpiry.Add(-zohoTokenSafetyMargin)) {
		return c.accessToken, nil
	}

	tokenURL := c.cfg.TokenURL
	if tokenURL == "" {
		tokenURL = defaultZohoTokenURL
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {c.cfg.RefreshToken},
		"client_id":     {c.cfg.ClientID},
		"client_secret": {c.cfg.ClientSecret},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("zoho_auth: build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("zoho_auth: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil {
		return "", fmt.Errorf("zoho_auth: decode token response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 || tok.Error != "" {
		return "", fmt.Errorf("zoho_auth: status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if tok.AccessToken == "" {
		return "", errors.New("zoho_auth: token response carried no access_token")
	}
	if tok.ExpiresIn <= 0 {
		tok.ExpiresIn = 3600
	}
	c.accessToken = tok.AccessToken
	c.tokenExpiry = time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	return c.accessToken, nil
}

// zohoEnvelope is the common Zoho Books response header.
type zohoEnvelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e zohoEnvelope) err(what string) error {
	if e.Code == 0 {
		return nil
	}
	return fmt.Errorf("zoho_rejected: %s (%d): %s", what, e.Code, e.Message)
}

// do sends one Zoho Books API request and decodes the JSON response.
func (c *zohoClient) do(ctx context.Context, method, path string, payload any, out any) error {
	token, err := c.token(ctx)
	if err != nil {
		return err
	}
	if c.cfg.OrganizationID != "" {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		path += sep + "organization_id=" + url.QueryEscape(c.cfg.OrganizationID)
	}
	var body io.Reader
	if payload != nil {
		buf, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("zoho: encode request: %w", err)
		}
		body = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.apiBase()+path, body)
	if err != nil {
		return fmt.Errorf("zoho_unavailable: build request: %w", err)
	}
	req.Header.Set("Authorization", "Zoho-oauthtoken "+token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("zoho_unavailable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("zoho_unavailable: status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("zoho: decode response: %w", err)
	}
	return nil
}

// findContactID looks a contact up by name and returns its Zoho id, creating
// it when absent. Keeps invoice pushes working on a fresh Books org.
func (c *zohoClient) findContactID(ctx context.Context, ct Contact) (string, error) {
	contactType := ct.ContactType
	if contactType != "vendor" {
		contactType = "customer"
	}
	var list struct {
		zohoEnvelope
		Contacts []struct {
			ContactID string `json:"contact_id"`
		} `json:"contacts"`
	}
	path := "/contacts?contact_name=" + url.QueryEscape(ct.Name)
	if err := c.do(ctx, http.MethodGet, path, nil, &list); err != nil {
		return "", err
	}
	if err := list.err("list contacts"); err != nil {
		return "", err
	}
	if len(list.Contacts) > 0 && list.Contacts[0].ContactID != "" {
		return list.Contacts[0].ContactID, nil
	}
	created, err := c.upsertContact(ctx, ct, "")
	if err != nil {
		return "", err
	}
	return created, nil
}

// upsertContact creates (empty id) or updates one Zoho Books contact.
func (c *zohoClient) upsertContact(ctx context.Context, ct Contact, contactID string) (string, error) {
	body := map[string]any{
		"contact_name": ct.Name,
		"contact_type": "customer",
		"email":        ct.Email,
		"phone":        ct.Phone,
		"gst_no":       ct.GSTIN,
	}
	if ct.ContactType == "vendor" {
		body["contact_type"] = "vendor"
	}
	if ct.Address != "" {
		body["billing_address"] = map[string]any{"address": ct.Address}
	}
	var res struct {
		zohoEnvelope
		Contact struct {
			ContactID string `json:"contact_id"`
		} `json:"contact"`
	}
	method, path := http.MethodPost, "/contacts"
	if contactID != "" {
		method, path = http.MethodPut, "/contacts/"+contactID
	}
	if err := c.do(ctx, method, path, body, &res); err != nil {
		return "", err
	}
	if err := res.err("save contact"); err != nil {
		return "", err
	}
	if res.Contact.ContactID == "" {
		return contactID, nil
	}
	return res.Contact.ContactID, nil
}

func (c *zohoClient) ExportInvoice(ctx context.Context, invoice ExportedInvoice) (ExportResult, error) {
	slog.Default().Info("[accounting:zoho] ExportInvoice called", "endpoint", c.cfg.Endpoint, "enabled", c.cfg.Enabled, "invoice", invoice.InvoiceNumber)
	if !c.cfg.Enabled {
		return ExportResult{}, ErrDisabled
	}
	if !c.cfg.UseMock {
		contactID, err := c.findContactID(ctx, Contact{
			ExternalID: invoice.ExternalID, Name: invoice.CustomerName,
			GSTIN: invoice.CustomerGSTIN, ContactType: "customer",
		})
		if err != nil {
			return ExportResult{}, err
		}
		lineItems := make([]map[string]any, 0, len(invoice.LineItems))
		for _, li := range invoice.LineItems {
			lineItems = append(lineItems, map[string]any{
				"description": li.Description,
				"quantity":    li.Quantity,
				"rate":        li.UnitPrice,
				"amount":      li.Amount,
			})
		}
		if len(lineItems) == 0 {
			lineItems = append(lineItems, map[string]any{
				"description": "Invoice " + invoice.InvoiceNumber,
				"quantity":    1,
				"rate":        invoice.TotalAmount,
			})
		}
		body := map[string]any{
			"customer_id":    contactID,
			"invoice_number": invoice.InvoiceNumber,
			"date":           invoice.InvoiceDate.Format("2006-01-02"),
			"due_date":       invoice.DueDate.Format("2006-01-02"),
			"line_items":     lineItems,
		}
		var res struct {
			zohoEnvelope
			Invoice struct {
				InvoiceID     string `json:"invoice_id"`
				InvoiceNumber string `json:"invoice_number"`
			} `json:"invoice"`
		}
		if err := c.do(ctx, http.MethodPost, "/invoices", body, &res); err != nil {
			return ExportResult{}, err
		}
		if err := res.err("create invoice"); err != nil {
			return ExportResult{}, err
		}
		extID := res.Invoice.InvoiceID
		if extID == "" {
			extID = "ZOHO-INV-" + invoice.InvoiceNumber
		}
		return ExportResult{
			SyncID:     uuid.New().String(),
			Status:     "SUCCESS",
			ExternalID: extID,
			Message:    "Invoice exported to Zoho Books successfully",
		}, nil
	}
	return ExportResult{
		SyncID:     uuid.New().String(),
		Status:     "SUCCESS",
		ExternalID: "ZOHO-MOCK-INV-" + invoice.InvoiceNumber,
		Message:    "Invoice exported to Zoho Books successfully",
	}, nil
}

func (c *zohoClient) SyncContacts(ctx context.Context, contacts []Contact) (SyncResult, error) {
	slog.Default().Info("[accounting:zoho] SyncContacts called", "endpoint", c.cfg.Endpoint, "enabled", c.cfg.Enabled, "count", len(contacts))
	if !c.cfg.Enabled {
		return SyncResult{}, ErrDisabled
	}
	if !c.cfg.UseMock {
		// Fail the whole call when the integration itself is unusable: a
		// per-contact error list would let callers record mappings for
		// contacts that never reached Zoho.
		if _, err := c.token(ctx); err != nil {
			return SyncResult{}, err
		}
		synced := 0
		var errs []string
		for _, ct := range contacts {
			if ct.Name == "" {
				errs = append(errs, "contact with empty name skipped")
				continue
			}
			contactID, err := c.findContactID(ctx, ct)
			if err != nil {
				errs = append(errs, ct.Name+": "+err.Error())
				continue
			}
			// findContactID may have created it; update keeps GSTIN/address fresh.
			if _, err := c.upsertContact(ctx, ct, contactID); err != nil {
				errs = append(errs, ct.Name+": "+err.Error())
				continue
			}
			synced++
		}
		return SyncResult{Synced: synced, Failed: len(errs), Errors: errs,
			Message: fmt.Sprintf("Synced %d/%d contacts to Zoho Books", synced, len(contacts))}, nil
	}
	return SyncResult{
		Synced:  len(contacts),
		Failed:  0,
		Errors:  nil,
		Message: fmt.Sprintf("Synced %d contacts to Zoho Books", len(contacts)),
	}, nil
}

func (c *zohoClient) PushJournalEntry(ctx context.Context, entry JournalEntry) (JournalEntryResult, error) {
	slog.Default().Info("[accounting:zoho] PushJournalEntry called", "endpoint", c.cfg.Endpoint, "enabled", c.cfg.Enabled, "reference", entry.Reference)
	if !c.cfg.Enabled {
		return JournalEntryResult{}, ErrDisabled
	}
	if !c.cfg.UseMock {
		lines := make([]map[string]any, 0, len(entry.Lines))
		for _, l := range entry.Lines {
			if l.Debit > 0 {
				lines = append(lines, map[string]any{"account_name": l.Account, "debit_or_credit": "debit", "amount": l.Debit})
			}
			if l.Credit > 0 {
				lines = append(lines, map[string]any{"account_name": l.Account, "debit_or_credit": "credit", "amount": l.Credit})
			}
		}
		if len(lines) == 0 {
			return JournalEntryResult{}, errors.New("journal entry has no debit or credit lines")
		}
		body := map[string]any{
			"journal_date":     entry.EntryDate.Format("2006-01-02"),
			"reference_number": entry.Reference,
			"notes":            entry.Narration,
			"line_items":       lines,
		}
		var res struct {
			zohoEnvelope
			Journal struct {
				JournalID string `json:"journal_id"`
			} `json:"journal"`
		}
		if err := c.do(ctx, http.MethodPost, "/journals", body, &res); err != nil {
			return JournalEntryResult{}, err
		}
		if err := res.err("create journal"); err != nil {
			return JournalEntryResult{}, err
		}
		id := res.Journal.JournalID
		if id == "" {
			id = "ZOHO-JE-" + entry.Reference
		}
		return JournalEntryResult{
			EntryID: id,
			Status:  "SUCCESS",
			Message: "Journal entry pushed to Zoho Books successfully",
		}, nil
	}
	return JournalEntryResult{
		EntryID: "ZOHO-MOCK-JE-" + uuid.New().String()[:8],
		Status:  "SUCCESS",
		Message: "Journal entry pushed to Zoho Books successfully",
	}, nil
}

package accounting

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/events"
)

// zohoStack starts a token endpoint + Books API stand-in and returns a live
// Zoho config. hits records "METHOD /path" for every API call.
type zohoStack struct {
	cfg        Config
	hits       []string
	mu         sync.Mutex
	tokenCalls int
	apiBodies  []map[string]any
}

func (z *zohoStack) record(hit string) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.hits = append(z.hits, hit)
}

func (z *zohoStack) hitList() []string {
	z.mu.Lock()
	defer z.mu.Unlock()
	return append([]string(nil), z.hits...)
}

func newZohoStack(t *testing.T) *zohoStack {
	t.Helper()
	z := &zohoStack{}

	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		z.tokenCalls++
		require.NoError(t, r.ParseForm())
		assert.Equal(t, "refresh_token", r.Form.Get("grant_type"))
		assert.Equal(t, "refresh-1", r.Form.Get("refresh_token"))
		assert.Equal(t, "client-1", r.Form.Get("client_id"))
		assert.Equal(t, "secret-1", r.Form.Get("client_secret"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"tok-1","expires_in":3600,"token_type":"Bearer"}`))
	}))
	t.Cleanup(tokenSrv.Close)

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Zoho-oauthtoken tok-1", r.Header.Get("Authorization"))
		z.record(r.Method + " " + r.URL.Path)
		if r.Body != nil {
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) == nil && body != nil {
				z.mu.Lock()
				z.apiBodies = append(z.apiBodies, body)
				z.mu.Unlock()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/contacts":
			_, _ = w.Write([]byte(`{"code":0,"contacts":[{"contact_id":"zc-1","contact_name":"Acme"}]}`))
		case r.URL.Path == "/invoices":
			_, _ = w.Write([]byte(`{"code":0,"message":"created","invoice":{"invoice_id":"zi-1","invoice_number":"INV-1"}}`))
		case r.URL.Path == "/journals":
			_, _ = w.Write([]byte(`{"code":0,"journal":{"journal_id":"zj-1"}}`))
		case strings.HasPrefix(r.URL.Path, "/contacts/"):
			_, _ = w.Write([]byte(`{"code":0,"contact":{"contact_id":"zc-1"}}`))
		default:
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
		}
	}))
	t.Cleanup(apiSrv.Close)

	z.cfg = Config{
		Provider: "zoho", Enabled: true, UseMock: false,
		Endpoint: apiSrv.URL, ClientID: "client-1", ClientSecret: "secret-1",
		RefreshToken: "refresh-1", TokenURL: tokenSrv.URL + "/oauth/v2/token",
	}
	return z
}

// Live Zoho: refresh once, send the documented Books payloads, reuse the token.
func TestZohoClient_TokenRefreshAndRequestShapes(t *testing.T) {
	z := newZohoStack(t)
	c := NewClient(z.cfg)
	ctx := context.Background()

	inv, err := c.ExportInvoice(ctx, ExportedInvoice{
		InvoiceNumber: "INV-1", CustomerName: "Acme", CustomerGSTIN: "27AAAAA0000A1Z5",
		TotalAmount: 1180,
		LineItems:   []LineItem{{Description: "Freight", Quantity: 1, UnitPrice: 1180, Amount: 1180}},
	})
	require.NoError(t, err)
	assert.Equal(t, "zi-1", inv.ExternalID)

	je, err := c.PushJournalEntry(ctx, JournalEntry{
		Reference: "JE-1", Narration: "payout",
		Lines: []JournalLine{{Account: "Freight Income", Debit: 1000}, {Account: "Bank", Credit: 1000}},
	})
	require.NoError(t, err)
	assert.Equal(t, "zj-1", je.EntryID)

	assert.Equal(t, []string{"GET /contacts", "POST /invoices", "POST /journals"}, z.hitList())
	assert.Equal(t, 1, z.tokenCalls, "token must be cached across calls")

	z.mu.Lock()
	defer z.mu.Unlock()
	require.Len(t, z.apiBodies, 2)
	assert.Equal(t, "zc-1", z.apiBodies[0]["customer_id"])
	assert.Equal(t, "INV-1", z.apiBodies[0]["invoice_number"])
	assert.Len(t, z.apiBodies[0]["line_items"], 1)
	assert.Equal(t, "debit", z.apiBodies[1]["line_items"].([]any)[0].(map[string]any)["debit_or_credit"])
}

// Unconfigured live Zoho must fail closed, never synthesize success.
func TestZohoClient_FailsClosedWhenUnconfigured(t *testing.T) {
	c := NewClient(Config{Provider: "zoho", Enabled: true, UseMock: false})
	ctx := context.Background()

	_, err := c.ExportInvoice(ctx, ExportedInvoice{InvoiceNumber: "INV-1"})
	assert.ErrorIs(t, err, ErrZohoNotConfigured)
	_, err = c.SyncContacts(ctx, []Contact{{Name: "Acme"}})
	assert.ErrorIs(t, err, ErrZohoNotConfigured)
	_, err = c.PushJournalEntry(ctx, JournalEntry{Reference: "JE-1", Lines: []JournalLine{{Account: "A", Debit: 1}}})
	assert.ErrorIs(t, err, ErrZohoNotConfigured)

	// Disabled still wins over unconfigured.
	disabled := NewClient(Config{Provider: "zoho", Enabled: false, UseMock: false})
	_, err = disabled.ExportInvoice(ctx, ExportedInvoice{})
	assert.ErrorIs(t, err, ErrDisabled)
}

// Provider errors and HTTP failures surface; they are never a fake success.
func TestZohoClient_SurfacesProviderErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/v2/token" {
			_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":1001,"message":"invalid customer"}`))
	}))
	defer srv.Close()

	cfg := Config{
		Provider: "zoho", Enabled: true, UseMock: false, Endpoint: srv.URL,
		ClientID: "c", ClientSecret: "s", RefreshToken: "r", TokenURL: srv.URL + "/oauth/v2/token",
	}
	_, err := NewClient(cfg).ExportInvoice(context.Background(), ExportedInvoice{InvoiceNumber: "INV-1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "zoho_auth")
	assert.Contains(t, err.Error(), "invalid_client")

	// Token OK, API rejects the payload.
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/v2/token" {
			_, _ = w.Write([]byte(`{"access_token":"t","expires_in":3600}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":1001,"message":"invalid customer"}`))
	}))
	defer ok.Close()
	cfg.Endpoint, cfg.TokenURL = ok.URL, ok.URL+"/oauth/v2/token"
	_, err = NewClient(cfg).PushJournalEntry(context.Background(), JournalEntry{Reference: "JE-1", Lines: []JournalLine{{Account: "A", Debit: 1}}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "zoho_rejected")
	assert.Contains(t, err.Error(), "invalid customer")

	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/v2/token" {
			_, _ = w.Write([]byte(`{"access_token":"t","expires_in":3600}`))
			return
		}
		http.Error(w, "books down", http.StatusBadGateway)
	}))
	defer down.Close()
	cfg.Endpoint, cfg.TokenURL = down.URL, down.URL+"/oauth/v2/token"
	_, err = NewClient(cfg).ExportInvoice(context.Background(), ExportedInvoice{InvoiceNumber: "INV-1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "zoho_unavailable")
}

// A duplicate event must not push twice: accounting_sync_log is the
// idempotency gate and accounting_mapping records the external id.
func TestZohoConsumer_IdempotentSync(t *testing.T) {
	db := tenantSyncDB(t)
	defer db.Close()
	z := newZohoStack(t)
	consumer := &Consumer{db: db, cfg: z.cfg}

	evt := events.Event{Type: "InvoiceGenerated", Payload: map[string]any{
		"InvoiceID": "inv-1", "tenant_id": "tenant-a", "InvoiceNumber": "INV-1",
		"CustomerName": "Acme", "amount": 500.0,
	}}
	first, err := consumer.ProcessEvent(context.Background(), evt)
	require.NoError(t, err)
	assert.True(t, first)

	second, err := consumer.ProcessEvent(context.Background(), evt)
	require.NoError(t, err)
	assert.False(t, second, "duplicate event must be skipped")

	assert.Equal(t, []string{"GET /contacts", "POST /invoices"}, z.hitList(),
		"the duplicate must not reach Zoho a second time")

	var status, externalID string
	require.NoError(t, db.QueryRow(`SELECT status, external_id FROM accounting_sync_log WHERE idempotency_key = 'InvoiceGenerated:inv-1'`).Scan(&status, &externalID))
	assert.Equal(t, "acked", status)
	assert.Equal(t, "zi-1", externalID)

	var mapped string
	require.NoError(t, db.QueryRow(`SELECT external_id FROM accounting_mapping WHERE entity_id = 'inv-1' AND adapter = 'zoho'`).Scan(&mapped))
	assert.Equal(t, "zi-1", mapped)
}

package channels

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWhatsApp_TemplateWebhookSendsHTTP(t *testing.T) {
	var got map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	p := NewWhatsAppProvider("webhook", map[string]string{"url": ts.URL}, waLogger())
	handled, err := p.SendWhatsAppTemplate(context.Background(), "+919876543210", "payment_request",
		map[string]string{"invoice_number": "INV-1"}, []string{"invoice_number"})
	require.NoError(t, err)
	require.True(t, handled)
	assert.Equal(t, "payment_request", got["template"])
	assert.Equal(t, "template", got["type"])
	assert.Equal(t, "+919876543210", got["recipient"])
	assert.Equal(t, "INV-1", got["params"].(map[string]any)["invoice_number"])
}

func TestWhatsApp_TemplateFailsClosedWithoutCreds(t *testing.T) {
	// Provider selected but unauthenticated: handled=true + error, never a
	// silent downgrade to free text.
	p := NewWhatsAppProvider("meta", nil, waLogger())
	handled, err := p.SendWhatsAppTemplate(context.Background(), "+919876543210", "payment_request", nil, nil)
	assert.True(t, handled)
	assert.Error(t, err)

	unconfigured := NewWhatsAppProvider("does-not-exist", nil, waLogger())
	handled, err = unconfigured.SendWhatsAppTemplate(context.Background(), "+919876543210", "payment_request", nil, nil)
	assert.False(t, handled, "unknown transport has no template support")
	require.NoError(t, err)
}

func TestWhatsApp_TemplateMockFallsBackToText(t *testing.T) {
	p := NewWhatsAppProvider("mock", nil, waLogger())
	handled, err := p.SendWhatsAppTemplate(context.Background(), "+919876543210", "payment_request", nil, nil)
	require.NoError(t, err)
	assert.False(t, handled)
}

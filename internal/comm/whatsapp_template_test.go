package comm

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeTemplateSender records template calls and can opt out of template
// support (handled=false) so the text fallback is exercised.
type fakeTemplateSender struct {
	fakeWhatsAppSender
	handled bool
	err     error
	tmpl    string
	params  map[string]string
	order   []string
}

func (f *fakeTemplateSender) SendWhatsAppTemplate(_ context.Context, _ string, template string, params map[string]string, order []string) (bool, error) {
	f.tmpl = template
	f.params = params
	f.order = order
	return f.handled, f.err
}

func TestWorker_WhatsAppTemplatePreferredOverText(t *testing.T) {
	db := newOutboxTestDB(t)
	sender := &fakeTemplateSender{handled: true}
	w := NewWorker(db, nil, sender, nil)
	w.interval = time.Hour
	w.SetJitter(0, 0)

	_, err := EnqueueRichWhatsApp(context.Background(), db, "t1", "+919876543210", "payment_request", WhatsAppPayload{
		Text:       "fallback text",
		Template:   "payment_request",
		Params:     map[string]string{"invoice_number": "INV-1", "pay_url": "https://x/pay/1"},
		ParamOrder: []string{"invoice_number", "pay_url"},
	})
	require.NoError(t, err)

	w.process(context.Background())

	assert.Equal(t, "payment_request", sender.tmpl)
	assert.Equal(t, "INV-1", sender.params["invoice_number"])
	assert.Equal(t, []string{"invoice_number", "pay_url"}, sender.order)
	assert.Empty(t, sender.sent(), "template path must not also send free text")
}

func TestWorker_WhatsAppTemplateUnsupportedFallsBackToText(t *testing.T) {
	db := newOutboxTestDB(t)
	sender := &fakeTemplateSender{handled: false}
	w := NewWorker(db, nil, sender, nil)
	w.interval = time.Hour
	w.SetJitter(0, 0)

	_, err := EnqueueRichWhatsApp(context.Background(), db, "t1", "+919876543210", "payment_request", WhatsAppPayload{
		Text: "rendered text", Template: "payment_request",
	})
	require.NoError(t, err)

	w.process(context.Background())

	require.Len(t, sender.sent(), 1)
	assert.Contains(t, sender.sent()[0], "rendered text")
}

func TestWorker_WhatsAppTemplateErrorFailsClosed(t *testing.T) {
	db := newOutboxTestDB(t)
	sender := &fakeTemplateSender{handled: true, err: fmt.Errorf("provider rejected template")}
	w := NewWorker(db, nil, sender, nil)
	w.interval = time.Hour
	w.SetJitter(0, 0)

	id, err := EnqueueRichWhatsApp(context.Background(), db, "t1", "+919876543210", "payment_request", WhatsAppPayload{
		Text: "fallback text", Template: "payment_request",
	})
	require.NoError(t, err)

	w.process(context.Background())

	status, _, _, lastErr := outboxRow(t, db, id)
	assert.Equal(t, "failed", status)
	assert.Contains(t, lastErr.String, "provider rejected template")
	assert.Empty(t, sender.sent(), "a real template failure must not be masked by a text send")
}

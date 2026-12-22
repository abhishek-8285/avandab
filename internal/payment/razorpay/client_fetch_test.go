package razorpay

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeFetcher is the resourceFetcher seam: it returns a canned body or error.
type fakeFetcher struct {
	body map[string]interface{}
	err  error
	got  string
}

func (f *fakeFetcher) Fetch(id string, _ map[string]interface{}, _ map[string]string) (map[string]interface{}, error) {
	f.got = id
	if f.err != nil {
		return nil, f.err
	}
	return f.body, nil
}

func TestFetchPayment(t *testing.T) {
	// Unconfigured clients fail closed instead of returning a zero payment.
	var nilClient *RazorpayClient
	_, err := nilClient.FetchPayment("pay_1")
	require.ErrorIs(t, err, ErrNotConfigured)
	_, err = (&RazorpayClient{}).FetchPayment("pay_1")
	require.ErrorIs(t, err, ErrNotConfigured)

	fetcher := &fakeFetcher{body: map[string]interface{}{
		"id":       "pay_1",
		"order_id": "order_1",
		"status":   "captured",
		"currency": "INR",
		"amount":   float64(50000), // SDK decodes JSON numbers as float64
	}}
	c := &RazorpayClient{payFetch: fetcher}
	details, err := c.FetchPayment("pay_1")
	require.NoError(t, err)
	assert.Equal(t, "pay_1", fetcher.got)
	assert.Equal(t, "pay_1", details.ID)
	assert.Equal(t, "order_1", details.OrderID)
	assert.Equal(t, "captured", details.Status)
	assert.Equal(t, "INR", details.Currency)
	assert.Equal(t, int64(50000), details.Amount, "paise must not be truncated")
	assert.True(t, details.Captured())

	// Provider error propagates.
	sentinel := errors.New("gateway down")
	_, err = (&RazorpayClient{payFetch: &fakeFetcher{err: sentinel}}).FetchPayment("pay_1")
	require.ErrorIs(t, err, sentinel)
}

func TestFetchOrder(t *testing.T) {
	var nilClient *RazorpayClient
	_, err := nilClient.FetchOrder("order_1")
	require.ErrorIs(t, err, ErrNotConfigured)
	_, err = (&RazorpayClient{}).FetchOrder("order_1")
	require.ErrorIs(t, err, ErrNotConfigured)

	fetcher := &fakeFetcher{body: map[string]interface{}{
		"id":       "order_1",
		"status":   "paid",
		"receipt":  "rcpt_inv-1",
		"currency": "INR",
		"amount":   int64(12345),
		"notes": map[string]interface{}{
			"invoice_id": "inv-1",
			"ignored":    42, // non-string note values are dropped
		},
	}}
	c := &RazorpayClient{orderFetch: fetcher}
	order, err := c.FetchOrder("order_1")
	require.NoError(t, err)
	assert.Equal(t, "order_1", order.ID)
	assert.Equal(t, "paid", order.Status)
	assert.Equal(t, "rcpt_inv-1", order.Receipt)
	assert.Equal(t, int64(12345), order.Amount)
	assert.Equal(t, map[string]string{"invoice_id": "inv-1"}, order.Notes)

	sentinel := errors.New("timeout")
	_, err = (&RazorpayClient{orderFetch: &fakeFetcher{err: sentinel}}).FetchOrder("order_1")
	require.ErrorIs(t, err, sentinel)
}

func TestPaymentDetailsCaptured(t *testing.T) {
	assert.False(t, (*PaymentDetails)(nil).Captured(), "nil payment is never captured")
	assert.False(t, (&PaymentDetails{Status: "authorized"}).Captured())
	assert.True(t, (&PaymentDetails{Status: "captured"}).Captured())
}

func TestProviderFieldParsing(t *testing.T) {
	// stringField
	assert.Equal(t, "", stringField(nil, "id"))
	assert.Equal(t, "x", stringField(map[string]interface{}{"id": "x"}, "id"))
	assert.Equal(t, "", stringField(map[string]interface{}{"id": 5}, "id"), "non-string is empty")
	assert.Equal(t, "", stringField(map[string]interface{}{}, "id"))

	// int64Field handles every numeric shape the SDK can produce.
	assert.Equal(t, int64(0), int64Field(nil, "amount"))
	assert.Equal(t, int64(199), int64Field(map[string]interface{}{"amount": float64(199)}, "amount"))
	assert.Equal(t, int64(200), int64Field(map[string]interface{}{"amount": int64(200)}, "amount"))
	assert.Equal(t, int64(201), int64Field(map[string]interface{}{"amount": int(201)}, "amount"))
	assert.Equal(t, int64(0), int64Field(map[string]interface{}{"amount": "202"}, "amount"), "strings are not money")
	assert.Equal(t, int64(0), int64Field(map[string]interface{}{}, "amount"))

	// stringMapField
	assert.Equal(t, map[string]string{}, stringMapField(nil, "notes"))
	assert.Equal(t, map[string]string{}, stringMapField(map[string]interface{}{"notes": "nope"}, "notes"))
	assert.Equal(t,
		map[string]string{"a": "1"},
		stringMapField(map[string]interface{}{"notes": map[string]string{"a": "1"}}, "notes"))
}

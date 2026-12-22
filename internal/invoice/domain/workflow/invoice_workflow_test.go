package workflow

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/invoice/application"
	"transport-app/internal/invoice/domain/aggregate"
)

func TestInvoiceWorkflow_CanPay(t *testing.T) {
	w := NewInvoiceWorkflow(nil, nil, nil, nil)
	require.NotNil(t, w)
	// Only an open invoice may take money.
	assert.True(t, w.CanPay(aggregate.PaymentStatusPending))
	assert.True(t, w.CanPay(aggregate.PaymentStatusPartiallyPaid))
	// Fully paid or non-payable states must not accept another payment.
	assert.False(t, w.CanPay(aggregate.PaymentStatusPaid))
	assert.False(t, w.CanPay(aggregate.PaymentStatus("void")))
	assert.False(t, w.CanPay(aggregate.PaymentStatus("")))
}

func TestInvoiceWorkflow_GenerateInvoice_ValidatesRequiredIDs(t *testing.T) {
	w := NewInvoiceWorkflow(nil, nil, nil, nil)
	ctx := context.Background()

	// Validation runs before the use case, so nil collaborators are safe.
	id, err := w.GenerateInvoice(ctx, application.GenerateInvoiceCommand{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "booking ID is required")
	assert.Empty(t, id)

	_, err = w.GenerateInvoice(ctx, application.GenerateInvoiceCommand{BookingID: "bk-1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "customer ID is required")
}

package main

// Regression test for audit C-3 wiring: the order->invoice binding store must
// be attached to BOTH use cases on the construction path main() uses. Before
// the fix main() built unbound use cases and injected them over the handler's
// bound ones, so the public /pay/{id}/razorpay/verify route still trusted the
// HMAC tuple alone.

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/config"
	paymentApp "transport-app/internal/payment/application"
	"transport-app/internal/shared/clock"
	"transport-app/internal/shared/id"
	"transport-app/internal/shared/uow"
)

func TestNewRazorpayUseCases_AttachesOrderBinding(t *testing.T) {
	db, err := sql.Open("sqlite", "file:razorpay-wiring?mode=memory&cache=shared")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	_, err = db.Exec(`CREATE TABLE razorpay_orders (
		order_id     TEXT PRIMARY KEY,
		tenant_id    TEXT NOT NULL,
		invoice_id   TEXT NOT NULL,
		amount_paise INTEGER NOT NULL,
		currency     TEXT NOT NULL DEFAULT 'INR',
		created_at   DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP)`)
	require.NoError(t, err)

	sqlUoW := uow.NewSQLUnitOfWork(db)
	realClock := clock.NewRealClock()
	recordUC := paymentApp.NewRecordPaymentUseCase(sqlUoW, id.NewUUIDGenerator(), realClock)
	cfg := &config.Config{RazorpayKeyID: "rzp_test_key", RazorpayKeySecret: "test-secret"}

	orderUC, verifyUC := newRazorpayUseCases(db, sqlUoW, recordUC, cfg, realClock)
	require.True(t, orderUC.HasOrderBinding(), "order creation must persist the order->invoice binding")
	require.True(t, verifyUC.HasOrderBinding(),
		"verify must fail closed against a missing binding; unbound would fail open")

	// Guard semantics: a bare constructor is unbound and main() refuses it.
	require.False(t, paymentApp.NewVerifyRazorpayPaymentUseCase(sqlUoW, recordUC, nil, "s", realClock).HasOrderBinding())
	require.False(t, paymentApp.NewCreateRazorpayOrderUseCase(sqlUoW, nil, "k").HasOrderBinding())
}

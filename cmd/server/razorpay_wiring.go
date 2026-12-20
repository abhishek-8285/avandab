package main

// Razorpay use-case construction, kept in one place so the order->invoice
// binding can never be dropped on one construction path again (audit C-3).
//
// Two wiring rules follow from the 2026-11-18 audit:
//  1. Both the public /pay/{invoiceId}/razorpay/* routes and the authed
//     /api/v1 payment routes must use the SAME bound use-case instances.
//  2. If the binding store is ever missing, verification must fail closed
//     (ErrRazorpayOrderNotBound) instead of trusting the HMAC tuple alone.
//     main() asserts the binding at boot; the helper is covered by
//     cmd/server/razorpay_wiring_test.go.

import (
	"database/sql"

	"transport-app/internal/config"
	paymentApp "transport-app/internal/payment/application"
	paymentSQL "transport-app/internal/payment/infrastructure/persistence/sql"
	"transport-app/internal/payment/razorpay"
	"transport-app/internal/shared/ports"
)

// newRazorpayUseCases builds the order + verify use cases with the persisted
// razorpay_orders binding attached to both.
func newRazorpayUseCases(
	db *sql.DB,
	uow ports.UnitOfWork,
	recordUC *paymentApp.RecordPaymentUseCase,
	cfg *config.Config,
	clock ports.Clock,
) (*paymentApp.CreateRazorpayOrderUseCase, *paymentApp.VerifyRazorpayPaymentUseCase) {
	client := razorpay.NewRazorpayClient(cfg.RazorpayKeyID, cfg.RazorpayKeySecret)
	binding := paymentSQL.NewRazorpayOrderSQLStore(db)
	orderUC := paymentApp.NewCreateRazorpayOrderUseCase(uow, client, cfg.RazorpayKeyID).
		WithOrderBinding(binding)
	verifyUC := paymentApp.NewVerifyRazorpayPaymentUseCase(uow, recordUC, client, cfg.RazorpayKeySecret, clock).
		WithPaymentGateway(client).
		WithOrderBinding(binding)
	return orderUC, verifyUC
}

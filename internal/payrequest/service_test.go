package payrequest

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/db"
	"transport-app/internal/shared"
)

func testContext(tenant string) context.Context {
	return shared.ContextWithTenantID(context.Background(), shared.TenantID(tenant))
}

func newTestService(t *testing.T) (*Service, *sql.DB) {
	t.Helper()
	d, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "payrequest.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	migFS, err := fs.Sub(db.Migrations, "migrations")
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, d, migFS)
	require.NoError(t, err)
	_, err = provider.UpTo(context.Background(), 249)
	require.NoError(t, err)

	_, err = d.Exec(`INSERT INTO tenants (id, name, slug) VALUES
		('tenant-a','Tenant A','tenant-a'), ('tenant-b','Tenant B','tenant-b')`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO customers (id, name, email, phone, tenant_id) VALUES
		('cust-a','Acme Transport','billing@acme.test','+919000000001','tenant-a'),
		('cust-b','Beta Logistics','billing@beta.test','+919000000002','tenant-b')`)
	require.NoError(t, err)
	seedInvoice(t, d, "tenant-a", "inv-a", "INV-A", "cust-a", 1000, 0, "2026-01-15")
	seedInvoice(t, d, "tenant-b", "inv-b", "INV-B", "cust-b", 500, 0, "2026-01-15")
	return NewService(d), d
}

func seedInvoice(t *testing.T, d *sql.DB, tenant, id, number, customer string, total, paid float64, due string) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO invoices
		(id, invoice_number, booking_id, customer_id, subtotal, tax, discount, total,
		 payment_status, tenant_id, paid_amount, due_date, status)
		VALUES (?, ?, ?, ?, ?, 0, 0, ?, 'pending', ?, ?, ?, 'outstanding')`,
		id, number, "bk-"+id, customer, total, total, tenant, paid, due)
	require.NoError(t, err)
}

func countRows(t *testing.T, d *sql.DB, table string) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow("SELECT COUNT(*) FROM "+table).Scan(&n))
	return n
}

func TestRenderMessage_Channels(t *testing.T) {
	due := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	in := RenderInput{
		InvoiceID: "inv-1", InvoiceNumber: "INV-1", CustomerName: "Acme",
		AmountMinor: 100000, DueDate: &due, BaseURL: "https://app.example",
	}
	link := "https://app.example/pay/inv-1"

	email := RenderMessage(in, ChannelEmail)
	assert.Contains(t, email.Subject, "INV-1")
	assert.Contains(t, email.Text, link)
	assert.Contains(t, email.Text, "1000.00")
	assert.Contains(t, email.Text, "15 Jan 2026")
	assert.Contains(t, email.HTML, link)

	wa := RenderMessage(in, ChannelWhatsApp)
	assert.Contains(t, wa.Text, link)
	assert.Contains(t, wa.Text, "1000.00")
	assert.Equal(t, TemplateName, wa.WATemplate)
	assert.Equal(t, link, wa.WAParams["pay_url"])
	assert.Equal(t, []string{"customer_name", "invoice_number", "amount", "due_date", "pay_url"}, wa.WAParamOrder)

	sms := RenderMessage(in, ChannelSMS)
	assert.Contains(t, sms.SMS, "app.example/pay/inv-1")
	assert.Contains(t, sms.SMS, "1000.00")
	assert.NotContains(t, sms.SMS, "https://")
}

func TestSend_IdempotentPerInvoiceChannelDay(t *testing.T) {
	svc, d := newTestService(t)
	ctx := testContext("tenant-a")
	now := time.Date(2026, 1, 10, 9, 0, 0, 0, time.UTC)

	first, err := svc.Send(ctx, SendInput{InvoiceID: "inv-a", Channel: ChannelEmail, BaseURL: "https://app.example", Now: now})
	require.NoError(t, err)
	assert.False(t, first.Duplicate)

	second, err := svc.Send(ctx, SendInput{InvoiceID: "inv-a", Channel: ChannelEmail, BaseURL: "https://app.example", Now: now.Add(2 * time.Hour)})
	require.NoError(t, err)
	assert.True(t, second.Duplicate)
	assert.Equal(t, first.Request.ID, second.Request.ID)
	assert.Equal(t, 1, countRows(t, d, "payment_requests"))
	assert.Equal(t, 1, countRows(t, d, "comm_outbox"))

	// Next day is a new request, not a duplicate.
	third, err := svc.Send(ctx, SendInput{InvoiceID: "inv-a", Channel: ChannelEmail, BaseURL: "https://app.example", Now: now.Add(24 * time.Hour)})
	require.NoError(t, err)
	assert.False(t, third.Duplicate)
	assert.Equal(t, 2, countRows(t, d, "payment_requests"))
}

func TestSend_TenantIsolation(t *testing.T) {
	svc, _ := newTestService(t)
	_, err := svc.Send(testContext("tenant-a"), SendInput{InvoiceID: "inv-b", Channel: ChannelEmail})
	assert.ErrorIs(t, err, ErrInvoiceNotFound)

	_, err = svc.History(testContext("tenant-a"), "inv-b")
	assert.ErrorIs(t, err, ErrInvoiceNotFound)
}

func TestSend_RejectsPaidAndMissingRecipient(t *testing.T) {
	svc, d := newTestService(t)
	_, err := d.Exec(`UPDATE invoices SET payment_status='paid', paid_amount=1000 WHERE id='inv-a'`)
	require.NoError(t, err)
	_, err = svc.Send(testContext("tenant-a"), SendInput{InvoiceID: "inv-a", Channel: ChannelEmail})
	assert.ErrorIs(t, err, ErrInvoicePaid)

	_, err = d.Exec(`UPDATE invoices SET payment_status='pending', paid_amount=0 WHERE id='inv-a'`)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE customers SET phone='' WHERE id='cust-a'`)
	require.NoError(t, err)
	_, err = svc.Send(testContext("tenant-a"), SendInput{InvoiceID: "inv-a", Channel: ChannelSMS})
	assert.ErrorIs(t, err, ErrNoRecipient)
}

func TestResolvePaid_CancelsPendingAndResolvesDelivered(t *testing.T) {
	svc, d := newTestService(t)
	ctx := testContext("tenant-a")
	now := time.Date(2026, 1, 10, 9, 0, 0, 0, time.UTC)
	res, err := svc.Send(ctx, SendInput{InvoiceID: "inv-a", Channel: ChannelEmail, Now: now})
	require.NoError(t, err)

	require.NoError(t, svc.ResolvePaid(ctx, "inv-a"))
	var status string
	require.NoError(t, d.QueryRow(`SELECT status FROM payment_requests WHERE id=?`, res.Request.ID).Scan(&status))
	assert.Equal(t, "cancelled", status)
	var outboxStatus string
	require.NoError(t, d.QueryRow(`SELECT status FROM comm_outbox WHERE id=?`, res.Request.OutboxID).Scan(&outboxStatus))
	assert.Equal(t, "dead", outboxStatus, "a paid invoice must never be chased")

	// Delivered request: sent -> opened -> paid.
	_, err = d.Exec(`UPDATE payment_requests SET status='queued' WHERE id=?`, res.Request.ID)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE comm_outbox SET status='sent' WHERE id=?`, res.Request.OutboxID)
	require.NoError(t, err)
	_, err = svc.History(ctx, "inv-a")
	require.NoError(t, err)
	require.NoError(t, d.QueryRow(`SELECT status FROM payment_requests WHERE id=?`, res.Request.ID).Scan(&status))
	assert.Equal(t, "sent", status)

	require.NoError(t, svc.MarkOpened(ctx, "inv-a"))
	require.NoError(t, svc.ResolvePaid(ctx, "inv-a"))
	require.NoError(t, d.QueryRow(`SELECT status FROM payment_requests WHERE id=?`, res.Request.ID).Scan(&status))
	assert.Equal(t, "paid", status)
}

func TestRunCadence_BeforeDueOnDueOverdueAndDedupe(t *testing.T) {
	svc, d := newTestService(t)
	ctx := testContext("tenant-a")
	now := time.Date(2026, 1, 10, 9, 0, 0, 0, time.UTC)

	require.NoError(t, svc.SaveSettings(ctx, Settings{
		Enabled: true, BeforeDueDays: 3, OverdueCadenceDays: 7, Channels: []string{ChannelEmail},
	}))

	// inv-a is due 2026-01-15: before-due fires on 2026-01-12.
	res, err := svc.RunCadence(ctx, "https://app.example", now)
	require.NoError(t, err)
	assert.True(t, res.Enabled)
	assert.Equal(t, 0, res.Queued)

	res, err = svc.RunCadence(ctx, "https://app.example", time.Date(2026, 1, 12, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.Equal(t, 1, res.Queued)
	assert.Equal(t, TriggerBeforeDue, requestTrigger(t, d))

	res, err = svc.RunCadence(ctx, "https://app.example", time.Date(2026, 1, 12, 18, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.Equal(t, 1, res.Duplicates)

	res, err = svc.RunCadence(ctx, "https://app.example", time.Date(2026, 1, 15, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.Equal(t, 1, res.Queued)
	assert.Equal(t, TriggerOnDue, requestTrigger(t, d))

	// 7 days overdue is the cadence day; 8 days is not.
	res, err = svc.RunCadence(ctx, "https://app.example", time.Date(2026, 1, 22, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.Equal(t, 1, res.Queued)
	assert.Equal(t, TriggerOverdue, requestTrigger(t, d))

	res, err = svc.RunCadence(ctx, "https://app.example", time.Date(2026, 1, 23, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	assert.Equal(t, 0, res.Queued)
}

func requestTrigger(t *testing.T, d *sql.DB) string {
	t.Helper()
	var trigger string
	require.NoError(t, d.QueryRow(`SELECT trigger_kind FROM payment_requests ORDER BY created_at DESC, rowid DESC LIMIT 1`).Scan(&trigger))
	return trigger
}

func TestRunCadence_DisabledIsGated(t *testing.T) {
	svc, d := newTestService(t)
	res, err := svc.RunCadence(testContext("tenant-a"), "https://app.example", time.Now())
	require.NoError(t, err)
	assert.False(t, res.Enabled)
	assert.Equal(t, 0, res.Queued)
	assert.Equal(t, 0, countRows(t, d, "payment_requests"))
}

func TestSettings_DefaultsAndRoundTrip(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := testContext("tenant-a")
	st, err := svc.Settings(ctx)
	require.NoError(t, err)
	assert.False(t, st.Enabled)
	assert.Equal(t, 3, st.BeforeDueDays)
	assert.Equal(t, []string{ChannelEmail, ChannelWhatsApp}, st.Channels)

	in := Settings{Enabled: true, BeforeDueDays: 5, OverdueCadenceDays: 3, Channels: []string{ChannelSMS}}
	require.NoError(t, svc.SaveSettings(ctx, in))
	got, err := svc.Settings(ctx)
	require.NoError(t, err)
	assert.Equal(t, in, got)

	// Other tenants keep the defaults.
	other, err := svc.Settings(testContext("tenant-b"))
	require.NoError(t, err)
	assert.False(t, other.Enabled)

	require.Error(t, svc.SaveSettings(ctx, Settings{OverdueCadenceDays: 0, Channels: []string{ChannelEmail}}))
	require.Error(t, svc.SaveSettings(ctx, Settings{OverdueCadenceDays: 7, Channels: []string{"carrier_pigeon"}}))
}

func TestSend_MultiBillReference(t *testing.T) {
	svc, d := newTestService(t)
	ctx := testContext("tenant-a")
	_, err := d.Exec(`INSERT INTO collection_payment_links (id, tenant_id, customer_id, link_code, status, open_balance_minor)
		VALUES ('link-1','tenant-a','cust-a','PL-9','open',250000)`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO collection_payment_link_bills (id, tenant_id, link_id, invoice_id, amount_due_minor)
		VALUES ('bill-1','tenant-a','link-1','inv-a',250000)`)
	require.NoError(t, err)

	res, err := svc.Send(ctx, SendInput{InvoiceID: "inv-a", Channel: ChannelWhatsApp, BaseURL: "https://app.example"})
	require.NoError(t, err)
	var payload string
	require.NoError(t, d.QueryRow(`SELECT payload_json FROM comm_outbox WHERE id=?`, res.Request.OutboxID).Scan(&payload))
	assert.Contains(t, payload, "PL-9")
	assert.Contains(t, payload, "2500.00")
}

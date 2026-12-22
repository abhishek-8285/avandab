package reconciliation

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

type fakeRecorder struct {
	calls []MatchPayment
	err   error
}

func (f *fakeRecorder) RecordPayment(_ context.Context, p MatchPayment) error {
	if f.err != nil {
		return f.err
	}
	f.calls = append(f.calls, p)
	return nil
}

const testSchema = `
CREATE TABLE tenants (id TEXT PRIMARY KEY, name TEXT NOT NULL);
INSERT INTO tenants (id, name) VALUES ('t1','Tenant One'), ('t2','Tenant Two');
CREATE TABLE reconciliation_items (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL,
    source TEXT NOT NULL,
    source_ref TEXT NOT NULL,
    direction TEXT NOT NULL DEFAULT 'in',
    amount_minor INTEGER NOT NULL,
    currency TEXT NOT NULL DEFAULT 'INR',
    occurred_at DATETIME NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending',
    raw_json TEXT NOT NULL DEFAULT '{}',
    created_at DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at DATETIME NOT NULL DEFAULT (datetime('now'))
);
CREATE UNIQUE INDEX idx_reconciliation_items_source_ref ON reconciliation_items (tenant_id, source, source_ref);
CREATE TABLE reconciliation_proposals (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL,
    item_id TEXT NOT NULL REFERENCES reconciliation_items(id) ON DELETE CASCADE,
    confidence REAL NOT NULL DEFAULT 0,
    match_type TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'proposed',
    target_table TEXT NOT NULL DEFAULT '',
    target_id TEXT NOT NULL DEFAULT '',
    score_details TEXT NOT NULL DEFAULT '{}',
    decided_by TEXT NOT NULL DEFAULT '',
    decided_at DATETIME,
    created_at DATETIME NOT NULL DEFAULT (datetime('now'))
);
CREATE UNIQUE INDEX idx_reconciliation_proposals_accepted_item ON reconciliation_proposals (item_id) WHERE status = 'accepted';
CREATE TABLE invoices (
    id TEXT PRIMARY KEY, invoice_number TEXT NOT NULL, customer_id TEXT NOT NULL,
    total REAL NOT NULL, paid_amount REAL NOT NULL DEFAULT 0,
    payment_status TEXT NOT NULL DEFAULT 'pending', status TEXT NOT NULL DEFAULT 'outstanding',
    created_at DATETIME NOT NULL DEFAULT (datetime('now')), tenant_id TEXT NOT NULL DEFAULT '1'
);
CREATE TABLE payments (
    id TEXT PRIMARY KEY, invoice_id TEXT NOT NULL, payment_date DATETIME NOT NULL,
    amount REAL NOT NULL, method TEXT NOT NULL, reference TEXT,
    tenant_id TEXT NOT NULL DEFAULT '1'
);
CREATE TABLE customers (id TEXT PRIMARY KEY, name TEXT NOT NULL, tenant_id TEXT NOT NULL DEFAULT '1');
`

func newTestService(t *testing.T) (*Service, *sql.DB, *fakeRecorder) {
	t.Helper()
	dsn := "file:" + strings.ReplaceAll(t.Name(), "/", "_") + "?mode=memory&cache=shared"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(testSchema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	rec := &fakeRecorder{}
	return NewService(db, rec), db, rec
}

func seedInvoice(t *testing.T, db *sql.DB, id, number, customer, tenant string, total float64, createdAt time.Time) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO customers (id, name, tenant_id) VALUES (?, ?, ?)
		ON CONFLICT(id) DO NOTHING`, "c-"+id, customer, tenant)
	if err != nil {
		t.Fatalf("seed customer: %v", err)
	}
	_, err = db.Exec(`INSERT INTO invoices (id, invoice_number, customer_id, total, paid_amount, payment_status, created_at, tenant_id)
		VALUES (?, ?, ?, ?, 0, 'pending', ?, ?)`, id, number, "c-"+id, total, createdAt.Format(time.RFC3339), tenant)
	if err != nil {
		t.Fatalf("seed invoice: %v", err)
	}
}

func ingestOne(t *testing.T, svc *Service, tenant, source, ref string, amount int64, occurred time.Time) Item {
	t.Helper()
	if _, err := svc.Ingest(context.Background(), tenant, []IngestRow{{
		Source: source, SourceRef: ref, AmountMinor: amount, OccurredAt: occurred,
	}}); err != nil {
		t.Fatalf("ingest: %v", err)
	}
	items, _, err := svc.ListItems(context.Background(), tenant, "", 10, 0)
	if err != nil || len(items) == 0 {
		t.Fatalf("list after ingest: %v (n=%d)", err, len(items))
	}
	for _, it := range items {
		if it.SourceRef == ref && it.Source == source {
			return it
		}
	}
	t.Fatalf("ingested item %s/%s not found", source, ref)
	return Item{}
}

func findProposal(ps []Proposal, table, target string) *Proposal {
	for i := range ps {
		if ps[i].TargetTable == table && ps[i].TargetID == target {
			return &ps[i]
		}
	}
	return nil
}

func TestIngestIdempotent(t *testing.T) {
	svc, db, _ := newTestService(t)
	ctx := context.Background()
	occurred := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	if _, err := svc.Ingest(ctx, "t1", []IngestRow{{Source: "bank_statement", SourceRef: "UTR-1", AmountMinor: 50000, OccurredAt: occurred}}); err != nil {
		t.Fatalf("first ingest: %v", err)
	}
	// Same (tenant, source, source_ref) with a corrected amount: update, no duplicate.
	if _, err := svc.Ingest(ctx, "t1", []IngestRow{{Source: "bank_statement", SourceRef: "UTR-1", AmountMinor: 60000, OccurredAt: occurred}}); err != nil {
		t.Fatalf("second ingest: %v", err)
	}
	var count int
	var amount int64
	if err := db.QueryRow(`SELECT COUNT(*), MAX(amount_minor) FROM reconciliation_items
		WHERE tenant_id='t1' AND source='bank_statement' AND source_ref='UTR-1'`).Scan(&count, &amount); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 || amount != 60000 {
		t.Fatalf("want 1 row with amount 60000, got %d rows amount %d", count, amount)
	}

	// Same reference from another source and another tenant are distinct rows.
	if _, err := svc.Ingest(ctx, "t1", []IngestRow{{Source: "razorpay", SourceRef: "UTR-1", AmountMinor: 1, OccurredAt: occurred}}); err != nil {
		t.Fatalf("other source: %v", err)
	}
	if _, err := svc.Ingest(ctx, "t2", []IngestRow{{Source: "bank_statement", SourceRef: "UTR-1", AmountMinor: 1, OccurredAt: occurred}}); err != nil {
		t.Fatalf("other tenant: %v", err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM reconciliation_items WHERE source_ref='UTR-1'`).Scan(&count); err != nil {
		t.Fatalf("count all: %v", err)
	}
	if count != 3 {
		t.Fatalf("want 3 distinct rows across source/tenant, got %d", count)
	}
}

func TestIngestRejectsUnknownSource(t *testing.T) {
	svc, _, _ := newTestService(t)
	_, err := svc.Ingest(context.Background(), "t1", []IngestRow{{Source: "nope", SourceRef: "x"}})
	if !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("want ErrInvalidInput, got %v", err)
	}
}

func TestGenerateProposalsRules(t *testing.T) {
	svc, db, _ := newTestService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seedInvoice(t, db, "inv-1", "INV-100", "Acme Logistics", "t1", 500, now)
	if _, err := db.Exec(`INSERT INTO payments (id, invoice_id, payment_date, amount, method, reference, tenant_id)
		VALUES ('pay-1','inv-1',?,100,'bank_transfer','UTR-9','t1')`, now.Format(time.RFC3339)); err != nil {
		t.Fatalf("seed payment: %v", err)
	}

	cases := []struct {
		name       string
		ref        string
		amount     int64
		wantTable  string
		wantTarget string
		wantConf   float64
		wantType   string
	}{
		{"exact invoice reference", "INV-100", 111, "invoices", "inv-1", 0.95, "exact"},
		{"exact payment reference", "UTR-9", 111, "payments", "pay-1", 0.95, "exact"},
		{"amount and date", "NEFT-XYZ", 50000, "invoices", "inv-1", 0.80, "fuzzy"},
		{"customer hint", "ACME LOGISTICS settlement", 111, "invoices", "inv-1", 0.60, "rule"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			it := ingestOne(t, svc, "t1", "bank_statement", tc.ref, tc.amount, now)
			ps, err := svc.GenerateProposals(ctx, "t1", it.ID)
			if err != nil {
				t.Fatalf("generate: %v", err)
			}
			p := findProposal(ps, tc.wantTable, tc.wantTarget)
			if p == nil {
				t.Fatalf("no %s/%s proposal in %+v", tc.wantTable, tc.wantTarget, ps)
			}
			if p.Confidence != tc.wantConf || p.MatchType != tc.wantType {
				t.Fatalf("want confidence %v type %s, got %v %s", tc.wantConf, tc.wantType, p.Confidence, p.MatchType)
			}
			if p.Rationale() == "" {
				t.Fatal("proposal has no rationale")
			}
		})
	}
}

func TestAcceptProposalOneAcceptedPerItem(t *testing.T) {
	svc, db, rec := newTestService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seedInvoice(t, db, "inv-1", "INV-A", "Acme", "t1", 500, now)
	seedInvoice(t, db, "inv-2", "INV-B", "Beta", "t1", 500, now)

	it := ingestOne(t, svc, "t1", "bank_statement", "NEFT-1", 50000, now)
	ps, err := svc.GenerateProposals(ctx, "t1", it.ID)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if len(ps) < 2 {
		t.Fatalf("want at least 2 proposals, got %d", len(ps))
	}

	first, err := svc.AcceptProposal(ctx, AcceptCommand{TenantID: "t1", ProposalID: ps[0].ID, DecidedBy: "admin-1", Reason: "bank ref", ApplyPayment: true})
	if err != nil {
		t.Fatalf("accept first: %v", err)
	}
	if first.Status != "accepted" || first.DecidedBy != "admin-1" || first.DecidedAt == nil {
		t.Fatalf("accepted proposal not marked: %+v", first)
	}
	if len(rec.calls) != 1 {
		t.Fatalf("want 1 payment recorded, got %d", len(rec.calls))
	}

	if _, err := svc.AcceptProposal(ctx, AcceptCommand{TenantID: "t1", ProposalID: ps[1].ID, DecidedBy: "admin-1", ApplyPayment: true}); !errors.Is(err, ErrAlreadyDecided) {
		t.Fatalf("second accept: want ErrAlreadyDecided, got %v", err)
	}
	if len(rec.calls) != 1 {
		t.Fatalf("second accept must not post another payment, got %d", len(rec.calls))
	}
	var accepted int
	if err := db.QueryRow(`SELECT COUNT(*) FROM reconciliation_proposals WHERE item_id=? AND status='accepted'`, it.ID).Scan(&accepted); err != nil {
		t.Fatalf("count accepted: %v", err)
	}
	if accepted != 1 {
		t.Fatalf("want exactly 1 accepted, got %d", accepted)
	}
}

func TestAcceptPaymentTargetDoesNotPostMoney(t *testing.T) {
	svc, db, rec := newTestService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seedInvoice(t, db, "inv-1", "INV-A", "Acme", "t1", 500, now)
	if _, err := db.Exec(`INSERT INTO payments (id, invoice_id, payment_date, amount, method, reference, tenant_id)
		VALUES ('pay-1','inv-1',?,100,'bank_transfer','UTR-9','t1')`, now.Format(time.RFC3339)); err != nil {
		t.Fatalf("seed payment: %v", err)
	}
	it := ingestOne(t, svc, "t1", "bank_statement", "UTR-9", 10000, now)
	ps, err := svc.GenerateProposals(ctx, "t1", it.ID)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	p := findProposal(ps, "payments", "pay-1")
	if p == nil {
		t.Fatalf("no payment proposal: %+v", ps)
	}
	if _, err := svc.AcceptProposal(ctx, AcceptCommand{TenantID: "t1", ProposalID: p.ID, DecidedBy: "admin-1", ApplyPayment: true}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if len(rec.calls) != 0 {
		t.Fatalf("linking an existing payment must not post money, got %d", len(rec.calls))
	}
}

func TestRejectProposal(t *testing.T) {
	svc, db, _ := newTestService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seedInvoice(t, db, "inv-1", "INV-A", "Acme", "t1", 500, now)
	it := ingestOne(t, svc, "t1", "bank_statement", "INV-A", 50000, now)
	ps, err := svc.GenerateProposals(ctx, "t1", it.ID)
	if err != nil || len(ps) == 0 {
		t.Fatalf("generate: %v", err)
	}
	if err := svc.RejectProposal(ctx, "t1", ps[0].ID, "admin-1", "wrong invoice"); err != nil {
		t.Fatalf("reject: %v", err)
	}
	var status string
	if err := db.QueryRow(`SELECT status FROM reconciliation_proposals WHERE id=?`, ps[0].ID).Scan(&status); err != nil {
		t.Fatalf("read: %v", err)
	}
	if status != "rejected" {
		t.Fatalf("want rejected, got %s", status)
	}
	if err := svc.RejectProposal(ctx, "t1", ps[0].ID, "admin-1", "again"); !errors.Is(err, ErrAlreadyDecided) {
		t.Fatalf("second reject: want ErrAlreadyDecided, got %v", err)
	}
}

func TestManualMatchAppliesPayment(t *testing.T) {
	svc, db, rec := newTestService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seedInvoice(t, db, "inv-1", "INV-A", "Acme", "t1", 500, now)
	it := ingestOne(t, svc, "t1", "bank_statement", "NEFT-777", 50000, now)

	p, err := svc.ManualMatch(ctx, ManualMatchCommand{TenantID: "t1", ItemID: it.ID, InvoiceID: "inv-1", DecidedBy: "admin-1", Reason: "checked slip"})
	if err != nil {
		t.Fatalf("manual match: %v", err)
	}
	if p.Status != "accepted" || p.MatchType != "manual" || p.TargetID != "inv-1" {
		t.Fatalf("unexpected proposal: %+v", p)
	}
	if len(rec.calls) != 1 || rec.calls[0].InvoiceID != "inv-1" || rec.calls[0].AmountMinor != 50000 {
		t.Fatalf("payment not applied: %+v", rec.calls)
	}
	var status string
	if err := db.QueryRow(`SELECT status FROM reconciliation_items WHERE id=?`, it.ID).Scan(&status); err != nil {
		t.Fatalf("read item: %v", err)
	}
	if status != "resolved" {
		t.Fatalf("want resolved, got %s", status)
	}
}

func TestManualMatchRejectsForeignInvoice(t *testing.T) {
	svc, db, _ := newTestService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seedInvoice(t, db, "inv-2", "INV-B", "Beta", "t2", 500, now)
	it := ingestOne(t, svc, "t1", "bank_statement", "NEFT-1", 50000, now)
	if _, err := svc.ManualMatch(ctx, ManualMatchCommand{TenantID: "t1", ItemID: it.ID, InvoiceID: "inv-2", DecidedBy: "admin-1"}); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("want ErrTargetNotFound, got %v", err)
	}
}

func TestTenantIsolation(t *testing.T) {
	svc, db, _ := newTestService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seedInvoice(t, db, "inv-1", "INV-A", "Acme", "t1", 500, now)
	it := ingestOne(t, svc, "t1", "bank_statement", "INV-A", 50000, now)
	ps, err := svc.GenerateProposals(ctx, "t1", it.ID)
	if err != nil || len(ps) == 0 {
		t.Fatalf("generate: %v", err)
	}

	if _, _, err := svc.GetItem(ctx, "t2", it.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetItem cross-tenant: want ErrNotFound, got %v", err)
	}
	items, total, err := svc.ListItems(ctx, "t2", "", 10, 0)
	if err != nil || len(items) != 0 || total != 0 {
		t.Fatalf("ListItems cross-tenant leaked: n=%d total=%d err=%v", len(items), total, err)
	}
	if _, err := svc.GenerateProposals(ctx, "t2", it.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GenerateProposals cross-tenant: want ErrNotFound, got %v", err)
	}
	if _, err := svc.AcceptProposal(ctx, AcceptCommand{TenantID: "t2", ProposalID: ps[0].ID, DecidedBy: "x"}); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("AcceptProposal cross-tenant: want ErrProposalNotFound, got %v", err)
	}
	if err := svc.RejectProposal(ctx, "t2", ps[0].ID, "x", "nope"); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("RejectProposal cross-tenant: want ErrProposalNotFound, got %v", err)
	}
	if _, err := svc.ManualMatch(ctx, ManualMatchCommand{TenantID: "t2", ItemID: it.ID, InvoiceID: "inv-1", DecidedBy: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ManualMatch cross-tenant: want ErrNotFound, got %v", err)
	}
}

func TestListItemsOpenExcludesResolved(t *testing.T) {
	svc, db, _ := newTestService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seedInvoice(t, db, "inv-1", "INV-A", "Acme", "t1", 500, now)
	it := ingestOne(t, svc, "t1", "bank_statement", "NEFT-1", 50000, now)

	open, total, err := svc.ListItems(ctx, "t1", "open", 10, 0)
	if err != nil || len(open) != 1 || total != 1 {
		t.Fatalf("want 1 open item, got n=%d total=%d err=%v", len(open), total, err)
	}
	if _, err := svc.ManualMatch(ctx, ManualMatchCommand{TenantID: "t1", ItemID: it.ID, InvoiceID: "inv-1", DecidedBy: "admin-1"}); err != nil {
		t.Fatalf("manual match: %v", err)
	}
	open, total, err = svc.ListItems(ctx, "t1", "open", 10, 0)
	if err != nil || len(open) != 0 || total != 0 {
		t.Fatalf("resolved item must leave the open queue: n=%d total=%d err=%v", len(open), total, err)
	}
	if all, _, _ := svc.ListItems(ctx, "t1", "", 10, 0); len(all) != 1 {
		t.Fatalf("unfiltered list must still show the resolved item, got %d", len(all))
	}
}

func TestIngestValidation(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	cases := []struct {
		name string
		row  IngestRow
	}{
		{"empty ref", IngestRow{Source: "bank_statement"}},
		{"bad direction", IngestRow{Source: "bank_statement", SourceRef: "x", Direction: "sideways"}},
		{"negative amount", IngestRow{Source: "bank_statement", SourceRef: "x", AmountMinor: -1}},
		{"invalid raw json", IngestRow{Source: "bank_statement", SourceRef: "x", RawJSON: "{"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.Ingest(ctx, "t1", []IngestRow{tc.row}); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("want ErrInvalidInput, got %v", err)
			}
		})
	}
	if _, err := svc.Ingest(ctx, "", []IngestRow{{Source: "bank_statement", SourceRef: "x"}}); !errors.Is(err, ErrTenantRequired) {
		t.Fatalf("want ErrTenantRequired, got %v", err)
	}
}

// A recorder failure must leave the item retryable: the proposal is accepted
// but the item is not marked matched/resolved until the money is posted.
func TestAcceptProposalRetriesPaymentAfterRecorderFailure(t *testing.T) {
	svc, db, rec := newTestService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seedInvoice(t, db, "inv-1", "INV-A", "Acme", "t1", 500, now)
	it := ingestOne(t, svc, "t1", "bank_statement", "NEFT-1", 50000, now)
	ps, err := svc.GenerateProposals(ctx, "t1", it.ID)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	p := findProposal(ps, "invoices", "inv-1")
	if p == nil {
		t.Fatalf("no invoice proposal in %+v", ps)
	}

	rec.err = errors.New("recorder down")
	cmd := AcceptCommand{TenantID: "t1", ProposalID: p.ID, DecidedBy: "admin-1", ApplyPayment: true}
	if _, err := svc.AcceptProposal(ctx, cmd); err == nil {
		t.Fatal("want recorder error")
	}
	var status string
	if err := db.QueryRow(`SELECT status FROM reconciliation_items WHERE id = ?`, it.ID).Scan(&status); err != nil {
		t.Fatalf("item status: %v", err)
	}
	if status == "matched" || status == "resolved" {
		t.Fatalf("item settled before payment was recorded: %s", status)
	}
	if len(rec.calls) != 0 {
		t.Fatalf("no payment should be recorded, got %d", len(rec.calls))
	}

	rec.err = nil
	if _, err := svc.AcceptProposal(ctx, cmd); err != nil {
		t.Fatalf("retry after recorder failure: %v", err)
	}
	if len(rec.calls) != 1 {
		t.Fatalf("want exactly 1 payment on retry, got %d", len(rec.calls))
	}
	if err := db.QueryRow(`SELECT status FROM reconciliation_items WHERE id = ?`, it.ID).Scan(&status); err != nil {
		t.Fatalf("item status: %v", err)
	}
	if status != "resolved" {
		t.Fatalf("want resolved after payment, got %s", status)
	}
}

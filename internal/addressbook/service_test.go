package addressbook_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/addressbook"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_addressbook_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	migrationsDir := "../../db/migrations"
	if _, err := os.Stat(migrationsDir); os.IsNotExist(err) {
		for _, cand := range []string{"db/migrations", "../db/migrations", "../../db/migrations"} {
			if _, err := os.Stat(cand); err == nil {
				migrationsDir = cand
				break
			}
		}
	}
	goose.SetLogger(goose.NopLogger())
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, migrationsDir))

	_, err = db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Tenant A', 'tenant-a'),
		('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)
	return db
}

func seedCustomer(t *testing.T, db *sql.DB, tenant, id, name string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO customers (id, tenant_id, name, phone) VALUES ($1,$2,$3,'+919000000000')`, id, tenant, name)
	require.NoError(t, err)
}

func seedFacility(t *testing.T, db *sql.DB, tenant, id, name string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO facilities (id, tenant_id, facility_code, name, facility_type)
		VALUES ($1,$2,$3,$4,'depot')`, id, tenant, "F-"+id, name)
	require.NoError(t, err)
}

func countRows(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(query, args...).Scan(&n))
	return n
}

func TestCreate_DefaultInvariantDedupeAndTags(t *testing.T) {
	db := openTestDB(t)
	svc := addressbook.NewService(db)
	ctx := context.Background()
	seedCustomer(t, db, "tenant-a", "cust-a1", "Alpha Transport")

	in := addressbook.EntryInput{
		PartyType:    addressbook.PartyCustomer,
		CustomerID:   "cust-a1",
		Label:        "Head office",
		AddressLine1: "12 MG Road",
		City:         "Bengaluru",
		Pincode:      "560001",
		IsDefault:    true,
		Tags:         []string{" HQ ", "billing", "hq"},
	}
	first, err := svc.Create(ctx, "tenant-a", in)
	require.NoError(t, err)
	assert.True(t, first.IsDefault)
	assert.Equal(t, []string{"billing", "hq"}, first.Tags)

	in2 := in
	in2.Label = "Warehouse"
	in2.AddressLine1 = "99 Outer Ring Road"
	in2.IsDefault = true
	in2.Tags = nil
	second, err := svc.Create(ctx, "tenant-a", in2)
	require.NoError(t, err)

	gotFirst, err := svc.Get(ctx, "tenant-a", first.ID)
	require.NoError(t, err)
	assert.False(t, gotFirst.IsDefault, "old default must be demoted")
	assert.True(t, second.IsDefault)
	assert.Equal(t, 1, countRows(t, db,
		`SELECT COUNT(*) FROM address_book_entries WHERE tenant_id='tenant-a' AND customer_id='cust-a1' AND is_default=1`))

	// Same party + same address is deduped, not duplicated.
	dup, err := svc.Create(ctx, "tenant-a", in)
	require.NoError(t, err)
	assert.Equal(t, first.ID, dup.ID)
	assert.Equal(t, 2, countRows(t, db, `SELECT COUNT(*) FROM address_book_entries WHERE tenant_id='tenant-a'`))

	// Tag filter and tag vocabulary.
	list, total, err := svc.List(ctx, "tenant-a", addressbook.ListFilter{Tag: "hq"})
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	require.Len(t, list, 1)
	assert.Equal(t, first.ID, list[0].ID)

	tags, err := svc.ListTags(ctx, "tenant-a")
	require.NoError(t, err)
	assert.Equal(t, []string{"billing", "hq"}, tags)

	// Archiving the default leaves the party without a default.
	require.NoError(t, svc.Archive(ctx, "tenant-a", second.ID))
	archived, err := svc.Get(ctx, "tenant-a", second.ID)
	require.NoError(t, err)
	assert.False(t, archived.IsActive)
	assert.False(t, archived.IsDefault)

	// Facility defaults are a separate scope.
	seedFacility(t, db, "tenant-a", "fac-a1", "A Depot")
	f1, err := svc.Create(ctx, "tenant-a", addressbook.EntryInput{PartyType: addressbook.PartyFacility, FacilityID: "fac-a1", Label: "Gate 1", City: "Pune", IsDefault: true})
	require.NoError(t, err)
	f2, err := svc.Create(ctx, "tenant-a", addressbook.EntryInput{PartyType: addressbook.PartyFacility, FacilityID: "fac-a1", Label: "Gate 2", City: "Pune", IsDefault: true})
	require.NoError(t, err)
	gotF1, err := svc.Get(ctx, "tenant-a", f1.ID)
	require.NoError(t, err)
	assert.False(t, gotF1.IsDefault)
	assert.True(t, f2.IsDefault)
}

func TestRecordUsage_CounterAndEventAreTransactional(t *testing.T) {
	db := openTestDB(t)
	svc := addressbook.NewService(db)
	ctx := context.Background()
	seedCustomer(t, db, "tenant-a", "cust-a1", "Alpha")
	entry, err := svc.Create(ctx, "tenant-a", addressbook.EntryInput{
		PartyType: addressbook.PartyCustomer, CustomerID: "cust-a1", AddressLine1: "1 Main St", City: "Pune",
	})
	require.NoError(t, err)

	for i := 0; i < 5; i++ {
		_, err := svc.RecordUsage(ctx, "tenant-a", entry.ID, addressbook.UsageEvent{
			ContextType: string(addressbook.UsageBooking), ContextID: fmt.Sprintf("bk-%d", i), Role: "pickup",
		})
		require.NoError(t, err)
	}
	used, err := svc.Get(ctx, "tenant-a", entry.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(5), used.UsageCount)
	require.NotNil(t, used.LastUsedAt)
	assert.Equal(t, 5, countRows(t, db, `SELECT COUNT(*) FROM address_book_usage_events WHERE entry_id=$1`, entry.ID))

	// Fail the counter update after the event insert: the whole transaction
	// must roll back, leaving neither the 6th event nor an advanced counter.
	_, err = db.Exec(`CREATE TRIGGER abort_usage_update BEFORE UPDATE OF usage_count ON address_book_entries
		WHEN NEW.usage_count > 5 BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	require.NoError(t, err)
	_, err = svc.RecordUsage(ctx, "tenant-a", entry.ID, addressbook.UsageEvent{ContextType: "manual", Role: "contact"})
	require.Error(t, err)

	after, err := svc.Get(ctx, "tenant-a", entry.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(5), after.UsageCount)
	assert.Equal(t, 5, countRows(t, db, `SELECT COUNT(*) FROM address_book_usage_events WHERE entry_id=$1`, entry.ID))

	// Rejecting an unknown context happens before any write.
	_, err = svc.RecordUsage(ctx, "tenant-a", entry.ID, addressbook.UsageEvent{ContextType: "carrier"})
	require.ErrorIs(t, err, addressbook.ErrValidation)
}

func TestAnalytics_TopUsedPerCustomerAndDormant(t *testing.T) {
	db := openTestDB(t)
	svc := addressbook.NewService(db)
	ctx := context.Background()
	seedCustomer(t, db, "tenant-a", "cust-a1", "Alpha")
	seedCustomer(t, db, "tenant-a", "cust-a2", "Beta")

	hot, err := svc.Create(ctx, "tenant-a", addressbook.EntryInput{PartyType: addressbook.PartyCustomer, CustomerID: "cust-a1", AddressLine1: "Hot St", City: "Pune"})
	require.NoError(t, err)
	cold, err := svc.Create(ctx, "tenant-a", addressbook.EntryInput{PartyType: addressbook.PartyCustomer, CustomerID: "cust-a1", AddressLine1: "Cold St", City: "Pune"})
	require.NoError(t, err)
	stale, err := svc.Create(ctx, "tenant-a", addressbook.EntryInput{PartyType: addressbook.PartyCustomer, CustomerID: "cust-a2", AddressLine1: "Stale St", City: "Pune"})
	require.NoError(t, err)

	for i := 0; i < 3; i++ {
		_, err := svc.RecordUsage(ctx, "tenant-a", hot.ID, addressbook.UsageEvent{ContextType: "trip", ContextID: "trip-1"})
		require.NoError(t, err)
	}
	_, err = svc.RecordUsage(ctx, "tenant-a", stale.ID, addressbook.UsageEvent{
		ContextType: "manual", UsedAt: time.Now().Add(-120 * 24 * time.Hour),
	})
	require.NoError(t, err)
	_ = cold

	top, err := svc.MostUsed(ctx, "tenant-a", 10)
	require.NoError(t, err)
	require.NotEmpty(t, top)
	assert.Equal(t, hot.ID, top[0].ID)

	perCustomer, err := svc.CustomerUsage(ctx, "tenant-a")
	require.NoError(t, err)
	require.Len(t, perCustomer, 2)
	assert.Equal(t, "cust-a1", perCustomer[0].CustomerID)
	assert.Equal(t, 2, perCustomer[0].EntryCount)
	assert.Equal(t, int64(3), perCustomer[0].UsageCount)

	cutoff := time.Now().Add(-90 * 24 * time.Hour)
	dormant, err := svc.Dormant(ctx, "tenant-a", cutoff, 10)
	require.NoError(t, err)
	ids := make([]string, len(dormant))
	for i, e := range dormant {
		ids[i] = e.ID
	}
	assert.Contains(t, ids, cold.ID)
	assert.Contains(t, ids, stale.ID)
	assert.NotContains(t, ids, hot.ID)

	summary, err := svc.Summary(ctx, "tenant-a", cutoff)
	require.NoError(t, err)
	assert.Equal(t, 3, summary.ActiveEntries)
	assert.Equal(t, int64(4), summary.TotalUsage)
	assert.Equal(t, 2, summary.DormantEntries)
	assert.Equal(t, 0, summary.ArchivedEntries)
}

func TestTenantIsolation(t *testing.T) {
	db := openTestDB(t)
	svc := addressbook.NewService(db)
	ctx := context.Background()
	seedCustomer(t, db, "tenant-a", "cust-a1", "Alpha")
	seedCustomer(t, db, "tenant-b", "cust-b1", "Beta")

	entry, err := svc.Create(ctx, "tenant-a", addressbook.EntryInput{
		PartyType: addressbook.PartyCustomer, CustomerID: "cust-a1", AddressLine1: "A St", City: "Pune", Tags: []string{"hq"},
	})
	require.NoError(t, err)

	_, err = svc.Get(ctx, "tenant-b", entry.ID)
	require.ErrorIs(t, err, addressbook.ErrNotFound)
	_, err = svc.Update(ctx, "tenant-b", entry.ID, addressbook.EntryInput{Label: "hijack"})
	require.ErrorIs(t, err, addressbook.ErrNotFound)
	require.ErrorIs(t, svc.Archive(ctx, "tenant-b", entry.ID), addressbook.ErrNotFound)
	require.ErrorIs(t, svc.SetTags(ctx, "tenant-b", entry.ID, []string{"x"}), addressbook.ErrNotFound)
	_, err = svc.RecordUsage(ctx, "tenant-b", entry.ID, addressbook.UsageEvent{ContextType: "manual"})
	require.ErrorIs(t, err, addressbook.ErrNotFound)

	list, total, err := svc.List(ctx, "tenant-b", addressbook.ListFilter{})
	require.NoError(t, err)
	assert.Equal(t, 0, total)
	assert.Empty(t, list)

	tags, err := svc.ListTags(ctx, "tenant-b")
	require.NoError(t, err)
	assert.Empty(t, tags)

	// A cross-tenant party reference is rejected as not found.
	_, err = svc.Create(ctx, "tenant-a", addressbook.EntryInput{
		PartyType: addressbook.PartyCustomer, CustomerID: "cust-b1", AddressLine1: "B St",
	})
	require.ErrorIs(t, err, addressbook.ErrNotFound)

	// Missing tenant fails closed.
	_, _, err = svc.List(ctx, "", addressbook.ListFilter{})
	require.ErrorIs(t, err, addressbook.ErrTenantRequired)
}

func TestUpdate_KeepsPartyAndNormalizes(t *testing.T) {
	db := openTestDB(t)
	svc := addressbook.NewService(db)
	ctx := context.Background()
	seedCustomer(t, db, "tenant-a", "cust-a1", "Alpha")
	entry, err := svc.Create(ctx, "tenant-a", addressbook.EntryInput{
		PartyType: addressbook.PartyCustomer, CustomerID: "cust-a1", AddressLine1: "A St", City: "Pune",
	})
	require.NoError(t, err)

	updated, err := svc.Update(ctx, "tenant-a", entry.ID, addressbook.EntryInput{
		PartyType: addressbook.PartyFacility, FacilityID: "ignored",
		Label: "  Main gate ", AddressLine1: " B St ", City: "Mumbai", IsDefault: true,
		Tags: []string{"Receiving"},
	})
	require.NoError(t, err)
	assert.Equal(t, addressbook.PartyCustomer, updated.PartyType)
	assert.Equal(t, "cust-a1", updated.CustomerID)
	assert.Empty(t, updated.FacilityID)
	assert.Equal(t, "Main gate", updated.Label)
	assert.Equal(t, "B St", updated.AddressLine1)
	assert.True(t, updated.IsDefault)
	assert.Equal(t, []string{"receiving"}, updated.Tags)

	_, err = svc.Update(ctx, "tenant-a", entry.ID, addressbook.EntryInput{PartyType: addressbook.PartyCustomer, CustomerID: "cust-a1", ContactEmail: "not-an-email"})
	require.True(t, errors.Is(err, addressbook.ErrValidation))
}

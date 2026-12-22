package client

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("client_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared")
	require.NoError(t, err)

	dir := "../../db/migrations"
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("migrations dir: %v", err)
	}
	goose.SetLogger(goose.NopLogger())
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, dir))
	_, err = db.Exec(`INSERT INTO tenants (id, name, slug) VALUES
		('t-1','Tenant One','t-1'), ('t-2','Tenant Two','t-2')`)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func mustClient(t *testing.T, svc *Service, tenant, code string) *Client {
	t.Helper()
	c, err := svc.Create(context.Background(), tenant, CreateClientInput{
		Code: code, Name: "Client " + code, BillingCycle: BillingMonthly, CreditLimit: 10000,
	})
	require.NoError(t, err)
	return c
}

func TestClientTenantIsolation(t *testing.T) {
	db := testDB(t)
	svc := NewService(db)
	ctx := context.Background()

	c1 := mustClient(t, svc, "t-1", "acme")
	c2 := mustClient(t, svc, "t-2", "beta")

	got, err := svc.Get(ctx, "t-1", c1.ID)
	require.NoError(t, err)
	assert.Equal(t, "t-1", got.TenantID)

	_, err = svc.Get(ctx, "t-1", c2.ID)
	assert.ErrorIs(t, err, ErrNotFound, "cross-tenant read must 404")

	list, total, err := svc.List(ctx, "t-1", Filter{})
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	assert.Equal(t, []string{c1.ID}, []string{list[0].ID})

	_, err = svc.AddContract(ctx, "t-1", c2.ID, CreateContractInput{AgreementNumber: "X", ValidFrom: time.Now()})
	assert.ErrorIs(t, err, ErrNotFound, "cross-tenant write must be rejected")
}

func TestContractValidityGate(t *testing.T) {
	db := testDB(t)
	svc := NewService(db)
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	svc.WithClock(func() time.Time { return now })

	expired := mustClient(t, svc, "t-1", "expired")
	active := mustClient(t, svc, "t-1", "active")
	unmanaged := mustClient(t, svc, "t-1", "unmanaged")

	_, err := svc.AddContract(ctx, "t-1", expired.ID, CreateContractInput{
		AgreementNumber: "A-OLD", ValidFrom: now.Add(-48 * time.Hour), ValidTo: ptr(now.Add(-24 * time.Hour)),
	})
	require.NoError(t, err)
	_, err = svc.AddContract(ctx, "t-1", active.ID, CreateContractInput{
		AgreementNumber: "A-NEW", ValidFrom: now.Add(-time.Hour), ValidTo: ptr(now.Add(24 * time.Hour)),
	})
	require.NoError(t, err)

	t.Setenv("CLIENT_CONTRACT_GATE", "false")
	assert.NoError(t, svc.CheckClientContract(ctx, "t-1", expired.ID), "gate disabled by config")

	t.Setenv("CLIENT_CONTRACT_GATE", "true")
	assert.ErrorIs(t, svc.CheckClientContract(ctx, "t-1", expired.ID), ErrContractExpired)
	assert.NoError(t, svc.CheckClientContract(ctx, "t-1", active.ID))
	assert.NoError(t, svc.CheckClientContract(ctx, "t-1", unmanaged.ID), "no agreements = not yet managed")
	assert.NoError(t, svc.CheckClientContract(ctx, "t-1", ""), "legacy booking without client")
}

func TestMarginByClientAndLane(t *testing.T) {
	db := testDB(t)
	svc := NewService(db)
	ctx := context.Background()
	c := mustClient(t, svc, "t-1", "acme")
	other := mustClient(t, svc, "t-2", "other")

	exec := func(q string, args ...any) {
		t.Helper()
		_, err := db.Exec(q, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO customers (id, name, phone, tenant_id) VALUES ('cust-1','Shipper','999','t-1')`)
	exec(`INSERT INTO routes (id, tenant_id, source, destination, distance, estimated_hours, standard_fare) VALUES ('r-1','t-1','Pune','Mumbai',150,3,4500)`)
	exec(`INSERT INTO bookings (id, booking_number, customer_id, pickup_date, route_id, vehicle_type, price, status, tenant_id, client_id)
		VALUES ('b-1','BK-1','cust-1',datetime('now'),'r-1','truck',1000,'confirmed','t-1',?)`, c.ID)
	exec(`INSERT INTO trips (id, trip_number, booking_id, route_id, departure_time, tenant_id)
		VALUES ('tr-1','TR-1','b-1','r-1',datetime('now'),'t-1')`)
	exec(`INSERT INTO driver_expenses (id, trip_id, expense_type, amount, tenant_id)
		VALUES ('e-1','tr-1','fuel',400,'t-1')`)

	rows, err := svc.Margin(ctx, "t-1", MarginFilter{ClientID: c.ID})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, c.ID, rows[0].ClientID)
	assert.Equal(t, "Pune -> Mumbai", rows[0].Lane)
	assert.Equal(t, 1, rows[0].Bookings)
	assert.InDelta(t, 1000, rows[0].Revenue, 0.001)
	assert.InDelta(t, 400, rows[0].Cost, 0.001)
	assert.InDelta(t, 600, rows[0].Margin, 0.001)

	rows, err = svc.Margin(ctx, "t-1", MarginFilter{ClientID: other.ID})
	require.NoError(t, err)
	assert.Empty(t, rows, "tenant-scoped margin must not leak another tenant's client")
}

func ptr[T any](v T) *T { return &v }

package orderintake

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

func newTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_orderintake_%d_%s", time.Now().UnixNano(), strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	dir := "../../db/migrations"
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		dir = "db/migrations"
	}
	goose.SetLogger(goose.NopLogger())
	_ = goose.SetDialect("sqlite")
	require.NoError(t, goose.Up(db, dir))
	return db
}

type seqIDs struct{ n int }

func (s *seqIDs) next() string { s.n++; return fmt.Sprintf("oi-%d", s.n) }

type fakeCreator struct {
	calls int
	reqs  []BookingRequest
	id    string
	err   error
}

func (f *fakeCreator) CreateBooking(_ context.Context, req BookingRequest) (string, error) {
	f.calls++
	f.reqs = append(f.reqs, req)
	if f.err != nil {
		return "", f.err
	}
	if f.id == "" {
		return "bk-1", nil
	}
	return f.id, nil
}

func fixedClock() time.Time { return time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC) }

func newSvc(t *testing.T, creator BookingCreator) (*Service, *sql.DB) {
	t.Helper()
	db := newTestDB(t)
	return NewService(NewRepository(db), creator, (&seqIDs{}).next, fixedClock), db
}

func seedCustomerRoute(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO customers (id, name, phone, tenant_id)
		VALUES ('cust-1', 'Acme Logistics', '9990000001', '1')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO routes (id, source, destination, distance, estimated_hours, standard_fare, tenant_id)
		VALUES ('route-1', 'Mumbai', 'Pune', 150, 3, 5000, '1')`)
	require.NoError(t, err)
}

func apiRow() map[string]any {
	return map[string]any{
		"order_id":       "PO-100",
		"customer":       "Acme Logistics",
		"consignor":      "Acme Warehouse",
		"consignee":      "Buyer Ltd",
		"pickup_address": "Mumbai",
		"drop_address":   "Pune",
		"cargo":          "Steel coils",
		"weight_kg":      "1200",
		"quantity":       "2",
		"value":          "₹45,000",
		"pickup_date":    "21/12/2026",
		"delivery_date":  "23/12/2026",
		"priority":       "HIGH",
		"vehicle_type":   "truck",
	}
}

// One mapping template per source: API JSON paths, normalized CSV headers and
// the email envelope + body fields all land on the same canonical fields.
func TestOrderIntake_MappingPerChannel(t *testing.T) {
	t.Run("api", func(t *testing.T) {
		got := MapPayload(DefaultMapping(ChannelAPI), apiRow())
		assert.Equal(t, "PO-100", got["external_reference"])
		assert.Equal(t, "Acme Logistics", got["customer"])
		assert.Equal(t, "Mumbai", got["pickup_address"])
		assert.Equal(t, "1200", got["weight_kg"])
		assert.Equal(t, "21/12/2026", got["requested_pickup_date"])
	})
	t.Run("api nested path", func(t *testing.T) {
		m := Mapping{"customer": {"order.party.name"}, "pickup_address": {"stops.0.address"}}
		payload := map[string]any{
			"order": map[string]any{"party": map[string]any{"name": "Acme"}},
			"stops": []any{map[string]any{"address": "Mumbai"}},
		}
		got := MapPayload(m, payload)
		assert.Equal(t, "Acme", got["customer"])
		assert.Equal(t, "Mumbai", got["pickup_address"])
	})
	t.Run("csv", func(t *testing.T) {
		rows, err := ParseCSV(strings.NewReader(
			"Order No,Party,Pickup Address,Destination,Goods,Weight (kg),Qty,Value,Pickup Date\n" +
				"PO-200,Acme Logistics,Mumbai,Pune,Steel,900,3,12000,2026-12-22\n"))
		require.NoError(t, err)
		require.Len(t, rows, 1)
		got := MapPayload(DefaultMapping(ChannelCSV), rows[0])
		assert.Equal(t, "PO-200", got["external_reference"])
		assert.Equal(t, "Acme Logistics", got["customer"])
		assert.Equal(t, "900", got["weight_kg"])
		assert.Equal(t, "2026-12-22", got["requested_pickup_date"])
	})
	t.Run("email", func(t *testing.T) {
		in, payload, err := ParseEmail(strings.NewReader(`{
			"from":"ops@acme.example","subject":"New order",
			"body":"customer: Acme Logistics\npickup address: Mumbai\ndrop: Pune\ncargo: Steel\nweight: 500 kg\npickup date: 2026-12-24",
			"message_id":"msg-1","tenant_id":"1"}`))
		require.NoError(t, err)
		assert.Equal(t, "msg-1", in.MessageID)
		got := MapPayload(DefaultMapping(ChannelEmail), payload)
		assert.Equal(t, "New order", got["external_reference"])
		assert.Equal(t, "Acme Logistics", got["customer"])
		assert.Equal(t, "Mumbai", got["pickup_address"])
		assert.Equal(t, "Pune", got["drop_address"])
		assert.Equal(t, "2026-12-24", got["requested_pickup_date"])
		assert.Contains(t, got["notes"], "customer: Acme")
	})
}

func TestOrderIntake_ValidationTypedErrors(t *testing.T) {
	env, errs := Normalize(map[string]string{
		"customer":              "",
		"pickup_address":        "Pune",
		"drop_address":          "Pune",
		"cargo_description":     "",
		"weight_kg":             "heavy",
		"quantity":              "1.5",
		"declared_value":        "-4",
		"requested_pickup_date": "31/02/2026",
		"priority":              "asap",
	})
	require.NotEmpty(t, errs)
	assert.Equal(t, "normal", env.Priority, "invalid priority keeps the default")

	byField := map[string][]string{}
	for _, e := range errs {
		byField[e.Field] = append(byField[e.Field], e.Code)
	}
	assert.Contains(t, byField["customer"], "required")
	assert.Contains(t, byField["cargo_description"], "required")
	assert.Contains(t, byField["drop_address"], "same_as_pickup")
	assert.Contains(t, byField["weight_kg"], "invalid_number")
	assert.Contains(t, byField["quantity"], "invalid_number")
	assert.Contains(t, byField["declared_value"], "negative")
	assert.Contains(t, byField["requested_pickup_date"], "invalid_date")
	assert.Contains(t, byField["priority"], "invalid_enum")

	// A valid row normalizes dates and amounts.
	env, errs = Normalize(map[string]string{
		"customer": "Acme", "pickup_address": "Mumbai", "drop_address": "Pune",
		"cargo_description": "Steel", "weight_kg": "1,200", "declared_value": "₹45,000",
		"requested_pickup_date": "21/12/2026", "priority": "urgent",
	})
	require.Empty(t, errs)
	assert.Equal(t, "2026-12-21", env.RequestedPickupDate)
	require.NotNil(t, env.WeightKG)
	assert.Equal(t, 1200.0, *env.WeightKG)
	require.NotNil(t, env.DeclaredValue)
	assert.Equal(t, 45000.0, *env.DeclaredValue)
	assert.Equal(t, "urgent", env.Priority)
}

func ingestAPI(t *testing.T, svc *Service, row map[string]any, key string) IngestResult {
	t.Helper()
	res, err := svc.Ingest(context.Background(), IngestInput{
		TenantID: "1", Channel: ChannelAPI, Rows: []map[string]any{row}, IdempotencyKey: key,
	})
	require.NoError(t, err)
	require.Len(t, res, 1)
	return res[0]
}

func TestOrderIntake_DedupeAndIdempotency(t *testing.T) {
	svc, _ := newSvc(t, &fakeCreator{})

	first := ingestAPI(t, svc, apiRow(), "webhook-1")
	assert.Equal(t, StatusValidated, first.Order.Status)
	assert.False(t, first.Replay)

	// Same idempotency key: replay, same row.
	again := ingestAPI(t, svc, apiRow(), "webhook-1")
	assert.True(t, again.Replay)
	assert.Equal(t, first.Order.ID, again.Order.ID)

	// Same external reference, new key: duplicate.
	row2 := apiRow()
	row2["weight_kg"] = "999"
	dupRef := ingestAPI(t, svc, row2, "webhook-2")
	assert.True(t, dupRef.Duplicate)
	assert.Equal(t, first.Order.ID, dupRef.Order.ID)

	// No external reference: identical content dedupes by hash.
	hashRow := apiRow()
	delete(hashRow, "order_id")
	h1 := ingestAPI(t, svc, hashRow, "")
	h2 := ingestAPI(t, svc, hashRow, "")
	assert.True(t, h2.Replay || h2.Duplicate, "identical reference-less content resolves to the first row")
	assert.Equal(t, h1.Order.ID, h2.Order.ID)

	orders, err := svc.List(context.Background(), "1", "", 10, 0)
	require.NoError(t, err)
	assert.Len(t, orders, 2, "replays and duplicates never create rows")
}

func TestOrderIntake_ConversionLinksBooking(t *testing.T) {
	creator := &fakeCreator{id: "bk-42"}
	svc, db := newSvc(t, creator)
	seedCustomerRoute(t, db)

	res := ingestAPI(t, svc, apiRow(), "conv-1")
	require.Equal(t, StatusValidated, res.Order.Status)

	converted, err := svc.Convert(context.Background(), "1", res.Order.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusConverted, converted.Status)
	assert.Equal(t, "bk-42", converted.BookingID)
	assert.NotNil(t, converted.ConvertedAt)

	require.Equal(t, 1, creator.calls)
	req := creator.reqs[0]
	assert.Equal(t, "cust-1", req.CustomerID, "customer name resolves inside the tenant")
	assert.Equal(t, "route-1", req.RouteID, "pickup/drop resolve to a tenant route")
	assert.Equal(t, "2026-12-21", req.PickupDate)
	assert.Equal(t, int64(2), req.Passengers)
	assert.Equal(t, 45000.0, req.Price)
	require.NotNil(t, req.CargoWeight)
	assert.Equal(t, 1200.0, *req.CargoWeight)
	assert.Equal(t, "order-intake:"+res.Order.ID, req.IdempotencyKey)
	assert.Contains(t, req.Notes, "PO-100")

	// Converting again is idempotent: no second booking.
	again, err := svc.Convert(context.Background(), "1", res.Order.ID)
	require.NoError(t, err)
	assert.Equal(t, "bk-42", again.BookingID)
	assert.Equal(t, 1, creator.calls)
}

func TestOrderIntake_RejectedRows(t *testing.T) {
	creator := &fakeCreator{}
	svc, db := newSvc(t, creator)
	seedCustomerRoute(t, db)

	// Invalid envelope: staged rejected, conversion refuses.
	bad := apiRow()
	bad["pickup_date"] = ""
	res := ingestAPI(t, svc, bad, "bad-1")
	assert.Equal(t, StatusRejected, res.Order.Status)
	require.NotEmpty(t, res.Order.Errors)
	_, err := svc.Convert(context.Background(), "1", res.Order.ID)
	assert.ErrorIs(t, err, ErrState)

	// Valid envelope but unknown customer: conversion rejects with a reason.
	unknown := apiRow()
	unknown["customer"] = "Nobody Ltd"
	unknown["order_id"] = "PO-UNKNOWN"
	res = ingestAPI(t, svc, unknown, "unknown-1")
	require.Equal(t, StatusValidated, res.Order.Status)
	_, err = svc.Convert(context.Background(), "1", res.Order.ID)
	assert.ErrorIs(t, err, ErrUnresolved)
	assert.Equal(t, 0, creator.calls)

	stored, err := svc.Get(context.Background(), "1", res.Order.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusRejected, stored.Status)
	assert.Contains(t, stored.RejectReason, "customer")

	// Operator rejection of a still-valid row.
	valid := apiRow()
	valid["order_id"] = "PO-REJECT"
	res = ingestAPI(t, svc, valid, "reject-1")
	rejected, err := svc.Reject(context.Background(), "1", res.Order.ID, "duplicate PO")
	require.NoError(t, err)
	assert.Equal(t, StatusRejected, rejected.Status)
	assert.Equal(t, "duplicate PO", rejected.RejectReason)
}

func TestOrderIntake_TenantIsolation(t *testing.T) {
	svc, _ := newSvc(t, &fakeCreator{})
	res := ingestAPI(t, svc, apiRow(), "tenant-1")

	_, err := svc.Get(context.Background(), "2", res.Order.ID)
	assert.ErrorIs(t, err, ErrNotFound, "another tenant's id looks missing")

	list, err := svc.List(context.Background(), "2", "", 10, 0)
	require.NoError(t, err)
	assert.Empty(t, list)

	counts, err := svc.Counts(context.Background(), "1")
	require.NoError(t, err)
	assert.Equal(t, 1, counts[StatusValidated])
}

package tyre_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/tyre"
)

type rfidFixture struct {
	db      *sql.DB
	svc     *tyre.RFIDService
	tyreSvc *tyre.Service
	ctx     context.Context
	t1      *tyre.Tyre
	t2      *tyre.Tyre
	tb      *tyre.Tyre
}

// newRFIDFixture seeds two tyres in tenant-a and one in tenant-b.
func newRFIDFixture(t *testing.T) *rfidFixture {
	t.Helper()
	db := newTestTyreDB(t)
	repo := tyre.NewSQLRepository(db)
	f := &rfidFixture{
		db:      db,
		svc:     tyre.NewRFIDService(repo),
		tyreSvc: tyre.NewService(repo),
		ctx:     context.Background(),
	}
	mk := func(tenant, serial string) *tyre.Tyre {
		ty, err := f.tyreSvc.CreateTyre(f.ctx, tenant, tyre.CreateTyreInput{
			SerialNumber: serial, Brand: "MRF", Size: "295/80R22.5",
		})
		require.NoError(t, err)
		return ty
	}
	f.t1 = mk("tenant-a", "RFID-T1")
	f.t2 = mk("tenant-a", "RFID-T2")
	f.tb = mk("tenant-b", "RFID-TB")
	return f
}

func (f *rfidFixture) reader(t *testing.T, tenant, code string) *tyre.RFIDReader {
	t.Helper()
	rd, err := f.svc.CreateReader(f.ctx, tenant, tyre.CreateRFIDReaderInput{Code: code, ReaderType: tyre.RFIDReaderGate})
	require.NoError(t, err)
	return rd
}

func timePtr(t time.Time) *time.Time { return &t }

func TestRFID_BindingLifecycleUniqueness(t *testing.T) {
	f := newRFIDFixture(t)
	svc, ctx := f.svc, f.ctx

	// One active tag per tyre: rebinding retires the previous tag.
	tag1, err := svc.BindTag(ctx, "tenant-a", tyre.BindRFIDTagInput{TyreID: f.t1.ID, EPC: "epc-0001"})
	require.NoError(t, err)
	assert.Equal(t, "EPC-0001", tag1.EPC, "EPC normalized")

	tag2, err := svc.BindTag(ctx, "tenant-a", tyre.BindRFIDTagInput{TyreID: f.t1.ID, EPC: "EPC-0002"})
	require.NoError(t, err)

	tags, err := svc.ListTags(ctx, "tenant-a", f.t1.ID)
	require.NoError(t, err)
	require.Len(t, tags, 2)
	active := 0
	for _, tag := range tags {
		if tag.Status == tyre.RFIDTagActive {
			active++
			assert.Equal(t, tag2.ID, tag.ID)
		} else {
			assert.Equal(t, tag1.ID, tag.ID)
			assert.NotNil(t, tag.UnboundAt)
		}
	}
	assert.Equal(t, 1, active)

	// One active binding per EPC.
	_, err = svc.BindTag(ctx, "tenant-a", tyre.BindRFIDTagInput{TyreID: f.t2.ID, EPC: "EPC-0002"})
	assert.ErrorIs(t, err, tyre.ErrRFIDTagEPCInUse)

	// Retiring frees the EPC for another tyre.
	require.NoError(t, svc.RetireTag(ctx, "tenant-a", tag2.ID))
	rebound, err := svc.BindTag(ctx, "tenant-a", tyre.BindRFIDTagInput{TyreID: f.t2.ID, EPC: "EPC-0002"})
	require.NoError(t, err)
	assert.Equal(t, f.t2.ID, rebound.TyreID)

	// Cross-tenant misses are indistinguishable from missing rows.
	err = svc.RetireTag(ctx, "tenant-b", rebound.ID)
	assert.ErrorIs(t, err, tyre.ErrRFIDTagNotFound)

	// Unknown tyre 404s.
	_, err = svc.BindTag(ctx, "tenant-a", tyre.BindRFIDTagInput{TyreID: "tyre-nope", EPC: "EPC-9"})
	assert.ErrorIs(t, err, tyre.ErrRFIDTyreNotFound)
}

func TestRFID_ReaderRegistry(t *testing.T) {
	f := newRFIDFixture(t)
	svc, ctx := f.svc, f.ctx

	rd := f.reader(t, "tenant-a", "GATE-01")
	assert.Equal(t, tyre.RFIDReaderGate, rd.ReaderType)
	assert.Equal(t, tyre.RFIDReaderActive, rd.Status)

	// Duplicate code in the same tenant conflicts.
	_, err := svc.CreateReader(ctx, "tenant-a", tyre.CreateRFIDReaderInput{Code: "GATE-01"})
	assert.ErrorIs(t, err, tyre.ErrRFIDReaderExists)

	// Invalid enum rejected before SQL.
	_, err = svc.CreateReader(ctx, "tenant-a", tyre.CreateRFIDReaderInput{Code: "X1", ReaderType: "satellite"})
	assert.Error(t, err)

	updated, err := svc.SetReaderStatus(ctx, "tenant-a", rd.ID, tyre.RFIDReaderMaintenance)
	require.NoError(t, err)
	assert.Equal(t, tyre.RFIDReaderMaintenance, updated.Status)

	// Tenant isolation: tenant-b cannot see or mutate tenant-a's reader.
	listB, err := svc.ListReaders(ctx, "tenant-b")
	require.NoError(t, err)
	assert.Empty(t, listB)
	_, err = svc.SetReaderStatus(ctx, "tenant-b", rd.ID, tyre.RFIDReaderInactive)
	assert.ErrorIs(t, err, tyre.ErrRFIDReaderNotFound)
}

func TestRFID_MismatchReasonsAndIdempotentIngest(t *testing.T) {
	f := newRFIDFixture(t)
	svc, ctx := f.svc, f.ctx

	_, err := f.tyreSvc.MountTyre(ctx, "tenant-a", f.t1.ID, tyre.MountTyreInput{
		VehicleID: "veh-1", AxlePosition: "FL", MountOdometerKM: 50000,
	})
	require.NoError(t, err)
	reader := f.reader(t, "tenant-a", "GATE-02")

	base := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	read := func(epc string, at time.Time, vehicleID, expectedTyre string) *tyre.RFIDRead {
		t.Helper()
		r, _, err := svc.IngestRead(ctx, "tenant-a", tyre.IngestRFIDReadInput{
			ReaderID: reader.ID, EPC: epc, ReadAt: timePtr(at),
			VehicleID: vehicleID, ExpectedTyreID: expectedTyre,
		})
		require.NoError(t, err)
		require.NotNil(t, r)
		return r
	}

	// Unknown tag (never bound).
	r := read("EPC-UNKNOWN", base, "", "")
	assert.Equal(t, tyre.RFIDMatchMismatch, r.MatchStatus)
	assert.Equal(t, tyre.RFIDMismatchUnknownTag, r.MismatchReason)

	tag, err := svc.BindTag(ctx, "tenant-a", tyre.BindRFIDTagInput{TyreID: f.t1.ID, EPC: "EPC-BOUND"})
	require.NoError(t, err)

	// Tag is fine but the tyre sits on another vehicle.
	r = read("EPC-BOUND", base.Add(1*time.Minute), "veh-2", "")
	assert.Equal(t, tyre.RFIDMismatchTyreOnOtherVehicle, r.MismatchReason)

	// The reader expected a different tyre.
	r = read("EPC-BOUND", base.Add(2*time.Minute), "", f.t2.ID)
	assert.Equal(t, tyre.RFIDMismatchTagBoundToOtherTyre, r.MismatchReason)

	// Matching vehicle context is a clean read.
	r = read("EPC-BOUND", base.Add(3*time.Minute), "veh-1", f.t1.ID)
	assert.Equal(t, tyre.RFIDMatchMatched, r.MatchStatus)
	assert.Empty(t, r.MismatchReason)
	assert.Equal(t, f.t1.ID, *r.TyreID)

	// Idempotent on (reader, EPC, read_at): a retry inserts nothing.
	retry, inserted, err := svc.IngestRead(ctx, "tenant-a", tyre.IngestRFIDReadInput{
		ReaderID: reader.ID, EPC: "EPC-BOUND", ReadAt: timePtr(base.Add(3 * time.Minute)),
	})
	require.NoError(t, err)
	assert.False(t, inserted)
	require.NotNil(t, retry)
	assert.Equal(t, r.ID, retry.ID)
	var readCount int
	require.NoError(t, f.db.QueryRow(`SELECT COUNT(*) FROM tyre_rfid_reads WHERE reader_id = $1 AND epc = 'EPC-BOUND'`, reader.ID).Scan(&readCount))
	assert.Equal(t, 3, readCount, "three distinct timestamps so far, the retry collapsed")

	// Scrapped tyre.
	_, err = f.tyreSvc.ScrapTyre(ctx, "tenant-a", f.t1.ID, tyre.ScrapTyreInput{Reason: "sidewall cut"})
	require.NoError(t, err)
	r = read("EPC-BOUND", base.Add(4*time.Minute), "", "")
	assert.Equal(t, tyre.RFIDMismatchTyreScrapped, r.MismatchReason)

	// Retired tag.
	require.NoError(t, svc.RetireTag(ctx, "tenant-a", tag.ID))
	r = read("EPC-BOUND", base.Add(5*time.Minute), "", "")
	assert.Equal(t, tyre.RFIDMismatchTagRetired, r.MismatchReason)

	// Exception queue is tenant-scoped.
	exceptions, total, err := svc.ListExceptions(ctx, "tenant-a", 50, 0)
	require.NoError(t, err)
	assert.Equal(t, 5, total, "unknown, other-vehicle, other-tyre, scrapped, retired")
	assert.Len(t, exceptions, 5)
	exceptionsB, totalB, err := svc.ListExceptions(ctx, "tenant-b", 50, 0)
	require.NoError(t, err)
	assert.Equal(t, 0, totalB)
	assert.Empty(t, exceptionsB)
}

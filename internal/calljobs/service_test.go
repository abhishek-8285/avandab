package calljobs_test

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

	"transport-app/internal/calljobs"
	driverapp "transport-app/internal/driver/application"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_calljobs_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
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

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := db.Exec(query, args...)
	require.NoError(t, err)
}

func countRows(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(query, args...).Scan(&n))
	return n
}

// seedOffer creates a driver, vehicle, customer, route, booking, trip and an
// offered dispatch offer, all in one tenant.
func seedOffer(t *testing.T, db *sql.DB, tenant, suffix, driverPhone, emergencyPhone string) (driverID, offerID string) {
	t.Helper()
	driverID = "drv-" + suffix
	offerID = "off-" + suffix
	bookingID := "bk-" + suffix
	tripID := "trip-" + suffix
	vehicleID := "veh-" + suffix
	customerID := "cust-" + suffix
	routeID := "rte-" + suffix

	mustExec(t, db, `INSERT INTO drivers (id, driver_id, first_name, last_name, phone, emergency_contact_phone, tenant_id)
		VALUES ($1, $1, 'Test', 'Driver', $2, $3, $4)`, driverID, driverPhone, emergencyPhone, tenant)
	mustExec(t, db, `INSERT INTO vehicles (id, registration_number, vehicle_number, vehicle_type, capacity, status, tenant_id)
		VALUES ($1, $2, $2, 'truck', 1000, 'available', $3)`, vehicleID, "MH12"+suffix, tenant)
	mustExec(t, db, `INSERT INTO customers (id, tenant_id, name, phone) VALUES ($1, $2, $3, '+919000000000')`,
		customerID, tenant, "Customer "+suffix)
	mustExec(t, db, `INSERT INTO routes (id, source, destination, distance, estimated_hours, standard_fare, tenant_id, source_normalized, dest_normalized)
		VALUES ($1, $2, $3, 150, 3, 5000, $4, $2, $3)`, routeID, "Pune "+suffix, "Mumbai "+suffix, tenant)
	mustExec(t, db, `INSERT INTO bookings (id, booking_number, customer_id, pickup_date, route_id, vehicle_type, price, status, tenant_id)
		VALUES ($1, $2, $3, datetime('now'), $4, 'truck', 5000, 'confirmed', $5)`,
		bookingID, "BKG-"+suffix, customerID, routeID, tenant)
	mustExec(t, db, `INSERT INTO trips (id, trip_number, booking_id, route_id, departure_time, status, tenant_id)
		VALUES ($1, $2, $3, $4, datetime('now'), 'scheduled', $5)`,
		tripID, "TRIP-"+suffix, bookingID, routeID, tenant)
	mustExec(t, db, `INSERT INTO dispatch_offers (id, tenant_id, booking_id, driver_id, vehicle_id, status, offered_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, 'offered', datetime('now'), datetime('now', '+15 minutes'))`,
		offerID, tenant, bookingID, driverID, vehicleID)
	return driverID, offerID
}

type fakeProvider struct {
	sid        string
	err        error
	calls      int
	lastReq    calljobs.CallRequest
	validToken string
}

func (f *fakeProvider) Name() string { return "fake" }

func (f *fakeProvider) PlaceCall(_ context.Context, req calljobs.CallRequest) (string, error) {
	f.calls++
	f.lastReq = req
	if f.err != nil {
		return "", f.err
	}
	f.sid = fmt.Sprintf("CA-%d", f.calls)
	return f.sid, nil
}

func (f *fakeProvider) ValidateWebhook(_ string, _ map[string]string, signature string) error {
	if f.validToken != "" && signature != f.validToken {
		return calljobs.ErrInvalidWebhookSignature
	}
	return nil
}

func newTestService(t *testing.T, db *sql.DB, provider calljobs.Provider, now *time.Time) *calljobs.Service {
	t.Helper()
	opts := calljobs.Options{
		Provider:       provider,
		DriverCommands: driverapp.NewDriverAppService(db),
		MaxAttempts:    2,
		BackoffBase:    time.Minute,
	}
	if now != nil {
		opts.Now = func() time.Time { return *now }
	}
	return calljobs.NewService(db, opts)
}

func TestCreateFromOffer_PhoneResolutionOneLiveCallAndTenantScope(t *testing.T) {
	db := openTestDB(t)
	svc := newTestService(t, db, &fakeProvider{}, nil)
	ctx := context.Background()

	driverID, offerID := seedOffer(t, db, "tenant-a", "a1", "+919876543210", "+919800000000")

	job, err := svc.CreateFromOffer(ctx, calljobs.CreateFromOfferInput{TenantID: "tenant-a", OfferID: offerID})
	require.NoError(t, err)
	assert.Equal(t, driverID, job.RecipientID)
	assert.Equal(t, "+919876543210", job.RecipientPhone)
	assert.Equal(t, "driver_profile", job.PhoneResolutionSource)
	assert.Equal(t, calljobs.JobQueued, job.Status)
	assert.Equal(t, "fake", job.Provider)

	// One live call per offer.
	_, err = svc.CreateFromOffer(ctx, calljobs.CreateFromOfferInput{TenantID: "tenant-a", OfferID: offerID})
	assert.ErrorIs(t, err, calljobs.ErrLiveCallExists)

	// The partial unique index now owns dispatch_ai uniqueness: a second live
	// dispatch call cannot even be inserted behind the service's back.
	_, err = db.Exec(`INSERT INTO call_jobs (id, tenant_id, purpose, dispatch_offer_id, recipient_type,
		recipient_id, recipient_phone, provider, status, next_attempt_at)
		VALUES ('cj-dup', 'tenant-a', 'dispatch_ai', $1, 'driver', $2, '+919876543210', 'fake', 'queued', datetime('now'))`,
		offerID, driverID)
	require.Error(t, err, "uq_call_jobs_dispatch_live rejects a second live dispatch call")

	// The trigger path still guards any live call for the offer, including a
	// purpose outside the index predicate.
	mustExec(t, db, `INSERT INTO call_jobs (id, tenant_id, purpose, dispatch_offer_id, recipient_type,
		recipient_id, recipient_phone, provider, status, next_attempt_at)
		VALUES ('cj-racer', 'tenant-a', 'alert_ivr', $1, 'driver', $2, '+919876543210', 'fake', 'queued', datetime('now'))`,
		offerID, driverID)
	_, err = svc.Trigger(ctx, "tenant-a", job.ID)
	assert.ErrorIs(t, err, calljobs.ErrLiveCallExists)

	// Cross-tenant read looks like a missing row.
	_, err = svc.Get(ctx, "tenant-b", job.ID)
	assert.ErrorIs(t, err, calljobs.ErrNotFound)
	jobsB, err := svc.List(ctx, "tenant-b", calljobs.ListFilter{})
	require.NoError(t, err)
	assert.Empty(t, jobsB)

	// Emergency contact is the fallback when the profile phone is empty.
	_, offerNoPhone := seedOffer(t, db, "tenant-a", "a2", "", "+919811111111")
	fallback, err := svc.CreateFromOffer(ctx, calljobs.CreateFromOfferInput{TenantID: "tenant-a", OfferID: offerNoPhone})
	require.NoError(t, err)
	assert.Equal(t, "+919811111111", fallback.RecipientPhone)
	assert.Equal(t, "fallback", fallback.PhoneResolutionSource)

	// Manual override wins.
	_, offerManual := seedOffer(t, db, "tenant-a", "a3", "+919822222222", "")
	manual, err := svc.CreateFromOffer(ctx, calljobs.CreateFromOfferInput{
		TenantID: "tenant-a", OfferID: offerManual, ManualPhone: "+919833333333", RecipientName: "Dispatcher Pick",
	})
	require.NoError(t, err)
	assert.Equal(t, "+919833333333", manual.RecipientPhone)
	assert.Equal(t, "manual", manual.PhoneResolutionSource)
	assert.Equal(t, "Dispatcher Pick", manual.RecipientName)

	// No phone anywhere fails honestly.
	_, offerNone := seedOffer(t, db, "tenant-a", "a4", "", "")
	_, err = svc.CreateFromOffer(ctx, calljobs.CreateFromOfferInput{TenantID: "tenant-a", OfferID: offerNone})
	assert.ErrorIs(t, err, calljobs.ErrNoPhone)

	// Missing tenant is rejected.
	_, err = svc.CreateFromOffer(ctx, calljobs.CreateFromOfferInput{OfferID: offerID})
	assert.ErrorIs(t, err, calljobs.ErrTenantRequired)
}

func TestIntentAccept_AppliesThroughDriverCommandOnce(t *testing.T) {
	db := openTestDB(t)
	provider := &fakeProvider{}
	svc := newTestService(t, db, provider, nil)
	ctx := context.Background()

	driverID, offerID := seedOffer(t, db, "tenant-a", "accept", "+919876543210", "")
	job, err := svc.CreateFromOffer(ctx, calljobs.CreateFromOfferInput{TenantID: "tenant-a", OfferID: offerID})
	require.NoError(t, err)

	att, err := svc.Trigger(ctx, "tenant-a", job.ID)
	require.NoError(t, err)
	require.NotEmpty(t, att.ProviderCallID)

	callback := calljobs.CallbackEvent{
		ProviderCallID: att.ProviderCallID,
		Status:         "in-progress",
		DTMF:           "1",
	}
	got, err := svc.HandleCallback(ctx, callback)
	require.NoError(t, err)
	assert.Equal(t, calljobs.IntentAccept, got.Intent)

	detail, err := svc.Detail(ctx, "tenant-a", job.ID)
	require.NoError(t, err)
	assert.Equal(t, calljobs.JobCompleted, detail.Job.Status)
	assert.Equal(t, "accepted", detail.Job.Outcome)
	assert.Contains(t, detail.Job.DispatchEffect, "accepted")

	// The offer moved only through the driver command path.
	var offerStatus, channel, reason string
	require.NoError(t, db.QueryRow(`SELECT status, COALESCE(response_channel,''), COALESCE(response_reason,'')
		FROM dispatch_offers WHERE id = $1`, offerID).Scan(&offerStatus, &channel, &reason))
	assert.Equal(t, "accepted", offerStatus)
	assert.Equal(t, "ivr", channel)
	assert.Equal(t, "accept", reason)
	var tripDriver string
	require.NoError(t, db.QueryRow(`SELECT driver_id FROM trips WHERE booking_id = 'bk-accept'`).Scan(&tripDriver))
	assert.Equal(t, driverID, tripDriver)

	// Duplicate provider callback is a no-op: same effect, one command row.
	_, err = svc.HandleCallback(ctx, callback)
	require.NoError(t, err)
	detail2, err := svc.Detail(ctx, "tenant-a", job.ID)
	require.NoError(t, err)
	assert.Equal(t, detail.Job.DispatchEffect, detail2.Job.DispatchEffect)
	assert.Equal(t, 1, countRows(t, db, `SELECT COUNT(*) FROM driver_commands WHERE command_id = $1`,
		"calljob:"+job.ID+":accept"))
	assert.Equal(t, 1, countRows(t, db, `SELECT COUNT(*) FROM call_attempts WHERE job_id = $1`, job.ID))
}

func TestIntentDeclineAndCallback(t *testing.T) {
	db := openTestDB(t)
	provider := &fakeProvider{}
	svc := newTestService(t, db, provider, nil)
	ctx := context.Background()

	_, offerID := seedOffer(t, db, "tenant-a", "decline", "+919876543210", "")
	job, err := svc.CreateFromOffer(ctx, calljobs.CreateFromOfferInput{TenantID: "tenant-a", OfferID: offerID})
	require.NoError(t, err)
	att, err := svc.Trigger(ctx, "tenant-a", job.ID)
	require.NoError(t, err)

	got, err := svc.HandleCallback(ctx, calljobs.CallbackEvent{
		ProviderCallID: att.ProviderCallID, Status: "in-progress", DTMF: "2",
	})
	require.NoError(t, err)
	assert.Equal(t, calljobs.IntentDecline, got.Intent)
	detail, err := svc.Detail(ctx, "tenant-a", job.ID)
	require.NoError(t, err)
	assert.Equal(t, "declined", detail.Job.Outcome)

	var status string
	require.NoError(t, db.QueryRow(`SELECT status FROM dispatch_offers WHERE id = $1`, offerID).Scan(&status))
	assert.Equal(t, "rejected", status)

	// Callback request keeps the offer untouched.
	_, offerCallback := seedOffer(t, db, "tenant-a", "callback", "+919876543210", "")
	jobCb, err := svc.CreateFromOffer(ctx, calljobs.CreateFromOfferInput{TenantID: "tenant-a", OfferID: offerCallback})
	require.NoError(t, err)
	attCb, err := svc.Trigger(ctx, "tenant-a", jobCb.ID)
	require.NoError(t, err)
	_, err = svc.HandleCallback(ctx, calljobs.CallbackEvent{
		ProviderCallID: attCb.ProviderCallID, Status: "in-progress", Speech: "please call me back later",
	})
	require.NoError(t, err)
	detailCb, err := svc.Detail(ctx, "tenant-a", jobCb.ID)
	require.NoError(t, err)
	assert.Equal(t, "callback_requested", detailCb.Job.Outcome)
	require.NoError(t, db.QueryRow(`SELECT status FROM dispatch_offers WHERE id = $1`, offerCallback).Scan(&status))
	assert.Equal(t, "offered", status)
}

func TestRetryBackoffAndMaxAttempts(t *testing.T) {
	db := openTestDB(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	provider := &fakeProvider{err: errors.New("provider down")}
	svc := newTestService(t, db, provider, &now)
	ctx := context.Background()

	_, offerID := seedOffer(t, db, "tenant-a", "retry", "+919876543210", "")
	job, err := svc.CreateFromOffer(ctx, calljobs.CreateFromOfferInput{TenantID: "tenant-a", OfferID: offerID})
	require.NoError(t, err)

	_, err = svc.Trigger(ctx, "tenant-a", job.ID)
	require.Error(t, err)

	detail, err := svc.Detail(ctx, "tenant-a", job.ID)
	require.NoError(t, err)
	assert.Equal(t, calljobs.JobQueued, detail.Job.Status)
	assert.Equal(t, 1, detail.Job.Attempts)
	require.NotNil(t, detail.Job.NextAttemptAt)
	assert.True(t, detail.Job.NextAttemptAt.After(now))

	// Not due yet.
	dialed, err := svc.RunDue(ctx, 10)
	require.NoError(t, err)
	assert.Equal(t, 0, dialed)

	// Due: second (and last) attempt fails -> terminal.
	now = now.Add(2 * time.Minute)
	dialed, err = svc.RunDue(ctx, 10)
	require.Error(t, err)      // the provider failure is reported, not swallowed
	assert.Equal(t, 0, dialed) // trigger failed, but the job was attempted
	detail, err = svc.Detail(ctx, "tenant-a", job.ID)
	require.NoError(t, err)
	assert.Equal(t, 2, detail.Job.Attempts)
	assert.Equal(t, calljobs.JobFailed, detail.Job.Status)
	assert.Nil(t, detail.Job.NextAttemptAt)
	assert.Len(t, detail.Attempts, 2)

	// A terminal job cannot be dialed again.
	_, err = svc.Trigger(ctx, "tenant-a", job.ID)
	assert.ErrorIs(t, err, calljobs.ErrNotDialable)
}

func TestNoAnswerCallbackSchedulesRetry(t *testing.T) {
	db := openTestDB(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	provider := &fakeProvider{}
	svc := newTestService(t, db, provider, &now)
	ctx := context.Background()

	_, offerID := seedOffer(t, db, "tenant-a", "noans", "+919876543210", "")
	job, err := svc.CreateFromOffer(ctx, calljobs.CreateFromOfferInput{TenantID: "tenant-a", OfferID: offerID})
	require.NoError(t, err)
	att, err := svc.Trigger(ctx, "tenant-a", job.ID)
	require.NoError(t, err)

	_, err = svc.HandleCallback(ctx, calljobs.CallbackEvent{ProviderCallID: att.ProviderCallID, Status: "no-answer"})
	require.NoError(t, err)
	detail, err := svc.Detail(ctx, "tenant-a", job.ID)
	require.NoError(t, err)
	assert.Equal(t, calljobs.JobQueued, detail.Job.Status)
	require.NotNil(t, detail.Job.NextAttemptAt)
	assert.Equal(t, calljobs.AttemptNoAnswer, detail.Attempts[0].Status)

	// Duplicate no-answer callback must not push the job further.
	_, err = svc.HandleCallback(ctx, calljobs.CallbackEvent{ProviderCallID: att.ProviderCallID, Status: "no-answer"})
	require.NoError(t, err)
	detail2, err := svc.Detail(ctx, "tenant-a", job.ID)
	require.NoError(t, err)
	assert.Equal(t, *detail.Job.NextAttemptAt, *detail2.Job.NextAttemptAt)
}

func TestCancelIsTenantScopedAndTerminal(t *testing.T) {
	db := openTestDB(t)
	svc := newTestService(t, db, &fakeProvider{}, nil)
	ctx := context.Background()

	_, offerID := seedOffer(t, db, "tenant-a", "cancel", "+919876543210", "")
	job, err := svc.CreateFromOffer(ctx, calljobs.CreateFromOfferInput{TenantID: "tenant-a", OfferID: offerID})
	require.NoError(t, err)

	// Another tenant cannot cancel (or even see) the job.
	_, err = svc.Cancel(ctx, "tenant-b", job.ID)
	assert.ErrorIs(t, err, calljobs.ErrNotFound)

	cancelled, err := svc.Cancel(ctx, "tenant-a", job.ID)
	require.NoError(t, err)
	assert.Equal(t, calljobs.JobCancelled, cancelled.Status)

	// Idempotent, but a completed job is not cancellable.
	again, err := svc.Cancel(ctx, "tenant-a", job.ID)
	require.NoError(t, err)
	assert.Equal(t, calljobs.JobCancelled, again.Status)

	mustExec(t, db, `UPDATE call_jobs SET status = 'completed' WHERE id = $1`, job.ID)
	_, err = svc.Cancel(ctx, "tenant-a", job.ID)
	assert.ErrorIs(t, err, calljobs.ErrNotCancellable)
}

func TestParseIntent(t *testing.T) {
	cases := []struct {
		dtmf, speech string
		want         string
		eta          int
	}{
		{"1", "", calljobs.IntentAccept, 0},
		{"2", "", calljobs.IntentDecline, 0},
		{"3", "", calljobs.IntentCallback, 0},
		{"4", "", calljobs.IntentETA, 0},
		{"", "yes I accept the trip", calljobs.IntentAccept, 0},
		{"", "sorry, cannot take it", calljobs.IntentDecline, 0},
		{"", "call me back", calljobs.IntentCallback, 0},
		{"", "eta 25 minutes", calljobs.IntentETA, 25},
		{"", "what is the weather", "", 0},
	}
	for _, c := range cases {
		got := calljobs.ParseIntent(c.dtmf, c.speech)
		assert.Equal(t, c.want, got.Kind, "dtmf=%q speech=%q", c.dtmf, c.speech)
		assert.Equal(t, c.eta, got.ETAMinutes, "dtmf=%q speech=%q", c.dtmf, c.speech)
	}
}

func TestTwilioProvider_FailsClosedAndVerifiesSignature(t *testing.T) {
	ctx := context.Background()
	unconfigured := calljobs.NewTwilioProvider(calljobs.TwilioConfig{})
	_, err := unconfigured.PlaceCall(ctx, calljobs.CallRequest{To: "+919876543210", TwiMLURL: "https://example.test/twiml"})
	assert.ErrorIs(t, err, calljobs.ErrProviderNotConfigured)
	assert.ErrorIs(t, unconfigured.ValidateWebhook("https://example.test/hook", nil, "sig"), calljobs.ErrProviderNotConfigured)

	configured := calljobs.NewTwilioProvider(calljobs.TwilioConfig{
		AccountSID: "AC123", AuthToken: "secret", FromNumber: "+911234567890",
	})
	params := map[string]string{"CallSid": "CA123", "CallStatus": "ringing"}
	url := "https://example.test/api/v1/call-jobs/webhook/twilio"
	sig := calljobs.SignTwilioWebhook("secret", url, params)
	require.NoError(t, configured.ValidateWebhook(url, params, sig))
	assert.ErrorIs(t, configured.ValidateWebhook(url, params, "tampered"), calljobs.ErrInvalidWebhookSignature)
	assert.ErrorIs(t, configured.ValidateWebhook(url, map[string]string{"CallSid": "CA123", "CallStatus": "completed"}, sig), calljobs.ErrInvalidWebhookSignature)

	// Non-E.164 recipients are rejected before any API call.
	_, err = configured.PlaceCall(ctx, calljobs.CallRequest{To: "9876543210", TwiMLURL: "https://example.test/twiml"})
	assert.Error(t, err)
}

func TestMigrationsContainCallJobs(t *testing.T) {
	db := openTestDB(t)
	for _, table := range []string{"call_jobs", "call_attempts"} {
		var one int
		err := db.QueryRow(`SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = $1`, table).Scan(&one)
		require.NoError(t, err, table)
	}
	cols := []string{}
	rows, err := db.Query(`PRAGMA table_info(dispatch_offers)`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		require.NoError(t, rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk))
		cols = append(cols, name)
	}
	assert.Contains(t, cols, "response_channel")
	assert.Contains(t, cols, "response_reason")
}

// A crash after the dialing CAS leaves the job in 'dialing'; RunDue must
// reclaim it instead of stranding it forever.
func TestRunDueReclaimsStaleDialing(t *testing.T) {
	db := openTestDB(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	provider := &fakeProvider{}
	svc := newTestService(t, db, provider, &now)
	ctx := context.Background()

	_, offerID := seedOffer(t, db, "tenant-a", "stale", "+919876543210", "")
	job, err := svc.CreateFromOffer(ctx, calljobs.CreateFromOfferInput{TenantID: "tenant-a", OfferID: offerID})
	require.NoError(t, err)

	// Simulate the crash window: claimed for dialing, never finished.
	mustExec(t, db, `UPDATE call_jobs SET status = 'dialing', updated_at = $1 WHERE id = $2`,
		now.Add(-10*time.Minute), job.ID)

	dialed, err := svc.RunDue(ctx, 10)
	require.NoError(t, err)
	assert.Equal(t, 1, dialed)
	assert.Equal(t, 1, provider.calls)
}

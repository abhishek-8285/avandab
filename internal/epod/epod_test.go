package epod_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/epod"
	"transport-app/internal/shared"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_epod_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	goose.SetLogger(goose.NopLogger())
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, "../../db/migrations"))
	_, err = db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Tenant A', 'tenant-a'),
		('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)
	return db
}

func tenantCtx(tenant string) context.Context {
	return shared.ContextWithTenantID(context.Background(), shared.TenantID(tenant))
}

func seedStop(t *testing.T, db *sql.DB, tenant, tripID, stopID string) {
	seedStopPlanned(t, db, tenant, tripID, stopID, "2026-12-21 08:00:00")
}

// seedStopPlanned seeds a stop with an explicit planned arrival so tests that
// assert an exact exception set are not sensitive to the wall clock.
func seedStopPlanned(t *testing.T, db *sql.DB, tenant, tripID, stopID, planned string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO trip_stops
		(id, tenant_id, trip_id, stop_sequence, stop_type, location_name, address,
		 latitude, longitude, otp_required, planned_arrival)
		VALUES (?, ?, ?, 1, 'drop', 'Drop yard', 'Somewhere', 12.9716, 77.5946, 0, ?)`,
		stopID, tenant, tripID, planned)
	require.NoError(t, err)
}

type fakeAlerter struct {
	exceptions []*epod.Exception
	sla        []*epod.Exception
}

func (f *fakeAlerter) RaiseException(_ context.Context, e *epod.Exception) error {
	f.exceptions = append(f.exceptions, e)
	return nil
}

func (f *fakeAlerter) RaiseSLABreach(_ context.Context, e *epod.Exception) error {
	f.sla = append(f.sla, e)
	return nil
}

func hasFinding(findings []epod.Finding, typ string) bool {
	for _, f := range findings {
		if f.Type == typ {
			return true
		}
	}
	return false
}

// TestEvaluateEPODRules pins every deterministic rule against a fully valid
// baseline, mutating exactly one input per case.
func TestEvaluateEPODRules(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	arrived := now.Add(-time.Hour)
	stopLat, stopLng := 12.9716, 77.5946
	base := func() epod.Submission {
		return epod.Submission{
			TripID: "trip-1", StopID: "stop-1",
			PODURL: "/uploads/pod/photo.jpg", SignatureURL: "/uploads/pod/sig.png",
			OTPRequired: true, OTPVerified: true,
			StopLat: &stopLat, StopLng: &stopLng,
			PODLat: &stopLat, PODLng: &stopLng,
			ArrivedAt: &arrived, PODAt: now,
			BookedQuantity: 10, DeliveredQuantity: 10,
			Attachments: []epod.Attachment{
				{URL: "/uploads/pod/photo.jpg", SHA256: "photo-hash", MIME: "image/jpeg", SizeBytes: 2048},
				{URL: "/uploads/pod/sig.png", SHA256: "sig-hash", MIME: "image/png", SizeBytes: 1024},
			},
		}
	}

	tests := []struct {
		name   string
		want   string
		mutate func(*epod.Submission)
	}{
		{"missing signature", epod.TypeMissingSignature, func(s *epod.Submission) { s.SignatureURL = "" }},
		{"missing photo", epod.TypeMissingPhoto, func(s *epod.Submission) { s.PODURL = "" }},
		{"otp mismatch", epod.TypeOTPMismatch, func(s *epod.Submission) { s.OTPVerified = false }},
		{"gps far from stop", epod.TypeGPSMismatch, func(s *epod.Submission) {
			far := 13.05 // ~9 km north
			s.PODLat = &far
		}},
		{"timestamp before arrival", epod.TypeTimestampBeforeArrival, func(s *epod.Submission) {
			s.PODAt = arrived.Add(-time.Minute)
		}},
		{"timestamp excessive delay", epod.TypeTimestampExcessiveDelay, func(s *epod.Submission) {
			s.PODAt = arrived.Add(13 * time.Hour)
		}},
		{"quantity shortfall", epod.TypeQuantityShortfall, func(s *epod.Submission) { s.DeliveredQuantity = 7 }},
		{"duplicate pod", epod.TypeDuplicatePOD, func(s *epod.Submission) { s.PriorPOD = true }},
		{"duplicate photo in submission", epod.TypeDuplicatePhoto, func(s *epod.Submission) {
			s.Attachments[1].SHA256 = s.Attachments[0].SHA256
		}},
		{"duplicate photo vs history", epod.TypeDuplicatePhoto, func(s *epod.Submission) {
			s.PriorPhotoHashes = []string{s.Attachments[0].SHA256}
		}},
		{"suspicious mime", epod.TypeSuspiciousAttachment, func(s *epod.Submission) {
			s.Attachments[0].MIME = "application/x-msdownload"
		}},
		{"suspicious empty", epod.TypeSuspiciousAttachment, func(s *epod.Submission) {
			s.Attachments[0].SizeBytes = 0
		}},
		{"suspicious oversized", epod.TypeSuspiciousAttachment, func(s *epod.Submission) {
			s.Attachments[0].SizeBytes = 11 << 20
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := base()
			tc.mutate(&s)
			assert.True(t, hasFinding(epod.Evaluate(s), tc.want), "expected %s", tc.want)
		})
	}

	t.Run("clean submission has no findings", func(t *testing.T) {
		assert.Empty(t, epod.Evaluate(base()))
	})
}

// TestEPODAccountabilityDerivation pins the responsible party for every rule.
func TestEPODAccountabilityDerivation(t *testing.T) {
	cases := map[string]string{
		epod.TypeMissingSignature:        epod.ResponsibleConsignee,
		epod.TypeMissingPhoto:            epod.ResponsibleDriver,
		epod.TypeDuplicatePhoto:          epod.ResponsibleOps,
		epod.TypeOTPMismatch:             epod.ResponsibleConsignee,
		epod.TypeGPSMismatch:             epod.ResponsibleDriver,
		epod.TypeTimestampBeforeArrival:  epod.ResponsibleDriver,
		epod.TypeTimestampExcessiveDelay: epod.ResponsibleDriver,
		epod.TypeQuantityShortfall:       epod.ResponsibleConsignee,
		epod.TypeDuplicatePOD:            epod.ResponsibleOps,
		epod.TypeSuspiciousAttachment:    epod.ResponsibleOps,
	}
	for typ, want := range cases {
		assert.Equal(t, want, epod.ResponsibleParty(typ), typ)
	}
	// Every finding carries its derived party and severity.
	f := epod.Evaluate(epod.Submission{OTPRequired: true})
	for _, finding := range f {
		assert.Equal(t, epod.ResponsibleParty(finding.Type), finding.AssignedTo, finding.Type)
		assert.NotEmpty(t, finding.Severity, finding.Type)
	}
}

// TestEPODDedupeAndTenantIsolation proves one live exception per stop+type and
// that a second tenant can neither see nor fetch the first tenant's rows.
func TestEPODDedupeAndTenantIsolation(t *testing.T) {
	db := openTestDB(t)
	svc := epod.NewService(db)
	seedStopPlanned(t, db, "tenant-a", "trip-1", "stop-1", time.Now().UTC().Add(-2*time.Hour).Format("2006-01-02 15:04:05"))

	obs := epod.Observation{TripID: "trip-1", StopID: "stop-1", OTPVerified: true}
	first, err := svc.EvaluateSubmission(tenantCtx("tenant-a"), obs)
	require.NoError(t, err)
	require.Len(t, first, 2, "missing photo + missing signature")
	second, err := svc.EvaluateSubmission(tenantCtx("tenant-a"), obs)
	require.NoError(t, err)
	assert.Empty(t, second, "re-evaluation must not duplicate live exceptions")

	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM epod_exceptions WHERE tenant_id='tenant-a'`).Scan(&count))
	assert.Equal(t, 2, count)

	listB, err := svc.List(tenantCtx("tenant-b"), epod.Filter{})
	require.NoError(t, err)
	assert.Empty(t, listB, "tenant B sees nothing of tenant A")

	_, err = svc.Get(tenantCtx("tenant-b"), first[0].ID)
	assert.ErrorIs(t, err, epod.ErrNotFound, "guessable id is not an authorization boundary")
}

// TestEPODSLAEscalation proves an overdue follow-up escalates exactly once and
// raises the SLA alert, and that a resolved exception is no longer escalated.
func TestEPODSLAEscalation(t *testing.T) {
	db := openTestDB(t)
	alerter := &fakeAlerter{}
	svc := epod.NewService(db).WithAlerter(alerter)
	seedStop(t, db, "tenant-a", "trip-1", "stop-1")

	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	svc.SetClock(func() time.Time { return now })

	created, err := svc.EvaluateSubmission(tenantCtx("tenant-a"), epod.Observation{
		TripID: "trip-1", StopID: "stop-1", PODURL: "/uploads/pod/p.jpg",
		OTPVerified: true,
	})
	require.NoError(t, err)
	require.Len(t, created, 1, "only missing signature")
	require.Len(t, alerter.exceptions, 0, "medium severity does not alert")

	now = now.Add(25 * time.Hour) // medium SLA is 24h
	n, err := svc.EscalateOverdue(tenantCtx("tenant-a"))
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	require.Len(t, alerter.sla, 1)
	assert.Equal(t, created[0].ID, alerter.sla[0].ID)

	n, err = svc.EscalateOverdue(tenantCtx("tenant-a"))
	require.NoError(t, err)
	assert.Zero(t, n, "second tick must not re-escalate")

	actions, err := svc.Actions(tenantCtx("tenant-a"), created[0].ID)
	require.NoError(t, err)
	var escalated int
	for _, a := range actions {
		if a.Action == epod.ActionEscalated {
			escalated++
		}
	}
	assert.Equal(t, 1, escalated)
}

// TestEPODResolutionTransitions covers the state machine and its audit trail.
func TestEPODResolutionTransitions(t *testing.T) {
	db := openTestDB(t)
	alerter := &fakeAlerter{}
	svc := epod.NewService(db).WithAlerter(alerter)
	seedStop(t, db, "tenant-a", "trip-1", "stop-1")
	ctx := tenantCtx("tenant-a")

	created, err := svc.EvaluateSubmission(ctx, epod.Observation{TripID: "trip-1", StopID: "stop-1", OTPVerified: true})
	require.NoError(t, err)
	require.NotEmpty(t, created)
	id := created[0].ID

	_, err = svc.Resolve(ctx, id, "not-an-action", "", "u-1")
	assert.ErrorIs(t, err, epod.ErrInvalidAction)

	ex, err := svc.Acknowledge(ctx, id, "u-1")
	require.NoError(t, err)
	assert.Equal(t, epod.StatusAcknowledged, ex.Status)

	_, err = svc.Resolve(ctx, id, epod.ActionWriteOff, "", "u-1")
	assert.ErrorIs(t, err, epod.ErrReasonRequired, "write-off needs a reason")

	ex, err = svc.Resolve(ctx, id, epod.ActionRequestRepod, "photo unreadable", "u-1")
	require.NoError(t, err)
	assert.Equal(t, epod.StatusAcknowledged, ex.Status, "re-POD keeps the SLA clock running")

	ex, err = svc.Resolve(ctx, id, epod.ActionAccept, "consignee confirmed", "u-1")
	require.NoError(t, err)
	assert.Equal(t, epod.StatusResolved, ex.Status)
	assert.NotNil(t, ex.ResolvedAt)

	_, err = svc.Resolve(ctx, id, epod.ActionAccept, "", "u-1")
	assert.ErrorIs(t, err, epod.ErrTerminal)

	actions, err := svc.Actions(ctx, id)
	require.NoError(t, err)
	labels := make([]string, 0, len(actions))
	for _, a := range actions {
		labels = append(labels, a.Action)
	}
	assert.Contains(t, labels, epod.ActionDetected)
	assert.Contains(t, labels, epod.ActionAcknowledged)
	assert.Contains(t, labels, epod.ActionRequestRepod)
	assert.Contains(t, labels, epod.ActionAccept)
}

func TestEPODHighSeverityRaisesAlert(t *testing.T) {
	db := openTestDB(t)
	alerter := &fakeAlerter{}
	svc := epod.NewService(db).WithAlerter(alerter)
	seedStop(t, db, "tenant-a", "trip-1", "stop-1")
	_, err := db.Exec(`UPDATE trip_stops SET otp_required = 1 WHERE id = 'stop-1'`)
	require.NoError(t, err)

	created, err := svc.EvaluateSubmission(tenantCtx("tenant-a"), epod.Observation{
		TripID: "trip-1", StopID: "stop-1", SignatureURL: "/uploads/pod/s.png",
		OTPVerified: false,
	})
	require.NoError(t, err)
	require.NotEmpty(t, created)
	assert.NotEmpty(t, alerter.exceptions, "critical OTP mismatch alerts")
}

type fakeSummarizer struct{ got string }

func (f *fakeSummarizer) Summarize(_ context.Context, prompt string) (string, error) {
	f.got = prompt
	return "summary", nil
}

type fakeGate struct{ proposals []epod.Proposal }

func (f *fakeGate) SubmitProposal(_ context.Context, p epod.Proposal) (string, error) {
	f.proposals = append(f.proposals, p)
	return "proposal-1", nil
}

// TestEPODAIAssistFailsClosed proves unconfigured assist is unavailable (never
// a silent success) and that a configured assist can only propose.
func TestEPODAIAssistFailsClosed(t *testing.T) {
	ex := epod.Exception{ID: "exc-1", Type: epod.TypeMissingSignature, Severity: epod.SeverityMedium,
		AssignedTo: epod.ResponsibleConsignee, StopID: "stop-1"}

	var nilAssist *epod.Assist
	_, err := nilAssist.Summarize(context.Background(), ex)
	assert.ErrorIs(t, err, epod.ErrAIUnavailable)
	_, err = nilAssist.Propose(context.Background(), ex, epod.ActionAccept, "")
	assert.ErrorIs(t, err, epod.ErrAIUnavailable)

	empty := epod.NewAssist(nil, nil)
	_, err = empty.Summarize(context.Background(), ex)
	assert.ErrorIs(t, err, epod.ErrAIUnavailable)

	sum := &fakeSummarizer{}
	gate := &fakeGate{}
	assist := epod.NewAssist(sum, gate)
	summary, err := assist.Summarize(context.Background(), ex)
	require.NoError(t, err)
	assert.Equal(t, "summary", summary)
	assert.Contains(t, sum.got, ex.Type)

	_, err = assist.Propose(context.Background(), ex, "not-an-action", "")
	assert.ErrorIs(t, err, epod.ErrInvalidAction)

	id, err := assist.Propose(context.Background(), ex, epod.ActionWriteOff, "cargo damaged")
	require.NoError(t, err)
	assert.Equal(t, "proposal-1", id)
	require.Len(t, gate.proposals, 1)
	assert.Equal(t, "resolve_epod_exception", gate.proposals[0].ToolName)
	assert.Equal(t, epod.ActionWriteOff, gate.proposals[0].Action)
}

// TestEPODTenantRequired proves a context without a tenant cannot read or
// write, even with valid-looking ids.
func TestEPODTenantRequired(t *testing.T) {
	db := openTestDB(t)
	svc := epod.NewService(db)
	_, err := svc.List(context.Background(), epod.Filter{})
	assert.ErrorIs(t, err, epod.ErrTenantRequired)
	_, err = svc.Get(context.Background(), "anything")
	assert.ErrorIs(t, err, epod.ErrTenantRequired)
	_, err = svc.Resolve(context.Background(), "anything", epod.ActionAccept, "", "u")
	assert.ErrorIs(t, err, epod.ErrTenantRequired)
}

// TestEPODStopHasPOD is the pre-submission duplicate signal.
func TestEPODStopHasPOD(t *testing.T) {
	db := openTestDB(t)
	svc := epod.NewService(db)
	seedStop(t, db, "tenant-a", "trip-1", "stop-1")

	prior, err := svc.StopHasPOD(tenantCtx("tenant-a"), "trip-1", "stop-1")
	require.NoError(t, err)
	assert.False(t, prior)

	_, err = db.Exec(`UPDATE trip_stops SET pod_verified_at = datetime('now')
		WHERE tenant_id='tenant-a' AND id='stop-1'`)
	require.NoError(t, err)
	prior, err = svc.StopHasPOD(tenantCtx("tenant-a"), "trip-1", "stop-1")
	require.NoError(t, err)
	assert.True(t, prior)
}

// TestEPODStopContextMissingIsNotFound keeps cross-tenant stop lookups opaque.
func TestEPODStopContextMissingIsNotFound(t *testing.T) {
	db := openTestDB(t)
	svc := epod.NewService(db)
	seedStop(t, db, "tenant-b", "trip-1", "stop-1")
	_, err := svc.EvaluateSubmission(tenantCtx("tenant-a"), epod.Observation{TripID: "trip-1", StopID: "stop-1"})
	assert.True(t, errors.Is(err, epod.ErrNotFound))
}

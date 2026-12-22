package calljobs_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/calljobs"
)

// seedAlert creates one operational alert for IVR tests.
func seedAlert(t *testing.T, db *sql.DB, id, tenant, status, metadata string) {
	t.Helper()
	mustExec(t, db, `INSERT INTO alerts (id, source, alert_type, severity, status, dedup_key,
		title, message, tenant_id, ack_status, next_escalation_at, metadata,
		created_at, updated_at, first_seen_at, last_seen_at)
		VALUES ($1, 'telemetry', 'cargo_lock_tamper', 'critical', $2, 'dk-'||$1,
		'Cargo lock tamper', 'Tamper detected on cargo lock', $3, 'open', datetime('now'), $4,
		datetime('now'), datetime('now'), datetime('now'), datetime('now'))`,
		id, status, tenant, metadata)
}

func alertRow(t *testing.T, db *sql.DB, id string) (status, ackStatus, ackedBy string, nextEsc sql.NullString) {
	t.Helper()
	require.NoError(t, db.QueryRow(`SELECT status, ack_status, COALESCE(acked_by, ''), next_escalation_at
		FROM alerts WHERE id = $1`, id).Scan(&status, &ackStatus, &ackedBy, &nextEsc))
	return
}

func TestCreateFromAlert_QueuesIVRJobWithPhoneResolutionAndTenantScope(t *testing.T) {
	db := openTestDB(t)
	svc := newTestService(t, db, &fakeProvider{}, nil)
	ctx := context.Background()
	seedAlert(t, db, "al-1", "tenant-a", "open", `{"phone":"+919800000001"}`)
	seedAlert(t, db, "al-nophone", "tenant-a", "open", `{}`)
	seedAlert(t, db, "al-resolved", "tenant-a", "resolved", `{"phone":"+919800000002"}`)

	job, err := svc.CreateFromAlert(ctx, calljobs.CreateFromAlertInput{TenantID: "tenant-a", AlertID: "al-1"})
	require.NoError(t, err)
	assert.Equal(t, calljobs.PurposeAlertIVR, job.Purpose)
	assert.Equal(t, "al-1", job.AlertID)
	assert.Equal(t, "+919800000001", job.RecipientPhone)
	assert.Equal(t, "alert_target", job.PhoneResolutionSource)
	assert.Equal(t, calljobs.JobQueued, job.Status)

	// One live call per alert.
	_, err = svc.CreateFromAlert(ctx, calljobs.CreateFromAlertInput{TenantID: "tenant-a", AlertID: "al-1"})
	assert.ErrorIs(t, err, calljobs.ErrLiveCallExists)

	// Manual phone wins over the alert metadata.
	mustExec(t, db, `UPDATE call_jobs SET status = 'completed' WHERE id = $1`, job.ID)
	manual, err := svc.CreateFromAlert(ctx, calljobs.CreateFromAlertInput{
		TenantID: "tenant-a", AlertID: "al-1", ManualPhone: "+919811111111",
	})
	require.NoError(t, err)
	assert.Equal(t, "+919811111111", manual.RecipientPhone)
	assert.Equal(t, "manual", manual.PhoneResolutionSource)

	// No phone anywhere fails honestly.
	_, err = svc.CreateFromAlert(ctx, calljobs.CreateFromAlertInput{TenantID: "tenant-a", AlertID: "al-nophone"})
	assert.ErrorIs(t, err, calljobs.ErrNoPhone)

	// Resolved alerts are not called again.
	_, err = svc.CreateFromAlert(ctx, calljobs.CreateFromAlertInput{TenantID: "tenant-a", AlertID: "al-resolved"})
	assert.ErrorIs(t, err, calljobs.ErrValidation)

	// Cross-tenant alert reads as missing.
	_, err = svc.CreateFromAlert(ctx, calljobs.CreateFromAlertInput{TenantID: "tenant-b", AlertID: "al-1"})
	assert.ErrorIs(t, err, calljobs.ErrNotFound)
	jobsB, err := svc.List(ctx, "tenant-b", calljobs.ListFilter{})
	require.NoError(t, err)
	assert.Empty(t, jobsB)
}

func TestAlertIVR_DTMFAckAppliesOnce(t *testing.T) {
	db := openTestDB(t)
	svc := newTestService(t, db, &fakeProvider{}, nil)
	ctx := context.Background()
	seedAlert(t, db, "al-ack", "tenant-a", "open", `{"phone":"+919800000003"}`)

	job, err := svc.CreateFromAlert(ctx, calljobs.CreateFromAlertInput{TenantID: "tenant-a", AlertID: "al-ack"})
	require.NoError(t, err)
	att, err := svc.Trigger(ctx, "tenant-a", job.ID)
	require.NoError(t, err)
	require.NotEmpty(t, att.ProviderCallID)

	cb := calljobs.CallbackEvent{ProviderCallID: att.ProviderCallID, Status: "in-progress", DTMF: "1"}
	got, err := svc.HandleCallback(ctx, cb)
	require.NoError(t, err)
	assert.Equal(t, calljobs.IntentAck, got.Intent)
	assert.Equal(t, "ack", got.AckStatus)

	detail, err := svc.Detail(ctx, "tenant-a", job.ID)
	require.NoError(t, err)
	assert.Equal(t, calljobs.JobCompleted, detail.Job.Status)
	assert.Equal(t, "alert_acked", detail.Job.Outcome)
	assert.Equal(t, "alert:acknowledged", detail.Job.DispatchEffect)

	status, ackStatus, ackedBy, nextEsc := alertRow(t, db, "al-ack")
	assert.Equal(t, "acknowledged", status)
	assert.Equal(t, "acked", ackStatus)
	assert.Equal(t, "ivr:+919800000003", ackedBy)
	assert.False(t, nextEsc.Valid, "ack must clear the escalation clock")

	// Replayed provider callback is a no-op: one attempt, no second ack write.
	_, err = svc.HandleCallback(ctx, cb)
	require.NoError(t, err)
	assert.Equal(t, 1, countRows(t, db, `SELECT COUNT(*) FROM call_attempts WHERE job_id = $1`, job.ID))
}

func TestAlertIVR_AttemptLifecycleAndProviderCallbackIdempotent(t *testing.T) {
	db := openTestDB(t)
	svc := newTestService(t, db, &fakeProvider{}, nil)
	ctx := context.Background()
	seedAlert(t, db, "al-life", "tenant-a", "open", `{"phone":"+919800000004"}`)
	job, err := svc.CreateFromAlert(ctx, calljobs.CreateFromAlertInput{TenantID: "tenant-a", AlertID: "al-life"})
	require.NoError(t, err)
	att, err := svc.Trigger(ctx, "tenant-a", job.ID)
	require.NoError(t, err)

	// ringing -> answered -> completed, with media refs captured.
	_, err = svc.HandleCallback(ctx, calljobs.CallbackEvent{ProviderCallID: att.ProviderCallID, Status: "ringing"})
	require.NoError(t, err)
	_, err = svc.HandleCallback(ctx, calljobs.CallbackEvent{
		ProviderCallID: att.ProviderCallID, Status: "in-progress",
		TranscriptRef: "trx-1", RecordingRef: "rec-1",
	})
	require.NoError(t, err)
	// Duplicate answered callback keeps the same single attempt and refs.
	_, err = svc.HandleCallback(ctx, calljobs.CallbackEvent{
		ProviderCallID: att.ProviderCallID, Status: "in-progress",
		TranscriptRef: "trx-1", RecordingRef: "rec-1",
	})
	require.NoError(t, err)
	_, err = svc.HandleCallback(ctx, calljobs.CallbackEvent{ProviderCallID: att.ProviderCallID, Status: "completed"})
	require.NoError(t, err)

	assert.Equal(t, 1, countRows(t, db, `SELECT COUNT(*) FROM call_attempts WHERE job_id = $1`, job.ID))
	var status, trx, rec string
	require.NoError(t, db.QueryRow(`SELECT status, COALESCE(transcript_ref,''), COALESCE(recording_ref,'')
		FROM call_attempts WHERE job_id = $1`, job.ID).Scan(&status, &trx, &rec))
	assert.Equal(t, calljobs.AttemptCompleted, status)
	assert.Equal(t, "trx-1", trx)
	assert.Equal(t, "rec-1", rec)
	detail, err := svc.Detail(ctx, "tenant-a", job.ID)
	require.NoError(t, err)
	assert.Equal(t, calljobs.JobCompleted, detail.Job.Status)
}

func TestAlertIVR_EscalateNow(t *testing.T) {
	db := openTestDB(t)
	svc := newTestService(t, db, &fakeProvider{}, nil)
	ctx := context.Background()
	seedAlert(t, db, "al-esc", "tenant-a", "open", `{"phone":"+919800000005"}`)
	job, err := svc.CreateFromAlert(ctx, calljobs.CreateFromAlertInput{TenantID: "tenant-a", AlertID: "al-esc"})
	require.NoError(t, err)
	att, err := svc.Trigger(ctx, "tenant-a", job.ID)
	require.NoError(t, err)

	before := time.Now().Add(-time.Minute).UTC()
	_, err = svc.HandleCallback(ctx, calljobs.CallbackEvent{ProviderCallID: att.ProviderCallID, Status: "in-progress", DTMF: "2"})
	require.NoError(t, err)
	status, _, _, nextEsc := alertRow(t, db, "al-esc")
	assert.Equal(t, "escalated", status)
	require.True(t, nextEsc.Valid)
	due, perr := time.Parse("2006-01-02 15:04:05", nextEsc.String)
	if perr != nil {
		due, perr = time.Parse(time.RFC3339Nano, nextEsc.String)
	}
	require.NoError(t, perr)
	assert.False(t, due.Before(before), "escalation is due immediately")
}

func TestPurposeForProviderCall(t *testing.T) {
	db := openTestDB(t)
	svc := newTestService(t, db, &fakeProvider{}, nil)
	ctx := context.Background()
	seedAlert(t, db, "al-purpose", "tenant-a", "open", `{"phone":"+919800000006"}`)
	job, err := svc.CreateFromAlert(ctx, calljobs.CreateFromAlertInput{TenantID: "tenant-a", AlertID: "al-purpose"})
	require.NoError(t, err)
	att, err := svc.Trigger(ctx, "tenant-a", job.ID)
	require.NoError(t, err)

	purpose, err := svc.PurposeForProviderCall(ctx, att.ProviderCallID)
	require.NoError(t, err)
	assert.Equal(t, calljobs.PurposeAlertIVR, purpose)
	_, err = svc.PurposeForProviderCall(ctx, "CA-unknown")
	assert.ErrorIs(t, err, calljobs.ErrAttemptNotFound)
}

// The on-call user phone must come from the alert's tenant: a user row in
// another tenant can never supply the number.
func TestCreateFromAlertUserPhoneIsTenantScoped(t *testing.T) {
	db := openTestDB(t)
	svc := newTestService(t, db, &fakeProvider{}, nil)
	ctx := context.Background()

	seedAlert(t, db, "al-user", "tenant-a", "open", `{}`)
	mustExec(t, db, `INSERT INTO users (id, tenant_id, email, phone, password_hash, name, role_id, status)
		VALUES ('u-other', 'tenant-b', 'other@example.com', '+919899999999', 'x', 'Other', (SELECT id FROM roles LIMIT 1), 'active')`)
	mustExec(t, db, `UPDATE alerts SET user_id = 'u-other' WHERE id = 'al-user'`)

	_, err := svc.CreateFromAlert(ctx, calljobs.CreateFromAlertInput{TenantID: "tenant-a", AlertID: "al-user"})
	assert.ErrorIs(t, err, calljobs.ErrNoPhone, "foreign tenant user phone must not be used")
}

package coaching

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

// ---- harness ----

func newCoachingTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_coaching_%d", time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)

	migrationsDir := "../../db/migrations"
	if _, err := os.Stat(migrationsDir); os.IsNotExist(err) {
		for _, cand := range []string{"db/migrations", "../db/migrations"} {
			if _, err := os.Stat(cand); err == nil {
				migrationsDir = cand
				break
			}
		}
	}
	_ = goose.SetDialect("sqlite")
	require.NoError(t, goose.Up(db, migrationsDir))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

type fakeOutbox struct {
	calls       int
	lastMsg     string
	lastTo      string
	lastChannel string
	fail        error
}

func (f *fakeOutbox) enqueue(channel, phone, message string) (string, error) {
	f.calls++
	f.lastChannel = channel
	f.lastTo = phone
	f.lastMsg = message
	if f.fail != nil {
		return "", f.fail
	}
	return "provider-msg-1", nil
}

func (f *fakeOutbox) EnqueueWhatsApp(_ context.Context, _ string, phone, _, message string) (string, error) {
	return f.enqueue("WHATSAPP", phone, message)
}

func (f *fakeOutbox) EnqueueSMS(_ context.Context, _ string, phone, _, message string) (string, error) {
	return f.enqueue("SMS", phone, message)
}

type fixture struct {
	db     *sql.DB
	svc    *Service
	repo   *SQLRepository
	outbox *fakeOutbox
	now    time.Time
}

func (f *fixture) clock() time.Time { return f.now }

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := newCoachingTestDB(t)
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	f := &fixture{db: db, now: now, outbox: &fakeOutbox{}}
	f.repo = NewSQLRepository(db)
	f.svc = NewService(f.repo).WithOutbox(f.outbox).WithClock(f.clock).
		WithPublicBaseURL("https://fleet.example").WithInvitationTTL(48 * time.Hour)
	seedOrgs(t, db)
	return f
}

func seedOrgs(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('tenant-A','A','tenant-A'),('tenant-B','B','tenant-B')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO drivers
		(id, tenant_id, driver_id, first_name, last_name, phone, email, license_number, license_expiry, status, coaching_opt_in)
		VALUES ('drv-A','tenant-A','DRV-A','Ravi','Kumar','+919800000011','ravi@example.com','DL-A',date('now','+2 year'),'available',1),
		       ('drv-B','tenant-B','DRV-B','Sita','Devi','+919800000012','sita@example.com','DL-B',date('now','+2 year'),'available',1)`)
	require.NoError(t, err)
}

func seedModule(t *testing.T, db *sql.DB, tenantID, id, code string, ack bool, passPercent int) {
	t.Helper()
	content := `[
		{"type":"video","title":"Spot the hazard","body":"Watch the clip","media_url":"https://cdn.example/v.mp4"},
		{"type":"policy","title":"Following distance","body":"Keep three seconds."},
		{"type":"quiz","title":"Check","question":"Safe gap?","options":["One second","Three seconds"],"correct_index":1}
	]`
	if ack {
		content = content[:len(content)-1] + `,{"type":"ack","title":"I understand","body":"I will keep a three-second gap."}]`
	}
	ackInt := 0
	if ack {
		ackInt = 1
	}
	_, err := db.Exec(`INSERT INTO coaching_modules
		(id, tenant_id, code, title, description, category, source, default_locale,
		 duration_seconds, content_json, quiz_pass_percent, acknowledgement_required, status)
		VALUES ($1,$2,$3,$4,'desc','SAFETY','LIBRARY','en',120,$5,$6,$7,'PUBLISHED')`,
		id, tenantID, code, "Module "+code, content, passPercent, ackInt)
	require.NoError(t, err)
}

func (f *fixture) assign(t *testing.T, driverID, moduleID string, due *time.Time) *AssignmentView {
	t.Helper()
	a, err := f.svc.Assign(context.Background(), "tenant-A", AssignInput{
		DriverID: driverID, ModuleID: moduleID, CreatedBy: "user-A", DueAt: due,
	})
	require.NoError(t, err)
	return a
}

// ---- tests ----

func TestAssign_FreezesContentAndAllowsOneOpenAssignment(t *testing.T) {
	f := newFixture(t)
	seedModule(t, f.db, "tenant-A", "mod-1", "SAFE-1", false, 80)

	a := f.assign(t, "drv-A", "mod-1", nil)
	assert.Equal(t, StatusAssigned, a.Status)
	assert.NotEmpty(t, a.ContentHash)
	snap, err := ParseSnapshot(a.ContentJSON)
	require.NoError(t, err)
	assert.Equal(t, "Module SAFE-1", snap.Title)
	assert.Len(t, snap.Steps, 3)

	// A later module edit must not rewrite the frozen assignment.
	_, err = f.db.Exec(`UPDATE coaching_modules SET title = 'changed' WHERE id = 'mod-1'`)
	require.NoError(t, err)
	got, err := f.svc.GetAssignment(context.Background(), "tenant-A", a.ID)
	require.NoError(t, err)
	gotSnap, err := ParseSnapshot(got.ContentJSON)
	require.NoError(t, err)
	assert.Equal(t, "Module SAFE-1", gotSnap.Title)

	_, err = f.svc.Assign(context.Background(), "tenant-A", AssignInput{DriverID: "drv-A", ModuleID: "mod-1"})
	assert.ErrorIs(t, err, ErrAlreadyOpen)

	// Once the open assignment is cancelled a fresh one is allowed.
	_, err = f.svc.SetOptIn(context.Background(), "tenant-A", "drv-A", false)
	require.NoError(t, err)
	_, err = f.svc.Assign(context.Background(), "tenant-A", AssignInput{DriverID: "drv-A", ModuleID: "mod-1"})
	require.NoError(t, err)
}

func TestInvitation_ConsentGate(t *testing.T) {
	f := newFixture(t)
	seedModule(t, f.db, "tenant-A", "mod-1", "SAFE-1", false, 80)
	a := f.assign(t, "drv-A", "mod-1", nil)

	_, err := f.db.Exec(`UPDATE drivers SET coaching_opt_in = 0 WHERE id = 'drv-A'`)
	require.NoError(t, err)
	_, _, err = f.svc.CreateInvitation(context.Background(), "tenant-A", a.ID, ChannelWhatsApp)
	assert.ErrorIs(t, err, ErrConsentRequired)
	assert.Zero(t, f.outbox.calls, "nothing may be sent without consent")

	_, err = f.svc.SetOptIn(context.Background(), "tenant-A", "drv-A", true)
	require.NoError(t, err)
	inv, raw, err := f.svc.CreateInvitation(context.Background(), "tenant-A", a.ID, ChannelWhatsApp)
	require.NoError(t, err)
	assert.Equal(t, DeliverySent, inv.DeliveryStatus)
	assert.Equal(t, 1, f.outbox.calls)
	assert.Contains(t, f.outbox.lastMsg, "/coach/"+raw)
}

func TestInvitation_TokenHashedTTLRevokeAndMultiUse(t *testing.T) {
	f := newFixture(t)
	seedModule(t, f.db, "tenant-A", "mod-1", "SAFE-1", false, 80)
	a := f.assign(t, "drv-A", "mod-1", nil)

	inv, raw, err := f.svc.CreateInvitation(context.Background(), "tenant-A", a.ID, ChannelWhatsApp)
	require.NoError(t, err)
	require.NotEmpty(t, raw)

	var stored string
	require.NoError(t, f.db.QueryRow(`SELECT token_hash FROM coaching_invitations WHERE id = $1`, inv.ID).Scan(&stored))
	assert.NotEqual(t, raw, stored, "raw token must never be stored")
	assert.Equal(t, HashToken(raw), stored)

	// Multi-use until expiry: two views, consumed_at stays the first one.
	l1, err := f.svc.Redeem(context.Background(), raw)
	require.NoError(t, err)
	first := l1.Invitation.ConsumedAt
	require.NotNil(t, first)
	f.now = f.now.Add(time.Hour)
	l2, err := f.svc.Redeem(context.Background(), raw)
	require.NoError(t, err)
	require.NotNil(t, l2.Invitation.ConsumedAt)
	assert.True(t, l2.Invitation.ConsumedAt.Equal(*first))

	// Revoke kills it.
	_, err = f.svc.RevokeInvitation(context.Background(), "tenant-A", inv.ID)
	require.NoError(t, err)
	_, err = f.svc.Redeem(context.Background(), raw)
	assert.ErrorIs(t, err, ErrTokenRevoked)

	// A resent link replaces the revoked one.
	_, raw2, err := f.svc.ResendInvitation(context.Background(), "tenant-A", a.ID, ChannelWhatsApp)
	require.NoError(t, err)
	assert.NotEqual(t, raw, raw2)
	_, err = f.svc.Redeem(context.Background(), raw2)
	require.NoError(t, err)

	// TTL: past expiry the link is gone.
	f.now = f.now.Add(49 * time.Hour)
	_, err = f.svc.Redeem(context.Background(), raw2)
	assert.ErrorIs(t, err, ErrTokenExpired)
}

func TestQuiz_PassThresholdAndAcknowledgement(t *testing.T) {
	f := newFixture(t)
	seedModule(t, f.db, "tenant-A", "mod-ack", "SAFE-ACK", true, 80)
	a := f.assign(t, "drv-A", "mod-ack", nil)
	_, raw, err := f.svc.CreateInvitation(context.Background(), "tenant-A", a.ID, ChannelWhatsApp)
	require.NoError(t, err)

	// Quiz step is index 2; wrong answer scores 0 and stays in progress.
	res, err := f.svc.SubmitQuiz(context.Background(), raw, map[int]int{2: 0})
	require.NoError(t, err)
	assert.Equal(t, 0, res.Score)
	assert.False(t, res.Passed)
	assert.Equal(t, StatusInProgress, res.Status)

	// Acknowledgement before passing is refused.
	assert.ErrorIs(t, f.svc.Acknowledge(context.Background(), raw), ErrAcknowledgement)

	res, err = f.svc.SubmitQuiz(context.Background(), raw, map[int]int{2: 1})
	require.NoError(t, err)
	assert.Equal(t, 100, res.Score)
	assert.True(t, res.Passed)
	assert.Equal(t, StatusCompleted, res.Status)

	require.NoError(t, f.svc.Acknowledge(context.Background(), raw))
	got, err := f.svc.GetAssignment(context.Background(), "tenant-A", a.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusAcknowledged, got.Status)
	require.NotNil(t, got.AcknowledgedAt)
	require.NotNil(t, got.CompletedAt)
	assert.Equal(t, 100, *got.QuizScore)

	progress, err := f.svc.DriverProgress(context.Background(), "tenant-A", "drv-A")
	require.NoError(t, err)
	require.Len(t, progress, 1)
	assert.True(t, progress[0].Viewed)
	assert.True(t, progress[0].Completed)
	assert.True(t, progress[0].Acknowledged)
}

func TestOptOut_CancelsOpenAssignmentsAndRevokesInvitations(t *testing.T) {
	f := newFixture(t)
	seedModule(t, f.db, "tenant-A", "mod-1", "SAFE-1", false, 80)
	seedModule(t, f.db, "tenant-A", "mod-2", "SAFE-2", false, 80)
	a1 := f.assign(t, "drv-A", "mod-1", nil)
	a2 := f.assign(t, "drv-A", "mod-2", nil)
	inv, _, err := f.svc.CreateInvitation(context.Background(), "tenant-A", a1.ID, ChannelWhatsApp)
	require.NoError(t, err)

	cancelled, err := f.svc.SetOptIn(context.Background(), "tenant-A", "drv-A", false)
	require.NoError(t, err)
	assert.Equal(t, 2, cancelled)

	for _, id := range []string{a1.ID, a2.ID} {
		got, err := f.svc.GetAssignment(context.Background(), "tenant-A", id)
		require.NoError(t, err)
		assert.Equal(t, StatusCancelled, got.Status)
	}
	gotInv, err := f.repo.InvitationByID(context.Background(), "tenant-A", inv.ID)
	require.NoError(t, err)
	assert.Equal(t, DeliveryRevoked, gotInv.DeliveryStatus)

	_, _, err = f.svc.CreateInvitation(context.Background(), "tenant-A", a1.ID, ChannelWhatsApp)
	assert.ErrorIs(t, err, ErrConsentRequired)
}

func TestExpireOverdue_ExpiresAssignmentAndInvitation(t *testing.T) {
	f := newFixture(t)
	seedModule(t, f.db, "tenant-A", "mod-1", "SAFE-1", false, 80)
	due := f.now.Add(-time.Minute)
	a := f.assign(t, "drv-A", "mod-1", &due)
	inv, _, err := f.svc.CreateInvitation(context.Background(), "tenant-A", a.ID, ChannelWhatsApp)
	require.NoError(t, err)

	assignments, _, err := f.svc.ExpireOverdue(context.Background(), "tenant-A")
	require.NoError(t, err)
	assert.Equal(t, 1, assignments)

	got, err := f.svc.GetAssignment(context.Background(), "tenant-A", a.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusExpired, got.Status)
	gotInv, err := f.repo.InvitationByID(context.Background(), "tenant-A", inv.ID)
	require.NoError(t, err)
	assert.Equal(t, DeliveryExpired, gotInv.DeliveryStatus)
}

func TestOptOutByToken_DoesNotRequireOpenAssignment(t *testing.T) {
	f := newFixture(t)
	seedModule(t, f.db, "tenant-A", "mod-1", "SAFE-1", false, 80)
	due := f.now.Add(time.Hour)
	a := f.assign(t, "drv-A", "mod-1", &due)
	_, raw, err := f.svc.CreateInvitation(context.Background(), "tenant-A", a.ID, ChannelWhatsApp)
	require.NoError(t, err)

	cancelled, err := f.svc.OptOutByToken(context.Background(), raw)
	require.NoError(t, err)
	assert.Equal(t, 1, cancelled)

	driver, err := f.repo.GetDriver(context.Background(), "tenant-A", "drv-A")
	require.NoError(t, err)
	assert.False(t, driver.CoachingOptIn)
	got, err := f.svc.GetAssignment(context.Background(), "tenant-A", a.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusCancelled, got.Status)
}

func TestRedeem_ExpiresOverdueAssignment(t *testing.T) {
	f := newFixture(t)
	seedModule(t, f.db, "tenant-A", "mod-1", "SAFE-1", false, 80)
	due := f.now.Add(-time.Minute)
	a := f.assign(t, "drv-A", "mod-1", &due)
	_, raw, err := f.svc.CreateInvitation(context.Background(), "tenant-A", a.ID, ChannelWhatsApp)
	require.NoError(t, err)

	_, err = f.svc.Redeem(context.Background(), raw)
	assert.ErrorIs(t, err, ErrAssignmentClosed)
	got, err := f.svc.GetAssignment(context.Background(), "tenant-A", a.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusExpired, got.Status)
}

func TestTenantIsolation(t *testing.T) {
	f := newFixture(t)
	seedModule(t, f.db, "tenant-A", "mod-1", "SAFE-1", false, 80)
	a := f.assign(t, "drv-A", "mod-1", nil)

	_, err := f.svc.GetAssignment(context.Background(), "tenant-B", a.ID)
	assert.ErrorIs(t, err, ErrNotFound)
	_, _, err = f.svc.CreateInvitation(context.Background(), "tenant-B", a.ID, ChannelWhatsApp)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = f.svc.DriverProgress(context.Background(), "tenant-B", "drv-A")
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = f.svc.Assign(context.Background(), "tenant-B", AssignInput{DriverID: "drv-A", ModuleID: "mod-1"})
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestInvitation_SMSGoesThroughOutbox(t *testing.T) {
	f := newFixture(t)
	seedModule(t, f.db, "tenant-A", "mod-1", "SAFE-1", false, 80)
	a := f.assign(t, "drv-A", "mod-1", nil)

	inv, raw, err := f.svc.CreateInvitation(context.Background(), "tenant-A", a.ID, ChannelSMS)
	require.NoError(t, err)
	assert.Equal(t, DeliverySent, inv.DeliveryStatus)
	assert.Equal(t, "SMS", f.outbox.lastChannel)
	assert.Equal(t, "+919800000011", f.outbox.lastTo)
	assert.Contains(t, f.outbox.lastMsg, "/coach/"+raw)
	// The token itself is still valid if the link is shared another way.
	_, err = f.svc.Redeem(context.Background(), raw)
	require.NoError(t, err)
}

func TestInvitation_WhatsAppOutboxFailureIsVisible(t *testing.T) {
	f := newFixture(t)
	seedModule(t, f.db, "tenant-A", "mod-1", "SAFE-1", false, 80)
	a := f.assign(t, "drv-A", "mod-1", nil)
	f.outbox.fail = errors.New("relay down")

	inv, _, err := f.svc.CreateInvitation(context.Background(), "tenant-A", a.ID, ChannelWhatsApp)
	require.NoError(t, err)
	assert.Equal(t, DeliveryFailed, inv.DeliveryStatus)
	assert.Contains(t, inv.LastError, "relay down")
}

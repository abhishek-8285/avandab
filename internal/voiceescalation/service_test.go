package voiceescalation

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

type testClock struct{ t time.Time }

func (c *testClock) Now() time.Time { return c.t }

func migrationsDir(t *testing.T) string {
	t.Helper()
	for _, cand := range []string{"../../db/migrations", "db/migrations", "../db/migrations"} {
		if st, err := os.Stat(cand); err == nil && st.IsDir() {
			return cand
		}
	}
	t.Fatal("migrations directory not found")
	return ""
}

func newTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_voicesc_%d", time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	_ = goose.SetDialect("sqlite")
	require.NoError(t, goose.Up(db, migrationsDir(t)))
	_, err = db.Exec(`INSERT INTO tenants (id, name, slug) VALUES
		('tenant-a','Tenant A','tenant-a'), ('tenant-b','Tenant B','tenant-b')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO vehicles
		(id, tenant_id, vehicle_number, registration_number, vehicle_type, capacity)
		VALUES ('veh-1','tenant-a','V1','V1','truck',1000)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO drivers
		(id, driver_id, first_name, last_name, phone, license_number, license_expiry, tenant_id, preferred_language)
		VALUES ('drv-1','drv-1','Test','Driver','+919000000000','LIC-1','2030-01-01','tenant-a','en')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO voice_alert_templates
		(id, tenant_id, alert_code, language, title, body_template, priority, enabled)
		VALUES ('tpl-en','tenant-a','LOW_FUEL','en','Low fuel','Fuel low on {{.vehicle}}','HIGH',1)`)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newTestService(t *testing.T, db *sql.DB, clock *testClock) *Service {
	t.Helper()
	return NewService(db, Options{Now: clock.Now})
}

func insertAlert(t *testing.T, db *sql.DB, id, tenant, severity string, firstSeen time.Time, metadata string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO alerts
		(id, source, alert_type, severity, status, dedup_key, tenant_id, ack_status,
		 severity_rank, money_at_risk, title, message, occurrences, first_seen_at, last_seen_at,
		 escalation_step, metadata, created_at, updated_at)
		VALUES ($1,'fuel','low_fuel',$2,'open',$3,$4,'open',4,0,'Low fuel','Low fuel',1,$5,$5,0,$6,$5,$5)`,
		id, severity, "fuel:low_fuel:"+id, tenant, DBTime(firstSeen), metadata)
	require.NoError(t, err)
}

func countLogs(t *testing.T, db *sql.DB, tenant string) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM voice_escalation_log WHERE tenant_id = ?`, tenant).Scan(&n))
	return n
}

func TestLadderOrderingAndOneLiveAttempt(t *testing.T) {
	db := newTestDB(t)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	svc := newTestService(t, db, clock)
	ctx := context.Background()

	_, err := svc.UpsertLevel(ctx, LevelInput{TenantID: "tenant-a", AlertType: "low_fuel", Severity: SeverityWarning, Level: 2, AfterSeconds: 300, Action: ActionNotify})
	require.NoError(t, err)
	_, err = svc.UpsertLevel(ctx, LevelInput{TenantID: "tenant-a", AlertType: "low_fuel", Severity: SeverityWarning, Level: 1, AfterSeconds: 60, Action: ActionNotify})
	require.NoError(t, err)

	// Out-of-order delay is rejected, the ladder is an ordered invariant.
	_, err = svc.UpsertLevel(ctx, LevelInput{TenantID: "tenant-a", AlertType: "low_fuel", Severity: SeverityWarning, Level: 1, AfterSeconds: 400, Action: ActionNotify})
	assert.ErrorIs(t, err, ErrValidation)

	levels, err := svc.ListLevels(ctx, "tenant-a", "low_fuel")
	require.NoError(t, err)
	require.Len(t, levels, 2)
	assert.Equal(t, 1, levels[0].Level)
	assert.Equal(t, 2, levels[1].Level)

	insertAlert(t, db, "alert-1", "tenant-a", SeverityWarning, clock.t, `{"driver_id":"drv-1","vehicle_id":"veh-1"}`)
	clock.t = clock.t.Add(61 * time.Second)

	log, err := svc.Evaluate(ctx, "tenant-a", "alert-1")
	require.NoError(t, err)
	require.NotNil(t, log)
	assert.Equal(t, 1, log.Level)
	assert.Equal(t, StatusSent, log.Status)

	again, err := svc.Evaluate(ctx, "tenant-a", "alert-1")
	require.NoError(t, err)
	require.NotNil(t, again)
	assert.Equal(t, log.ID, again.ID, "a live attempt is returned, never duplicated")
	assert.Equal(t, 1, countLogs(t, db, "tenant-a"))

	clock.t = clock.t.Add(301 * time.Second)
	second, err := svc.Evaluate(ctx, "tenant-a", "alert-1")
	require.NoError(t, err)
	require.NotNil(t, second)
	assert.Equal(t, 2, second.Level)
	assert.Equal(t, 2, countLogs(t, db, "tenant-a"))
}

func TestFrozenSnapshot(t *testing.T) {
	db := newTestDB(t)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	svc := newTestService(t, db, clock)
	ctx := context.Background()

	_, err := svc.UpsertLevel(ctx, LevelInput{TenantID: "tenant-a", AlertType: "low_fuel", Severity: SeverityWarning,
		Level: 1, AfterSeconds: 0, Action: LadderInCabTTS, TemplateID: "tpl-en"})
	require.NoError(t, err)
	insertAlert(t, db, "alert-1", "tenant-a", SeverityWarning, clock.t, `{"driver_id":"drv-1","vehicle_id":"veh-1"}`)

	log, err := svc.Evaluate(ctx, "tenant-a", "alert-1")
	require.NoError(t, err)
	require.NotNil(t, log)
	assert.Equal(t, StatusSent, log.Status)
	assert.NotEmpty(t, log.VoiceQueueID)
	assert.Equal(t, "en", log.Language)
	snap, err := SnapshotOf(*log)
	require.NoError(t, err)
	assert.Equal(t, LadderInCabTTS, snap.RequestedAction)
	assert.Equal(t, "tpl-en", snap.TemplateID)
	assert.Contains(t, snap.TemplateBody, "Fuel low on")

	// Template and driver language change after the attempt: the row is frozen.
	_, err = db.Exec(`UPDATE voice_alert_templates SET body_template = 'CHANGED' WHERE id = 'tpl-en'`)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE drivers SET preferred_language = 'hi' WHERE id = 'drv-1'`)
	require.NoError(t, err)

	again, err := svc.Evaluate(ctx, "tenant-a", "alert-1")
	require.NoError(t, err)
	require.NotNil(t, again)
	assert.Equal(t, log.ID, again.ID)
	assert.Equal(t, "en", again.Language)
	againSnap, err := SnapshotOf(*again)
	require.NoError(t, err)
	assert.Contains(t, againSnap.TemplateBody, "Fuel low on")
	assert.NotEqual(t, "CHANGED", againSnap.TemplateBody)

	var queueLang string
	require.NoError(t, db.QueryRow(`SELECT language FROM in_cab_voice_queue WHERE id = ?`, log.VoiceQueueID).Scan(&queueLang))
	assert.Equal(t, "en", queueLang)
}

func TestLanguageResolution(t *testing.T) {
	db := newTestDB(t)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	svc := newTestService(t, db, clock)
	ctx := context.Background()

	_, err := svc.UpsertLevel(ctx, LevelInput{TenantID: "tenant-a", AlertType: "low_fuel", Severity: SeverityWarning,
		Level: 1, AfterSeconds: 0, Action: ActionNotify})
	require.NoError(t, err)

	insertAlert(t, db, "alert-driver", "tenant-a", SeverityWarning, clock.t, `{"driver_id":"drv-1"}`)
	_, err = db.Exec(`UPDATE drivers SET preferred_language = 'hi' WHERE id = 'drv-1'`)
	require.NoError(t, err)
	log, err := svc.Evaluate(ctx, "tenant-a", "alert-driver")
	require.NoError(t, err)
	assert.Equal(t, "hi", log.Language, "driver preference wins")

	// No driver preference -> tenant default.
	_, err = db.Exec(`UPDATE drivers SET preferred_language = '' WHERE id = 'drv-1'`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO company_config (tenant_id, key, value) VALUES ('tenant-a','voice.default_language','ta')`)
	require.NoError(t, err)
	insertAlert(t, db, "alert-tenant", "tenant-a", SeverityWarning, clock.t, `{"driver_id":"drv-1"}`)
	log, err = svc.Evaluate(ctx, "tenant-a", "alert-tenant")
	require.NoError(t, err)
	assert.Equal(t, "ta", log.Language)

	// Nothing configured -> en.
	_, err = db.Exec(`DELETE FROM company_config WHERE key = 'voice.default_language'`)
	require.NoError(t, err)
	insertAlert(t, db, "alert-fallback", "tenant-a", SeverityWarning, clock.t, ``)
	log, err = svc.Evaluate(ctx, "tenant-a", "alert-fallback")
	require.NoError(t, err)
	assert.Equal(t, "en", log.Language)
}

func TestTenantIsolation(t *testing.T) {
	db := newTestDB(t)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	svc := newTestService(t, db, clock)
	ctx := context.Background()

	_, err := svc.UpsertLevel(ctx, LevelInput{TenantID: "tenant-a", AlertType: "low_fuel", Severity: SeverityWarning,
		Level: 1, AfterSeconds: 0, Action: ActionNotify})
	require.NoError(t, err)
	insertAlert(t, db, "alert-a", "tenant-a", SeverityWarning, clock.t, `{}`)
	insertAlert(t, db, "alert-b", "tenant-b", SeverityWarning, clock.t, `{}`)

	log, err := svc.Evaluate(ctx, "tenant-a", "alert-a")
	require.NoError(t, err)
	require.NotNil(t, log)

	foreign, err := svc.Evaluate(ctx, "tenant-b", "alert-b")
	require.NoError(t, err)
	assert.Nil(t, foreign, "tenant-b has no ladder of its own")

	_, err = svc.GetLog(ctx, "tenant-b", log.ID)
	assert.ErrorIs(t, err, ErrNotFound)
	logs, err := svc.ListLogs(ctx, "tenant-b", "", 100)
	require.NoError(t, err)
	assert.Empty(t, logs)

	// Same unique key in another tenant is a separate rung.
	_, err = svc.UpsertLevel(ctx, LevelInput{TenantID: "tenant-b", AlertType: "low_fuel", Severity: SeverityWarning,
		Level: 1, AfterSeconds: 0, Action: ActionNotify})
	require.NoError(t, err)
	var n int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM voice_escalation_levels WHERE alert_type = 'low_fuel' AND level = 1`).Scan(&n))
	assert.Equal(t, 2, n)
}

func TestLinksInCabCallJobsAndStatusLifecycle(t *testing.T) {
	db := newTestDB(t)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	svc := newTestService(t, db, clock)
	ctx := context.Background()

	// In-cab TTS links the playback queue; its ack flows back into the log.
	_, err := svc.UpsertLevel(ctx, LevelInput{TenantID: "tenant-a", AlertType: "low_fuel", Severity: SeverityWarning,
		Level: 1, AfterSeconds: 0, Action: LadderInCabTTS, TemplateID: "tpl-en"})
	require.NoError(t, err)
	insertAlert(t, db, "alert-voice", "tenant-a", SeverityWarning, clock.t, `{"driver_id":"drv-1","vehicle_id":"veh-1"}`)
	log, err := svc.Evaluate(ctx, "tenant-a", "alert-voice")
	require.NoError(t, err)
	require.NotEmpty(t, log.VoiceQueueID)

	_, err = db.Exec(`UPDATE in_cab_voice_queue SET status = 'ACKED' WHERE id = ?`, log.VoiceQueueID)
	require.NoError(t, err)
	refreshed, err := svc.Evaluate(ctx, "tenant-a", "alert-voice")
	require.NoError(t, err)
	assert.Equal(t, StatusAcked, refreshed.Status)

	_, err = svc.MarkStatus(ctx, "tenant-a", log.ID, StatusPending)
	assert.ErrorIs(t, err, ErrIllegalStatus, "ACKED is terminal")

	// Call action links a call_jobs row of purpose alert_ivr.
	_, err = svc.UpsertLevel(ctx, LevelInput{TenantID: "tenant-a", AlertType: "low_fuel", Severity: SeverityCritical,
		Level: 1, AfterSeconds: 0, Action: LadderTTSCallDriver})
	require.NoError(t, err)
	insertAlert(t, db, "alert-call", "tenant-a", SeverityCritical, clock.t, `{"driver_id":"drv-1","vehicle_id":"veh-1"}`)
	callLog, err := svc.Evaluate(ctx, "tenant-a", "alert-call")
	require.NoError(t, err)
	require.NotNil(t, callLog)
	assert.Equal(t, StatusSent, callLog.Status)
	snap, err := SnapshotOf(*callLog)
	require.NoError(t, err)
	require.NotEmpty(t, snap.CallJobID)

	var purpose, alertID, phone string
	require.NoError(t, db.QueryRow(`SELECT purpose, alert_id, recipient_phone FROM call_jobs WHERE id = ?`, snap.CallJobID).
		Scan(&purpose, &alertID, &phone))
	assert.Equal(t, "alert_ivr", purpose)
	assert.Equal(t, "alert-call", alertID)
	assert.Equal(t, "+919000000000", phone)
}

func TestUpsertLevelValidation(t *testing.T) {
	db := newTestDB(t)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	svc := newTestService(t, db, clock)
	ctx := context.Background()

	_, err := svc.UpsertLevel(ctx, LevelInput{TenantID: "tenant-a", AlertType: "low_fuel", Severity: "bogus", Level: 1, Action: ActionNotify})
	assert.ErrorIs(t, err, ErrValidation)
	_, err = svc.UpsertLevel(ctx, LevelInput{TenantID: "tenant-a", AlertType: "low_fuel", Level: 0, Action: ActionNotify})
	assert.ErrorIs(t, err, ErrValidation)
	_, err = svc.UpsertLevel(ctx, LevelInput{TenantID: "tenant-a", AlertType: "low_fuel", Level: 1, Action: "YELL"})
	assert.ErrorIs(t, err, ErrValidation)
	_, err = svc.UpsertLevel(ctx, LevelInput{AlertType: "low_fuel", Level: 1, Action: ActionNotify})
	assert.ErrorIs(t, err, ErrTenantRequired)
}

// The one-live-attempt invariant is enforced by the insert itself, so two
// concurrent evaluators cannot append duplicate ladder attempts.
func TestInsertLogDedupesLiveAttempt(t *testing.T) {
	db := newTestDB(t)
	repo := NewRepository(db)
	ctx := context.Background()
	now := time.Now().UTC()

	insertAlert(t, db, "al-live", "tenant-a", "critical", now, "{}")
	_, err := db.Exec(`INSERT INTO voice_escalation_levels
		(id, tenant_id, alert_type, severity, level, after_seconds, action, enabled)
		VALUES ('lvl-live', 'tenant-a', 'low_fuel', 'critical', 1, 0, 'VOICE', 1)`)
	require.NoError(t, err)

	first := &Log{ID: "vel-first", TenantID: "tenant-a", AlertID: "al-live", LevelID: "lvl-live",
		Level: 1, Action: ActionVoice, Status: StatusSent, TriggeredAt: now}
	inserted, err := repo.InsertLog(ctx, first)
	require.NoError(t, err)
	assert.True(t, inserted)

	second := &Log{ID: "vel-second", TenantID: "tenant-a", AlertID: "al-live", LevelID: "lvl-live",
		Level: 1, Action: ActionVoice, Status: StatusSent, TriggeredAt: now}
	inserted, err = repo.InsertLog(ctx, second)
	require.NoError(t, err)
	assert.False(t, inserted)
	assert.Equal(t, 1, countLogs(t, db, "tenant-a"))
}

// TestInsertLogMapsLiveAttemptUniqueViolation simulates the race the
// insert-select cannot see: another evaluator opens the live attempt between
// the NOT EXISTS check and our insert. uq_voice_escalation_log_live rejects it
// and InsertLog reports the loss as (false, nil), not a raw driver error.
func TestInsertLogMapsLiveAttemptUniqueViolation(t *testing.T) {
	db := newTestDB(t)
	repo := NewRepository(db)
	ctx := context.Background()
	now := time.Now().UTC()
	insertAlert(t, db, "al-race", "tenant-a", "critical", now, "{}")

	_, err := db.Exec(`CREATE TRIGGER race_live_attempt BEFORE INSERT ON voice_escalation_log
		WHEN NEW.alert_id IS NOT NULL AND NEW.id != 'vel-racer'
		BEGIN
			INSERT INTO voice_escalation_log (id, tenant_id, alert_id, level, action, status)
			VALUES ('vel-racer', NEW.tenant_id, NEW.alert_id, NEW.level, 'VOICE', 'SENT');
		END`)
	require.NoError(t, err)

	l := &Log{ID: "vel-outer", TenantID: "tenant-a", AlertID: "al-race", Level: 1,
		Action: ActionVoice, Status: StatusSent, TriggeredAt: now}
	inserted, err := repo.InsertLog(ctx, l)
	require.NoError(t, err)
	assert.False(t, inserted)
}

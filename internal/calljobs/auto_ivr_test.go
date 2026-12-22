package calljobs_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/calljobs"
)

func TestAutoIVR_OncePerAlertNumberWithCooldown(t *testing.T) {
	db := openTestDB(t)
	clock := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	svc := calljobs.NewService(db, calljobs.Options{
		Provider:          &fakeProvider{},
		AutoIVRAlertTypes: []string{"cargo_lock_tamper"},
		AutoIVRCooldown:   15 * time.Minute,
		Now:               func() time.Time { return clock },
	})
	ctx := context.Background()

	seedAlert(t, db, "al-auto", "tenant-a", "open", `{}`)
	mustExec(t, db, `INSERT INTO alert_rules
		(id, source, alert_type, name, severity, cooldown_seconds, channel_routing, escalation_schedule)
		VALUES ('rule-auto-test', 'telemetry', 'cargo_lock_tamper', 'Auto IVR', 'critical', 300,
		'{"in_app":true}',
		'[{"after_seconds":0,"target_role":"","channel":"in_app","recipients":["+919800000001","+919800000002"]}]')`)
	mustExec(t, db, `UPDATE alerts SET rule_id = 'rule-auto-test' WHERE id = 'al-auto'`)

	jobs, err := svc.AutoIVR(ctx, "tenant-a", "al-auto")
	require.NoError(t, err)
	require.Len(t, jobs, 2, "one call per escalation-schedule number")
	assert.Equal(t, calljobs.PurposeAlertIVR, jobs[0].Purpose)

	// Re-running the hook while both calls are live creates nothing.
	jobs, err = svc.AutoIVR(ctx, "tenant-a", "al-auto")
	require.NoError(t, err)
	assert.Empty(t, jobs)

	// Same alert+number is still guarded while live.
	_, err = svc.CreateFromAlert(ctx, calljobs.CreateFromAlertInput{
		TenantID: "tenant-a", AlertID: "al-auto", ManualPhone: "+919800000001",
	})
	assert.ErrorIs(t, err, calljobs.ErrLiveCallExists)

	// Calls finish, but the cooldown still holds the numbers.
	mustExec(t, db, `UPDATE call_jobs SET status = 'completed' WHERE alert_id = 'al-auto'`)
	jobs, err = svc.AutoIVR(ctx, "tenant-a", "al-auto")
	require.NoError(t, err)
	assert.Empty(t, jobs, "cooldown blocks a re-call")

	// After the cooldown a new call is allowed.
	clock = clock.Add(16 * time.Minute)
	jobs, err = svc.AutoIVR(ctx, "tenant-a", "al-auto")
	require.NoError(t, err)
	assert.Len(t, jobs, 2)

	// Foreign tenant: the alert reads as missing and no call is created.
	_, err = svc.AutoIVR(ctx, "tenant-b", "al-auto")
	assert.ErrorIs(t, err, calljobs.ErrNotFound)
	jobsB, err := svc.List(ctx, "tenant-b", calljobs.ListFilter{})
	require.NoError(t, err)
	assert.Empty(t, jobsB)

	// Non-configured alert types never auto-dial.
	mustExec(t, db, `UPDATE alerts SET alert_type = 'speeding' WHERE id = 'al-auto'`)
	jobs, err = svc.AutoIVR(ctx, "tenant-a", "al-auto")
	require.NoError(t, err)
	assert.Empty(t, jobs)
}

func TestAutoIVR_ResolvesTargetRolePhones(t *testing.T) {
	db := openTestDB(t)
	clock := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	svc := calljobs.NewService(db, calljobs.Options{
		Provider:          &fakeProvider{},
		AutoIVRAlertTypes: []string{"cargo_lock_tamper"},
		Now:               func() time.Time { return clock },
	})
	ctx := context.Background()
	seedAlert(t, db, "al-role", "tenant-a", "open", `{}`)
	mustExec(t, db, `INSERT INTO users (id, tenant_id, email, phone, password_hash, name, role_id, status)
		VALUES ('u-role', 'tenant-a', 'role@example.com', '+919800000009', 'x', 'On Call',
		(SELECT id FROM roles WHERE lower(name) = 'dispatcher' LIMIT 1), 'active')`)
	mustExec(t, db, `INSERT INTO alert_rules
		(id, source, alert_type, name, severity, cooldown_seconds, channel_routing, escalation_schedule)
		VALUES ('rule-role-test', 'telemetry', 'cargo_lock_tamper', 'Role IVR', 'critical', 300,
		'{"in_app":true}', '[{"after_seconds":0,"target_role":"dispatcher","channel":"in_app"}]')`)
	mustExec(t, db, `UPDATE alerts SET rule_id = 'rule-role-test' WHERE id = 'al-role'`)

	jobs, err := svc.AutoIVR(ctx, "tenant-a", "al-role")
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	assert.Equal(t, "+919800000009", jobs[0].RecipientPhone)
}

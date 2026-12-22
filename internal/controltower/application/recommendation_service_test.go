package application

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	alertsdomain "transport-app/internal/alerts/domain"
	"transport-app/internal/controltower/domain"
	dispatchapp "transport-app/internal/dispatch/application"
	"transport-app/internal/shared"
	tripagg "transport-app/internal/trip/domain/aggregate"
)

// ── fakes ────────────────────────────────────────────────────────────────

type fakeTower struct {
	trips  []domain.ControlTowerTrip
	tenant shared.TenantID
	byID   map[string]domain.ControlTowerTrip
}

func (f *fakeTower) GetTrips(context.Context, shared.TenantID, string) ([]domain.ControlTowerTrip, error) {
	return f.trips, nil
}

func (f *fakeTower) GetTrip(_ context.Context, tenantID shared.TenantID, tripID string) (*domain.ControlTowerTrip, error) {
	if f.tenant != "" && tenantID != f.tenant {
		return nil, sql.ErrNoRows
	}
	if t, ok := f.byID[tripID]; ok {
		return &t, nil
	}
	return nil, sql.ErrNoRows
}

type fakeDispatch struct {
	driverCmds  []dispatchapp.AssignDriverCommand
	vehicleCmds []dispatchapp.AssignVehicleCommand
	err         error
}

func (f *fakeDispatch) AssignDriver(_ context.Context, cmd dispatchapp.AssignDriverCommand) error {
	f.driverCmds = append(f.driverCmds, cmd)
	return f.err
}

func (f *fakeDispatch) AssignVehicle(_ context.Context, cmd dispatchapp.AssignVehicleCommand) error {
	f.vehicleCmds = append(f.vehicleCmds, cmd)
	return f.err
}

type fakeAlertOps struct {
	alerts     []alertsdomain.Alert
	ackOK      bool
	snoozeOK   bool
	acked      []string
	snoozed    []string
	snoozeTill time.Time
	err        error
}

func (f *fakeAlertOps) ListInbox(context.Context, string, string, int) ([]alertsdomain.Alert, error) {
	return f.alerts, f.err
}

func (f *fakeAlertOps) InboxAck(_ context.Context, alertID, _, _ string) (bool, error) {
	f.acked = append(f.acked, alertID)
	return f.ackOK, f.err
}

func (f *fakeAlertOps) InboxSnooze(_ context.Context, alertID, _, _ string, until time.Time) (bool, error) {
	f.snoozed = append(f.snoozed, alertID)
	f.snoozeTill = until
	return f.snoozeOK, f.err
}

type fakeApproval struct {
	tools   []string
	args    []string
	summary []string
	id      string
	err     error
}

func (f *fakeApproval) SubmitProposal(_ context.Context, toolName, summary string, args json.RawMessage, _, _ string) (string, error) {
	f.tools = append(f.tools, toolName)
	f.summary = append(f.summary, summary)
	f.args = append(f.args, string(args))
	if f.id == "" {
		f.id = "act-1"
	}
	return f.id, f.err
}

type fakeNarrator struct {
	reply string
	err   error
	calls int
}

func (f *fakeNarrator) Complete(context.Context, string) (string, error) {
	f.calls++
	return f.reply, f.err
}

func fixedNow() time.Time { return time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC) }

func testTower() *fakeTower {
	eta := fixedNow().Add(-15 * time.Minute)
	trip := domain.ControlTowerTrip{
		TripID: "trip-1", TripNumber: "TRIP-1", Status: "in_transit",
		Driver:      domain.DriverInfo{ID: "d1", Name: "Driver One", Phone: "999"},
		Vehicle:     domain.VehicleInfo{ID: "v1", VehicleNumber: "VH-1"},
		Telemetry:   domain.ControlTowerTelemetry{EtaMax: &eta, MarkerStatus: "running"},
		CurrentStop: &domain.ControlTowerStop{ID: "s1", StopSequence: 1, Latitude: 28.6, Longitude: 77.1, Status: "pending"},
	}
	return &fakeTower{trips: []domain.ControlTowerTrip{trip}, tenant: "tenant-a", byID: map[string]domain.ControlTowerTrip{"trip-1": trip}}
}

func newTestService(t *testing.T, tower TripProjection) (*RecommendationService, *sql.DB) {
	t.Helper()
	db := openFeedbackDB(t)
	svc := NewRecommendationService(db, tower).WithClock(fixedNow)
	return svc, db
}

// ── List / narration ────────────────────────────────────────────────────

func TestRecommendationService_List_DeterministicWithoutLLM(t *testing.T) {
	svc, db := newTestService(t, testTower())
	defer db.Close()

	recs, err := svc.List(context.Background(), "tenant-a", ListOptions{WithAI: true})
	require.NoError(t, err)
	require.Len(t, recs, 1)
	assert.Equal(t, RecKindDelayedTrip, recs[0].Kind)
	assert.Nil(t, recs[0].AI, "no narrator configured: deterministic only")
}

func TestRecommendationService_List_NarratesWhenConfigured(t *testing.T) {
	svc, db := newTestService(t, testTower())
	defer db.Close()
	n := &fakeNarrator{reply: `{"rationale":"Trip is late; call the driver.","action":{"tool":"assign_driver","args":{"trip_id":"trip-1","driver_id":"d9"}}}`}
	svc.WithNarrator(n, "test-model")

	recs, err := svc.List(context.Background(), "tenant-a", ListOptions{WithAI: true})
	require.NoError(t, err)
	require.Len(t, recs, 1)
	require.NotNil(t, recs[0].AI)
	assert.Equal(t, "Trip is late; call the driver.", recs[0].AI.Rationale)
	assert.Equal(t, ActionAssignDriver, recs[0].AI.Tool)
	assert.Equal(t, "d9", recs[0].AI.Args["driver_id"])
	assert.Equal(t, "test-model", recs[0].AI.Model)
	assert.Equal(t, 1, n.calls)
}

func TestRecommendationService_List_FailsClosedOnBadNarration(t *testing.T) {
	cases := []struct {
		name  string
		reply string
		err   error
	}{
		{"llm error", "", errors.New("provider down")},
		{"not json", "assign someone please", nil},
		{"unknown tool", `{"rationale":"x","action":{"tool":"drop_database","args":{"trip_id":"trip-1"}}}`, nil},
		{"wrong trip", `{"rationale":"x","action":{"tool":"assign_driver","args":{"trip_id":"other","driver_id":"d9"}}}`, nil},
		{"empty rationale", `{"rationale":"  "}`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, db := newTestService(t, testTower())
			defer db.Close()
			svc.WithNarrator(&fakeNarrator{reply: tc.reply, err: tc.err}, "")
			recs, err := svc.List(context.Background(), "tenant-a", ListOptions{WithAI: true})
			require.NoError(t, err)
			require.Len(t, recs, 1)
			assert.Nil(t, recs[0].AI, "bad LLM output must not enrich the recommendation")
			assert.Equal(t, RecKindDelayedTrip, recs[0].Kind)
		})
	}
}

func TestRecommendationService_List_TenantRequired(t *testing.T) {
	svc := NewRecommendationService(nil, testTower())
	_, err := svc.List(context.Background(), "", ListOptions{})
	require.Error(t, err)
}

// ── Apply ───────────────────────────────────────────────────────────────

func TestRecommendationService_ApplyAssignDriver(t *testing.T) {
	svc, db := newTestService(t, testTower())
	defer db.Close()
	d := &fakeDispatch{}
	svc.WithDispatch(d)

	res, err := svc.Apply(context.Background(), "tenant-a", "user-1", "Admin", ApplyRecommendationRequest{
		RecommendationID: "stuck_dispatch:trip-1:no_driver",
		Kind:             RecKindStuckDispatch,
		Action:           ActionAssignDriver,
		TripID:           "trip-1",
		DriverID:         "d1",
	})
	require.NoError(t, err)
	assert.Equal(t, FeedbackApplied, res.Status)
	require.Len(t, d.driverCmds, 1)
	assert.Equal(t, tripagg.TripID("trip-1"), d.driverCmds[0].TripID)
	assert.Equal(t, "d1", d.driverCmds[0].DriverID)
	assert.Equal(t, shared.TenantID("tenant-a"), d.driverCmds[0].TenantID)
	assert.Equal(t, "user-1", d.driverCmds[0].ActorID)

	fb, err := svc.Feedback(context.Background(), "tenant-a", 10)
	require.NoError(t, err)
	require.Len(t, fb, 1)
	assert.Equal(t, FeedbackApplied, fb[0].Status)
	assert.Equal(t, "user-1", fb[0].ActedBy)
	assert.Equal(t, "trip-1", fb[0].EntityID)
}

func TestRecommendationService_ApplyAssignVehicle(t *testing.T) {
	svc, db := newTestService(t, testTower())
	defer db.Close()
	d := &fakeDispatch{}
	svc.WithDispatch(d)

	_, err := svc.Apply(context.Background(), "tenant-a", "user-1", "Admin", ApplyRecommendationRequest{
		RecommendationID: "stuck_dispatch:trip-1:no_vehicle",
		Action:           ActionAssignVehicle, TripID: "trip-1", VehicleID: "v9",
	})
	require.NoError(t, err)
	require.Len(t, d.vehicleCmds, 1)
	assert.Equal(t, "v9", d.vehicleCmds[0].VehicleID)
}

func TestRecommendationService_ApplyAlertAckAndSnooze(t *testing.T) {
	svc, db := newTestService(t, testTower())
	defer db.Close()
	a := &fakeAlertOps{ackOK: true, snoozeOK: true}
	svc.WithAlerts(a)

	_, err := svc.Apply(context.Background(), "tenant-a", "user-1", "Admin", ApplyRecommendationRequest{
		RecommendationID: "critical_alert:alert-1", Action: ActionAckAlert, AlertID: "alert-1",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"alert-1"}, a.acked)

	_, err = svc.Apply(context.Background(), "tenant-a", "user-1", "Admin", ApplyRecommendationRequest{
		RecommendationID: "critical_alert:alert-1", Action: ActionSnoozeAlert, AlertID: "alert-1", SnoozeMinutes: 45,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"alert-1"}, a.snoozed)
	assert.Equal(t, fixedNow().Add(45*time.Minute), a.snoozeTill)
}

func TestRecommendationService_ApplyForeignEntityIs404(t *testing.T) {
	svc, db := newTestService(t, testTower())
	defer db.Close()
	svc.WithDispatch(&fakeDispatch{})
	svc.WithAlerts(&fakeAlertOps{ackOK: false})

	_, err := svc.Apply(context.Background(), "tenant-b", "user-1", "Admin", ApplyRecommendationRequest{
		RecommendationID: "x", Action: ActionAssignDriver, TripID: "trip-1", DriverID: "d1",
	})
	assert.ErrorIs(t, err, ErrRecommendationNotFound, "trip belongs to tenant-a")

	_, err = svc.Apply(context.Background(), "tenant-a", "user-1", "Admin", ApplyRecommendationRequest{
		RecommendationID: "x", Action: ActionAckAlert, AlertID: "foreign-alert",
	})
	assert.ErrorIs(t, err, ErrRecommendationNotFound, "alert update matched no tenant row")
}

func TestRecommendationService_ApplyRejectsUnsupportedAction(t *testing.T) {
	svc, db := newTestService(t, testTower())
	defer db.Close()
	for _, action := range []string{ActionEscalate, ActionCallDriver, "", "drop_table"} {
		_, err := svc.Apply(context.Background(), "tenant-a", "u", "U", ApplyRecommendationRequest{
			RecommendationID: "x", Action: action,
		})
		assert.ErrorIs(t, err, ErrRecommendationAction, action)
	}
}

// ── AI proposals ───────────────────────────────────────────────────────

func TestRecommendationService_QueueAIProposal_GoesThroughApprovalGate(t *testing.T) {
	svc, db := newTestService(t, testTower())
	defer db.Close()
	dispatch := &fakeDispatch{}
	gate := &fakeApproval{id: "act-42"}
	svc.WithDispatch(dispatch).WithApproval(gate)

	res, err := svc.QueueAIProposal(context.Background(), "tenant-a", "user-1", "Admin", AIProposalRequest{
		RecommendationID: "stuck_dispatch:trip-1:no_driver",
		Kind:             RecKindStuckDispatch,
		Tool:             ActionAssignDriver,
		Args:             map[string]string{"trip_id": "trip-1", "driver_id": "d1"},
		Summary:          "Assign nearest driver",
		Rationale:        "closest driver",
	})
	require.NoError(t, err)
	assert.Equal(t, "act-42", res.ApprovalActionID)
	assert.Equal(t, FeedbackQueued, res.Status)
	assert.Empty(t, dispatch.driverCmds, "the LLM proposal must never execute directly")
	require.Len(t, gate.tools, 1)
	assert.Equal(t, ActionAssignDriver, gate.tools[0])
	assert.Contains(t, gate.args[0], `"trip_id":"trip-1"`)

	fb, err := svc.Feedback(context.Background(), "tenant-a", 10)
	require.NoError(t, err)
	require.Len(t, fb, 1)
	assert.Equal(t, FeedbackQueued, fb[0].Status)
	assert.True(t, fb[0].AIAssisted)
	assert.Equal(t, "act-42", fb[0].ApprovalActionID)
}

func TestRecommendationService_QueueAIProposal_FailsClosed(t *testing.T) {
	svc, db := newTestService(t, testTower())
	defer db.Close()

	// No approval gate configured.
	_, err := svc.QueueAIProposal(context.Background(), "tenant-a", "u", "U", AIProposalRequest{
		Tool: ActionAssignDriver, Args: map[string]string{"trip_id": "trip-1", "driver_id": "d1"},
	})
	assert.ErrorIs(t, err, ErrRecommendationAI)

	// Gate present but tool not in the allowed set.
	svc.WithApproval(&fakeApproval{})
	_, err = svc.QueueAIProposal(context.Background(), "tenant-a", "u", "U", AIProposalRequest{
		Tool: "drop_database", Args: map[string]string{"trip_id": "trip-1"},
	})
	assert.ErrorIs(t, err, ErrRecommendationAction)

	// Foreign trip is a 404 even with an otherwise valid proposal.
	_, err = svc.QueueAIProposal(context.Background(), "tenant-b", "u", "U", AIProposalRequest{
		Tool: ActionAssignDriver, Args: map[string]string{"trip_id": "trip-1", "driver_id": "d1"},
	})
	assert.ErrorIs(t, err, ErrRecommendationNotFound)
}

// ── Feedback persistence / tenant isolation ────────────────────────────

func openFeedbackDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE controltower_recommendation_feedback (
		id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, recommendation_id TEXT NOT NULL,
		kind TEXT NOT NULL DEFAULT '', status TEXT NOT NULL,
		action_type TEXT NOT NULL DEFAULT '', entity_type TEXT NOT NULL DEFAULT '',
		entity_id TEXT NOT NULL DEFAULT '', ai_assisted INTEGER NOT NULL DEFAULT 0,
		model TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL DEFAULT '',
		acted_by TEXT NOT NULL DEFAULT '', acted_by_name TEXT NOT NULL DEFAULT '',
		approval_action_id TEXT NOT NULL DEFAULT '',
		acted_at DATETIME NOT NULL DEFAULT (datetime('now')))`)
	require.NoError(t, err)
	return db
}

func TestFeedbackStore_PersistsAndIsolatesTenants(t *testing.T) {
	db := openFeedbackDB(t)
	defer db.Close()
	store := NewFeedbackStore(db)

	require.NoError(t, store.Record(context.Background(), &RecommendationFeedback{
		TenantID: "tenant-a", RecommendationID: "rec-1", Kind: RecKindDelayedTrip,
		Status: FeedbackApplied, ActionType: ActionCallDriver, ActedBy: "u1", ActedAt: fixedNow(),
	}))
	require.NoError(t, store.Record(context.Background(), &RecommendationFeedback{
		TenantID: "tenant-b", RecommendationID: "rec-2", Kind: RecKindSOS,
		Status: FeedbackDismissed, ActedBy: "u2", ActedAt: fixedNow().Add(time.Minute),
	}))

	a, err := store.List(context.Background(), "tenant-a", 10)
	require.NoError(t, err)
	require.Len(t, a, 1)
	assert.Equal(t, "rec-1", a[0].RecommendationID)

	b, err := store.List(context.Background(), "tenant-b", 10)
	require.NoError(t, err)
	require.Len(t, b, 1)
	assert.Equal(t, "rec-2", b[0].RecommendationID)

	none, err := store.List(context.Background(), "", 10)
	require.NoError(t, err)
	assert.Empty(t, none, "blank tenant must never return rows")
}

func TestRecommendationService_DismissRecordsFeedback(t *testing.T) {
	svc, db := newTestService(t, testTower())
	defer db.Close()

	require.NoError(t, svc.Dismiss(context.Background(), "tenant-a", "user-1", "Admin", DismissRecommendationRequest{
		RecommendationID: "idle_vehicle:v1", Kind: RecKindIdleVehicle,
		EntityType: "vehicle", EntityID: "v1", Reason: "not needed",
	}))
	fb, err := svc.Feedback(context.Background(), "tenant-a", 10)
	require.NoError(t, err)
	require.Len(t, fb, 1)
	assert.Equal(t, FeedbackDismissed, fb[0].Status)
	assert.Equal(t, "not needed", fb[0].Reason)
}

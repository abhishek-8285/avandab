package sap

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/shared"
)

func sapTestDB(t *testing.T) *sql.DB {
	t.Helper()
	cwd, _ := os.Getwd()
	if filepath.Base(cwd) == "sap" {
		t.Chdir("../../..")
	}
	name := fmt.Sprintf("test_sap_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, "db/migrations"))
	t.Cleanup(func() { _ = db.Close() })
	for _, tid := range []string{"tenant-a", "tenant-b"} {
		_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES (?, ?, ?)`, tid, tid, tid)
		require.NoError(t, err)
	}
	return db
}

func sapCtx(tid string) context.Context {
	return shared.ContextWithTenantID(context.Background(), shared.TenantID(tid))
}

type fakeAdapter struct {
	pushes  int
	fails   int
	pushed  []OutboundMessage
	pages   []PullPage
	pullErr error
}

func (f *fakeAdapter) Name() string     { return AdapterName }
func (f *fakeAdapter) Configured() bool { return true }

func (f *fakeAdapter) Push(_ context.Context, msg OutboundMessage) (PushResult, error) {
	f.pushes++
	f.pushed = append(f.pushed, msg)
	if f.fails > 0 {
		f.fails--
		return PushResult{}, errors.New("sap_unavailable: boom")
	}
	return PushResult{ExternalID: "SAP-" + msg.EntityID, MessageID: "MSG-" + msg.EntityID, Status: "acked"}, nil
}

func (f *fakeAdapter) Pull(_ context.Context, _, _ string) (PullPage, error) {
	if f.pullErr != nil {
		return PullPage{}, f.pullErr
	}
	if len(f.pages) == 0 {
		return PullPage{}, nil
	}
	page := f.pages[0]
	f.pages = f.pages[1:]
	return page, nil
}

func TestPushStateMachine_BackoffAndRecovery(t *testing.T) {
	db := sapTestDB(t)
	fixed := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	fake := &fakeAdapter{fails: 1}
	svc := NewService(db, fake)
	svc.now = func() time.Time { return fixed }
	ctx := sapCtx("tenant-a")

	msg, inserted, err := svc.Enqueue(ctx, OutboundMessage{
		EntityType: EntityInvoice, EntityID: "inv-1", IdempotencyKey: "invoice:inv-1",
		Payload: json.RawMessage(`{"amount":100}`),
	})
	require.NoError(t, err)
	require.True(t, inserted)

	res, err := svc.TriggerPush(ctx, EntityInvoice)
	require.Error(t, err)
	require.Equal(t, 1, res.Failed)
	require.Equal(t, 1, fake.pushes)

	st, err := svc.StateFor(ctx, EntityInvoice, DirectionOut)
	require.NoError(t, err)
	require.Equal(t, StatusError, st.Status)
	require.Equal(t, 1, st.ErrorCount)

	got, err := svc.GetMessage(ctx, msg.ID)
	require.NoError(t, err)
	require.Equal(t, "failed", got.Status)
	require.Equal(t, 1, got.Attempts)
	require.Equal(t, "sap_unavailable", got.ErrorCode)
	require.NotNil(t, got.NextAttemptAt)
	require.True(t, fixed.Add(time.Minute).Equal(*got.NextAttemptAt), "first retry is scheduled 1m out: %v", got.NextAttemptAt)
	require.Equal(t, time.Minute, Backoff(1))

	// Immediate retry: backoff must stop the send and keep the error state.
	fixed = fixed.Add(30 * time.Second)
	res, err = svc.TriggerPush(ctx, EntityInvoice)
	require.NoError(t, err)
	require.Equal(t, 0, res.Sent)
	require.Equal(t, 1, res.Deferred)
	require.Equal(t, 1, fake.pushes, "must not re-send inside the backoff window")

	// After the retry time the same message goes out exactly once and the
	// state recovers to idle.
	fixed = fixed.Add(2 * time.Minute)
	res, err = svc.TriggerPush(ctx, EntityInvoice)
	require.NoError(t, err)
	require.Equal(t, 1, res.Sent)
	require.Equal(t, 2, fake.pushes)
	st, err = svc.StateFor(ctx, EntityInvoice, DirectionOut)
	require.NoError(t, err)
	require.Equal(t, StatusIdle, st.Status)
	require.Equal(t, 0, st.ErrorCount)
	require.Empty(t, st.LastError)

	// Replaying the same message never sends again.
	_, inserted, err = svc.Enqueue(ctx, OutboundMessage{
		EntityType: EntityInvoice, EntityID: "inv-1", IdempotencyKey: "invoice:inv-1",
		Payload: json.RawMessage(`{"amount":100}`),
	})
	require.NoError(t, err)
	require.False(t, inserted, "same idempotency key must return the existing row")
	res, err = svc.TriggerPush(ctx, EntityInvoice)
	require.NoError(t, err)
	require.Equal(t, 0, res.Sent)
	require.Equal(t, 2, fake.pushes, "idempotent replay must not double-send")
}

func TestBackoff_GrowsAndCaps(t *testing.T) {
	require.Equal(t, time.Minute, Backoff(0))
	require.Equal(t, time.Minute, Backoff(1))
	require.Equal(t, 2*time.Minute, Backoff(2))
	require.Equal(t, 4*time.Minute, Backoff(3))
	require.Equal(t, time.Hour, Backoff(7))
	require.Equal(t, time.Hour, Backoff(100))
}

func TestStateMachine_PauseResumeAndRunningGuard(t *testing.T) {
	db := sapTestDB(t)
	svc := NewService(db, &fakeAdapter{})
	ctx := sapCtx("tenant-a")

	st, err := svc.Pause(ctx, EntityJournal, DirectionOut)
	require.NoError(t, err)
	require.Equal(t, StatusPaused, st.Status)

	_, err = svc.TriggerPush(ctx, EntityJournal)
	require.ErrorIs(t, err, ErrPaused)

	st, err = svc.Resume(ctx, EntityJournal, DirectionOut)
	require.NoError(t, err)
	require.Equal(t, StatusIdle, st.Status)

	require.NoError(t, svc.setState(ctx, "tenant-a", EntityJournal, DirectionOut, StatusRunning, 0, "", nil, nil))
	_, err = svc.TriggerPush(ctx, EntityJournal)
	require.ErrorIs(t, err, ErrRunning)
}

func TestTenantIsolation_StatesMessagesAndIdempotency(t *testing.T) {
	db := sapTestDB(t)
	fake := &fakeAdapter{}
	svc := NewService(db, fake)
	ctxA, ctxB := sapCtx("tenant-a"), sapCtx("tenant-b")

	msgA, _, err := svc.Enqueue(ctxA, OutboundMessage{
		EntityType: EntityInvoice, EntityID: "inv-a", IdempotencyKey: "invoice:inv-a",
		Payload: json.RawMessage(`{"tenant":"a"}`),
	})
	require.NoError(t, err)
	_, err = svc.TriggerPush(ctxA, EntityInvoice)
	require.NoError(t, err)
	require.Equal(t, 1, fake.pushes)

	// Tenant B cannot read A's message and has no pending work of its own.
	_, err = svc.GetMessage(ctxB, msgA.ID)
	require.ErrorIs(t, err, ErrNotFound)
	listB, err := svc.ListMessages(ctxB, MessageFilter{})
	require.NoError(t, err)
	require.Empty(t, listB)
	resB, err := svc.TriggerPush(ctxB, EntityInvoice)
	require.NoError(t, err)
	require.Equal(t, 0, resB.Sent)
	require.Equal(t, 1, fake.pushes)

	stB, err := svc.StateFor(ctxB, EntityInvoice, DirectionOut)
	require.NoError(t, err)
	require.Equal(t, StatusIdle, stB.Status, "B must not inherit A's state")

	// A's idempotency key is not reusable by B.
	_, _, err = svc.Enqueue(ctxB, OutboundMessage{
		EntityType: EntityInvoice, EntityID: "inv-b", IdempotencyKey: "invoice:inv-a",
		Payload: json.RawMessage(`{}`),
	})
	require.Error(t, err)

	// A's mapping cannot be overwritten by B.
	err = upsertMapping(context.Background(), db, "tenant-b", EntityInvoice, "inv-a", AdapterName, "SAP-B", time.Now())
	require.Error(t, err)
	var owner string
	require.NoError(t, db.QueryRow(`SELECT tenant_id FROM accounting_mapping WHERE entity_type = ? AND entity_id = ? AND adapter = ?`,
		EntityInvoice, "inv-a", AdapterName).Scan(&owner))
	require.Equal(t, "tenant-a", owner)
}

func TestPull_InboundIdempotencyByMessageID(t *testing.T) {
	db := sapTestDB(t)
	fake := &fakeAdapter{pages: []PullPage{
		{
			Messages: []InboundMessage{{
				MessageID: "MSG-1", EntityType: EntityInvoice, EntityID: "inv-9",
				ExternalID: "SAP-9", Payload: json.RawMessage(`{"total":99}`),
			}},
			NextCursor: "cursor-1",
		},
		{
			Messages: []InboundMessage{{
				MessageID: "MSG-1", EntityType: EntityInvoice, EntityID: "inv-9",
				ExternalID: "SAP-9", Payload: json.RawMessage(`{"total":99}`),
			}},
			NextCursor: "cursor-1",
		},
	}}
	svc := NewService(db, fake)
	ctx := sapCtx("tenant-a")

	res, err := svc.TriggerPull(ctx, EntityInvoice)
	require.NoError(t, err)
	require.Equal(t, 1, res.Processed)
	require.Equal(t, 0, res.Duplicates)
	require.Equal(t, "cursor-1", res.Cursor)

	res, err = svc.TriggerPull(ctx, EntityInvoice)
	require.NoError(t, err)
	require.Equal(t, 0, res.Processed)
	require.Equal(t, 1, res.Duplicates, "same SAP message id must replay as duplicate")

	var logs, mappings int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM accounting_sync_log WHERE idempotency_key = 'sap-in:tenant-a:MSG-1'`).Scan(&logs))
	require.Equal(t, 1, logs)
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM accounting_mapping WHERE entity_id = 'inv-9'`).Scan(&mappings))
	require.Equal(t, 1, mappings)
	st, err := svc.StateFor(ctx, EntityInvoice, DirectionIn)
	require.NoError(t, err)
	require.Equal(t, "cursor-1", st.Cursor)
	require.Equal(t, StatusIdle, st.Status)
}

func TestPull_RejectsInboundWithoutMessageID(t *testing.T) {
	db := sapTestDB(t)
	fake := &fakeAdapter{pages: []PullPage{{Messages: []InboundMessage{{
		EntityType: EntityInvoice, EntityID: "inv-1", ExternalID: "SAP-1",
	}}}}}
	svc := NewService(db, fake)
	_, err := svc.TriggerPull(sapCtx("tenant-a"), EntityInvoice)
	require.Error(t, err)
	var logs int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM accounting_sync_log WHERE direction = 'in'`).Scan(&logs))
	require.Equal(t, 0, logs, "unkeyed inbound messages must not be recorded")
}

func TestSAPAdapter_UnconfiguredFailsClosed(t *testing.T) {
	for _, cfg := range []Config{
		{},
		{Enabled: true, Endpoint: "https://sap.example.com"},
		{Enabled: true, APIKey: "key"},
		{Enabled: false, Endpoint: "https://sap.example.com", APIKey: "key"},
	} {
		a := NewSAPAdapter(cfg)
		_, err := a.Push(context.Background(), OutboundMessage{EntityType: EntityInvoice, EntityID: "1", IdempotencyKey: "k", Payload: json.RawMessage(`{}`)})
		require.ErrorIs(t, err, ErrNotConfigured)
		_, err = a.Pull(context.Background(), EntityInvoice, "")
		require.ErrorIs(t, err, ErrNotConfigured)
	}
}

func TestService_UnconfiguredAdapterIsErrorNotSuccess(t *testing.T) {
	db := sapTestDB(t)
	svc := NewService(db, NewSAPAdapter(Config{}))
	ctx := sapCtx("tenant-a")
	msg, _, err := svc.Enqueue(ctx, OutboundMessage{
		EntityType: EntityInvoice, EntityID: "inv-1", IdempotencyKey: "invoice:inv-1",
		Payload: json.RawMessage(`{}`),
	})
	require.NoError(t, err)

	res, err := svc.TriggerPush(ctx, EntityInvoice)
	require.ErrorIs(t, err, ErrNotConfigured)
	require.Equal(t, 0, res.Sent)
	require.Equal(t, 1, res.Failed)

	got, err := svc.GetMessage(ctx, msg.ID)
	require.NoError(t, err)
	require.Equal(t, "failed", got.Status)
	require.Equal(t, "sap_not_configured", got.ErrorCode)
}

func TestSAPAdapter_ConfiguredHTTPRoundTrip(t *testing.T) {
	var sawKey bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawKey = r.Header.Get("X-API-Key") == "secret"
		switch r.Method {
		case http.MethodPost:
			if r.URL.Path != "/api/v1/sap/sync/invoice" {
				t.Errorf("push path = %q", r.URL.Path)
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode push body: %v", err)
				return
			}
			if body["idempotency_key"] != "invoice:1" {
				t.Errorf("idempotency_key = %v", body["idempotency_key"])
			}
			_, _ = w.Write([]byte(`{"external_id":"SAP-1","message_id":"MSG-1","status":"acked"}`))
		case http.MethodGet:
			if got := r.URL.Query().Get("cursor"); got != "cursor-0" {
				t.Errorf("cursor = %q", got)
			}
			_, _ = w.Write([]byte(`{"messages":[{"message_id":"MSG-9","entity_type":"invoice","entity_id":"inv-9","external_id":"SAP-9","payload":{"x":1}}],"next_cursor":"cursor-1"}`))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	a := NewSAPAdapter(Config{Enabled: true, Endpoint: srv.URL, APIKey: "secret"})
	require.True(t, a.Configured())

	pushed, err := a.Push(context.Background(), OutboundMessage{
		EntityType: EntityInvoice, EntityID: "inv-1", IdempotencyKey: "invoice:1", Payload: json.RawMessage(`{"amount":1}`),
	})
	require.NoError(t, err)
	require.Equal(t, "SAP-1", pushed.ExternalID)
	require.True(t, sawKey)

	page, err := a.Pull(context.Background(), EntityInvoice, "cursor-0")
	require.NoError(t, err)
	require.Equal(t, "cursor-1", page.NextCursor)
	require.Len(t, page.Messages, 1)
	require.Equal(t, "MSG-9", page.Messages[0].MessageID)
}

func TestSAPAdapter_Non2xxIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("upstream down"))
	}))
	defer srv.Close()
	a := NewSAPAdapter(Config{Enabled: true, Endpoint: srv.URL, APIKey: "k"})
	_, err := a.Push(context.Background(), OutboundMessage{EntityType: EntityInvoice, EntityID: "1", IdempotencyKey: "k", Payload: json.RawMessage(`{}`)})
	require.Error(t, err)
	require.False(t, errors.Is(err, ErrNotConfigured))
	require.Contains(t, err.Error(), "sap_unavailable")
}

func TestEnqueue_ValidatesInput(t *testing.T) {
	db := sapTestDB(t)
	svc := NewService(db, &fakeAdapter{})
	ctx := sapCtx("tenant-a")
	for _, in := range []OutboundMessage{
		{EntityType: EntityInvoice, EntityID: "1", Payload: json.RawMessage(`{}`)},
		{IdempotencyKey: "k", EntityID: "1", Payload: json.RawMessage(`{}`)},
		{IdempotencyKey: "k", EntityType: EntityInvoice, Payload: json.RawMessage(`{}`)},
		{IdempotencyKey: "k", EntityType: EntityInvoice, EntityID: "1", Payload: json.RawMessage(`not-json`)},
	} {
		_, _, err := svc.Enqueue(ctx, in)
		require.Error(t, err)
	}
	_, _, err := svc.Enqueue(context.Background(), OutboundMessage{IdempotencyKey: "k", EntityType: EntityInvoice, EntityID: "1"})
	require.Error(t, err, "tenant is required")
}

func TestListStates_FillsDefaultsAndIsTenantScoped(t *testing.T) {
	db := sapTestDB(t)
	svc := NewService(db, &fakeAdapter{})
	ctxA, ctxB := sapCtx("tenant-a"), sapCtx("tenant-b")

	require.NoError(t, svc.setState(ctxA, "tenant-a", EntityInvoice, DirectionOut, StatusPaused, 2, "boom", nil, nil))

	statesA, err := svc.ListStates(ctxA)
	require.NoError(t, err)
	require.Len(t, statesA, len(KnownEntities)*len(KnownDirections))
	var paused bool
	for _, st := range statesA {
		if st.Entity == EntityInvoice && st.Direction == DirectionOut {
			paused = st.Status == StatusPaused && st.ErrorCount == 2
		}
	}
	require.True(t, paused)

	statesB, err := svc.ListStates(ctxB)
	require.NoError(t, err)
	for _, st := range statesB {
		require.Equal(t, StatusIdle, st.Status, "B must never see A's state")
	}
}

// A crash between the claim and the ack must not park a message in 'sent'
// forever: after the lease expires the next push reclaims and sends it once.
func TestPush_ReclaimsStaleSentClaimAfterCrash(t *testing.T) {
	db := sapTestDB(t)
	fixed := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	fake := &fakeAdapter{}
	svc := NewService(db, fake)
	svc.now = func() time.Time { return fixed }
	ctx := sapCtx("tenant-a")

	msg, _, err := svc.Enqueue(ctx, OutboundMessage{
		EntityType: EntityInvoice, EntityID: "inv-crash", IdempotencyKey: "invoice:inv-crash",
		Payload: json.RawMessage(`{"amount":1}`),
	})
	require.NoError(t, err)
	// Simulate the crash: claimed (sent) but never acked.
	_, err = db.Exec(`UPDATE accounting_sync_log SET status = 'sent', attempts = attempts + 1, last_attempt_at = ? WHERE id = ?`, fixed, msg.ID)
	require.NoError(t, err)

	res, err := svc.TriggerPush(ctx, EntityInvoice)
	require.NoError(t, err)
	require.Equal(t, 0, res.Sent)
	require.Equal(t, 0, fake.pushes, "a live claim must not be re-sent")

	fixed = fixed.Add(sentLease + time.Minute)
	res, err = svc.TriggerPush(ctx, EntityInvoice)
	require.NoError(t, err)
	require.Equal(t, 1, res.Sent)
	require.Equal(t, 1, fake.pushes, "the stale claim is reclaimed exactly once")

	got, err := svc.GetMessage(ctx, msg.ID)
	require.NoError(t, err)
	require.Equal(t, "acked", got.Status)
}

// The inbound idempotency key is per tenant: the same SAP message id delivered
// to two tenants is two messages, not a silent drop for the second.
func TestProcessInbound_SameMessageIDDifferentTenants(t *testing.T) {
	db := sapTestDB(t)
	svc := NewService(db, &fakeAdapter{})
	in := InboundMessage{MessageID: "MSG-SHARED", EntityType: EntityInvoice, EntityID: "inv-x", ExternalID: "SAP-X", Payload: json.RawMessage(`{}`)}

	ok, err := svc.processInbound(context.Background(), "tenant-a", in)
	require.NoError(t, err)
	require.True(t, ok)

	inB := in
	inB.EntityID = "inv-y" // mappings are tenant-owned; only the message id is shared
	ok, err = svc.processInbound(context.Background(), "tenant-b", inB)
	require.NoError(t, err)
	require.True(t, ok, "another tenant's message must not be dropped by a global key")

	// Same tenant replay stays idempotent.
	ok, err = svc.processInbound(context.Background(), "tenant-a", in)
	require.NoError(t, err)
	require.False(t, ok)

	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM accounting_sync_log WHERE idempotency_key LIKE 'sap-in:%MSG-SHARED'`).Scan(&count))
	require.Equal(t, 2, count)
}

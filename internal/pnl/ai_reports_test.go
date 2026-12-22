package pnl

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func aiTestService(t *testing.T) (*AIService, *RollupService) {
	t.Helper()
	db := newRollupTestDB(t)
	seedRollupFleet(t, db)
	rollups := NewRollupService(db)
	from, to := janRange()
	_, err := rollups.Refresh(context.Background(), "t1", from, to)
	require.NoError(t, err)
	return NewAIService(db, rollups), rollups
}

func janInput() GenerateReportInput {
	return GenerateReportInput{From: "2026-01-01", To: "2026-01-31"}
}

// Fail closed: no LLM configured still yields the deterministic report, with
// an explicit unavailable flag and no invented narrative.
func TestAIReport_FailClosed_WithoutCompleter(t *testing.T) {
	svc, _ := aiTestService(t)
	rep, err := svc.Generate(context.Background(), "t1", janInput(), "dispatcher")
	require.NoError(t, err)
	assert.False(t, rep.AIAvailable)
	assert.True(t, rep.AISummaryUnavailable)
	assert.Empty(t, rep.Narrative)
	assert.Equal(t, AIReportPending, rep.Status)
	assert.NotEmpty(t, rep.SnapshotHash)
	assert.Equal(t, "dispatcher", rep.RequestedBy)
}

// Fail closed: a configured client that errors is recorded as unavailable,
// never papered over with placeholder text.
func TestAIReport_FailClosed_OnLLMError(t *testing.T) {
	svc, _ := aiTestService(t)
	svc.SetCompleter(CompleterFunc(func(context.Context, string, string) (string, error) {
		return "", errors.New("llm down")
	}), "test-model")
	rep, err := svc.Generate(context.Background(), "t1", janInput(), "dispatcher")
	require.NoError(t, err)
	assert.False(t, rep.AIAvailable)
	assert.True(t, rep.AISummaryUnavailable)
	assert.Empty(t, rep.Narrative)
	assert.Equal(t, "test-model", rep.Model)
}

func TestAIReport_LLMNarrativeAndPrompt(t *testing.T) {
	svc, _ := aiTestService(t)
	var prompt string
	svc.SetCompleter(CompleterFunc(func(_ context.Context, _, userPrompt string) (string, error) {
		prompt = userPrompt
		return "  Delhi → Jaipur leads.  ", nil
	}), "test-model")
	rep, err := svc.Generate(context.Background(), "t1", janInput(), "dispatcher")
	require.NoError(t, err)
	assert.True(t, rep.AIAvailable)
	assert.False(t, rep.AISummaryUnavailable)
	assert.Equal(t, "Delhi → Jaipur leads.", rep.Narrative)
	assert.Contains(t, prompt, "Delhi → Jaipur", "narrative prompt carries the deterministic data")
	assert.Contains(t, prompt, "2026-01-01")
}

// Same data ⇒ same snapshot hash, across separate generations; different
// range or changed data ⇒ different hash.
func TestAIReport_SnapshotHashStability(t *testing.T) {
	svc, rollups := aiTestService(t)
	first, err := svc.Generate(context.Background(), "t1", janInput(), "u")
	require.NoError(t, err)
	second, err := svc.Generate(context.Background(), "t1", janInput(), "u")
	require.NoError(t, err)
	assert.Equal(t, first.SnapshotHash, second.SnapshotHash, "same data must hash the same")
	assert.NotEqual(t, first.ID, second.ID)

	other, err := svc.Generate(context.Background(), "t1",
		GenerateReportInput{From: "2026-02-01", To: "2026-02-28"}, "u")
	require.NoError(t, err)
	assert.NotEqual(t, first.SnapshotHash, other.SnapshotHash, "different range, different hash")

	// Re-materializing unchanged source data keeps the hash stable.
	from, to := janRange()
	_, err = rollups.Refresh(context.Background(), "t1", from, to)
	require.NoError(t, err)
	third, err := svc.Generate(context.Background(), "t1", janInput(), "u")
	require.NoError(t, err)
	assert.Equal(t, first.SnapshotHash, third.SnapshotHash)

	// A changed rollup changes the hash.
	_, err = rollups.db.Exec(`UPDATE pnl_dimension_daily SET revenue = revenue + 1
		WHERE tenant_id = 't1' AND dimension = 'route' AND dimension_id = 'r1'`)
	require.NoError(t, err)
	changed, err := svc.Generate(context.Background(), "t1", janInput(), "u")
	require.NoError(t, err)
	assert.NotEqual(t, first.SnapshotHash, changed.SnapshotHash)
}

func TestAIReport_ApprovalGate(t *testing.T) {
	svc, _ := aiTestService(t)
	ctx := context.Background()
	rep, err := svc.Generate(ctx, "t1", janInput(), "dispatcher")
	require.NoError(t, err)
	require.Equal(t, AIReportPending, rep.Status)

	approved, err := svc.Approve(ctx, "t1", rep.ID, "admin")
	require.NoError(t, err)
	assert.Equal(t, AIReportApproved, approved.Status)
	assert.Equal(t, "admin", approved.ApprovedBy)
	assert.NotEmpty(t, approved.ApprovedAt)

	_, err = svc.Approve(ctx, "t1", rep.ID, "admin")
	assert.ErrorIs(t, err, ErrAIReportNotPending, "second approval must not re-run")
	_, err = svc.Reject(ctx, "t1", rep.ID, "admin", "no")
	assert.ErrorIs(t, err, ErrAIReportNotPending, "an approved report cannot be rejected")

	second, err := svc.Generate(ctx, "t1", janInput(), "dispatcher")
	require.NoError(t, err)
	_, err = svc.Reject(ctx, "t1", second.ID, "admin", "  ")
	assert.ErrorIs(t, err, ErrAIReportInvalid, "rejection needs a reason")
	rejected, err := svc.Reject(ctx, "t1", second.ID, "admin", "numbers stale")
	require.NoError(t, err)
	assert.Equal(t, AIReportRejected, rejected.Status)
	assert.Equal(t, "numbers stale", rejected.RejectedReason)
}

func TestAIReport_TenantIsolation(t *testing.T) {
	svc, rollups := aiTestService(t)
	ctx := context.Background()
	from, to := janRange()
	_, err := rollups.Refresh(ctx, "t2", from, to)
	require.NoError(t, err)
	mine, err := svc.Generate(ctx, "t1", janInput(), "u1")
	require.NoError(t, err)
	theirs, err := svc.Generate(ctx, "t2", janInput(), "u2")
	require.NoError(t, err)

	_, err = svc.Get(ctx, "t1", theirs.ID)
	assert.ErrorIs(t, err, ErrAIReportNotFound, "cross-tenant read looks missing")
	_, err = svc.Approve(ctx, "t1", theirs.ID, "admin")
	assert.ErrorIs(t, err, ErrAIReportNotFound, "cross-tenant approval looks missing")

	list, err := svc.List(ctx, "t1", "", 20, 0)
	require.NoError(t, err)
	for _, r := range list {
		assert.NotEqual(t, theirs.ID, r.ID)
	}
	assert.Contains(t, ids(list), mine.ID)

	// The other tenant still sees and can decide its own report.
	still, err := svc.Get(ctx, "t2", theirs.ID)
	require.NoError(t, err)
	assert.Equal(t, AIReportPending, still.Status)
}

func ids(reports []AIReport) []string {
	out := make([]string, 0, len(reports))
	for _, r := range reports {
		out = append(out, r.ID)
	}
	return out
}

func TestAIReport_InvalidInput(t *testing.T) {
	svc, _ := aiTestService(t)
	ctx := context.Background()
	for _, in := range []GenerateReportInput{
		{From: "nope", To: "2026-01-31"},
		{From: "2026-02-01", To: "2026-01-01"},
		{From: "2026-01-01", To: "2026-01-31", Dimension: "driver"},
	} {
		_, err := svc.Generate(ctx, "t1", in, "u")
		assert.ErrorIs(t, err, ErrAIReportInvalid, "%+v", in)
	}
	assert.True(t, strings.Contains(ErrAIReportInvalid.Error(), "ai report"))
}

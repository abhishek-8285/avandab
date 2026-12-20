package application

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

type fixedClock struct{ t time.Time }

func (c *fixedClock) Now() time.Time { return c.t }
func (c *fixedClock) advance(d time.Duration) {
	c.t = c.t.Add(d)
}

type recordingEmitter struct{ got []SLAAlert }

func (e *recordingEmitter) EmitWorkflowSLA(_ context.Context, b SLAAlert) error {
	e.got = append(e.got, b)
	return nil
}

func newWorkflowTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_workflow_%d", time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)&_foreign_keys=1")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_ = goose.SetDialect("sqlite")
	require.NoError(t, goose.Up(db, "../../../db/migrations"))

	_, err = db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('t1', 'Tenant One', 't1'), ('t2', 'Tenant Two', 't2')`)
	require.NoError(t, err)
	for _, u := range []string{"u-maker", "u-checker", "u-approver", "u-admin"} {
		_, err = db.Exec(`INSERT INTO users (id, email, password_hash, name, role_id, status)
			VALUES (?, ?, 'hash', ?, 1, 'active')`, u, u+"@test.local", u)
		require.NoError(t, err)
		_, err = db.Exec(`INSERT OR IGNORE INTO user_roles (user_id, role_id)
			SELECT ?, id FROM roles WHERE name = 'admin'`, u)
		require.NoError(t, err)
	}
	_, err = db.Exec(`INSERT INTO facilities (id, tenant_id, facility_code, name, facility_type)
		VALUES ('fac-1', 't1', 'BR-1', 'Branch One', 'branch'),
		       ('fac-2', 't1', 'BR-2', 'Branch Two', 'branch')`)
	require.NoError(t, err)
	return db
}

func mustDefinition(t *testing.T, svc *Service, tenant string, docType DocumentType, facility *string, steps []StepInput, activate bool) *Definition {
	t.Helper()
	def, err := svc.SaveDefinition(context.Background(), SaveDefinitionCommand{
		TenantID: tenant, Name: string(docType) + " flow", DocumentType: docType,
		FacilityID: facility, Steps: steps, Activate: activate,
	})
	require.NoError(t, err)
	return def
}

func adminStep(name string) StepInput {
	return StepInput{Name: name, ApproverRole: "admin", RequiredApprovals: 1}
}

func TestResolveDefinition_BranchOverrideElseTenantDefault(t *testing.T) {
	db := newWorkflowTestDB(t)
	svc := NewService(db)
	fac1 := "fac-1"
	tenantDef := mustDefinition(t, svc, "t1", DocumentTypeInvoice, nil, []StepInput{adminStep("default")}, true)
	branchDef := mustDefinition(t, svc, "t1", DocumentTypeInvoice, &fac1, []StepInput{adminStep("branch")}, true)

	got, err := svc.ResolveDefinition(context.Background(), "t1", DocumentTypeInvoice, &fac1)
	require.NoError(t, err)
	assert.Equal(t, branchDef.ID, got.ID, "active branch override wins")

	other := "fac-2"
	got, err = svc.ResolveDefinition(context.Background(), "t1", DocumentTypeInvoice, &other)
	require.NoError(t, err)
	assert.Equal(t, tenantDef.ID, got.ID, "unmatched branch falls back to tenant default")

	got, err = svc.ResolveDefinition(context.Background(), "t1", DocumentTypeInvoice, nil)
	require.NoError(t, err)
	assert.Equal(t, tenantDef.ID, got.ID)

	// A newer inactive version must not shadow the active one.
	_, err = svc.SaveDefinition(context.Background(), SaveDefinitionCommand{
		TenantID: "t1", DefinitionID: branchDef.ID, DocumentType: DocumentTypeInvoice,
		Steps: []StepInput{adminStep("v2 draft")},
	})
	require.NoError(t, err)
	got, err = svc.ResolveDefinition(context.Background(), "t1", DocumentTypeInvoice, &fac1)
	require.NoError(t, err)
	assert.Equal(t, branchDef.ID, got.ID, "draft version is not resolvable")
}

func TestVersioning_DoesNotMutateInFlightInstance(t *testing.T) {
	db := newWorkflowTestDB(t)
	svc := NewService(db)
	ctx := context.Background()
	v1 := mustDefinition(t, svc, "t1", DocumentTypeExpense, nil, []StepInput{adminStep("v1 step")}, true)
	inst, err := svc.SubmitDocument(ctx, SubmitDocumentCommand{
		TenantID: "t1", DocumentType: DocumentTypeExpense, DocumentID: "exp-1", MakerUserID: "u-maker",
	})
	require.NoError(t, err)
	v1StepID := *inst.CurrentStepID

	v2, err := svc.SaveDefinition(ctx, SaveDefinitionCommand{
		TenantID: "t1", DefinitionID: v1.ID, DocumentType: DocumentTypeExpense,
		Steps: []StepInput{adminStep("v2 step")}, Activate: true,
	})
	require.NoError(t, err)
	require.NotEqual(t, v1.ID, v2.ID)

	resolved, err := svc.ResolveDefinition(ctx, "t1", DocumentTypeExpense, nil)
	require.NoError(t, err)
	assert.Equal(t, v2.ID, resolved.ID, "new submissions use v2")

	detail, err := svc.GetInstance(ctx, "t1", inst.ID, "u-checker")
	require.NoError(t, err)
	assert.Equal(t, v1.ID, detail.Instance.WorkflowDefinitionID, "in-flight instance keeps v1")
	assert.Equal(t, v1StepID, *detail.Instance.CurrentStepID)
	require.Len(t, detail.Steps, 1)
	assert.Equal(t, "v1 step", detail.Steps[0].Step.Name)

	// The old step is still decidable after v2 activation.
	_, err = svc.Decide(ctx, DecideCommand{
		TenantID: "t1", InstanceID: inst.ID, UserID: "u-checker", Decision: DecisionApprove,
	})
	require.NoError(t, err)
}

func TestMakerChecker_RejectsMakerOnMakerStep(t *testing.T) {
	db := newWorkflowTestDB(t)
	svc := NewService(db)
	ctx := context.Background()
	makerStep := StepInput{Name: "self-check", ApproverRole: "admin", RequiredApprovals: 1, IsMakerStep: true}
	mustDefinition(t, svc, "t1", DocumentTypePayment, nil, []StepInput{makerStep}, true)
	inst, err := svc.SubmitDocument(ctx, SubmitDocumentCommand{
		TenantID: "t1", DocumentType: DocumentTypePayment, DocumentID: "pay-1", MakerUserID: "u-maker",
	})
	require.NoError(t, err)

	_, err = svc.Decide(ctx, DecideCommand{
		TenantID: "t1", InstanceID: inst.ID, UserID: "u-maker", Decision: DecisionApprove,
	})
	require.ErrorIs(t, err, ErrMakerChecker)

	_, err = svc.Decide(ctx, DecideCommand{
		TenantID: "t1", InstanceID: inst.ID, UserID: "u-checker", Decision: DecisionApprove,
	})
	require.NoError(t, err)
}

func TestQuorum_CountsDistinctApproversAndAdvances(t *testing.T) {
	db := newWorkflowTestDB(t)
	svc := NewService(db)
	ctx := context.Background()
	steps := []StepInput{
		{Name: "two eyes", ApproverRole: "admin", RequiredApprovals: 2},
		adminStep("final"),
	}
	mustDefinition(t, svc, "t1", DocumentTypeSTO, nil, steps, true)
	inst, err := svc.SubmitDocument(ctx, SubmitDocumentCommand{
		TenantID: "t1", DocumentType: DocumentTypeSTO, DocumentID: "sto-1", MakerUserID: "u-maker",
	})
	require.NoError(t, err)

	detail, err := svc.Decide(ctx, DecideCommand{
		TenantID: "t1", InstanceID: inst.ID, UserID: "u-approver", Decision: DecisionApprove, Comments: "ok",
	})
	require.NoError(t, err)
	assert.Equal(t, inst.CurrentStepID, detail.Instance.CurrentStepID, "one of two approvals does not advance")
	assert.Equal(t, 1, detail.Steps[0].Approved)
	assert.Len(t, detail.Steps[0].Decisions, 1, "decision audit is recorded")

	_, err = svc.Decide(ctx, DecideCommand{
		TenantID: "t1", InstanceID: inst.ID, UserID: "u-approver", Decision: DecisionApprove,
	})
	require.ErrorIs(t, err, ErrAlreadyDecide)

	detail, err = svc.Decide(ctx, DecideCommand{
		TenantID: "t1", InstanceID: inst.ID, UserID: "u-checker", Decision: DecisionApprove,
	})
	require.NoError(t, err)
	require.NotNil(t, detail.Instance.CurrentStepID)
	assert.NotEqual(t, *inst.CurrentStepID, *detail.Instance.CurrentStepID, "quorum met advances to next step")
	assert.Equal(t, "final", detail.Steps[1].Step.Name)
}

func TestSubmitDocument_OneLiveInstanceAndRejectReturnPaths(t *testing.T) {
	db := newWorkflowTestDB(t)
	svc := NewService(db)
	ctx := context.Background()
	mustDefinition(t, svc, "t1", DocumentTypeVendor, nil, []StepInput{adminStep("review")}, true)
	cmd := SubmitDocumentCommand{TenantID: "t1", DocumentType: DocumentTypeVendor, DocumentID: "vend-1", MakerUserID: "u-maker"}

	first, err := svc.SubmitDocument(ctx, cmd)
	require.NoError(t, err)
	_, err = svc.SubmitDocument(ctx, cmd)
	require.ErrorIs(t, err, ErrLiveInstance)

	// Return cancels the cycle so the document can be resubmitted.
	_, err = svc.Decide(ctx, DecideCommand{
		TenantID: "t1", InstanceID: first.ID, UserID: "u-checker", Decision: DecisionReturn,
	})
	require.NoError(t, err)
	second, err := svc.SubmitDocument(ctx, cmd)
	require.NoError(t, err)

	detail, err := svc.Decide(ctx, DecideCommand{
		TenantID: "t1", InstanceID: second.ID, UserID: "u-checker", Decision: DecisionReject, Comments: "missing invoice",
	})
	require.NoError(t, err)
	assert.Equal(t, StatusRejected, detail.Instance.Status)
	assert.NotNil(t, detail.Instance.CompletedAt)

	// Rejected is no longer live.
	_, err = svc.SubmitDocument(ctx, cmd)
	require.NoError(t, err)
}

func TestTenantIsolation(t *testing.T) {
	db := newWorkflowTestDB(t)
	svc := NewService(db)
	ctx := context.Background()
	defA := mustDefinition(t, svc, "t1", DocumentTypeBooking, nil, []StepInput{adminStep("a")}, true)
	mustDefinition(t, svc, "t2", DocumentTypeBooking, nil, []StepInput{adminStep("b")}, true)

	instA, err := svc.SubmitDocument(ctx, SubmitDocumentCommand{
		TenantID: "t1", DocumentType: DocumentTypeBooking, DocumentID: "bk-1", MakerUserID: "u-maker",
	})
	require.NoError(t, err)

	_, err = svc.GetInstance(ctx, "t2", instA.ID, "u-checker")
	require.ErrorIs(t, err, ErrNotFound, "cross-tenant instance read is a 404")
	_, err = svc.GetDefinition(ctx, "t2", defA.ID)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = svc.Decide(ctx, DecideCommand{
		TenantID: "t2", InstanceID: instA.ID, UserID: "u-checker", Decision: DecisionApprove,
	})
	require.ErrorIs(t, err, ErrNotFound, "cross-tenant decision is a 404")

	inboxB, err := svc.ListInbox(ctx, "t2", "u-checker", "all", 50)
	require.NoError(t, err)
	assert.Empty(t, inboxB)

	// Same document id in another tenant gets its own instance.
	instB, err := svc.SubmitDocument(ctx, SubmitDocumentCommand{
		TenantID: "t2", DocumentType: DocumentTypeBooking, DocumentID: "bk-1", MakerUserID: "u-maker",
	})
	require.NoError(t, err)
	assert.NotEqual(t, instA.ID, instB.ID)
	assert.Equal(t, "t2", instB.TenantID)
}

func TestSLABreach_DetectsAndEmitsThroughAlertEmitter(t *testing.T) {
	db := newWorkflowTestDB(t)
	clock := &fixedClock{t: time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)}
	emitter := &recordingEmitter{}
	svc := NewService(db, WithClock(clock), WithAlertEmitter(emitter))
	ctx := context.Background()
	sla := 2
	mustDefinition(t, svc, "t1", DocumentTypePurchaseOrder, nil, []StepInput{
		{Name: "PO review", ApproverRole: "admin", RequiredApprovals: 1, SLAHours: &sla},
	}, true)
	_, err := svc.SubmitDocument(ctx, SubmitDocumentCommand{
		TenantID: "t1", DocumentType: DocumentTypePurchaseOrder, DocumentID: "po-1",
	})
	require.NoError(t, err)

	breaches, err := svc.DetectSLABreaches(ctx, "t1")
	require.NoError(t, err)
	assert.Empty(t, breaches, "inside SLA")

	clock.advance(3 * time.Hour)
	breaches, err = svc.DetectSLABreaches(ctx, "t1")
	require.NoError(t, err)
	require.Len(t, breaches, 1)
	assert.Equal(t, int64(1), breaches[0].HoursOverdue)
	assert.Equal(t, "PO review", breaches[0].StepName)

	n, err := svc.EmitSLABreaches(ctx, "t1")
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	require.Len(t, emitter.got, 1)
	assert.Equal(t, "t1", emitter.got[0].TenantID)
}

package application

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/shared"
)

// DocumentType is the kind of business document a workflow approves.
// Values mirror the CHECK constraint in migration 00213.
type DocumentType string

const (
	DocumentTypeBooking       DocumentType = "BOOKING"
	DocumentTypeTrip          DocumentType = "TRIP"
	DocumentTypeInvoice       DocumentType = "INVOICE"
	DocumentTypePayment       DocumentType = "PAYMENT"
	DocumentTypeExpense       DocumentType = "EXPENSE"
	DocumentTypeSTO           DocumentType = "STO"
	DocumentTypeLoadPlan      DocumentType = "LOAD_PLAN"
	DocumentTypePurchaseOrder DocumentType = "PURCHASE_ORDER"
	DocumentTypeVendor        DocumentType = "VENDOR"
	DocumentTypeOther         DocumentType = "OTHER"
)

// DocumentTypes lists every valid document type in display order.
var DocumentTypes = []DocumentType{
	DocumentTypeBooking, DocumentTypeTrip, DocumentTypeInvoice,
	DocumentTypePayment, DocumentTypeExpense, DocumentTypeSTO,
	DocumentTypeLoadPlan, DocumentTypePurchaseOrder, DocumentTypeVendor,
	DocumentTypeOther,
}

// Valid reports whether d is a document type accepted by the schema.
func (d DocumentType) Valid() bool {
	for _, t := range DocumentTypes {
		if d == t {
			return true
		}
	}
	return false
}

// InstanceStatus mirrors the workflow_instances status CHECK.
type InstanceStatus string

const (
	StatusPending    InstanceStatus = "PENDING"
	StatusInProgress InstanceStatus = "IN_PROGRESS"
	StatusApproved   InstanceStatus = "APPROVED"
	StatusRejected   InstanceStatus = "REJECTED"
	StatusCancelled  InstanceStatus = "CANCELLED"
)

// Open reports whether the instance still blocks resubmission.
func (s InstanceStatus) Open() bool {
	return s == StatusPending || s == StatusInProgress
}

// DecisionKind mirrors the workflow_decisions decision CHECK.
type DecisionKind string

const (
	DecisionApprove DecisionKind = "APPROVE"
	DecisionReject  DecisionKind = "REJECT"
	DecisionReturn  DecisionKind = "RETURN"
)

// Valid reports whether d is a decidable action.
func (d DecisionKind) Valid() bool {
	return d == DecisionApprove || d == DecisionReject || d == DecisionReturn
}

// Domain errors. Handlers map these onto HTTP status codes.
var (
	ErrNotFound      = errors.New("workflow: not found")
	ErrNoDefinition  = errors.New("workflow: no active definition for this document type")
	ErrLiveInstance  = errors.New("workflow: document already has a live approval")
	ErrNotApprover   = errors.New("workflow: user is not an approver for this step")
	ErrMakerChecker  = errors.New("workflow: maker cannot check their own submission")
	ErrAlreadyDecide = errors.New("workflow: step already decided by this user")
	ErrStepChanged   = errors.New("workflow: step changed concurrently")
	ErrInvalid       = errors.New("workflow: invalid input")
)

// Definition is one immutable version of an approval workflow.
type Definition struct {
	ID           string       `json:"id"`
	TenantID     string       `json:"tenant_id"`
	Name         string       `json:"name"`
	DocumentType DocumentType `json:"document_type"`
	FacilityID   *string      `json:"facility_id,omitempty"`
	Version      int          `json:"version"`
	IsActive     bool         `json:"is_active"`
	Description  string       `json:"description"`
	CreatedBy    *string      `json:"created_by,omitempty"`
	CreatedAt    time.Time    `json:"created_at"`
	UpdatedAt    time.Time    `json:"updated_at"`
	Steps        []Step       `json:"steps,omitempty"`
}

// Step is one ordered approval stage of a definition.
type Step struct {
	ID                   string    `json:"id"`
	TenantID             string    `json:"tenant_id"`
	WorkflowDefinitionID string    `json:"workflow_definition_id"`
	StepOrder            int       `json:"step_order"`
	Name                 string    `json:"name"`
	ApproverRole         *string   `json:"approver_role,omitempty"`
	ApproverUserID       *string   `json:"approver_user_id,omitempty"`
	RequiredApprovals    int       `json:"required_approvals"`
	IsMakerStep          bool      `json:"is_maker_step"`
	SLAHours             *int      `json:"sla_hours,omitempty"`
	CreatedAt            time.Time `json:"created_at"`
}

// Instance is one document moving through a definition version.
type Instance struct {
	ID                   string         `json:"id"`
	TenantID             string         `json:"tenant_id"`
	WorkflowDefinitionID string         `json:"workflow_definition_id"`
	DocumentType         DocumentType   `json:"document_type"`
	DocumentID           string         `json:"document_id"`
	FacilityID           *string        `json:"facility_id,omitempty"`
	Status               InstanceStatus `json:"status"`
	CurrentStepID        *string        `json:"current_step_id,omitempty"`
	MakerUserID          *string        `json:"maker_user_id,omitempty"`
	StartedAt            time.Time      `json:"started_at"`
	CompletedAt          *time.Time     `json:"completed_at,omitempty"`
	CreatedAt            time.Time      `json:"created_at"`
	UpdatedAt            time.Time      `json:"updated_at"`
}

// Decision is an immutable per-approver vote, also the audit record.
type Decision struct {
	ID            string       `json:"id"`
	TenantID      string       `json:"tenant_id"`
	InstanceID    string       `json:"instance_id"`
	StepID        string       `json:"step_id"`
	Decision      DecisionKind `json:"decision"`
	DeciderUserID string       `json:"decider_user_id"`
	Comments      string       `json:"comments"`
	DecidedAt     time.Time    `json:"decided_at"`
}

// StepInput is one step supplied by the definition editor.
type StepInput struct {
	Name              string
	ApproverRole      string
	ApproverUserID    string
	RequiredApprovals int
	IsMakerStep       bool
	SLAHours          *int
}

// SaveDefinitionCommand creates a new definition version. When DefinitionID
// points at an existing definition the new version keeps that definition's
// document type and branch scope, so an active definition is never mutated.
type SaveDefinitionCommand struct {
	TenantID     string
	DefinitionID string
	Name         string
	DocumentType DocumentType
	FacilityID   *string
	Description  string
	CreatedBy    string
	Steps        []StepInput
	Activate     bool
}

// SubmitDocumentCommand opens an approval instance for a submitted document.
type SubmitDocumentCommand struct {
	TenantID     string
	DocumentType DocumentType
	DocumentID   string
	FacilityID   *string
	MakerUserID  string
}

// DecideCommand records one approver's vote.
type DecideCommand struct {
	TenantID   string
	InstanceID string
	UserID     string
	Decision   DecisionKind
	Comments   string
}

// AlertEmitter publishes workflow SLA breaches into the alert pipeline.
type AlertEmitter interface {
	EmitWorkflowSLA(ctx context.Context, breach SLAAlert) error
}

// Clock supplies time for deterministic SLA tests.
type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now().UTC() }

// Option configures the workflow service.
type Option func(*Service)

// WithClock injects a clock (tests).
func WithClock(c Clock) Option {
	return func(s *Service) {
		if c != nil {
			s.clock = c
		}
	}
}

// WithAlertEmitter wires the alert pipeline.
func WithAlertEmitter(e AlertEmitter) Option {
	return func(s *Service) { s.alerts = e }
}

// Service owns branch workflow definitions, instances and decisions.
// Every query is tenant-scoped; callers pass the tenant from the request
// context (handlers) or an explicit worker tenant.
type Service struct {
	db     *sql.DB
	clock  Clock
	newID  func() string
	alerts AlertEmitter
}

// NewService builds the branch workflow service.
func NewService(db *sql.DB, opts ...Option) *Service {
	s := &Service{
		db:    db,
		clock: realClock{},
		newID: func() string { return uuid.NewString() },
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// queryer is satisfied by *sql.DB and *sql.Tx.
type queryer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *Service) withTx(ctx context.Context, fn func(*sql.Tx) error) error {
	if s == nil || s.db == nil {
		return errors.New("workflow: database not configured")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func nullableString(ns sql.NullString) *string {
	if !ns.Valid {
		return nil
	}
	v := ns.String
	return &v
}

func nullableInt(ni sql.NullInt64) *int {
	if !ni.Valid {
		return nil
	}
	v := int(ni.Int64)
	return &v
}

func nullableTime(nt sql.NullTime) *time.Time {
	if !nt.Valid {
		return nil
	}
	v := nt.Time
	return &v
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func nullIfEmpty(v string) any {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return v
}

func uniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") ||
		strings.Contains(msg, "duplicate key") ||
		strings.Contains(msg, "unique failed")
}

const definitionColumns = `id, tenant_id, name, document_type, facility_id, version, is_active,
	description, created_by, created_at, updated_at`

type scanner interface {
	Scan(dest ...any) error
}

func scanDefinition(row scanner) (*Definition, error) {
	var d Definition
	var facility, createdBy sql.NullString
	var active int
	if err := row.Scan(&d.ID, &d.TenantID, &d.Name, &d.DocumentType, &facility,
		&d.Version, &active, &d.Description, &createdBy, &d.CreatedAt, &d.UpdatedAt); err != nil {
		return nil, err
	}
	d.FacilityID = nullableString(facility)
	d.CreatedBy = nullableString(createdBy)
	d.IsActive = active == 1
	return &d, nil
}

const stepColumns = `id, tenant_id, workflow_definition_id, step_order, name, approver_role,
	approver_user_id, required_approvals, is_maker_step, sla_hours, created_at`

func scanStep(row scanner) (*Step, error) {
	var st Step
	var role, user sql.NullString
	var maker int
	var sla sql.NullInt64
	if err := row.Scan(&st.ID, &st.TenantID, &st.WorkflowDefinitionID, &st.StepOrder,
		&st.Name, &role, &user, &st.RequiredApprovals, &maker, &sla, &st.CreatedAt); err != nil {
		return nil, err
	}
	st.ApproverRole = nullableString(role)
	st.ApproverUserID = nullableString(user)
	st.IsMakerStep = maker == 1
	st.SLAHours = nullableInt(sla)
	return &st, nil
}

const instanceColumns = `id, tenant_id, workflow_definition_id, document_type, document_id,
	facility_id, status, current_step_id, maker_user_id, started_at, completed_at,
	created_at, updated_at`

func scanInstance(row scanner) (*Instance, error) {
	var i Instance
	var facility, step, maker sql.NullString
	var completed sql.NullTime
	if err := row.Scan(&i.ID, &i.TenantID, &i.WorkflowDefinitionID, &i.DocumentType,
		&i.DocumentID, &facility, &i.Status, &step, &maker, &i.StartedAt,
		&completed, &i.CreatedAt, &i.UpdatedAt); err != nil {
		return nil, err
	}
	i.FacilityID = nullableString(facility)
	i.CurrentStepID = nullableString(step)
	i.MakerUserID = nullableString(maker)
	i.CompletedAt = nullableTime(completed)
	return &i, nil
}

func getInstanceRow(ctx context.Context, q queryer, tenantID, instanceID string) (*Instance, error) {
	row := q.QueryRowContext(ctx, `SELECT `+instanceColumns+` FROM workflow_instances
		WHERE id = ? AND tenant_id = ?`, instanceID, tenantID)
	inst, err := scanInstance(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return inst, err
}

func getStepRow(ctx context.Context, q queryer, tenantID, definitionID, stepID string) (*Step, error) {
	row := q.QueryRowContext(ctx, `SELECT `+stepColumns+` FROM workflow_steps
		WHERE id = ? AND tenant_id = ? AND workflow_definition_id = ?`,
		stepID, tenantID, definitionID)
	st, err := scanStep(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return st, err
}

func firstStep(ctx context.Context, q queryer, tenantID, definitionID string) (*Step, error) {
	row := q.QueryRowContext(ctx, `SELECT `+stepColumns+` FROM workflow_steps
		WHERE tenant_id = ? AND workflow_definition_id = ?
		ORDER BY step_order LIMIT 1`, tenantID, definitionID)
	st, err := scanStep(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return st, err
}

// SaveDefinition creates the next immutable version for a scope. Editing an
// active definition never touches it: a fresh inactive version is written,
// and ActivateDefinition flips the active pointer when the admin is ready.
func (s *Service) SaveDefinition(ctx context.Context, cmd SaveDefinitionCommand) (*Definition, error) {
	tenant, err := shared.RequireTenantOr(ctx, cmd.TenantID)
	if err != nil {
		return nil, err
	}
	if !cmd.DocumentType.Valid() {
		return nil, fmt.Errorf("%w: unknown document type %q", ErrInvalid, cmd.DocumentType)
	}
	if len(cmd.Steps) == 0 {
		return nil, fmt.Errorf("%w: at least one approval step is required", ErrInvalid)
	}
	if err := normalizeSteps(cmd.Steps); err != nil {
		return nil, err
	}
	cmd.Name = strings.TrimSpace(cmd.Name)
	facility := normalizeFacility(cmd.FacilityID)

	var out *Definition
	err = s.withTx(ctx, func(tx *sql.Tx) error {
		scopeDoc := cmd.DocumentType
		scopeFacility := facility
		if cmd.DefinitionID != "" {
			existing, err := s.getDefinition(ctx, tx, string(tenant), cmd.DefinitionID)
			if err != nil {
				return err
			}
			scopeDoc = existing.DocumentType
			scopeFacility = existing.FacilityID
		}
		if cmd.Name == "" {
			cmd.Name = string(scopeDoc) + " approval"
		}
		version, err := nextDefinitionVersion(ctx, tx, string(tenant), scopeDoc, scopeFacility)
		if err != nil {
			return err
		}
		id := s.newID()
		now := s.clock.Now()
		if _, err := tx.ExecContext(ctx, `INSERT INTO workflow_definitions
			(id, tenant_id, name, document_type, facility_id, version, is_active,
			 description, created_by, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?)`,
			id, string(tenant), cmd.Name, string(scopeDoc), scopeFacility, version,
			cmd.Description, nullIfEmpty(cmd.CreatedBy), now, now); err != nil {
			return err
		}
		for i, in := range cmd.Steps {
			if _, err := tx.ExecContext(ctx, `INSERT INTO workflow_steps
				(id, tenant_id, workflow_definition_id, step_order, name, approver_role,
				 approver_user_id, required_approvals, is_maker_step, sla_hours, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				s.newID(), string(tenant), id, i+1, in.Name,
				nullIfEmpty(in.ApproverRole), nullIfEmpty(in.ApproverUserID),
				in.RequiredApprovals, boolInt(in.IsMakerStep), in.SLAHours, now); err != nil {
				return err
			}
		}
		if cmd.Activate {
			if err := activateDefinition(ctx, tx, string(tenant), id, now); err != nil {
				return err
			}
		}
		out, err = s.getDefinition(ctx, tx, string(tenant), id)
		return err
	})
	return out, err
}

// ActivateDefinition makes one version the only active definition for its
// scope. In-flight instances keep their old definition and step rows.
func (s *Service) ActivateDefinition(ctx context.Context, tenantID, definitionID string) (*Definition, error) {
	tenant, err := shared.RequireTenantOr(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	err = s.withTx(ctx, func(tx *sql.Tx) error {
		return activateDefinition(ctx, tx, string(tenant), definitionID, s.clock.Now())
	})
	if err != nil {
		return nil, err
	}
	return s.GetDefinition(ctx, string(tenant), definitionID)
}

func activateDefinition(ctx context.Context, tx *sql.Tx, tenantID, definitionID string, now time.Time) error {
	var docType DocumentType
	var facility sql.NullString
	var active int
	err := tx.QueryRowContext(ctx, `SELECT document_type, facility_id, is_active
		FROM workflow_definitions WHERE id = ? AND tenant_id = ?`,
		definitionID, tenantID).Scan(&docType, &facility, &active)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if active == 1 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE workflow_definitions
		SET is_active = 0, updated_at = ?
		WHERE tenant_id = ? AND document_type = ? AND COALESCE(facility_id, '') = ?
		  AND is_active = 1`, now, tenantID, string(docType), facility.String); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE workflow_definitions
		SET is_active = 1, updated_at = ? WHERE id = ? AND tenant_id = ?`, now, definitionID, tenantID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func nextDefinitionVersion(ctx context.Context, tx *sql.Tx, tenantID string, docType DocumentType, facilityID *string) (int, error) {
	var version int
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) + 1
		FROM workflow_definitions
		WHERE tenant_id = ? AND document_type = ? AND COALESCE(facility_id, '') = ?`,
		tenantID, string(docType), derefStr(facilityID)).Scan(&version)
	return version, err
}

func normalizeFacility(f *string) *string {
	if f == nil {
		return nil
	}
	v := strings.TrimSpace(*f)
	if v == "" {
		return nil
	}
	return &v
}

func normalizeSteps(steps []StepInput) error {
	for i := range steps {
		st := &steps[i]
		st.Name = strings.TrimSpace(st.Name)
		if st.Name == "" {
			st.Name = fmt.Sprintf("Step %d", i+1)
		}
		st.ApproverRole = strings.TrimSpace(st.ApproverRole)
		st.ApproverUserID = strings.TrimSpace(st.ApproverUserID)
		if st.ApproverRole == "" && st.ApproverUserID == "" {
			return fmt.Errorf("%w: step %d needs an approver role or user", ErrInvalid, i+1)
		}
		if st.RequiredApprovals < 1 {
			st.RequiredApprovals = 1
		}
		if st.SLAHours != nil && *st.SLAHours <= 0 {
			st.SLAHours = nil
		}
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// GetDefinition loads one version with its ordered steps.
func (s *Service) GetDefinition(ctx context.Context, tenantID, definitionID string) (*Definition, error) {
	tenant, err := shared.RequireTenantOr(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return s.getDefinition(ctx, s.db, string(tenant), definitionID)
}

func (s *Service) getDefinition(ctx context.Context, q queryer, tenantID, definitionID string) (*Definition, error) {
	row := q.QueryRowContext(ctx, `SELECT `+definitionColumns+` FROM workflow_definitions
		WHERE id = ? AND tenant_id = ?`, definitionID, tenantID)
	def, err := scanDefinition(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT `+stepColumns+` FROM workflow_steps
		WHERE tenant_id = ? AND workflow_definition_id = ? ORDER BY step_order`,
		tenantID, definitionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		st, err := scanStep(rows)
		if err != nil {
			return nil, err
		}
		def.Steps = append(def.Steps, *st)
	}
	return def, rows.Err()
}

// ListDefinitions returns every version for the tenant, newest first per
// scope. documentType may be empty to list all types.
func (s *Service) ListDefinitions(ctx context.Context, tenantID, documentType string) ([]Definition, error) {
	tenant, err := shared.RequireTenantOr(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	q := `SELECT ` + definitionColumns + ` FROM workflow_definitions WHERE tenant_id = ?`
	args := []any{string(tenant)}
	if documentType != "" {
		q += ` AND document_type = ?`
		args = append(args, documentType)
	}
	q += ` ORDER BY document_type, COALESCE(facility_id, ''), version DESC`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Definition{}
	for rows.Next() {
		d, err := scanDefinition(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// ResolveDefinition picks the active branch override, else the tenant-wide
// default. facilityID may be nil for documents without a branch.
func (s *Service) ResolveDefinition(ctx context.Context, tenantID string, docType DocumentType, facilityID *string) (*Definition, error) {
	tenant, err := shared.RequireTenantOr(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return resolveDefinition(ctx, s.db, string(tenant), docType, facilityID)
}

func resolveDefinition(ctx context.Context, q queryer, tenantID string, docType DocumentType, facilityID *string) (*Definition, error) {
	if !docType.Valid() {
		return nil, fmt.Errorf("%w: unknown document type %q", ErrInvalid, docType)
	}
	row := q.QueryRowContext(ctx, `SELECT `+definitionColumns+` FROM workflow_definitions
		WHERE tenant_id = ? AND document_type = ? AND is_active = 1
		  AND (facility_id IS NULL OR facility_id = ?)
		ORDER BY CASE WHEN facility_id IS NULL THEN 1 ELSE 0 END
		LIMIT 1`, tenantID, string(docType), derefStr(facilityID))
	def, err := scanDefinition(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoDefinition
	}
	return def, err
}

// SubmitDocument opens one instance per submitted document. The partial
// unique index in 00213 is the live-unique guard; a second submission while
// one is open returns ErrLiveInstance.
func (s *Service) SubmitDocument(ctx context.Context, cmd SubmitDocumentCommand) (*Instance, error) {
	tenant, err := shared.RequireTenantOr(ctx, cmd.TenantID)
	if err != nil {
		return nil, err
	}
	if !cmd.DocumentType.Valid() || strings.TrimSpace(cmd.DocumentID) == "" {
		return nil, fmt.Errorf("%w: document type and document id are required", ErrInvalid)
	}
	// Maker-checker needs the maker identity on every instance; without it
	// the separation check silently disappears.
	if strings.TrimSpace(cmd.MakerUserID) == "" {
		return nil, fmt.Errorf("%w: maker user is required", ErrInvalid)
	}
	facility := normalizeFacility(cmd.FacilityID)
	var out *Instance
	err = s.withTx(ctx, func(tx *sql.Tx) error {
		def, err := resolveDefinition(ctx, tx, string(tenant), cmd.DocumentType, facility)
		if err != nil {
			return err
		}
		step, err := firstStep(ctx, tx, string(tenant), def.ID)
		if err != nil {
			return fmt.Errorf("%w: definition has no steps", ErrInvalid)
		}
		id := s.newID()
		now := s.clock.Now()
		_, err = tx.ExecContext(ctx, `INSERT INTO workflow_instances
			(id, tenant_id, workflow_definition_id, document_type, document_id,
			 facility_id, status, current_step_id, maker_user_id, started_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, string(tenant), def.ID, string(cmd.DocumentType), cmd.DocumentID,
			facility, string(StatusInProgress), step.ID, nullIfEmpty(cmd.MakerUserID),
			now, now, now)
		if err != nil {
			if uniqueViolation(err) {
				return ErrLiveInstance
			}
			return err
		}
		out, err = getInstanceRow(ctx, tx, string(tenant), id)
		return err
	})
	return out, err
}

// FindLiveInstance returns the open approval for a document, if any.
func (s *Service) FindLiveInstance(ctx context.Context, tenantID string, docType DocumentType, documentID string) (*Instance, error) {
	tenant, err := shared.RequireTenantOr(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	row := s.db.QueryRowContext(ctx, `SELECT `+instanceColumns+` FROM workflow_instances
		WHERE tenant_id = ? AND document_type = ? AND document_id = ?
		  AND status IN ('PENDING', 'IN_PROGRESS')`, string(tenant), string(docType), documentID)
	inst, err := scanInstance(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return inst, err
}

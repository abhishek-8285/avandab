package application

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"transport-app/internal/database"
	"transport-app/internal/shared"
)

// StepState is one step of the timeline with its votes.
type StepState struct {
	Step         Step       `json:"step"`
	Decisions    []Decision `json:"decisions"`
	Approved     int        `json:"approved"`
	Required     int        `json:"required_approvals"`
	IsCurrent    bool       `json:"is_current"`
	IsComplete   bool       `json:"is_complete"`
	Overdue      bool       `json:"overdue"`
	HoursOverdue int64      `json:"hours_overdue"`
}

// InstanceDetail is the instance page projection: instance, definition,
// ordered step timeline and the viewer's own ability to act.
type InstanceDetail struct {
	Instance            Instance    `json:"instance"`
	Definition          Definition  `json:"definition"`
	Steps               []StepState `json:"steps"`
	CanDecide           bool        `json:"can_decide"`
	DecideBlockedReason string      `json:"decide_blocked_reason,omitempty"`
}

// InboxItem is one row of the approval inbox.
type InboxItem struct {
	InstanceID     string         `json:"instance_id"`
	DocumentType   DocumentType   `json:"document_type"`
	DocumentID     string         `json:"document_id"`
	DefinitionName string         `json:"definition_name"`
	StepName       string         `json:"step_name"`
	StepOrder      int            `json:"step_order"`
	Status         InstanceStatus `json:"status"`
	MakerUserID    *string        `json:"maker_user_id,omitempty"`
	StartedAt      time.Time      `json:"started_at"`
	SLAHours       *int           `json:"sla_hours,omitempty"`
	Overdue        bool           `json:"overdue"`
	HoursOverdue   int64          `json:"hours_overdue"`
}

// SLAAlert is one overdue approval step, ready for the alert pipeline.
type SLAAlert struct {
	TenantID     string
	InstanceID   string
	DocumentType DocumentType
	DocumentID   string
	StepID       string
	StepName     string
	SLAHours     int
	HoursOverdue int64
}

// GetInstance loads an instance with its timeline. viewerUserID is used only
// to compute CanDecide; an empty viewer leaves it false.
func (s *Service) GetInstance(ctx context.Context, tenantID, instanceID, viewerUserID string) (*InstanceDetail, error) {
	tenant, err := shared.RequireTenantOr(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	inst, err := getInstanceRow(ctx, s.db, string(tenant), instanceID)
	if err != nil {
		return nil, err
	}
	def, err := s.getDefinition(ctx, s.db, string(tenant), inst.WorkflowDefinitionID)
	if err != nil {
		return nil, err
	}
	decisions, err := s.listDecisions(ctx, s.db, string(tenant), inst.ID)
	if err != nil {
		return nil, err
	}
	byStep := map[string][]Decision{}
	for _, d := range decisions {
		byStep[d.StepID] = append(byStep[d.StepID], d)
	}

	now := s.clock.Now()
	detail := &InstanceDetail{Instance: *inst, Definition: *def}
	for _, st := range def.Steps {
		votes := byStep[st.ID]
		state := StepState{
			Step:       st,
			Decisions:  votes,
			Required:   st.RequiredApprovals,
			IsCurrent:  inst.CurrentStepID != nil && *inst.CurrentStepID == st.ID && inst.Status.Open(),
			IsComplete: inst.CurrentStepID == nil || st.StepOrder < currentStepOrder(def.Steps, inst.CurrentStepID),
		}
		for _, v := range votes {
			if v.Decision == DecisionApprove {
				state.Approved++
			}
		}
		if st.SLAHours != nil && state.IsCurrent {
			entered := stepEnteredAt(*inst, st.ID, decisions)
			deadline := entered.Add(time.Duration(*st.SLAHours) * time.Hour)
			if now.After(deadline) {
				state.Overdue = true
				state.HoursOverdue = int64(now.Sub(deadline).Hours())
			}
		}
		detail.Steps = append(detail.Steps, state)
	}

	if viewerUserID != "" {
		if err := s.canDecide(ctx, string(tenant), inst, byStep, viewerUserID); err == nil {
			detail.CanDecide = true
		} else {
			detail.DecideBlockedReason = err.Error()
		}
	}
	return detail, nil
}

func currentStepOrder(steps []Step, currentID *string) int {
	if currentID == nil {
		return 1 << 30
	}
	for _, st := range steps {
		if st.ID == *currentID {
			return st.StepOrder
		}
	}
	return 1 << 30
}

// stepEnteredAt is when the current step started: the last vote on an earlier
// step (advancement happens right after it) or the instance start.
func stepEnteredAt(inst Instance, currentStepID string, decisions []Decision) time.Time {
	entered := inst.StartedAt
	for _, d := range decisions {
		if d.StepID != currentStepID && d.DecidedAt.After(entered) {
			entered = d.DecidedAt
		}
	}
	return entered
}

func (s *Service) canDecide(ctx context.Context, tenantID string, inst *Instance, byStep map[string][]Decision, userID string) error {
	if !inst.Status.Open() || inst.CurrentStepID == nil {
		return errors.New("instance is closed")
	}
	step, err := getStepRow(ctx, s.db, tenantID, inst.WorkflowDefinitionID, *inst.CurrentStepID)
	if err != nil {
		return err
	}
	if err := authorizeStep(ctx, s.db, userID, step, inst.MakerUserID); err != nil {
		return err
	}
	for _, d := range byStep[step.ID] {
		if d.DeciderUserID == userID {
			return ErrAlreadyDecide
		}
	}
	return nil
}

func (s *Service) listDecisions(ctx context.Context, q queryer, tenantID, instanceID string) ([]Decision, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, tenant_id, instance_id, step_id,
		decision, decider_user_id, comments, decided_at
		FROM workflow_decisions WHERE tenant_id = ? AND instance_id = ?
		ORDER BY decided_at, id`, tenantID, instanceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Decision{}
	for rows.Next() {
		var d Decision
		if err := rows.Scan(&d.ID, &d.TenantID, &d.InstanceID, &d.StepID,
			&d.Decision, &d.DeciderUserID, &d.Comments, &d.DecidedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ListInbox returns open approvals. scope "mine" keeps only steps the user can
// act on; anything else (default "all") shows the tenant queue.
func (s *Service) ListInbox(ctx context.Context, tenantID, userID, scope string, limit int) ([]InboxItem, error) {
	tenant, err := shared.RequireTenantOr(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	q := `SELECT i.id, i.document_type, i.document_id, COALESCE(d.name, ''),
		       COALESCE(st.name, ''), COALESCE(st.step_order, 0), i.status,
		       i.maker_user_id, i.started_at, st.sla_hours,
		       COALESCE((SELECT MAX(wd.decided_at) FROM workflow_decisions wd
		                 WHERE wd.instance_id = i.id AND wd.step_id != i.current_step_id),
		                i.started_at) AS step_started_at
		FROM workflow_instances i
		JOIN workflow_definitions d ON d.id = i.workflow_definition_id
		LEFT JOIN workflow_steps st ON st.id = i.current_step_id
		WHERE i.tenant_id = ? AND i.status IN ('PENDING', 'IN_PROGRESS')`
	args := []any{string(tenant)}
	if scope == "mine" {
		q += ` AND (st.approver_user_id = ? OR EXISTS (
			SELECT 1 FROM user_roles ur JOIN roles ro ON ro.id = ur.role_id
			WHERE ur.user_id = ? AND ro.name = st.approver_role))`
		args = append(args, userID, userID)
	}
	q += ` ORDER BY i.started_at ASC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	now := s.clock.Now()
	out := []InboxItem{}
	for rows.Next() {
		var it InboxItem
		var maker sql.NullString
		var sla sql.NullInt64
		var stepStarted any
		if err := rows.Scan(&it.InstanceID, &it.DocumentType, &it.DocumentID,
			&it.DefinitionName, &it.StepName, &it.StepOrder, &it.Status,
			&maker, &it.StartedAt, &sla, &stepStarted); err != nil {
			return nil, err
		}
		it.MakerUserID = nullableString(maker)
		it.SLAHours = nullableInt(sla)
		if it.SLAHours != nil {
			// Overdue is measured from when the current step was entered,
			// not from instance start: an old instance on a fresh step is
			// not overdue yet.
			entered := it.StartedAt
			switch v := stepStarted.(type) {
			case time.Time:
				entered = v
			case string:
				if ts, perr := parseWorkflowTime(v); perr == nil {
					entered = ts
				}
			case []byte:
				if ts, perr := parseWorkflowTime(string(v)); perr == nil {
					entered = ts
				}
			}
			deadline := entered.Add(time.Duration(*it.SLAHours) * time.Hour)
			if now.After(deadline) {
				it.Overdue = true
				it.HoursOverdue = int64(now.Sub(deadline).Hours())
			}
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// Decide records one vote. Approvals advance only after required_approvals
// distinct approvers; a maker can never check their own maker step; reject
// closes the instance as rejected and return sends it back to the submitter
// (the instance is cancelled so a fresh one can be opened on resubmission).
func (s *Service) Decide(ctx context.Context, cmd DecideCommand) (*InstanceDetail, error) {
	tenant, err := shared.RequireTenantOr(ctx, cmd.TenantID)
	if err != nil {
		return nil, err
	}
	cmd.InstanceID = strings.TrimSpace(cmd.InstanceID)
	cmd.UserID = strings.TrimSpace(cmd.UserID)
	if cmd.InstanceID == "" || cmd.UserID == "" {
		return nil, fmt.Errorf("%w: instance and user are required", ErrInvalid)
	}
	kind := DecisionKind(strings.ToUpper(strings.TrimSpace(string(cmd.Decision))))
	if !kind.Valid() {
		return nil, fmt.Errorf("%w: unknown decision %q", ErrInvalid, cmd.Decision)
	}
	err = s.withTx(ctx, func(tx *sql.Tx) error {
		// Serialize concurrent votes on this instance: without the lock two
		// approvals can each count only themselves and neither reaches quorum.
		if err := lockInstanceRow(ctx, tx, s.db, string(tenant), cmd.InstanceID); err != nil {
			return err
		}
		inst, err := getInstanceRow(ctx, tx, string(tenant), cmd.InstanceID)
		if err != nil {
			return err
		}
		if !inst.Status.Open() || inst.CurrentStepID == nil {
			return fmt.Errorf("%w: instance is no longer open", ErrStepChanged)
		}
		step, err := getStepRow(ctx, tx, string(tenant), inst.WorkflowDefinitionID, *inst.CurrentStepID)
		if err != nil {
			return err
		}
		if err := authorizeStep(ctx, tx, cmd.UserID, step, inst.MakerUserID); err != nil {
			return err
		}
		var existing int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM workflow_decisions
			WHERE instance_id = ? AND step_id = ? AND decider_user_id = ?`,
			inst.ID, step.ID, cmd.UserID).Scan(&existing); err != nil {
			return err
		}
		if existing > 0 {
			return ErrAlreadyDecide
		}
		now := s.clock.Now()
		if _, err := tx.ExecContext(ctx, `INSERT INTO workflow_decisions
			(id, tenant_id, instance_id, step_id, decision, decider_user_id, comments, decided_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			s.newID(), string(tenant), inst.ID, step.ID, string(kind),
			cmd.UserID, cmd.Comments, now); err != nil {
			if uniqueViolation(err) {
				return ErrAlreadyDecide
			}
			return err
		}

		switch kind {
		case DecisionReject:
			return transitionInstance(ctx, tx, string(tenant), inst, nil, StatusRejected, &now, now)
		case DecisionReturn:
			return transitionInstance(ctx, tx, string(tenant), inst, nil, StatusCancelled, &now, now)
		default:
			var approvals int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM workflow_decisions
				WHERE instance_id = ? AND step_id = ? AND decision = 'APPROVE'`,
				inst.ID, step.ID).Scan(&approvals); err != nil {
				return err
			}
			if approvals < step.RequiredApprovals {
				return nil
			}
			next, err := nextStep(ctx, tx, string(tenant), inst.WorkflowDefinitionID, step.StepOrder)
			if errors.Is(err, ErrNotFound) {
				return transitionInstance(ctx, tx, string(tenant), inst, nil, StatusApproved, &now, now)
			}
			if err != nil {
				return err
			}
			return transitionInstance(ctx, tx, string(tenant), inst, &next.ID, StatusInProgress, nil, now)
		}
	})
	if err != nil {
		return nil, err
	}
	return s.GetInstance(ctx, string(tenant), cmd.InstanceID, cmd.UserID)
}

func nextStep(ctx context.Context, q queryer, tenantID, definitionID string, afterOrder int) (*Step, error) {
	row := q.QueryRowContext(ctx, `SELECT `+stepColumns+` FROM workflow_steps
		WHERE tenant_id = ? AND workflow_definition_id = ? AND step_order > ?
		ORDER BY step_order LIMIT 1`, tenantID, definitionID, afterOrder)
	st, err := scanStep(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return st, err
}

func transitionInstance(ctx context.Context, tx *sql.Tx, tenantID string, inst *Instance, nextStepID *string, status InstanceStatus, completedAt *time.Time, now time.Time) error {
	current := derefStr(inst.CurrentStepID)
	var res sql.Result
	var err error
	if nextStepID != nil {
		res, err = tx.ExecContext(ctx, `UPDATE workflow_instances
			SET current_step_id = ?, status = ?, completed_at = ?, updated_at = ?
			WHERE id = ? AND tenant_id = ? AND current_step_id = ?
			  AND status IN ('PENDING', 'IN_PROGRESS')`,
			*nextStepID, string(status), completedAt, now, inst.ID, tenantID, current)
	} else {
		res, err = tx.ExecContext(ctx, `UPDATE workflow_instances
			SET status = ?, completed_at = ?, updated_at = ?
			WHERE id = ? AND tenant_id = ? AND current_step_id = ?
			  AND status IN ('PENDING', 'IN_PROGRESS')`,
			string(status), completedAt, now, inst.ID, tenantID, current)
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrStepChanged
	}
	return nil
}

// lockInstanceRow serializes decisions on one instance. Postgres takes a row
// lock; SQLite has no FOR UPDATE, so a no-op write upgrades the transaction to
// a write lock and the peer waits instead of counting a stale quorum.
func lockInstanceRow(ctx context.Context, tx *sql.Tx, db *sql.DB, tenantID, instanceID string) error {
	if database.IsPostgres(db) {
		var id string
		err := tx.QueryRowContext(ctx,
			`SELECT id FROM workflow_instances WHERE tenant_id = ? AND id = ? FOR UPDATE`,
			tenantID, instanceID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	_, err := tx.ExecContext(ctx,
		`UPDATE workflow_instances SET updated_at = updated_at WHERE tenant_id = ? AND id = ?`,
		tenantID, instanceID)
	return err
}

// authorizeStep enforces approver identity plus maker-checker separation.
func authorizeStep(ctx context.Context, q queryer, userID string, step *Step, makerUserID *string) error {
	if step == nil {
		return ErrStepChanged
	}
	if step.ApproverUserID == nil && step.ApproverRole == nil {
		return ErrNotApprover
	}
	authorized := step.ApproverUserID != nil && *step.ApproverUserID != "" && *step.ApproverUserID == userID
	if !authorized && step.ApproverRole != nil && *step.ApproverRole != "" {
		ok, err := userHasRole(ctx, q, userID, *step.ApproverRole)
		if err != nil {
			return err
		}
		authorized = ok
	}
	if !authorized {
		return ErrNotApprover
	}
	// Maker-checker applies on every step, not only flagged ones: a maker
	// who happens to hold the approver role must never approve their own
	// submission.
	if makerUserID != nil && *makerUserID != "" && *makerUserID == userID {
		return ErrMakerChecker
	}
	return nil
}

func userHasRole(ctx context.Context, q queryer, userID, role string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_roles ur
		JOIN roles ro ON ro.id = ur.role_id
		WHERE ur.user_id = ? AND ro.name = ?`, userID, role).Scan(&n)
	return n > 0, err
}

// parseWorkflowTime reads timestamps coming out of aggregate expressions.
// SQLite loses the declared DATETIME affinity through COALESCE/MAX, so the
// driver hands back text; PostgreSQL returns a time.Time.
func parseWorkflowTime(raw string) (time.Time, error) {
	formats := []string{
		time.RFC3339Nano, time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05.999999999 -0700 MST",
		"2006-01-02 15:04:05 -0700 MST",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
	}
	for _, f := range formats {
		if ts, err := time.Parse(f, raw); err == nil {
			return ts.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("workflow: cannot parse timestamp %q", raw)
}

// DetectSLABreaches lists open steps past their sla_hours deadline.
func (s *Service) DetectSLABreaches(ctx context.Context, tenantID string) ([]SLAAlert, error) {
	tenant, err := shared.RequireTenantOr(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return s.detectSLABreaches(ctx, string(tenant))
}

func (s *Service) detectSLABreaches(ctx context.Context, tenantID string) ([]SLAAlert, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT i.id, i.tenant_id, i.document_type, i.document_id,
		       st.id, st.name, st.sla_hours,
		       COALESCE((SELECT MAX(d.decided_at) FROM workflow_decisions d
		                 WHERE d.instance_id = i.id AND d.step_id != i.current_step_id),
		                i.started_at) AS step_started_at
		FROM workflow_instances i
		JOIN workflow_steps st ON st.id = i.current_step_id
		WHERE i.tenant_id = ? AND i.status IN ('PENDING', 'IN_PROGRESS')
		  AND st.sla_hours IS NOT NULL`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	now := s.clock.Now()
	out := []SLAAlert{}
	for rows.Next() {
		var a SLAAlert
		var hours int
		var enteredRaw string
		if err := rows.Scan(&a.InstanceID, &a.TenantID, &a.DocumentType, &a.DocumentID,
			&a.StepID, &a.StepName, &hours, &enteredRaw); err != nil {
			return nil, err
		}
		entered, err := parseWorkflowTime(enteredRaw)
		if err != nil {
			return nil, err
		}
		deadline := entered.Add(time.Duration(hours) * time.Hour)
		if !now.After(deadline) {
			continue
		}
		a.SLAHours = hours
		a.HoursOverdue = int64(now.Sub(deadline).Hours())
		out = append(out, a)
	}
	return out, rows.Err()
}

// EmitSLABreaches detects overdue steps and publishes each through the alert
// pipeline. Pipeline dedup keeps one open alert per instance.
func (s *Service) EmitSLABreaches(ctx context.Context, tenantID string) (int, error) {
	if s.alerts == nil {
		return 0, errors.New("workflow: alert emitter not configured")
	}
	breaches, err := s.DetectSLABreaches(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	for _, b := range breaches {
		if err := s.alerts.EmitWorkflowSLA(ctx, b); err != nil {
			return 0, err
		}
	}
	return len(breaches), nil
}

// RunSLASweep emits SLA alerts for every tenant with open instances. Worker
// entry point: it is the only deliberately cross-tenant query, and each
// tenant's work then runs tenant-scoped.
func (s *Service) RunSLASweep(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT tenant_id FROM workflow_instances
		WHERE status IN ('PENDING', 'IN_PROGRESS')`)
	if err != nil {
		return err
	}
	var tenants []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			_ = rows.Close()
			return err
		}
		tenants = append(tenants, t)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, t := range tenants {
		if _, err := s.EmitSLABreaches(ctx, t); err != nil {
			return err
		}
	}
	return nil
}

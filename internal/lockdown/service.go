package lockdown

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/repository"
)

// Options configures a Service.
type Options struct {
	Now func() time.Time
}

// Service owns the lockdown request/approval/dispatch/ack state machine and
// the per-vehicle projection. Every method is tenant-scoped.
type Service struct {
	repo *Repository
	now  func() time.Time
}

func NewService(db *sql.DB, opts Options) *Service {
	s := &Service{repo: NewRepository(db), now: opts.Now}
	if s.now == nil {
		s.now = time.Now
	}
	return s
}

// withTx runs fn inside a transaction visible to repository calls made with
// the returned context (the repo-wide UoW pattern).
func (s *Service) withTx(ctx context.Context, fn func(ctx context.Context) error) error {
	tx, err := s.repo.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(repository.WithTxInContext(ctx, tx)); err != nil {
		return err
	}
	return tx.Commit()
}

// RequestLockdown opens a lockdown command for a vehicle. The approval gate
// is on by default: an automatic tamper request must be approved before it
// can be dispatched to the vehicle.
func (s *Service) RequestLockdown(ctx context.Context, in RequestInput) (*Command, error) {
	tenantID := strings.TrimSpace(in.TenantID)
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	vehicleID := strings.TrimSpace(in.VehicleID)
	if vehicleID == "" {
		return nil, fmt.Errorf("%w: vehicle id required", ErrValidation)
	}
	var commandID string
	err := s.withTx(ctx, func(ctx context.Context) error {
		locked, err := s.repo.LockVehicle(ctx, tenantID, vehicleID)
		if err != nil {
			return err
		}
		if !locked {
			return fmt.Errorf("%w: vehicle %s", ErrNotFound, vehicleID)
		}
		if alertID := strings.TrimSpace(in.SourceAlertID); alertID != "" {
			ok, err := s.repo.AlertExists(ctx, tenantID, alertID)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("%w: source alert %s", ErrNotFound, alertID)
			}
		}

		now := s.now().UTC()
		safeStop := true
		if in.SafeStop != nil {
			safeStop = *in.SafeStop
		}
		if !safeStop {
			if err := s.requireStationary(ctx, tenantID, vehicleID); err != nil {
				return err
			}
		}
		if err := s.ensureNoInFlight(ctx, tenantID, vehicleID, ""); err != nil {
			return err
		}
		state, err := s.repo.GetState(ctx, tenantID, vehicleID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if state != nil && (state.Status == StateLocked || state.Status == StateLockRequested) {
			return ErrAlreadyInFlight
		}

		approval := ApprovalPending
		reasonCode := strings.TrimSpace(in.ReasonCode)
		if reasonCode == "" {
			reasonCode = ReasonManual
		}
		payload, err := json.Marshal(map[string]any{
			"mode":            ModeLockdown,
			"safe_stop":       safeStop,
			"reason":          strings.TrimSpace(in.Reason),
			"reason_code":     reasonCode,
			"source_alert_id": strings.TrimSpace(in.SourceAlertID),
		})
		if err != nil {
			return err
		}
		expires := now.Add(ttl(in.TTL))
		cmd := Command{
			ID: "vc_" + uuid.NewString(), TenantID: tenantID, VehicleID: vehicleID,
			CommandType: LegacyLockCommandType, ParametersJSON: string(payload),
			Status: StatusPending, IssuedBy: defaultActor(in.IssuedBy), ApprovalStatus: approval,
			ReasonCode: reasonCode, SourceAlertID: strings.TrimSpace(in.SourceAlertID),
			RequestMode: ModeLockdown, ExpiresAt: &expires, CreatedAt: now,
		}
		commandID = cmd.ID
		if err := s.repo.InsertCommand(ctx, cmd); err != nil {
			return fmt.Errorf("create lockdown command: %w", err)
		}
		if err := s.appendEvent(ctx, cmd, EventRequested, "", StatusPending, cmd.IssuedBy,
			map[string]any{"safe_stop": safeStop, "reason": in.Reason, "source_alert_id": cmd.SourceAlertID}, now); err != nil {
			return err
		}
		return s.repo.UpsertState(ctx, State{
			VehicleID: vehicleID, TenantID: tenantID, Status: StateLockRequested,
			Reason: strings.TrimSpace(in.Reason), SourceAlertID: cmd.SourceAlertID,
			ActiveCommandID: cmd.ID, LastCommandAt: &now,
		}, now)
	})
	if err != nil {
		return nil, err
	}
	return s.repo.GetCommand(ctx, tenantID, commandID)
}

// RequestUnlock opens the release command for an active lockdown. The new
// command records override_of_command_id = the lockdown it releases.
func (s *Service) RequestUnlock(ctx context.Context, in UnlockInput) (*Command, error) {
	tenantID := strings.TrimSpace(in.TenantID)
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	vehicleID := strings.TrimSpace(in.VehicleID)
	if vehicleID == "" {
		return nil, fmt.Errorf("%w: vehicle id required", ErrValidation)
	}
	var commandID string
	err := s.withTx(ctx, func(ctx context.Context) error {
		locked, err := s.repo.LockVehicle(ctx, tenantID, vehicleID)
		if err != nil {
			return err
		}
		if !locked {
			return fmt.Errorf("%w: vehicle %s", ErrNotFound, vehicleID)
		}
		state, err := s.repo.GetState(ctx, tenantID, vehicleID)
		if err != nil || state.Status != StateLocked {
			if errors.Is(err, ErrNotFound) || err == nil {
				if n, _ := s.repo.InFlightCount(ctx, tenantID, vehicleID, ""); n > 0 {
					return ErrAlreadyInFlight
				}
				return ErrOverrideMismatch
			}
			return err
		}
		overrideID := strings.TrimSpace(in.OverrideOf)
		if overrideID == "" {
			overrideID = state.ActiveCommandID
		}
		if overrideID == "" {
			return ErrOverrideMismatch
		}
		if overrideID != state.ActiveCommandID {
			return ErrOverrideMismatch
		}
		orig, err := s.repo.GetCommand(ctx, tenantID, overrideID)
		if err != nil {
			return err
		}
		if orig.VehicleID != vehicleID || orig.RequestMode != ModeLockdown {
			return ErrOverrideMismatch
		}
		if orig.Status != StatusAcknowledged && orig.Status != StatusExecuted {
			return ErrOverrideMismatch
		}
		if err := s.ensureNoInFlight(ctx, tenantID, vehicleID, overrideID); err != nil {
			return err
		}

		now := s.now().UTC()
		approval := ApprovalPending
		payload, err := json.Marshal(map[string]any{
			"mode":        ModeUnlock,
			"override_of": overrideID,
			"reason":      strings.TrimSpace(in.Reason),
		})
		if err != nil {
			return err
		}
		expires := now.Add(ttl(in.TTL))
		cmd := Command{
			ID: "vc_" + uuid.NewString(), TenantID: tenantID, VehicleID: vehicleID,
			CommandType: LegacyUnlockCommandType, ParametersJSON: string(payload),
			Status: StatusPending, IssuedBy: defaultActor(in.IssuedBy), ApprovalStatus: approval,
			ReasonCode: ReasonManualOverride, RequestMode: ModeUnlock,
			OverrideOfCommandID: overrideID, ExpiresAt: &expires, CreatedAt: now,
		}
		commandID = cmd.ID
		if err := s.repo.InsertCommand(ctx, cmd); err != nil {
			return fmt.Errorf("create unlock command: %w", err)
		}
		if err := s.appendEvent(ctx, cmd, EventRequested, "", StatusPending, cmd.IssuedBy,
			map[string]any{"override_of": overrideID, "reason": in.Reason}, now); err != nil {
			return err
		}
		state.Status = StateUnlockRequested
		state.ActiveCommandID = cmd.ID
		state.LastCommandAt = &now
		return s.repo.UpsertState(ctx, *state, now)
	})
	if err != nil {
		return nil, err
	}
	return s.repo.GetCommand(ctx, tenantID, commandID)
}

func (s *Service) ensureNoInFlight(ctx context.Context, tenantID, vehicleID, excludeCommandID string) error {
	n, err := s.repo.InFlightCount(ctx, tenantID, vehicleID, excludeCommandID)
	if err != nil {
		return err
	}
	if n > 0 {
		return ErrAlreadyInFlight
	}
	return nil
}

// requireStationary is the motion guard for a lockdown without safe-stop:
// only fresh telemetry proving ~zero speed passes; no telemetry fails closed.
func (s *Service) requireStationary(ctx context.Context, tenantID, vehicleID string) error {
	speed, ok, err := s.repo.LatestSpeed(ctx, tenantID, vehicleID)
	if err != nil {
		return err
	}
	if !ok || speed >= stationarySpeedKMH {
		return ErrUnsafeMotion
	}
	return nil
}

// Approve authorizes a pending command. Only approved commands dispatch, and
// maker-checker applies: the approver must differ from the requester.
func (s *Service) Approve(ctx context.Context, tenantID, commandID, approver, note string) (*Command, error) {
	cmd, err := s.repo.GetCommand(ctx, tenantID, commandID)
	if err != nil {
		return nil, err
	}
	if cmd.ApprovalStatus != ApprovalPending || cmd.Status != StatusPending {
		return nil, ErrInvalidTransition
	}
	now := s.now().UTC()
	if cmd.ExpiresAt != nil && !now.Before(*cmd.ExpiresAt) {
		return nil, ErrExpired
	}
	approver = defaultActor(approver)
	if cmd.IssuedBy != "" && strings.EqualFold(approver, cmd.IssuedBy) {
		return nil, ErrSelfApproval
	}
	ok, err := s.repo.PatchCommand(ctx, tenantID, commandID, StatusPending, CommandPatch{
		ApprovalStatus: ApprovalApproved, ApprovedBy: approver, ApprovedAt: &now, ApprovalNote: note,
	})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrInvalidTransition
	}
	if err := s.appendEvent(ctx, *cmd, EventApproved, StatusPending, StatusPending, approver,
		map[string]any{"note": note}, now); err != nil {
		return nil, err
	}
	return s.repo.GetCommand(ctx, tenantID, commandID)
}

// Reject cancels a pending command and clears the projection slot.
func (s *Service) Reject(ctx context.Context, tenantID, commandID, approver, note string) (*Command, error) {
	cmd, err := s.repo.GetCommand(ctx, tenantID, commandID)
	if err != nil {
		return nil, err
	}
	if cmd.ApprovalStatus != ApprovalPending || cmd.Status != StatusPending {
		return nil, ErrInvalidTransition
	}
	now := s.now().UTC()
	ok, err := s.repo.PatchCommand(ctx, tenantID, commandID, StatusPending, CommandPatch{
		Status: StatusCancelled, ApprovalStatus: ApprovalRejected,
		ApprovedBy: defaultActor(approver), ApprovedAt: &now, ApprovalNote: note,
		ResultCode: "approval_rejected",
	})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrInvalidTransition
	}
	if err := s.appendEvent(ctx, *cmd, EventRejected, StatusPending, StatusCancelled,
		defaultActor(approver), map[string]any{"note": note}, now); err != nil {
		return nil, err
	}
	if err := s.releaseProjection(ctx, *cmd, now); err != nil {
		return nil, err
	}
	return s.repo.GetCommand(ctx, tenantID, commandID)
}

// Dispatch transmits an approved command to the vehicle. Safety gates are
// re-checked here (never only at request time): TTL, the active-command
// projection and, for a non-safe-stop lockdown, vehicle motion.
func (s *Service) Dispatch(ctx context.Context, tenantID, commandID, actor string) (*Command, error) {
	cmd, err := s.repo.GetCommand(ctx, tenantID, commandID)
	if err != nil {
		return nil, err
	}
	if cmd.ApprovalStatus != ApprovalApproved {
		return nil, ErrApprovalRequired
	}
	now := s.now().UTC()
	if cmd.ExpiresAt != nil && !now.Before(*cmd.ExpiresAt) {
		return nil, ErrExpired
	}
	state, err := s.repo.GetState(ctx, tenantID, cmd.VehicleID)
	if err != nil || state.ActiveCommandID != cmd.ID {
		return nil, ErrInvalidTransition
	}
	if cmd.RequestMode == ModeLockdown {
		safeStop, err := commandSafeStop(*cmd)
		if err != nil {
			return nil, err
		}
		if !safeStop {
			if err := s.requireStationary(ctx, tenantID, cmd.VehicleID); err != nil {
				return nil, err
			}
		}
	}
	ok, err := s.repo.PatchCommand(ctx, tenantID, commandID, StatusPending, CommandPatch{
		Status: StatusTransmitted, DispatchedAt: &now, LastAttemptAt: &now, BumpAttempt: true,
	})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrInvalidTransition
	}
	if err := s.appendEvent(ctx, *cmd, EventDispatched, StatusPending, StatusTransmitted, defaultActor(actor), nil, now); err != nil {
		return nil, err
	}
	return s.repo.GetCommand(ctx, tenantID, commandID)
}

// Ack records the device acknowledgement. A lockdown ack projects the vehicle
// as locked; an unlock ack projects it released and marks the original
// lockdown command as overridden.
func (s *Service) Ack(ctx context.Context, tenantID, commandID, deviceCommandID, resultCode, actor string) (*Command, error) {
	cmd, err := s.repo.GetCommand(ctx, tenantID, commandID)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	ok, err := s.repo.PatchCommand(ctx, tenantID, commandID, StatusTransmitted, CommandPatch{
		Status: StatusAcknowledged, AcknowledgedAt: &now,
		DeviceCommandID: deviceCommandID, ResultCode: resultCode,
	})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrInvalidTransition
	}
	if err := s.appendEvent(ctx, *cmd, EventAcknowledged, StatusTransmitted, StatusAcknowledged,
		defaultActor(actor), map[string]any{"device_command_id": deviceCommandID, "result_code": resultCode}, now); err != nil {
		return nil, err
	}

	state, err := s.repo.GetState(ctx, tenantID, cmd.VehicleID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	// The projection slot is owned by one command: a late ack (for example an
	// unlock that arrives after the vehicle was re-locked) must not overwrite
	// the newer state.
	if state == nil || state.ActiveCommandID != cmd.ID {
		return s.repo.GetCommand(ctx, tenantID, commandID)
	}
	state.LastCommandAt = &now
	if cmd.RequestMode == ModeUnlock {
		state.Status = StateReleased
		state.UnlockedAt = &now
		state.ActiveCommandID = ""
		if cmd.OverrideOfCommandID != "" {
			orig, err := s.repo.GetCommand(ctx, tenantID, cmd.OverrideOfCommandID)
			if err != nil {
				return nil, err
			}
			if err := s.appendEvent(ctx, *orig, EventOverridden, "", "", defaultActor(actor),
				map[string]any{"by_command_id": cmd.ID}, now); err != nil {
				return nil, err
			}
		}
	} else {
		state.Status = StateLocked
		state.LockedAt = &now
		state.ActiveCommandID = cmd.ID
	}
	if err := s.repo.UpsertState(ctx, *state, now); err != nil {
		return nil, err
	}
	return s.repo.GetCommand(ctx, tenantID, commandID)
}

// Complete records device execution (the final state).
func (s *Service) Complete(ctx context.Context, tenantID, commandID, actor string) (*Command, error) {
	cmd, err := s.repo.GetCommand(ctx, tenantID, commandID)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	ok, err := s.repo.PatchCommand(ctx, tenantID, commandID, StatusAcknowledged, CommandPatch{
		Status: StatusExecuted, ExecutedAt: &now,
	})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrInvalidTransition
	}
	if err := s.appendEvent(ctx, *cmd, EventExecuted, StatusAcknowledged, StatusExecuted, defaultActor(actor), nil, now); err != nil {
		return nil, err
	}
	return s.repo.GetCommand(ctx, tenantID, commandID)
}

// Fail closes an in-flight command as failed and releases the projection.
func (s *Service) Fail(ctx context.Context, tenantID, commandID, resultCode, message, actor string) (*Command, error) {
	cmd, err := s.repo.GetCommand(ctx, tenantID, commandID)
	if err != nil {
		return nil, err
	}
	if cmd.Status != StatusTransmitted && cmd.Status != StatusAcknowledged {
		return nil, ErrInvalidTransition
	}
	from := cmd.Status
	now := s.now().UTC()
	ok, err := s.repo.PatchCommand(ctx, tenantID, commandID, from, CommandPatch{
		Status: StatusFailed, ResultCode: resultCode, ErrorMessage: message,
	})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrInvalidTransition
	}
	if err := s.appendEvent(ctx, *cmd, EventFailed, from, StatusFailed, defaultActor(actor),
		map[string]any{"result_code": resultCode, "error": message}, now); err != nil {
		return nil, err
	}
	if err := s.releaseProjection(ctx, *cmd, now); err != nil {
		return nil, err
	}
	return s.repo.GetCommand(ctx, tenantID, commandID)
}

// ExpireStale cancels in-flight commands past expires_at and releases their
// projection. It returns how many commands were expired.
func (s *Service) ExpireStale(ctx context.Context, tenantID string) (int, error) {
	if strings.TrimSpace(tenantID) == "" {
		return 0, ErrTenantRequired
	}
	now := s.now().UTC()
	cmds, err := s.repo.ListExpirable(ctx, tenantID, now, 100)
	if err != nil {
		return 0, err
	}
	expired := 0
	for _, cmd := range cmds {
		ok, err := s.repo.PatchCommand(ctx, tenantID, cmd.ID, cmd.Status, CommandPatch{
			Status: StatusCancelled, ResultCode: "expired",
		})
		if err != nil {
			return expired, err
		}
		if !ok {
			continue
		}
		if err := s.appendEvent(ctx, cmd, EventExpired, cmd.Status, StatusCancelled, "system",
			map[string]any{"expires_at": cmd.ExpiresAt.Format(time.RFC3339)}, now); err != nil {
			return expired, err
		}
		if err := s.releaseProjection(ctx, cmd, now); err != nil {
			return expired, err
		}
		expired++
	}
	return expired, nil
}

// releaseProjection clears the vehicle slot only when this command owns it.
func (s *Service) releaseProjection(ctx context.Context, cmd Command, now time.Time) error {
	state, err := s.repo.GetState(ctx, cmd.TenantID, cmd.VehicleID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if state.ActiveCommandID != cmd.ID {
		return nil
	}
	state.LastCommandAt = &now
	if cmd.RequestMode == ModeUnlock {
		// A rejected/failed/expired unlock leaves the lockdown engaged.
		state.Status = StateLocked
		state.ActiveCommandID = cmd.OverrideOfCommandID
	} else {
		state.Status = StateClear
		state.ActiveCommandID = ""
	}
	return s.repo.UpsertState(ctx, *state, now)
}

// Get returns one tenant-scoped command.
func (s *Service) Get(ctx context.Context, tenantID, commandID string) (*Command, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	return s.repo.GetCommand(ctx, tenantID, commandID)
}

// Detail returns the command and its append-only audit timeline.
func (s *Service) Detail(ctx context.Context, tenantID, commandID string) (*Detail, error) {
	cmd, err := s.Get(ctx, tenantID, commandID)
	if err != nil {
		return nil, err
	}
	events, err := s.repo.ListEvents(ctx, tenantID, commandID)
	if err != nil {
		return nil, err
	}
	return &Detail{Command: *cmd, Events: events}, nil
}

// List returns the tenant's lockdown/unlock commands, newest first.
func (s *Service) List(ctx context.Context, tenantID string, limit int) ([]Command, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	return s.repo.ListCommands(ctx, tenantID, limit)
}

// State returns the projection for a vehicle.
func (s *Service) State(ctx context.Context, tenantID, vehicleID string) (*State, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	return s.repo.GetState(ctx, tenantID, vehicleID)
}

func (s *Service) appendEvent(ctx context.Context, cmd Command, eventType, from, to, actor string, details map[string]any, now time.Time) error {
	raw := "{}"
	if details != nil {
		b, err := json.Marshal(details)
		if err != nil {
			return err
		}
		raw = string(b)
	}
	return s.repo.AppendEvent(ctx, Event{
		ID: "vce_" + uuid.NewString(), TenantID: cmd.TenantID, CommandID: cmd.ID,
		VehicleID: cmd.VehicleID, EventType: eventType, FromStatus: from, ToStatus: to,
		Actor: defaultActor(actor), DetailsJSON: raw, OccurredAt: now,
	}, now)
}

func ttl(d time.Duration) time.Duration {
	if d <= 0 {
		return DefaultTTL
	}
	return d
}

// commandSafeStop decodes the frozen payload. A missing flag fails closed
// (false) so an old/malformed lockdown is treated as unsafe.
func commandSafeStop(cmd Command) (bool, error) {
	var payload struct {
		SafeStop *bool `json:"safe_stop"`
	}
	if strings.TrimSpace(cmd.ParametersJSON) == "" {
		return false, nil
	}
	if err := json.Unmarshal([]byte(cmd.ParametersJSON), &payload); err != nil {
		return false, fmt.Errorf("%w: command parameters are not valid JSON", ErrValidation)
	}
	return payload.SafeStop != nil && *payload.SafeStop, nil
}

func defaultActor(actor string) string {
	if a := strings.TrimSpace(actor); a != "" {
		return a
	}
	return "system"
}

package application

// RecommendationService composes the deterministic engine with the live
// cockpit data, optional LLM narration and the operator actions. The LLM is
// strictly an advisor: its proposed tool call is only ever queued through the
// existing approval gate (internal/agent.ApprovalService), never executed here.
// Unconfigured LLM or approval gate fails closed to the deterministic list.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	alertsdomain "transport-app/internal/alerts/domain"
	"transport-app/internal/controltower/domain"
	dispatchapp "transport-app/internal/dispatch/application"
	"transport-app/internal/shared"
	tripagg "transport-app/internal/trip/domain/aggregate"
)

// Errors mapped by the HTTP handlers (404/400/503).
var (
	ErrRecommendationNotFound = errors.New("recommendation: not found")
	ErrRecommendationAction   = errors.New("recommendation: action not allowed")
	ErrRecommendationAI       = errors.New("recommendation: AI assist unavailable")
)

const (
	// aiNarrationLimit caps LLM calls per request (cost + latency control).
	aiNarrationLimit = 5
	defaultSnoozeMin = 30
	maxSnoozeMin     = 24 * 60
)

// DispatchApplier is the existing dispatch assignment service.
type DispatchApplier interface {
	AssignDriver(ctx context.Context, cmd dispatchapp.AssignDriverCommand) error
	AssignVehicle(ctx context.Context, cmd dispatchapp.AssignVehicleCommand) error
}

// AlertOps is the existing alert inbox repository surface used here.
type AlertOps interface {
	ListInbox(ctx context.Context, tenantID, status string, limit int) ([]alertsdomain.Alert, error)
	InboxAck(ctx context.Context, alertID, userID, tenantID string) (bool, error)
	InboxSnooze(ctx context.Context, alertID, userID, tenantID string, until time.Time) (bool, error)
}

// ApprovalGate is satisfied by *agent.ApprovalService. SubmitProposal refuses
// tools that are not approval-gated, so this path cannot bypass the queue.
type ApprovalGate interface {
	SubmitProposal(ctx context.Context, toolName, summary string, args json.RawMessage, resource, permAction string) (string, error)
}

// Narrator is the LLM completion seam (the agent client in production).
type Narrator interface {
	Complete(ctx context.Context, prompt string) (string, error)
}

// NarratorFunc adapts a function to Narrator.
type NarratorFunc func(ctx context.Context, prompt string) (string, error)

// Complete implements Narrator.
func (f NarratorFunc) Complete(ctx context.Context, prompt string) (string, error) {
	return f(ctx, prompt)
}

// TripProjection is the cockpit read surface the service needs (*Service).
type TripProjection interface {
	GetTrips(ctx context.Context, tenantID shared.TenantID, statusFilter string) ([]domain.ControlTowerTrip, error)
	GetTrip(ctx context.Context, tenantID shared.TenantID, tripID string) (*domain.ControlTowerTrip, error)
}

// RecommendationService is stateless per request apart from its dependencies.
type RecommendationService struct {
	tower    TripProjection
	db       *sql.DB
	dispatch DispatchApplier
	alerts   AlertOps
	approval ApprovalGate
	narrator Narrator
	model    string
	now      func() time.Time
	feedback *FeedbackStore
}

// NewRecommendationService wires the service over the cockpit projection.
func NewRecommendationService(db *sql.DB, tower TripProjection) *RecommendationService {
	return &RecommendationService{
		tower:    tower,
		db:       db,
		now:      func() time.Time { return time.Now().UTC() },
		feedback: NewFeedbackStore(db),
	}
}

// WithDispatch wires the existing assignment use cases.
func (s *RecommendationService) WithDispatch(d DispatchApplier) *RecommendationService {
	s.dispatch = d
	return s
}

// WithAlerts wires the existing alert inbox repository.
func (s *RecommendationService) WithAlerts(a AlertOps) *RecommendationService {
	s.alerts = a
	return s
}

// WithApproval wires the existing approval gate for AI proposals.
func (s *RecommendationService) WithApproval(a ApprovalGate) *RecommendationService {
	s.approval = a
	return s
}

// WithNarrator wires the optional LLM narration (nil = deterministic only).
func (s *RecommendationService) WithNarrator(n Narrator, model string) *RecommendationService {
	s.narrator = n
	s.model = model
	return s
}

// AIEnabled reports whether LLM narration is configured (fail-closed gate).
func (s *RecommendationService) AIEnabled() bool { return s != nil && s.narrator != nil }

// WithClock overrides the clock in tests.
func (s *RecommendationService) WithClock(now func() time.Time) *RecommendationService {
	if now != nil {
		s.now = now
	}
	return s
}

// ListOptions tunes the recommendation read.
type ListOptions struct {
	WithAI bool
	Limit  int
}

// List returns the ranked recommendations for the tenant. AI narration is
// best-effort: any LLM failure leaves the deterministic recommendation intact.
func (s *RecommendationService) List(ctx context.Context, tenantID shared.TenantID, opts ListOptions) ([]Recommendation, error) {
	if s == nil || s.tower == nil {
		return nil, errors.New("recommendation: control tower service unavailable")
	}
	tenant := string(tenantID)
	if tenant == "" {
		tenant = string(shared.TenantIDFromContext(ctx))
	}
	if tenant == "" {
		return nil, errors.New("recommendation: tenant required")
	}

	trips, err := s.tower.GetTrips(ctx, shared.TenantID(tenant), "")
	if err != nil {
		return nil, err
	}

	snap := RecommendationSnapshot{Now: s.now(), Trips: trips}
	if s.alerts != nil {
		open, aErr := s.alerts.ListInbox(ctx, tenant, "open", 100)
		if aErr != nil {
			return nil, aErr
		}
		snap.Alerts = open
	}
	snap.PlannedArrivals = s.loadPlannedArrivals(ctx, tenant)
	snap.AvailableDrivers, snap.AvailableVehicles, snap.AssignedVehicleIDs = s.loadFleet(ctx, tenant, trips)

	recs := BuildRecommendations(snap)
	limit := opts.Limit
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	if len(recs) > limit {
		recs = recs[:limit]
	}
	if opts.WithAI {
		s.enrich(ctx, recs)
	}
	return recs, nil
}

// ApplyRecommendationRequest is the operator's decision on an action.
type ApplyRecommendationRequest struct {
	RecommendationID string `json:"recommendation_id"`
	Kind             string `json:"kind"`
	Action           string `json:"action"`
	TripID           string `json:"trip_id,omitempty"`
	DriverID         string `json:"driver_id,omitempty"`
	VehicleID        string `json:"vehicle_id,omitempty"`
	AlertID          string `json:"alert_id,omitempty"`
	SnoozeMinutes    int    `json:"snooze_minutes,omitempty"`
}

// ApplyResult reports what the operator's action did.
type ApplyResult struct {
	RecommendationID string `json:"recommendation_id"`
	Action           string `json:"action"`
	Status           string `json:"status"`
	Detail           string `json:"detail,omitempty"`
	ApprovalActionID string `json:"approval_action_id,omitempty"`
}

// Apply executes a deterministic action through the existing services and
// records the feedback. Unknown/foreign entities return
// ErrRecommendationNotFound (HTTP 404); unsupported actions return
// ErrRecommendationAction (HTTP 400).
func (s *RecommendationService) Apply(ctx context.Context, tenantID shared.TenantID, userID, userName string, req ApplyRecommendationRequest) (*ApplyResult, error) {
	if s == nil {
		return nil, ErrRecommendationAction
	}
	tenant := string(tenantID)
	if tenant == "" {
		tenant = string(shared.TenantIDFromContext(ctx))
	}
	if tenant == "" {
		return nil, ErrRecommendationAction
	}
	if req.Action == "" || req.RecommendationID == "" {
		return nil, ErrRecommendationAction
	}

	var (
		entityType, entityID, detail string
	)
	switch req.Action {
	case ActionAssignDriver:
		if s.dispatch == nil || req.TripID == "" || req.DriverID == "" {
			return nil, ErrRecommendationAction
		}
		if err := s.requireTrip(ctx, tenant, req.TripID); err != nil {
			return nil, err
		}
		if err := s.dispatch.AssignDriver(ctx, dispatchapp.AssignDriverCommand{
			TenantID: shared.TenantID(tenant), ActorID: userID,
			TripID: tripagg.TripID(req.TripID), DriverID: req.DriverID,
		}); err != nil {
			return nil, err
		}
		entityType, entityID = "trip", req.TripID
		detail = "driver " + req.DriverID + " assigned"
	case ActionAssignVehicle:
		if s.dispatch == nil || req.TripID == "" || req.VehicleID == "" {
			return nil, ErrRecommendationAction
		}
		if err := s.requireTrip(ctx, tenant, req.TripID); err != nil {
			return nil, err
		}
		if err := s.dispatch.AssignVehicle(ctx, dispatchapp.AssignVehicleCommand{
			TenantID: shared.TenantID(tenant), ActorID: userID,
			TripID: tripagg.TripID(req.TripID), VehicleID: req.VehicleID,
		}); err != nil {
			return nil, err
		}
		entityType, entityID = "trip", req.TripID
		detail = "vehicle " + req.VehicleID + " assigned"
	case ActionAckAlert, ActionSnoozeAlert:
		if s.alerts == nil || req.AlertID == "" {
			return nil, ErrRecommendationAction
		}
		if req.Action == ActionAckAlert {
			ok, err := s.alerts.InboxAck(ctx, req.AlertID, userID, tenant)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, ErrRecommendationNotFound
			}
			detail = "alert acknowledged"
		} else {
			mins := req.SnoozeMinutes
			if mins <= 0 {
				mins = defaultSnoozeMin
			}
			if mins > maxSnoozeMin {
				mins = maxSnoozeMin
			}
			ok, err := s.alerts.InboxSnooze(ctx, req.AlertID, userID, tenant, s.now().Add(time.Duration(mins)*time.Minute))
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, ErrRecommendationNotFound
			}
			detail = fmt.Sprintf("alert snoozed for %dm", mins)
		}
		entityType, entityID = "alert", req.AlertID
	default:
		return nil, ErrRecommendationAction
	}

	s.record(ctx, &RecommendationFeedback{
		TenantID: tenant, RecommendationID: req.RecommendationID, Kind: req.Kind,
		Status: FeedbackApplied, ActionType: req.Action,
		EntityType: entityType, EntityID: entityID,
		ActedBy: userID, ActedByName: userName, ActedAt: s.now(),
	})
	return &ApplyResult{RecommendationID: req.RecommendationID, Action: req.Action, Status: FeedbackApplied, Detail: detail}, nil
}

// DismissRecommendationRequest dismisses a recommendation (no mutation).
type DismissRecommendationRequest struct {
	RecommendationID string `json:"recommendation_id"`
	Kind             string `json:"kind"`
	EntityType       string `json:"entity_type"`
	EntityID         string `json:"entity_id"`
	Reason           string `json:"reason"`
}

// Dismiss records that an operator rejected a recommendation.
func (s *RecommendationService) Dismiss(ctx context.Context, tenantID shared.TenantID, userID, userName string, req DismissRecommendationRequest) error {
	if s == nil || req.RecommendationID == "" {
		return ErrRecommendationAction
	}
	tenant := string(tenantID)
	if tenant == "" {
		tenant = string(shared.TenantIDFromContext(ctx))
	}
	if tenant == "" {
		return ErrRecommendationAction
	}
	s.record(ctx, &RecommendationFeedback{
		TenantID: tenant, RecommendationID: req.RecommendationID, Kind: req.Kind,
		Status: FeedbackDismissed, EntityType: req.EntityType, EntityID: req.EntityID,
		Reason: req.Reason, ActedBy: userID, ActedByName: userName, ActedAt: s.now(),
	})
	return nil
}

// AIProposalRequest queues an LLM-proposed tool call for human approval.
type AIProposalRequest struct {
	RecommendationID string            `json:"recommendation_id"`
	Kind             string            `json:"kind"`
	Tool             string            `json:"tool"`
	Args             map[string]string `json:"args"`
	Summary          string            `json:"summary"`
	Rationale        string            `json:"rationale"`
	Model            string            `json:"model,omitempty"`
}

// allowedAITools is the only set the LLM may propose: existing approval-gated
// mutating tools. Anything else is refused before reaching the gate.
func allowedAITools(tool string) bool {
	return tool == ActionAssignDriver || tool == ActionAssignVehicle
}

// QueueAIProposal submits an AI-proposed action to the approval gate. It never
// executes the tool; a human approves it in the existing approval queue.
func (s *RecommendationService) QueueAIProposal(ctx context.Context, tenantID shared.TenantID, userID, userName string, req AIProposalRequest) (*ApplyResult, error) {
	if s == nil || s.approval == nil {
		return nil, ErrRecommendationAI
	}
	if !allowedAITools(req.Tool) {
		return nil, ErrRecommendationAction
	}
	tenant := string(tenantID)
	if tenant == "" {
		tenant = string(shared.TenantIDFromContext(ctx))
	}
	if tenant == "" {
		return nil, ErrRecommendationAction
	}
	tripID := req.Args["trip_id"]
	if tripID == "" {
		return nil, ErrRecommendationAction
	}
	// Tenancy gate: a foreign/unknown trip must look like a 404, not a queued action.
	if err := s.requireTrip(ctx, tenant, tripID); err != nil {
		return nil, err
	}
	switch req.Tool {
	case ActionAssignDriver:
		if req.Args["driver_id"] == "" {
			return nil, ErrRecommendationAction
		}
	case ActionAssignVehicle:
		if req.Args["vehicle_id"] == "" {
			return nil, ErrRecommendationAction
		}
	}

	args, err := json.Marshal(req.Args)
	if err != nil {
		return nil, ErrRecommendationAction
	}
	summary := req.Summary
	if summary == "" {
		summary = req.Tool + " proposed by AI for trip " + tripID
	}
	actionID, err := s.approval.SubmitProposal(ctx, req.Tool, summary, args, "trips", "assign")
	if err != nil {
		return nil, err
	}

	model := req.Model
	if model == "" {
		model = s.model
	}
	s.record(ctx, &RecommendationFeedback{
		TenantID: tenant, RecommendationID: req.RecommendationID, Kind: req.Kind,
		Status: FeedbackQueued, ActionType: req.Tool,
		EntityType: "trip", EntityID: tripID,
		AIAssisted: true, Model: model, Reason: req.Rationale,
		ActedBy: userID, ActedByName: userName,
		ApprovalActionID: actionID, ActedAt: s.now(),
	})
	return &ApplyResult{
		RecommendationID: req.RecommendationID,
		Action:           req.Tool,
		Status:           FeedbackQueued,
		Detail:           "queued for admin approval",
		ApprovalActionID: actionID,
	}, nil
}

// Feedback returns the tenant's persisted decisions (tuning data).
func (s *RecommendationService) Feedback(ctx context.Context, tenantID shared.TenantID, limit int) ([]RecommendationFeedback, error) {
	if s == nil || s.feedback == nil {
		return []RecommendationFeedback{}, nil
	}
	return s.feedback.List(ctx, string(tenantID), limit)
}

// record persists feedback best-effort: an operator action that already ran
// must not be reported as failed because the tuning log failed.
func (s *RecommendationService) record(ctx context.Context, fb *RecommendationFeedback) {
	if s == nil || s.feedback == nil {
		return
	}
	_ = s.feedback.Record(ctx, fb)
}

// requireTrip is the tenant-scoped existence gate used before mutating a trip.
func (s *RecommendationService) requireTrip(ctx context.Context, tenant, tripID string) error {
	if s.tower == nil {
		return ErrRecommendationAction
	}
	if _, err := s.tower.GetTrip(ctx, shared.TenantID(tenant), tripID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRecommendationNotFound
		}
		return err
	}
	return nil
}

func (s *RecommendationService) loadPlannedArrivals(ctx context.Context, tenant string) map[string]time.Time {
	out := map[string]time.Time{}
	if s.db == nil {
		return out
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, COALESCE(substr(CAST(arrival_time AS TEXT), 1, 19), '')
		FROM trips
		WHERE tenant_id = $1 AND arrival_time IS NOT NULL
		  AND status IN ('assigned','scheduled','started','reached_pickup','in_transit','delivered')`, tenant)
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, at string
		if err := rows.Scan(&id, &at); err != nil {
			continue
		}
		if t := parseTimeFlex(at); t != nil {
			out[id] = *t
		}
	}
	return out
}

func (s *RecommendationService) loadFleet(ctx context.Context, tenant string, trips []domain.ControlTowerTrip) ([]DriverCandidate, []VehicleCandidate, map[string]bool) {
	assigned := map[string]bool{}
	for _, t := range trips {
		if t.Vehicle.ID != "" && isActiveTripStatus(t.Status) {
			assigned[t.Vehicle.ID] = true
		}
	}
	if s.db == nil {
		return nil, nil, assigned
	}

	var drivers []DriverCandidate
	dRows, err := s.db.QueryContext(ctx, `
		SELECT d.id, COALESCE(d.first_name,''), COALESCE(d.last_name,''), COALESCE(d.phone,''),
		       p.latitude, p.longitude
		FROM drivers d
		LEFT JOIN driver_preferred_vehicles dpv ON dpv.driver_id = d.id AND dpv.unassigned_at IS NULL
		LEFT JOIN vehicle_latest_position p ON p.vehicle_id = dpv.vehicle_id
		WHERE d.status = 'available' AND d.tenant_id = $1
		ORDER BY d.id`, tenant)
	if err == nil {
		defer func() { _ = dRows.Close() }()
		seen := map[string]bool{}
		for dRows.Next() {
			var d DriverCandidate
			var first, last string
			var lat, lng sql.NullFloat64
			if err := dRows.Scan(&d.ID, &first, &last, &d.Phone, &lat, &lng); err != nil {
				continue
			}
			if seen[d.ID] {
				continue
			}
			seen[d.ID] = true
			d.Name = strings.TrimSpace(first + " " + last)
			if lat.Valid && lng.Valid {
				la, ln := lat.Float64, lng.Float64
				d.Latitude, d.Longitude = &la, &ln
			}
			drivers = append(drivers, d)
		}
	}

	var vehicles []VehicleCandidate
	vRows, err := s.db.QueryContext(ctx, `
		SELECT v.id, COALESCE(v.registration_number, v.vehicle_number, ''), p.latitude, p.longitude
		FROM vehicles v
		LEFT JOIN vehicle_latest_position p ON p.vehicle_id = v.id
		WHERE v.status = 'available' AND v.tenant_id = $1
		ORDER BY v.id`, tenant)
	if err == nil {
		defer func() { _ = vRows.Close() }()
		for vRows.Next() {
			var v VehicleCandidate
			var lat, lng sql.NullFloat64
			if err := vRows.Scan(&v.ID, &v.Number, &lat, &lng); err != nil {
				continue
			}
			if lat.Valid && lng.Valid {
				la, ln := lat.Float64, lng.Float64
				v.Latitude, v.Longitude = &la, &ln
			}
			vehicles = append(vehicles, v)
		}
	}
	return drivers, vehicles, assigned
}

// enrich asks the LLM for a short rationale + one proposed tool call per top
// recommendation. Every failure leaves the deterministic item untouched.
func (s *RecommendationService) enrich(ctx context.Context, recs []Recommendation) {
	if s.narrator == nil {
		return
	}
	for i := range recs {
		if i >= aiNarrationLimit {
			return
		}
		reply, err := s.narrator.Complete(ctx, narrationPrompt(recs[i]))
		if err != nil {
			continue
		}
		insight, ok := parseAIInsight(reply, recs[i])
		if !ok {
			continue
		}
		insight.Model = s.model
		recs[i].AI = &insight
	}
}

func narrationPrompt(rec Recommendation) string {
	var actions []string
	for _, a := range rec.Actions {
		if a.Applies {
			actions = append(actions, a.Type)
		}
	}
	return fmt.Sprintf(`You assist a fleet control tower. Given ONE ranked exception, reply with STRICT JSON only:
{"rationale":"<= 2 sentences explaining the priority and next step","action":{"tool":"assign_driver|assign_vehicle","args":{"trip_id":"...","driver_id":"...","vehicle_id":"..."}}}
Omit "action" when no tool applies. Never invent ids.
Exception: kind=%s impact=%d title=%q reason=%q trip_id=%q driver_id=%q vehicle_id=%q applicable_actions=%v`,
		rec.Kind, rec.Impact, rec.Title, rec.Reason, rec.TripID, rec.DriverID, rec.VehicleID, actions)
}

type aiReply struct {
	Rationale string `json:"rationale"`
	Action    *struct {
		Tool string            `json:"tool"`
		Args map[string]string `json:"args"`
	} `json:"action"`
}

// parseAIInsight validates the model output: bad JSON, an empty rationale, an
// unknown tool or a mismatched trip id all fail closed to nil.
func parseAIInsight(reply string, rec Recommendation) (AIInsight, bool) {
	raw := strings.TrimSpace(reply)
	if i := strings.Index(raw, "{"); i >= 0 {
		if j := strings.LastIndex(raw, "}"); j > i {
			raw = raw[i : j+1]
		}
	}
	var r aiReply
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return AIInsight{}, false
	}
	r.Rationale = strings.TrimSpace(r.Rationale)
	if r.Rationale == "" {
		return AIInsight{}, false
	}
	if len(r.Rationale) > 500 {
		r.Rationale = r.Rationale[:500]
	}
	ins := AIInsight{Rationale: r.Rationale}
	if r.Action != nil {
		if !allowedAITools(r.Action.Tool) || r.Action.Args == nil {
			return AIInsight{}, false
		}
		// The proposal must target the exception it explains.
		if rec.TripID == "" || r.Action.Args["trip_id"] != rec.TripID {
			return AIInsight{}, false
		}
		args := map[string]string{}
		for k, v := range r.Action.Args {
			args[k] = v
		}
		ins.Tool = r.Action.Tool
		ins.Args = args
	}
	return ins, true
}

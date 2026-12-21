package pnl

// AI-drafted P&L reports.
//
// The deterministic rollup data is always produced and persisted with a
// canonical SHA-256 snapshot hash. The LLM is a best-effort narrator: when it
// is unconfigured, errors or returns empty text the report is still saved, but
// ai_available stays false and narrative stays empty (never fabricated). Every
// report starts in pending_approval; only a human with pnl:write can move it
// to approved (final) or rejected, using the same atomic
// pending -> decided claim as the agent approval queue.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/shared"
)

// Errors shared with the HTTP layer.
var (
	ErrAIReportNotFound   = errors.New("ai report not found")
	ErrAIReportNotPending = errors.New("ai report is not pending approval")
	ErrAIReportInvalid    = errors.New("invalid ai report input")
)

// AI report lifecycle.
const (
	AIReportPending  = "pending_approval"
	AIReportApproved = "approved"
	AIReportRejected = "rejected"
)

// Completer is the seam over the agent LLM client: it takes a system and a
// user prompt and returns the model text. cmd/server adapts agent.Client to
// it, so this package stays free of the agent runtime.
type Completer interface {
	Complete(ctx context.Context, systemPrompt, userPrompt string) (string, error)
}

// CompleterFunc adapts a function to Completer (test fakes, adapters).
type CompleterFunc func(ctx context.Context, systemPrompt, userPrompt string) (string, error)

func (f CompleterFunc) Complete(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	return f(ctx, systemPrompt, userPrompt)
}

// ReportData is the deterministic payload an AI report is written from. It
// has no timestamp field: the same range and data always hash the same.
type ReportData struct {
	From      string         `json:"from"`
	To        string         `json:"to"`
	Dimension string         `json:"dimension"`
	RouteID   string         `json:"route_id,omitempty"`
	VehicleID string         `json:"vehicle_id,omitempty"`
	Totals    DimensionPnL   `json:"totals"`
	Routes    []DimensionPnL `json:"routes,omitempty"`
	Vehicles  []DimensionPnL `json:"vehicles,omitempty"`
}

// ReportData gathers the deterministic rollup view used by AI reports.
func (s *RollupService) ReportData(ctx context.Context, tenantID string, from, to time.Time,
	dimension Dimension, routeID, vehicleID string) (ReportData, error) {
	data := ReportData{From: dateString(from), To: dateString(to), Dimension: string(dimension),
		RouteID: routeID, VehicleID: vehicleID}
	routes, err := s.Totals(ctx, tenantID, DimensionRoute, from, to)
	if err != nil {
		return data, err
	}
	vehicles, err := s.Totals(ctx, tenantID, DimensionVehicle, from, to)
	if err != nil {
		return data, err
	}
	data.Totals, err = s.Summary(ctx, tenantID, from, to)
	if err != nil {
		return data, err
	}
	if dimension == DimensionAll || dimension == DimensionRoute {
		for _, d := range routes {
			if routeID == "" || d.DimensionID == routeID {
				data.Routes = append(data.Routes, d)
			}
		}
	}
	if dimension == DimensionAll || dimension == DimensionVehicle {
		for _, d := range vehicles {
			if vehicleID == "" || d.DimensionID == vehicleID {
				data.Vehicles = append(data.Vehicles, d)
			}
		}
	}
	return data, nil
}

// SnapshotHash is the canonical SHA-256 of the report data (hex).
func SnapshotHash(data ReportData) (string, []byte, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), raw, nil
}

// AIReport is a persisted report draft or decision.
type AIReport struct {
	ID                   string            `json:"id"`
	TenantID             string            `json:"tenant_id,omitempty"`
	Title                string            `json:"title"`
	Dimension            string            `json:"dimension"`
	From                 string            `json:"from"`
	To                   string            `json:"to"`
	Filters              map[string]string `json:"filters"`
	SnapshotHash         string            `json:"snapshot_hash"`
	Snapshot             json.RawMessage   `json:"snapshot,omitempty"`
	Model                string            `json:"model"`
	AIAvailable          bool              `json:"ai_available"`
	AISummaryUnavailable bool              `json:"ai_summary_unavailable"`
	Narrative            string            `json:"narrative"`
	Status               string            `json:"status"`
	RequestedBy          string            `json:"requested_by"`
	ApprovedBy           string            `json:"approved_by"`
	ApprovedAt           string            `json:"approved_at,omitempty"`
	RejectedReason       string            `json:"rejected_reason,omitempty"`
	CreatedAt            string            `json:"created_at"`
}

// GenerateReportInput is the request to draft a report.
type GenerateReportInput struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Dimension string `json:"dimension"`
	RouteID   string `json:"route_id"`
	VehicleID string `json:"vehicle_id"`
	Title     string `json:"title"`
}

// normalized parses and validates the input, defaulting to the last 30 days.
func (in GenerateReportInput) normalized(now time.Time) (time.Time, time.Time, Dimension, error) {
	fromStr, toStr := in.From, in.To
	if toStr == "" {
		toStr = now.Format("2006-01-02")
	}
	if fromStr == "" {
		fromStr = now.AddDate(0, 0, -30).Format("2006-01-02")
	}
	from, err := time.Parse("2006-01-02", fromStr)
	if err != nil {
		return time.Time{}, time.Time{}, "", fmt.Errorf("%w: from must be YYYY-MM-DD", ErrAIReportInvalid)
	}
	to, err := time.Parse("2006-01-02", toStr)
	if err != nil {
		return time.Time{}, time.Time{}, "", fmt.Errorf("%w: to must be YYYY-MM-DD", ErrAIReportInvalid)
	}
	if to.Before(from) {
		return time.Time{}, time.Time{}, "", fmt.Errorf("%w: to must be >= from", ErrAIReportInvalid)
	}
	dim := Dimension(strings.ToLower(strings.TrimSpace(in.Dimension)))
	if dim == "" {
		dim = DimensionAll
	}
	if dim != DimensionAll && dim != DimensionRoute && dim != DimensionVehicle {
		return time.Time{}, time.Time{}, "", fmt.Errorf("%w: dimension must be all, route or vehicle", ErrAIReportInvalid)
	}
	return from, to, dim, nil
}

// AIService drafts and stores AI P&L reports.
type AIService struct {
	db        *sql.DB
	rollups   *RollupService
	completer Completer
	model     string
}

// NewAIService wires the report store to the rollup read model. Without a
// completer it still generates deterministic reports, flagged unavailable.
func NewAIService(db *sql.DB, rollups *RollupService) *AIService {
	if rollups == nil {
		rollups = NewRollupService(db)
	}
	return &AIService{db: db, rollups: rollups}
}

// SetCompleter installs the LLM client (nil keeps the fail-closed path).
func (s *AIService) SetCompleter(c Completer, model string) {
	s.completer = c
	s.model = model
}

// AIAvailable reports whether a model client is configured.
func (s *AIService) AIAvailable() bool { return s != nil && s.completer != nil }

// Generate builds the deterministic report, optionally asks the model for a
// narrative, and persists the result as pending approval. An LLM failure is
// recorded as ai_available=false; it never blocks the report and never
// produces placeholder text.
func (s *AIService) Generate(ctx context.Context, tenantID string, in GenerateReportInput, requestedBy string) (*AIReport, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("ai report database is unavailable")
	}
	tid, err := shared.RequireTenantOr(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	tenantID = string(tid)
	from, to, dim, err := in.normalized(time.Now())
	if err != nil {
		return nil, err
	}
	data, err := s.rollups.ReportData(ctx, tenantID, from, to, dim, in.RouteID, in.VehicleID)
	if err != nil {
		return nil, err
	}
	hash, raw, err := SnapshotHash(data)
	if err != nil {
		return nil, err
	}

	narrative, aiAvailable := "", false
	if s.completer != nil {
		text, cerr := s.completer.Complete(ctx, aiReportSystemPrompt, buildAIReportPrompt(data))
		if cerr == nil && strings.TrimSpace(text) != "" {
			narrative = strings.TrimSpace(text)
			aiAvailable = true
		}
	}

	filters, _ := json.Marshal(map[string]string{"route_id": in.RouteID, "vehicle_id": in.VehicleID})
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = fmt.Sprintf("P&L %s to %s", data.From, data.To)
		if dim != DimensionAll {
			title += " · " + string(dim)
		}
	}
	id := uuid.NewString()
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO pnl_ai_reports
		  (id, tenant_id, title, dimension, from_date, to_date, filters_json, snapshot_json,
		   snapshot_hash, model, ai_available, narrative, status, requested_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		id, tenantID, title, string(dim), data.From, data.To, string(filters), string(raw),
		hash, s.model, boolInt(aiAvailable), narrative, AIReportPending, requestedBy)
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, tenantID, id)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

const aiReportColumns = `id, tenant_id, title, dimension, from_date, to_date, filters_json,
	snapshot_json, snapshot_hash, model, ai_available, narrative, status, requested_by,
	approved_by, approved_at, rejected_reason, created_at`

// Get returns one report, tenant-scoped. Another tenant's id is ErrAIReportNotFound.
func (s *AIService) Get(ctx context.Context, tenantID, id string) (*AIReport, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("ai report database is unavailable")
	}
	tid, err := shared.RequireTenantOr(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	row := s.db.QueryRowContext(ctx, `SELECT `+aiReportColumns+` FROM pnl_ai_reports WHERE id = $1 AND tenant_id = $2`,
		id, string(tid))
	rep, err := scanAIReport(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAIReportNotFound
	}
	if err != nil {
		return nil, err
	}
	return &rep, nil
}

// List returns the tenant's reports, newest first, optionally by status.
func (s *AIService) List(ctx context.Context, tenantID, status string, limit, offset int) ([]AIReport, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("ai report database is unavailable")
	}
	tid, err := shared.RequireTenantOr(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	q := `SELECT ` + aiReportColumns + ` FROM pnl_ai_reports WHERE tenant_id = $1`
	args := []any{string(tid)}
	if status != "" {
		q += ` AND status = $2`
		args = append(args, status)
	}
	q += fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT %d OFFSET %d`, limit, offset)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []AIReport{}
	for rows.Next() {
		rep, err := scanAIReport(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rep)
	}
	return out, rows.Err()
}

// Approve atomically claims a pending report and marks it final (approved).
// It only decides the caller tenant's report; anything else is not found.
func (s *AIService) Approve(ctx context.Context, tenantID, id, admin string) (*AIReport, error) {
	return s.decide(ctx, tenantID, id, admin, AIReportApproved, "")
}

// Reject declines a pending report with a mandatory reason.
func (s *AIService) Reject(ctx context.Context, tenantID, id, admin, reason string) (*AIReport, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, fmt.Errorf("%w: rejection reason is required", ErrAIReportInvalid)
	}
	return s.decide(ctx, tenantID, id, admin, AIReportRejected, reason)
}

func (s *AIService) decide(ctx context.Context, tenantID, id, admin, status, reason string) (*AIReport, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("ai report database is unavailable")
	}
	tid, err := shared.RequireTenantOr(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	args := []any{status, admin, reason, id, string(tid)}
	approvedAt := any(nil)
	if status == AIReportApproved {
		approvedAt = time.Now().UTC().Format(time.RFC3339)
		args[2] = ""
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE pnl_ai_reports
		SET status = $1, approved_by = $2, rejected_reason = $3,
		    approved_at = COALESCE($6, approved_at), updated_at = CURRENT_TIMESTAMP
		WHERE id = $4 AND tenant_id = $5 AND status = '`+AIReportPending+`'`,
		append(args, approvedAt)...)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Distinguish "not yours / missing" (404) from "already decided" (409).
		if _, err := s.Get(ctx, tenantID, id); err != nil {
			return nil, err
		}
		return nil, ErrAIReportNotPending
	}
	return s.Get(ctx, tenantID, id)
}

func scanAIReport(row interface{ Scan(...any) error }) (AIReport, error) {
	var rep AIReport
	var filters string
	var snapshot []byte
	var aiAvailable int
	var approvedAt sql.NullString
	if err := row.Scan(&rep.ID, &rep.TenantID, &rep.Title, &rep.Dimension, &rep.From, &rep.To,
		&filters, &snapshot, &rep.SnapshotHash, &rep.Model, &aiAvailable, &rep.Narrative,
		&rep.Status, &rep.RequestedBy, &rep.ApprovedBy, &approvedAt, &rep.RejectedReason,
		&rep.CreatedAt); err != nil {
		return rep, err
	}
	rep.AIAvailable = aiAvailable == 1
	rep.AISummaryUnavailable = !rep.AIAvailable
	if approvedAt.Valid {
		rep.ApprovedAt = approvedAt.String
	}
	rep.Snapshot = json.RawMessage(snapshot)
	rep.Filters = map[string]string{}
	_ = json.Unmarshal([]byte(filters), &rep.Filters)
	return rep, nil
}

const aiReportSystemPrompt = `You are a fleet finance analyst writing a short P&L brief for a transport operator.
Use ONLY the numbers in the supplied data. Never invent figures, routes or vehicles.
Be direct about losses and thin margins. Write 3-5 short paragraphs of plain text, no markdown tables.`

func buildAIReportPrompt(data ReportData) string {
	raw, _ := json.MarshalIndent(data, "", "  ")
	return `Summarize this route/vehicle P&L for ` + data.From + ` to ` + data.To + `.
Call out the fleet totals, the best and worst margin routes/vehicles, and any negative margins.
Data:
` + string(raw)
}

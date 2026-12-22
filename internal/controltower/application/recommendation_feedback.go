package application

// Recommendation feedback persistence: which recommendation was applied,
// dismissed or queued for approval, by whom and when. This is the tuning data
// for future ranking (and the audit trail of AI proposals).

import (
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"
)

// Feedback statuses.
const (
	FeedbackApplied   = "applied"
	FeedbackDismissed = "dismissed"
	FeedbackQueued    = "queued"
)

// RecommendationFeedback is one persisted operator decision.
type RecommendationFeedback struct {
	ID               string    `json:"id"`
	TenantID         string    `json:"tenant_id"`
	RecommendationID string    `json:"recommendation_id"`
	Kind             string    `json:"kind"`
	Status           string    `json:"status"`
	ActionType       string    `json:"action_type"`
	EntityType       string    `json:"entity_type"`
	EntityID         string    `json:"entity_id"`
	AIAssisted       bool      `json:"ai_assisted"`
	Model            string    `json:"model"`
	Reason           string    `json:"reason"`
	ActedBy          string    `json:"acted_by"`
	ActedByName      string    `json:"acted_by_name"`
	ApprovalActionID string    `json:"approval_action_id,omitempty"`
	ActedAt          time.Time `json:"acted_at"`
}

// FeedbackStore reads and writes controltower_recommendation_feedback.
type FeedbackStore struct {
	db *sql.DB
}

// NewFeedbackStore wires the store. A nil db makes every call a no-op/empty.
func NewFeedbackStore(db *sql.DB) *FeedbackStore { return &FeedbackStore{db: db} }

// Record inserts one feedback row. The id and timestamp are filled when empty.
func (s *FeedbackStore) Record(ctx context.Context, fb *RecommendationFeedback) error {
	if s == nil || s.db == nil || fb == nil {
		return nil
	}
	if fb.ID == "" {
		fb.ID = uuid.NewString()
	}
	if fb.ActedAt.IsZero() {
		fb.ActedAt = time.Now().UTC()
	}
	ai := 0
	if fb.AIAssisted {
		ai = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO controltower_recommendation_feedback (
			id, tenant_id, recommendation_id, kind, status, action_type,
			entity_type, entity_id, ai_assisted, model, reason,
			acted_by, acted_by_name, approval_action_id, acted_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		fb.ID, fb.TenantID, fb.RecommendationID, fb.Kind, fb.Status, fb.ActionType,
		fb.EntityType, fb.EntityID, ai, fb.Model, fb.Reason,
		fb.ActedBy, fb.ActedByName, fb.ApprovalActionID, fb.ActedAt)
	return err
}

// List returns the tenant's latest feedback rows (newest first). The tenant
// filter is mandatory: a blank tenant returns nothing.
func (s *FeedbackStore) List(ctx context.Context, tenantID string, limit int) ([]RecommendationFeedback, error) {
	if s == nil || s.db == nil || tenantID == "" {
		return []RecommendationFeedback{}, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, tenant_id, recommendation_id, kind, status, action_type,
		       entity_type, entity_id, ai_assisted, model, reason,
		       acted_by, acted_by_name, approval_action_id, acted_at
		FROM controltower_recommendation_feedback
		WHERE tenant_id = $1
		ORDER BY acted_at DESC, id DESC
		LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := []RecommendationFeedback{}
	for rows.Next() {
		var fb RecommendationFeedback
		var ai int
		if err := rows.Scan(
			&fb.ID, &fb.TenantID, &fb.RecommendationID, &fb.Kind, &fb.Status,
			&fb.ActionType, &fb.EntityType, &fb.EntityID, &ai, &fb.Model,
			&fb.Reason, &fb.ActedBy, &fb.ActedByName, &fb.ApprovalActionID,
			&fb.ActedAt,
		); err != nil {
			return nil, err
		}
		fb.AIAssisted = ai == 1
		out = append(out, fb)
	}
	return out, rows.Err()
}

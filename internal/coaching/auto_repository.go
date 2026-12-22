package coaching

import (
	"context"
	"time"
)

// ListUnprocessedRiskEvents returns the tenant's recent video/behaviour events
// that no coaching assignment references yet. The NOT EXISTS on
// trigger_event_id is the idempotency gate: a repeated scan returns nothing.
func (r *SQLRepository) ListUnprocessedRiskEvents(ctx context.Context, tenantID string, since, until time.Time, limit int) ([]RiskEvent, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT e.id, e.tenant_id, e.driver_id, e.event_source, e.event_type, e.occurred_at
		FROM (
			SELECT id, tenant_id, driver_id, 'VIDEO' AS event_source, event_type, event_time AS occurred_at
			FROM video_safety_events
			WHERE tenant_id = $1 AND driver_id IS NOT NULL
			  AND event_time >= $2 AND event_time < $3
			UNION ALL
			SELECT be.id, d.tenant_id, be.driver_id, 'BEHAVIOUR', be.event_type, be.occurred_at
			FROM driver_behaviour_events be
			JOIN drivers d ON d.id = be.driver_id
			WHERE d.tenant_id = $1 AND be.occurred_at >= $2 AND be.occurred_at < $3
		) e
		WHERE NOT EXISTS (
			SELECT 1 FROM coaching_assignments a
			WHERE a.tenant_id = e.tenant_id AND a.trigger_event_id = e.id)
		ORDER BY e.occurred_at ASC LIMIT $4`,
		tenantID, dbTimestamp(since), dbTimestamp(until), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []RiskEvent
	for rows.Next() {
		var e RiskEvent
		if err := rows.Scan(&e.ID, &e.TenantID, &e.DriverID, &e.Source, &e.EventType, &e.OccurredAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ListModulesForRiskEvent resolves the modules mapped to one event type.
func (r *SQLRepository) ListModulesForRiskEvent(ctx context.Context, tenantID, source, eventType string) ([]ModuleRiskEvent, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tenant_id, module_id, event_source, event_type
		FROM coaching_module_risk_events
		WHERE tenant_id = $1 AND event_source = $2 AND event_type = $3
		ORDER BY module_id`, tenantID, source, eventType)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ModuleRiskEvent
	for rows.Next() {
		var e ModuleRiskEvent
		if err := rows.Scan(&e.ID, &e.TenantID, &e.ModuleID, &e.EventSource, &e.EventType); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// CountRecentAutoAssignments counts trigger-created assignments in the weekly
// throttle window. Manual assignments do not consume the cap.
func (r *SQLRepository) CountRecentAutoAssignments(ctx context.Context, tenantID, driverID string, since time.Time) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM coaching_assignments
		WHERE tenant_id = $1 AND driver_id = $2 AND created_at >= $3
		  AND source IN ('RISK_EVENT', 'AUTO')`,
		tenantID, driverID, dbTimestamp(since)).Scan(&n)
	return n, err
}

// CountEventTypeAssignmentsSince counts assignments already triggered by an
// event of the same type, for the per-event-type cooldown.
func (r *SQLRepository) CountEventTypeAssignmentsSince(ctx context.Context, tenantID, driverID, source, eventType string, since time.Time) (int, error) {
	var query string
	switch source {
	case RiskSourceVideo:
		query = `
		SELECT COUNT(*) FROM coaching_assignments a
		WHERE a.tenant_id = $1 AND a.driver_id = $2 AND a.created_at >= $3
		  AND a.trigger_event_id IN (SELECT id FROM video_safety_events WHERE event_type = $4)`
	case RiskSourceBehaviour:
		query = `
		SELECT COUNT(*) FROM coaching_assignments a
		WHERE a.tenant_id = $1 AND a.driver_id = $2 AND a.created_at >= $3
		  AND a.trigger_event_id IN (SELECT id FROM driver_behaviour_events WHERE UPPER(event_type) = $4)`
	default:
		return 0, nil
	}
	var n int
	err := r.db.QueryRowContext(ctx, query,
		tenantID, driverID, dbTimestamp(since), eventType).Scan(&n)
	return n, err
}

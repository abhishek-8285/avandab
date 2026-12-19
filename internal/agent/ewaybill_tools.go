package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"transport-app/internal/ewaybill"
	"transport-app/internal/shared"
)

// extendEWayBillTool requests an e-way bill extension for a trip.
//
// The tool reports genuine lookup/provider failures as errors instead of
// rendering them as a successful "no e-way bill found" answer (the bug was
// that any DB failure looked like a clean empty result to the model).
func extendEWayBillTool(env *ToolEnv) *RegisteredTool {
	return &RegisteredTool{
		Name:        "extend_ewaybill",
		Description: "Request e-way bill extension for a trip. Requires trip id. Subject to geofence evidence gate.",
		Resource:    "trips",
		Action:      "update",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"trip_id": map[string]any{"type": "string", "description": "required trip id to extend eway bill for"},
			},
			"required": []string{"trip_id"},
		},
		Handler: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				TripID string `json:"trip_id"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", err
			}
			if in.TripID == "" {
				return "", fmt.Errorf("trip_id is required")
			}
			svc := env.EWayBill
			if svc == nil {
				return "eway bill service not available", nil
			}
			rec, err := svc.GetByTripForTenant(ctx, in.TripID, string(shared.TenantIDFromContext(ctx)))
			if err != nil {
				if errors.Is(err, ewaybill.ErrEWBNotFound) {
					return fmt.Sprintf("no eway bill found for trip %s", in.TripID), nil
				}
				return "", fmt.Errorf("look up eway bill for trip %s: %w", in.TripID, err)
			}
			if rec.Status != "active" {
				return fmt.Sprintf("eway bill %s is not active (status: %s)", rec.EwbNumber, rec.Status), nil
			}
			updated, err := svc.Extend(ctx, rec.EwbNumber, ewaybill.ExtendRequest{
				EwbNumber: rec.EwbNumber,
				Reason:    "extended via ops assistant",
			})
			if err != nil {
				return "", fmt.Errorf("extend eway bill %s: %w", rec.EwbNumber, err)
			}
			return fmt.Sprintf("extended ewb %s until %s", updated.EwbNumber, updated.ValidUntil.Format(time.RFC3339)), nil
		},
	}
}

package application

// AI-assisted decisioning for the Control Tower cockpit. The engine in this
// file is deterministic and works with no LLM: it ranks the open exceptions
// visible in the cockpit projection (delayed trips, stuck dispatches, SLA
// breaches, unacked critical alerts, idle vehicles) by operational impact and
// attaches the actions an operator can take. LLM narration lives in
// recommendation_service.go and may only add a rationale plus a proposed tool
// call - it never executes anything.

import (
	"fmt"
	"math"
	"sort"
	"time"

	alertsdomain "transport-app/internal/alerts/domain"
	"transport-app/internal/controltower/domain"
)

// Recommendation kinds.
const (
	RecKindSOS           = "sos"
	RecKindCriticalAlert = "critical_alert"
	RecKindSLABreach     = "sla_breach"
	RecKindDelayedTrip   = "delayed_trip"
	RecKindStuckDispatch = "stuck_dispatch"
	RecKindIdleVehicle   = "idle_vehicle"
)

// Action types a recommendation can offer. Only the first four are applied by
// the service; escalate/call_driver are advisory (a human follows up).
const (
	ActionAssignDriver  = "assign_driver"
	ActionAssignVehicle = "assign_vehicle"
	ActionAckAlert      = "ack_alert"
	ActionSnoozeAlert   = "snooze_alert"
	ActionEscalate      = "escalate"
	ActionCallDriver    = "call_driver"
)

// Impact weights. A recommendation's impact is its base plus a bounded
// urgency bonus, capped at 100, so ranking is stable and explainable.
const (
	impactSOS         = 100
	impactAlertRank1  = 95
	impactAlertRank2  = 85
	impactAlertOther  = 70
	impactSLABreach   = 88
	impactDelayed     = 60
	impactStuck       = 55
	impactNoDriver    = 70
	impactNoVehicle   = 65
	impactIdleVehicle = 20
)

// RecommendationAction is one button/step offered for a recommendation.
type RecommendationAction struct {
	Type    string            `json:"type"`
	Label   string            `json:"label"`
	Applies bool              `json:"applies"`        // service can apply it directly
	Tool    string            `json:"tool,omitempty"` // approval-gated tool for AI proposals
	Args    map[string]string `json:"args,omitempty"` // apply/proposal arguments
}

// AIInsight is the optional LLM layer on top of a deterministic recommendation.
// Tool/Args are a PROPOSAL only: they are queued through the approval gate,
// never executed by the model.
type AIInsight struct {
	Rationale string            `json:"rationale"`
	Tool      string            `json:"tool,omitempty"`
	Args      map[string]string `json:"args,omitempty"`
	Model     string            `json:"model,omitempty"`
}

// Recommendation is one ranked cockpit exception with its suggested actions.
type Recommendation struct {
	ID         string                 `json:"id"`
	Kind       string                 `json:"kind"`
	Impact     int                    `json:"impact"`
	Severity   string                 `json:"severity"`
	Title      string                 `json:"title"`
	Reason     string                 `json:"reason"`
	EntityType string                 `json:"entity_type"`
	EntityID   string                 `json:"entity_id"`
	TripID     string                 `json:"trip_id,omitempty"`
	AlertID    string                 `json:"alert_id,omitempty"`
	VehicleID  string                 `json:"vehicle_id,omitempty"`
	DriverID   string                 `json:"driver_id,omitempty"`
	Actions    []RecommendationAction `json:"actions"`
	AI         *AIInsight             `json:"ai,omitempty"`
}

// DriverCandidate is an available driver with an optional last position.
type DriverCandidate struct {
	ID        string
	Name      string
	Phone     string
	Latitude  *float64
	Longitude *float64
}

// VehicleCandidate is an available vehicle with an optional last position.
type VehicleCandidate struct {
	ID        string
	Number    string
	Latitude  *float64
	Longitude *float64
}

// RecommendationSnapshot is everything the deterministic engine looks at.
type RecommendationSnapshot struct {
	Now                time.Time
	Trips              []domain.ControlTowerTrip
	PlannedArrivals    map[string]time.Time
	Alerts             []alertsdomain.Alert
	AvailableDrivers   []DriverCandidate
	AvailableVehicles  []VehicleCandidate
	AssignedVehicleIDs map[string]bool
}

// BuildRecommendations ranks cockpit exceptions deterministically. The same
// snapshot always produces the same list (no clocks, maps or LLMs inside the
// scoring beyond the ordered sort keys).
func BuildRecommendations(snap RecommendationSnapshot) []Recommendation {
	now := snap.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var out []Recommendation

	assigned := snap.AssignedVehicleIDs
	if assigned == nil {
		assigned = map[string]bool{}
	}

	for _, trip := range snap.Trips {
		active := isActiveTripStatus(trip.Status)
		refLat, refLng := tripReferencePoint(trip)

		if trip.Safety.HasActiveSOS {
			rec := Recommendation{
				ID:         "sos:" + trip.TripID,
				Kind:       RecKindSOS,
				Impact:     impactSOS,
				Title:      "SOS active on trip " + displayTrip(trip),
				Reason:     "Driver pressed the emergency SOS; the trip needs an immediate human response.",
				EntityType: "trip",
				EntityID:   trip.TripID,
				TripID:     trip.TripID,
				VehicleID:  trip.Vehicle.ID,
				DriverID:   trip.Driver.ID,
			}
			if trip.Driver.Phone != "" {
				rec.Actions = append(rec.Actions, callDriverAction(trip))
			}
			rec.Actions = append(rec.Actions, RecommendationAction{Type: ActionEscalate, Label: "Escalate to ops lead"})
			out = append(out, rec)
		}

		if !active {
			continue
		}

		if planned, ok := snap.PlannedArrivals[trip.TripID]; ok && !planned.IsZero() && now.After(planned) {
			overdueMin := now.Sub(planned).Minutes()
			impact := overdueImpact(impactSLABreach, overdueMin, 10, 12)
			rec := Recommendation{
				ID:         "sla_breach:" + trip.TripID,
				Kind:       RecKindSLABreach,
				Impact:     impact,
				Title:      "SLA breach: trip " + displayTrip(trip),
				Reason:     fmt.Sprintf("Scheduled arrival passed %s ago and the trip is still %s.", humanDuration(now.Sub(planned)), trip.Status),
				EntityType: "trip",
				EntityID:   trip.TripID,
				TripID:     trip.TripID,
				VehicleID:  trip.Vehicle.ID,
				DriverID:   trip.Driver.ID,
			}
			rec.Actions = append(rec.Actions, callDriverAction(trip))
			if v, km, ok := nearestVehicle(snap.AvailableVehicles, refLat, refLng, trip.Vehicle.ID); ok {
				rec.Actions = append(rec.Actions, assignVehicleAction(trip.TripID, v.ID, fmt.Sprintf("Reassign vehicle to %s (%s)", v.Number, kmLabel(km))))
			}
			rec.Actions = append(rec.Actions, RecommendationAction{Type: ActionEscalate, Label: "Escalate SLA breach"})
			out = append(out, rec)
		}

		if trip.Telemetry.EtaMax != nil && now.After(*trip.Telemetry.EtaMax) {
			overdueMin := now.Sub(*trip.Telemetry.EtaMax).Minutes()
			impact := overdueImpact(impactDelayed, overdueMin, 5, 25)
			if trip.SyncState.IsStale {
				impact = clampImpact(impact + 5)
			}
			rec := Recommendation{
				ID:         "delayed_trip:" + trip.TripID,
				Kind:       RecKindDelayedTrip,
				Impact:     impact,
				Title:      "Trip " + displayTrip(trip) + " running late",
				Reason:     fmt.Sprintf("ETA window closed %s ago; progress %d/%d stops.", humanDuration(now.Sub(*trip.Telemetry.EtaMax)), trip.Progression.CompletedStops, trip.Progression.TotalStops),
				EntityType: "trip",
				EntityID:   trip.TripID,
				TripID:     trip.TripID,
				VehicleID:  trip.Vehicle.ID,
				DriverID:   trip.Driver.ID,
			}
			rec.Actions = append(rec.Actions, callDriverAction(trip))
			if v, km, ok := nearestVehicle(snap.AvailableVehicles, refLat, refLng, trip.Vehicle.ID); ok {
				rec.Actions = append(rec.Actions, assignVehicleAction(trip.TripID, v.ID, fmt.Sprintf("Reassign vehicle to %s (%s)", v.Number, kmLabel(km))))
			}
			rec.Actions = append(rec.Actions, RecommendationAction{Type: ActionEscalate, Label: "Escalate delay"})
			out = append(out, rec)
		}

		// Stuck dispatch: missing crew/vehicle or lost telemetry while active.
		switch {
		case trip.Driver.ID == "":
			impact := impactNoDriver
			if trip.StartTime != nil && now.After(*trip.StartTime) {
				impact = overdueImpact(impact, now.Sub(*trip.StartTime).Minutes(), 5, 20)
			}
			rec := Recommendation{
				ID:         "stuck_dispatch:" + trip.TripID + ":no_driver",
				Kind:       RecKindStuckDispatch,
				Impact:     impact,
				Title:      "Trip " + displayTrip(trip) + " has no driver",
				Reason:     "Dispatch cannot move without a driver.",
				EntityType: "trip",
				EntityID:   trip.TripID,
				TripID:     trip.TripID,
				VehicleID:  trip.Vehicle.ID,
			}
			if d, km, ok := nearestDriver(snap.AvailableDrivers, refLat, refLng); ok {
				rec.Reason = fmt.Sprintf("No driver assigned; nearest available driver is %s (%s).", d.Name, kmLabel(km))
				rec.Actions = append(rec.Actions, RecommendationAction{
					Type: ActionAssignDriver, Label: "Assign " + d.Name, Applies: true,
					Args: map[string]string{"trip_id": trip.TripID, "driver_id": d.ID},
				})
			} else {
				rec.Reason = "No driver assigned and no driver is available."
			}
			rec.Actions = append(rec.Actions, RecommendationAction{Type: ActionEscalate, Label: "Escalate to ops lead"})
			out = append(out, rec)
		case trip.Vehicle.ID == "":
			impact := impactNoVehicle
			if trip.StartTime != nil && now.After(*trip.StartTime) {
				impact = overdueImpact(impact, now.Sub(*trip.StartTime).Minutes(), 5, 20)
			}
			rec := Recommendation{
				ID:         "stuck_dispatch:" + trip.TripID + ":no_vehicle",
				Kind:       RecKindStuckDispatch,
				Impact:     impact,
				Title:      "Trip " + displayTrip(trip) + " has no vehicle",
				Reason:     "Driver assigned but no vehicle, so the trip cannot start.",
				EntityType: "trip",
				EntityID:   trip.TripID,
				TripID:     trip.TripID,
				DriverID:   trip.Driver.ID,
			}
			if v, km, ok := nearestVehicle(snap.AvailableVehicles, refLat, refLng, ""); ok {
				rec.Reason = fmt.Sprintf("No vehicle assigned; nearest available vehicle is %s (%s).", v.Number, kmLabel(km))
				rec.Actions = append(rec.Actions, assignVehicleAction(trip.TripID, v.ID, "Assign "+v.Number))
			} else {
				rec.Reason = "No vehicle assigned and no vehicle is available."
			}
			rec.Actions = append(rec.Actions, RecommendationAction{Type: ActionEscalate, Label: "Escalate to ops lead"})
			out = append(out, rec)
		case trip.SyncState.IsStale || trip.Telemetry.MarkerStatus == "no_signal":
			staleMin := 10.0
			if trip.Telemetry.LastSeenAt != nil {
				staleMin = now.Sub(*trip.Telemetry.LastSeenAt).Minutes()
			}
			impact := overdueImpact(impactStuck, staleMin, 10, 20)
			rec := Recommendation{
				ID:         "stuck_dispatch:" + trip.TripID + ":no_signal",
				Kind:       RecKindStuckDispatch,
				Impact:     impact,
				Title:      "Telemetry lost for trip " + displayTrip(trip),
				Reason:     fmt.Sprintf("No GPS signal for %s while the trip is %s.", humanDuration(time.Duration(staleMin)*time.Minute), trip.Status),
				EntityType: "trip",
				EntityID:   trip.TripID,
				TripID:     trip.TripID,
				VehicleID:  trip.Vehicle.ID,
				DriverID:   trip.Driver.ID,
			}
			rec.Actions = append(rec.Actions, callDriverAction(trip))
			rec.Actions = append(rec.Actions, RecommendationAction{Type: ActionEscalate, Label: "Escalate to ops lead"})
			out = append(out, rec)
		case trip.StartTime != nil && now.Sub(*trip.StartTime) > 2*time.Hour && trip.Progression.ProgressPercent == 0:
			hours := now.Sub(*trip.StartTime).Hours()
			rec := Recommendation{
				ID:         "stuck_dispatch:" + trip.TripID + ":no_progress",
				Kind:       RecKindStuckDispatch,
				Impact:     overdueImpact(impactStuck, hours*60, 30, 20),
				Title:      "No stop progress on trip " + displayTrip(trip),
				Reason:     fmt.Sprintf("Trip started %.1fh ago with 0/%d stops completed.", hours, trip.Progression.TotalStops),
				EntityType: "trip",
				EntityID:   trip.TripID,
				TripID:     trip.TripID,
				VehicleID:  trip.Vehicle.ID,
				DriverID:   trip.Driver.ID,
			}
			rec.Actions = append(rec.Actions, callDriverAction(trip))
			rec.Actions = append(rec.Actions, RecommendationAction{Type: ActionEscalate, Label: "Escalate to ops lead"})
			out = append(out, rec)
		}
	}

	for _, a := range snap.Alerts {
		rank := a.SeverityRank
		if rank == 0 {
			rank = alertsdomain.SeverityToRank(a.Severity)
		}
		if rank > 2 && a.Severity != alertsdomain.SeverityCritical && a.Severity != alertsdomain.SeverityBlocker {
			continue
		}
		base := impactAlertOther
		switch rank {
		case alertsdomain.RankCritical:
			base = impactAlertRank1
		case alertsdomain.RankUrgent:
			base = impactAlertRank2
		}
		age := 0.0
		if !a.CreatedAt.IsZero() {
			age = now.Sub(a.CreatedAt).Hours()
			if age < 0 {
				age = 0
			}
		}
		impact := clampImpact(base + int(math.Min(age, 5)))
		title := a.Title
		if title == "" {
			title = "Critical alert"
		}
		msg := a.Message
		if msg == "" {
			msg = title
		}
		rec := Recommendation{
			ID:         "critical_alert:" + a.ID,
			Kind:       RecKindCriticalAlert,
			Impact:     impact,
			Title:      title,
			Reason:     fmt.Sprintf("Unacknowledged %s alert for %s: %s", a.Severity, humanDuration(time.Duration(age*float64(time.Hour))), msg),
			EntityType: "alert",
			EntityID:   a.ID,
			AlertID:    a.ID,
		}
		if a.EntityType != nil && *a.EntityType == "trip" && a.EntityID != nil {
			rec.TripID = *a.EntityID
		}
		rec.Actions = append(rec.Actions,
			RecommendationAction{Type: ActionAckAlert, Label: "Acknowledge", Applies: true, Args: map[string]string{"alert_id": a.ID}},
			RecommendationAction{Type: ActionSnoozeAlert, Label: "Snooze 30m", Applies: true, Args: map[string]string{"alert_id": a.ID, "snooze_minutes": "30"}},
			RecommendationAction{Type: ActionEscalate, Label: "Escalate alert"},
		)
		out = append(out, rec)
	}

	for _, v := range snap.AvailableVehicles {
		if assigned[v.ID] {
			continue
		}
		out = append(out, Recommendation{
			ID:         "idle_vehicle:" + v.ID,
			Kind:       RecKindIdleVehicle,
			Impact:     impactIdleVehicle,
			Title:      "Idle vehicle " + v.Number,
			Reason:     "Vehicle is available with no active dispatch; it can absorb a pending assignment.",
			EntityType: "vehicle",
			EntityID:   v.ID,
			VehicleID:  v.ID,
			Actions:    []RecommendationAction{},
		})
	}

	return RankRecommendations(out)
}

// ActionPermission maps an actionable recommendation action to the existing
// RBAC permission that guards it (reused by the JSON and web handlers).
func ActionPermission(action string) (resource, permission string) {
	switch action {
	case ActionAssignDriver, ActionAssignVehicle:
		return "trips", "assign"
	case ActionAckAlert, ActionSnoozeAlert:
		return "alerts", "update"
	default:
		return "", ""
	}
}

// RankRecommendations sorts by impact (desc), then kind and id so equal-impact
// items are stable across requests. It also normalizes impact/severity.
func RankRecommendations(recs []Recommendation) []Recommendation {
	out := make([]Recommendation, len(recs))
	copy(out, recs)
	for i := range out {
		out[i].Impact = clampImpact(out[i].Impact)
		out[i].Severity = ImpactSeverity(out[i].Impact)
		if out[i].Actions == nil {
			out[i].Actions = []RecommendationAction{}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Impact != out[j].Impact {
			return out[i].Impact > out[j].Impact
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// ImpactSeverity maps a 0-100 impact to the operator-facing severity band.
func ImpactSeverity(impact int) string {
	switch {
	case impact >= 85:
		return "critical"
	case impact >= 60:
		return "high"
	case impact >= 40:
		return "medium"
	default:
		return "low"
	}
}

func clampImpact(v int) int {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func overdueImpact(base int, minutes float64, perMinutes, cap int) int {
	if minutes < 0 {
		minutes = 0
	}
	add := int(minutes) / perMinutes
	if add > cap {
		add = cap
	}
	return clampImpact(base + add)
}

func isActiveTripStatus(status string) bool {
	switch status {
	case "assigned", "scheduled", "started", "reached_pickup", "in_transit", "delivered":
		return true
	}
	return false
}

func displayTrip(t domain.ControlTowerTrip) string {
	if t.TripNumber != "" {
		return t.TripNumber
	}
	return t.TripID
}

func callDriverAction(t domain.ControlTowerTrip) RecommendationAction {
	a := RecommendationAction{Type: ActionCallDriver, Label: "Call driver"}
	if t.Driver.Phone != "" {
		a.Label = "Call " + t.Driver.Phone
		a.Args = map[string]string{"phone": t.Driver.Phone}
	}
	if t.Driver.ID != "" {
		if a.Args == nil {
			a.Args = map[string]string{}
		}
		a.Args["driver_id"] = t.Driver.ID
	}
	return a
}

func assignVehicleAction(tripID, vehicleID, label string) RecommendationAction {
	return RecommendationAction{
		Type: ActionAssignVehicle, Label: label, Applies: true,
		Args: map[string]string{"trip_id": tripID, "vehicle_id": vehicleID},
	}
}

// tripReferencePoint prefers the next stop, then any stop, then live telemetry.
func tripReferencePoint(t domain.ControlTowerTrip) (*float64, *float64) {
	stop := t.CurrentStop
	if stop == nil && len(t.Stops) > 0 {
		for i := range t.Stops {
			if t.Stops[i].Status != "completed" && t.Stops[i].Status != "skipped" {
				stop = &t.Stops[i]
				break
			}
		}
	}
	if stop != nil && !(stop.Latitude == 0 && stop.Longitude == 0) {
		lat, lng := stop.Latitude, stop.Longitude
		return &lat, &lng
	}
	if t.Telemetry.Latitude != nil && t.Telemetry.Longitude != nil {
		return t.Telemetry.Latitude, t.Telemetry.Longitude
	}
	return nil, nil
}

// nearestDriver returns the closest available driver (stable by ID on equal
// distance) and its distance. Drivers without a position are still eligible,
// ranked after positioned ones by ID.
func nearestDriver(drivers []DriverCandidate, refLat, refLng *float64) (DriverCandidate, float64, bool) {
	if len(drivers) == 0 {
		return DriverCandidate{}, 0, false
	}
	sorted := make([]DriverCandidate, len(drivers))
	copy(sorted, drivers)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })

	best := sorted[0]
	bestKm := math.Inf(1)
	for _, d := range sorted {
		if refLat == nil || refLng == nil || d.Latitude == nil || d.Longitude == nil {
			continue
		}
		km := haversineKM(*refLat, *refLng, *d.Latitude, *d.Longitude)
		if km < bestKm {
			best, bestKm = d, km
		}
	}
	if math.IsInf(bestKm, 1) {
		return best, 0, true
	}
	return best, bestKm, true
}

// nearestVehicle returns the closest available vehicle excluding one id.
func nearestVehicle(vehicles []VehicleCandidate, refLat, refLng *float64, excludeID string) (VehicleCandidate, float64, bool) {
	var candidates []VehicleCandidate
	for _, v := range vehicles {
		if v.ID == excludeID {
			continue
		}
		candidates = append(candidates, v)
	}
	if len(candidates) == 0 {
		return VehicleCandidate{}, 0, false
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })

	best := candidates[0]
	bestKm := math.Inf(1)
	for _, v := range candidates {
		if refLat == nil || refLng == nil || v.Latitude == nil || v.Longitude == nil {
			continue
		}
		km := haversineKM(*refLat, *refLng, *v.Latitude, *v.Longitude)
		if km < bestKm {
			best, bestKm = v, km
		}
	}
	if math.IsInf(bestKm, 1) {
		return best, 0, true
	}
	return best, bestKm, true
}

// haversineKM is the great-circle distance between two points in kilometres.
func haversineKM(lat1, lng1, lat2, lng2 float64) float64 {
	const earthRadiusKM = 6371.0
	rad := math.Pi / 180
	dLat := (lat2 - lat1) * rad
	dLng := (lng2 - lng1) * rad
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLng/2)*math.Sin(dLng/2)
	return earthRadiusKM * 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
}

func kmLabel(km float64) string {
	if km <= 0 {
		return "distance unknown"
	}
	return fmt.Sprintf("%.1f km away", km)
}

func humanDuration(d time.Duration) string {
	if d < time.Minute {
		return "<1m"
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%.1fh", d.Hours())
	}
	return fmt.Sprintf("%.1fd", d.Hours()/24)
}

package cargolock

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
)

// TamperAlert is the normalized payload handed to the existing alerts
// pipeline when a tamper event lands.
type TamperAlert struct {
	TenantID     string
	LockID       string
	VehicleID    string
	SerialNumber string
	EventID      string
	OccurredAt   time.Time
	Details      string
}

// AlertSink raises a tamper alert. The handler adapts it onto the alert
// pipeline; nil means alerts are not wired (event ledger still records).
type AlertSink func(ctx context.Context, a TamperAlert) error

// Options configures a Service.
type Options struct {
	Now    func() time.Time
	Alerts AlertSink
}

// Service owns cargo lock registration, idempotent event ingest and unlock
// rule evaluation.
type Service struct {
	repo   *Repository
	now    func() time.Time
	alerts AlertSink
}

func NewService(db *sql.DB, opts Options) *Service {
	s := &Service{repo: NewRepository(db), now: opts.Now, alerts: opts.Alerts}
	if s.now == nil {
		s.now = time.Now
	}
	return s
}

// AlertSink lets the handler attach the pipeline after construction.
func (s *Service) SetAlertSink(sink AlertSink) { s.alerts = sink }

// RegisterInput is one device registration.
type RegisterInput struct {
	TenantID        string
	SerialNumber    string
	LockType        string
	VehicleID       string
	ContainerRef    string
	PIN             string
	FirmwareVersion string
	BatteryPct      *int
}

// RegisterDevice validates, hashes the PIN (never stores it) and inserts the
// device. Serial numbers are unique per tenant.
func (s *Service) RegisterDevice(ctx context.Context, in RegisterInput) (*Device, error) {
	tenantID := strings.TrimSpace(in.TenantID)
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	serial := strings.TrimSpace(in.SerialNumber)
	if serial == "" {
		return nil, fmt.Errorf("%w: serial number required", ErrValidation)
	}
	lockType := strings.ToUpper(strings.TrimSpace(in.LockType))
	if lockType == "" {
		lockType = TypeELock
	}
	switch lockType {
	case TypeELock, TypeSeal, TypePadlock, TypeDoorSensor:
	default:
		return nil, fmt.Errorf("%w: lock type %q", ErrValidation, lockType)
	}
	if in.BatteryPct != nil && (*in.BatteryPct < 0 || *in.BatteryPct > 100) {
		return nil, fmt.Errorf("%w: battery pct out of range", ErrValidation)
	}
	pinHash := ""
	if strings.TrimSpace(in.PIN) != "" {
		h, err := hashPIN(in.PIN)
		if err != nil {
			return nil, err
		}
		pinHash = h
	}

	devices, err := s.repo.ListDevices(ctx, tenantID, 500)
	if err != nil {
		return nil, err
	}
	for _, d := range devices {
		if d.SerialNumber == serial {
			return nil, ErrDuplicateSerial
		}
	}

	now := s.now().UTC()
	d := Device{
		ID:              "clk_" + uuid.NewString(),
		TenantID:        tenantID,
		SerialNumber:    serial,
		LockType:        lockType,
		VehicleID:       strings.TrimSpace(in.VehicleID),
		ContainerRef:    strings.TrimSpace(in.ContainerRef),
		Status:          StatusUnknown,
		BatteryPct:      in.BatteryPct,
		FirmwareVersion: strings.TrimSpace(in.FirmwareVersion),
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := s.repo.CreateDevice(ctx, d, pinHash); err != nil {
		if isUniqueViolation(err) {
			return nil, ErrDuplicateSerial
		}
		return nil, fmt.Errorf("register cargo lock: %w", err)
	}
	return s.repo.GetDevice(ctx, tenantID, d.ID)
}

// isUniqueViolation normalizes SQLite and Postgres unique errors so the
// register path maps the DB constraint (not only the 500-row pre-check) to
// ErrDuplicateSerial.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") ||
		strings.Contains(msg, "duplicate key") ||
		strings.Contains(msg, "unique failed")
}

// SetPIN replaces the device PIN hash. The plaintext is never persisted.
func (s *Service) SetPIN(ctx context.Context, tenantID, lockID, pin string) error {
	if strings.TrimSpace(tenantID) == "" {
		return ErrTenantRequired
	}
	if _, err := s.repo.GetDevice(ctx, tenantID, lockID); err != nil {
		return err
	}
	h, err := hashPIN(pin)
	if err != nil {
		return err
	}
	return s.repo.SetDevicePIN(ctx, tenantID, lockID, h, s.now().UTC())
}

func (s *Service) ListDevices(ctx context.Context, tenantID string, limit int) ([]Device, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	return s.repo.ListDevices(ctx, tenantID, limit)
}

func (s *Service) GetDevice(ctx context.Context, tenantID, lockID string) (*Device, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	return s.repo.GetDevice(ctx, tenantID, lockID)
}

func (s *Service) Timeline(ctx context.Context, tenantID, lockID string, limit int) ([]Event, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	if _, err := s.repo.GetDevice(ctx, tenantID, lockID); err != nil {
		return nil, err
	}
	return s.repo.ListEvents(ctx, tenantID, lockID, limit)
}

// EventInput is one device/app event to ingest.
type EventInput struct {
	TenantID      string
	LockID        string
	EventType     string
	Source        string
	DeviceEventID string
	PIN           string
	Latitude      *float64
	Longitude     *float64
	GeofenceID    string
	Details       map[string]any
	OccurredAt    *time.Time
}

var validEventTypes = map[string]bool{
	EventLocked: true, EventUnlocked: true, EventUnlockDenied: true, EventPINFailed: true,
	EventTamperDetected: true, EventDoorOpened: true, EventDoorClosed: true,
	EventBatteryLow: true, EventGeofenceBreach: true,
}

// IngestEvent records a device event once per (lock, device event id). A
// replayed device event returns the original row with inserted=false.
func (s *Service) IngestEvent(ctx context.Context, in EventInput) (*Event, bool, error) {
	tenantID := strings.TrimSpace(in.TenantID)
	if tenantID == "" {
		return nil, false, ErrTenantRequired
	}
	eventType := strings.ToUpper(strings.TrimSpace(in.EventType))
	if !validEventTypes[eventType] {
		return nil, false, fmt.Errorf("%w: event type %q", ErrValidation, eventType)
	}
	source := strings.ToUpper(strings.TrimSpace(in.Source))
	if source == "" {
		source = SourceDevice
	}
	switch source {
	case SourceDevice, SourceDriverApp, SourceDispatch, SourceAutomation, SourceGeofence:
	default:
		return nil, false, fmt.Errorf("%w: source %q", ErrValidation, source)
	}
	dev, err := s.repo.GetDevice(ctx, tenantID, in.LockID)
	if err != nil {
		return nil, false, err
	}

	occurred := s.now().UTC()
	if in.OccurredAt != nil {
		occurred = in.OccurredAt.UTC()
	}
	pinVerified := false
	if strings.TrimSpace(in.PIN) != "" && dev.HasPIN {
		pinVerified = verifyPIN(dev.pinHash, in.PIN)
	}
	details, err := json.Marshal(in.Details)
	if err != nil {
		return nil, false, fmt.Errorf("%w: details: %v", ErrValidation, err)
	}
	if in.DeviceEventID != "" {
		details = mergeJSON(details, map[string]any{"device_event_id": in.DeviceEventID})
	}

	ev := Event{
		ID:          eventID(dev.ID, in.DeviceEventID),
		TenantID:    tenantID,
		LockID:      dev.ID,
		VehicleID:   dev.VehicleID,
		EventType:   eventType,
		Source:      source,
		PINVerified: pinVerified,
		Latitude:    in.Latitude,
		Longitude:   in.Longitude,
		GeofenceID:  strings.TrimSpace(in.GeofenceID),
		Details:     string(details),
		OccurredAt:  occurred,
	}
	inserted, err := s.repo.InsertEvent(ctx, ev, s.now().UTC())
	if err != nil {
		return nil, false, fmt.Errorf("record cargo lock event: %w", err)
	}
	if !inserted {
		return &ev, false, nil
	}

	if status := statusForEvent(eventType); status != "" {
		if err := s.repo.UpdateDeviceStatus(ctx, tenantID, dev.ID, status, &occurred, s.now().UTC()); err != nil {
			return nil, true, fmt.Errorf("update lock status: %w", err)
		}
	}
	if eventType == EventTamperDetected && s.alerts != nil {
		if err := s.alerts(ctx, TamperAlert{
			TenantID: tenantID, LockID: dev.ID, VehicleID: dev.VehicleID,
			SerialNumber: dev.SerialNumber, EventID: ev.ID,
			OccurredAt: occurred, Details: ev.Details,
		}); err != nil {
			return &ev, true, fmt.Errorf("raise tamper alert: %w", err)
		}
	}
	return &ev, true, nil
}

// EvaluateUnlock runs the geofence rules for one unlock request, verifies the
// PIN when required and writes the resulting ledger event. Failures to unlock
// are recorded as UNLOCK_DENIED / PIN_FAILED before the error is returned.
func (s *Service) EvaluateUnlock(ctx context.Context, in UnlockInput) (*UnlockDecision, *Event, error) {
	tenantID := strings.TrimSpace(in.TenantID)
	if tenantID == "" {
		return nil, nil, ErrTenantRequired
	}
	dev, err := s.repo.GetDevice(ctx, tenantID, in.LockID)
	if err != nil {
		return nil, nil, err
	}
	rules, err := s.repo.ListRules(ctx, tenantID, dev.ID)
	if err != nil {
		return nil, nil, err
	}
	fences, err := s.repo.RuleGeofences(ctx, tenantID, dev.ID)
	if err != nil {
		return nil, nil, err
	}
	inside := map[string]bool{}
	if in.Latitude != nil && in.Longitude != nil {
		for id, g := range fences {
			inside[id] = g.ContainsEntry(*in.Latitude, *in.Longitude, 0)
		}
	}
	decision := EvaluateUnlock(rules, inside, in.SpeedKMH)

	source := strings.ToUpper(strings.TrimSpace(in.Source))
	if source == "" {
		source = SourceDriverApp
	}
	base := EventInput{
		TenantID: tenantID, LockID: dev.ID, Source: source,
		DeviceEventID: in.DeviceEventID, Latitude: in.Latitude, Longitude: in.Longitude,
		GeofenceID: decision.GeofenceID,
	}

	if decision.RequirePIN {
		if strings.TrimSpace(in.PIN) == "" {
			return &decision, nil, ErrPINRequired
		}
		if !dev.HasPIN || !verifyPIN(dev.pinHash, in.PIN) {
			base.EventType = EventPINFailed
			base.Details = map[string]any{"reason": "pin_mismatch", "rule_id": decision.RuleID}
			ev, _, recErr := s.IngestEvent(ctx, base)
			if recErr != nil {
				return &decision, ev, recErr
			}
			return &decision, ev, ErrPINInvalid
		}
		// A verified PIN satisfies the gate.
		decision.Allowed = true
	}
	if !decision.Allowed {
		base.EventType = EventUnlockDenied
		base.Details = map[string]any{"reason": decision.Reason, "rule_id": decision.RuleID}
		ev, _, recErr := s.IngestEvent(ctx, base)
		if recErr != nil {
			return &decision, ev, recErr
		}
		return &decision, ev, fmt.Errorf("%w: %s", ErrUnlockDenied, decision.Reason)
	}

	base.EventType = EventUnlocked
	base.PIN = in.PIN
	base.Details = map[string]any{"reason": decision.Reason, "rule_id": decision.RuleID}
	ev, _, err := s.IngestEvent(ctx, base)
	if err != nil {
		return &decision, ev, err
	}
	return &decision, ev, nil
}

// RuleInput upserts one lock→geofence rule.
type RuleInput struct {
	TenantID    string
	LockID      string
	GeofenceID  string
	Action      string
	RequirePIN  bool
	MaxSpeedKMH *float64
	Enabled     *bool
}

func (s *Service) AddRule(ctx context.Context, in RuleInput) (*UnlockRule, error) {
	tenantID := strings.TrimSpace(in.TenantID)
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	if _, err := s.repo.GetDevice(ctx, tenantID, in.LockID); err != nil {
		return nil, err
	}
	geofenceID := strings.TrimSpace(in.GeofenceID)
	ok, err := s.repo.GeofenceExists(ctx, tenantID, geofenceID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: geofence %s", ErrRuleNotFound, geofenceID)
	}
	action := strings.ToUpper(strings.TrimSpace(in.Action))
	if action == "" {
		action = RuleRequirePIN
	}
	switch action {
	case RuleAllow, RuleDeny, RuleRequirePIN:
	default:
		return nil, fmt.Errorf("%w: action %q", ErrValidation, action)
	}
	if in.MaxSpeedKMH != nil && *in.MaxSpeedKMH < 0 {
		return nil, fmt.Errorf("%w: max speed must be >= 0", ErrValidation)
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	now := s.now().UTC()
	rule := UnlockRule{
		ID: "clr_" + uuid.NewString(), TenantID: tenantID, LockID: in.LockID,
		GeofenceID: geofenceID, Action: action, RequirePIN: in.RequirePIN,
		MaxSpeedKMH: in.MaxSpeedKMH, Enabled: enabled, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.repo.CreateRule(ctx, rule, now); err != nil {
		return nil, err
	}
	return &rule, nil
}

func (s *Service) ListRules(ctx context.Context, tenantID, lockID string) ([]UnlockRule, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	return s.repo.ListRules(ctx, tenantID, lockID)
}

// ── helpers ───────────────────────────────────────────────────────────────

const (
	minPINLen = 4
	maxPINLen = 8
)

func hashPIN(pin string) (string, error) {
	pin = strings.TrimSpace(pin)
	if len(pin) < minPINLen || len(pin) > maxPINLen {
		return "", fmt.Errorf("%w: pin must be %d-%d characters", ErrValidation, minPINLen, maxPINLen)
	}
	for _, r := range pin {
		if r < '0' || r > '9' {
			return "", fmt.Errorf("%w: pin must be numeric", ErrValidation)
		}
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pin), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("hash pin: %w", err)
	}
	return string(h), nil
}

func verifyPIN(hash, pin string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(strings.TrimSpace(pin))) == nil
}

// eventID derives a stable row id from the device event id so replayed
// events collide on the primary key instead of duplicating the ledger.
func eventID(lockID, deviceEventID string) string {
	if strings.TrimSpace(deviceEventID) == "" {
		return "cle_" + uuid.NewString()
	}
	sum := sha256.Sum256([]byte(lockID + "|" + deviceEventID))
	return "cle_" + hex.EncodeToString(sum[:20])
}

func statusForEvent(eventType string) string {
	switch eventType {
	case EventLocked:
		return StatusLocked
	case EventUnlocked:
		return StatusUnlocked
	case EventTamperDetected:
		return StatusTampered
	}
	return ""
}

func mergeJSON(raw []byte, extra map[string]any) []byte {
	merged := map[string]any{}
	_ = json.Unmarshal(raw, &merged)
	if merged == nil { // "null" unmarshals to a nil map
		merged = map[string]any{}
	}
	for k, v := range extra {
		merged[k] = v
	}
	out, err := json.Marshal(merged)
	if err != nil {
		return raw
	}
	return out
}

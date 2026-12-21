package simtracking

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Service is the application layer: validation, accuracy filtering, device
// resolution and the ingest/latest/staleness orchestration.
type Service struct {
	repo         *SQLRepository
	maxAccuracyM float64
	now          func() time.Time
}

// Option tunes the service.
type Option func(*Service)

// WithMaxAccuracyM overrides the accepted accuracy radius in metres.
func WithMaxAccuracyM(m float64) Option {
	return func(s *Service) {
		if m > 0 {
			s.maxAccuracyM = m
		}
	}
}

// WithClock injects a clock for deterministic tests.
func WithClock(now func() time.Time) Option {
	return func(s *Service) { s.now = now }
}

// NewService builds the service.
func NewService(repo *SQLRepository, opts ...Option) *Service {
	s := &Service{repo: repo, maxAccuracyM: DefaultMaxAccuracyM, now: func() time.Time { return time.Now().UTC() }}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// CreateDevice registers a SIM/tracker in the tenant registry.
func (s *Service) CreateDevice(ctx context.Context, tenantID string, in DeviceInput) (*Device, error) {
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	if err := validateDeviceInput(in); err != nil {
		return nil, err
	}
	if err := s.ensureICCIDFree(ctx, in.ICCID, ""); err != nil {
		return nil, err
	}
	if err := s.repo.EnsureBinding(ctx, tenantID, in.VehicleID, in.DriverID); err != nil {
		return nil, err
	}
	now := s.now()
	d := &Device{
		ID: uuid.NewString(), TenantID: tenantID,
		Carrier:   strings.TrimSpace(in.Carrier),
		CreatedAt: now, UpdatedAt: now,
	}
	applyDeviceInput(d, in)
	if d.Status == StatusActive {
		t := now
		d.ActivatedAt = &t
	}
	if err := s.repo.InsertDevice(ctx, d); err != nil {
		return nil, err
	}
	return d, nil
}

// UpdateDevice replaces the mutable fields of a tenant-owned device.
func (s *Service) UpdateDevice(ctx context.Context, tenantID, id string, in DeviceInput) (*Device, error) {
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	d, err := s.repo.GetDevice(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if err := validateDeviceInput(in); err != nil {
		return nil, err
	}
	if err := s.ensureICCIDFree(ctx, in.ICCID, d.ID); err != nil {
		return nil, err
	}
	if err := s.repo.EnsureBinding(ctx, tenantID, in.VehicleID, in.DriverID); err != nil {
		return nil, err
	}
	now := s.now()
	applyDeviceInput(d, in)
	d.UpdatedAt = now
	if d.Status == StatusActive && d.ActivatedAt == nil {
		t := now
		d.ActivatedAt = &t
	}
	if err := s.repo.UpdateDevice(ctx, d); err != nil {
		return nil, err
	}
	return d, nil
}

// DeleteDevice removes a device from the registry.
func (s *Service) DeleteDevice(ctx context.Context, tenantID, id string) error {
	if tenantID == "" {
		return ErrTenantRequired
	}
	return s.repo.DeleteDevice(ctx, tenantID, id)
}

// GetDevice reads one tenant-owned device.
func (s *Service) GetDevice(ctx context.Context, tenantID, id string) (*Device, error) {
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	return s.repo.GetDevice(ctx, tenantID, id)
}

// ListDevices reads the tenant registry.
func (s *Service) ListDevices(ctx context.Context, tenantID string) ([]Device, error) {
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	return s.repo.ListDevices(ctx, tenantID)
}

// Ingest resolves the device, filters implausible accuracy, stores the fix
// idempotently and refreshes the per-vehicle latest fix. Replays are safe:
// the latest upsert is idempotent and never moves backwards in time.
func (s *Service) Ingest(ctx context.Context, tenantID string, in IngestInput) (IngestResult, error) {
	var res IngestResult
	if tenantID == "" {
		return res, ErrTenantRequired
	}
	if in.Latitude < -90 || in.Latitude > 90 || in.Longitude < -180 || in.Longitude > 180 {
		return res, fmt.Errorf("%w: latitude/longitude out of range", ErrInvalidInput)
	}
	if !ValidSource(in.Source) {
		return res, fmt.Errorf("%w: unknown source %q", ErrInvalidInput, in.Source)
	}
	if in.AccuracyM != nil {
		if *in.AccuracyM < 0 {
			return res, fmt.Errorf("%w: negative accuracy", ErrInvalidInput)
		}
		if *in.AccuracyM > s.maxAccuracyM {
			return res, fmt.Errorf("%w: %.0fm > %.0fm", ErrAccuracyExceeded, *in.AccuracyM, s.maxAccuracyM)
		}
	}
	observedAt := in.ObservedAt.UTC()
	if in.ObservedAt.IsZero() {
		observedAt = s.now()
	}

	device, err := s.repo.FindDeviceByIdentifier(ctx, tenantID, in)
	if err != nil {
		if err == ErrInvalidInput {
			return res, fmt.Errorf("%w: device_id, msisdn, imei or iccid required", ErrInvalidInput)
		}
		if err == ErrNotFound {
			return res, ErrDeviceNotFound
		}
		return res, err
	}

	p := &Position{
		ID: uuid.NewString(), TenantID: tenantID, DeviceID: device.ID,
		VehicleID: device.VehicleID, DriverID: device.DriverID,
		Source: in.Source, Latitude: in.Latitude, Longitude: in.Longitude,
		AccuracyM: in.AccuracyM,
		MCC:       strPtr(in.MCC), MNC: strPtr(in.MNC), LAC: strPtr(in.LAC),
		CellID: strPtr(in.CellID), SignalDBM: in.SignalDBM,
		ProviderMsgID: strPtr(in.ProviderMsgID),
		ObservedAt:    observedAt, ReceivedAt: s.now(),
	}
	res.LowAccuracy = IsLowAccuracy(p.Source)

	inserted, err := s.repo.InsertPosition(ctx, p)
	if err != nil {
		return res, err
	}
	res.Duplicate = !inserted
	if inserted {
		res.PositionID = p.ID
	}
	if err := s.repo.TouchDeviceSeen(ctx, tenantID, device.ID, observedAt); err != nil {
		return res, err
	}
	// Upsert even on a duplicate: if a previous attempt stored the position
	// but died before the latest row, the replay heals the map.
	updated, err := s.repo.UpsertLatest(ctx, p)
	if err != nil {
		return res, err
	}
	res.LatestUpdated = updated
	return res, nil
}

// VehicleOptions lists bindable vehicles for the tenant.
func (s *Service) VehicleOptions(ctx context.Context, tenantID string) ([]BindOption, error) {
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	return s.repo.VehicleOptions(ctx, tenantID)
}

// DriverOptions lists bindable drivers for the tenant.
func (s *Service) DriverOptions(ctx context.Context, tenantID string) ([]BindOption, error) {
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	return s.repo.DriverOptions(ctx, tenantID)
}

// LatestForMap returns SIM fallbacks for vehicles without a fresh GPS fix.
func (s *Service) LatestForMap(ctx context.Context, q MapQuery) ([]MapPosition, error) {
	if q.TenantID == "" {
		return nil, ErrTenantRequired
	}
	return s.repo.LatestForMap(ctx, q)
}

// Stale lists vehicles whose latest SIM fix is past the staleness window.
func (s *Service) Stale(ctx context.Context, tenantID string, now time.Time, staleAfter time.Duration) ([]MapPosition, error) {
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	return s.repo.Stale(ctx, tenantID, now, staleAfter)
}

// ensureICCIDFree maps a duplicate SIM serial to the registry conflict error.
func (s *Service) ensureICCIDFree(ctx context.Context, iccid, excludeID string) error {
	exists, err := s.repo.ICCIDExists(ctx, iccid, excludeID)
	if err != nil {
		return err
	}
	if exists {
		return ErrConflict
	}
	return nil
}

// applyDeviceInput normalizes the registry fields in place.
func applyDeviceInput(d *Device, in DeviceInput) {
	d.Kind = strings.TrimSpace(in.Kind)
	if d.Kind == "" {
		d.Kind = KindSIM
	}
	d.Status = strings.TrimSpace(in.Status)
	if d.Status == "" {
		d.Status = StatusInventory
	}
	d.IMEI = strPtr(in.IMEI)
	d.MSISDN = strPtr(in.MSISDN)
	d.ICCID = strPtr(in.ICCID)
	d.DriverID = strPtr(in.DriverID)
	d.VehicleID = strPtr(in.VehicleID)
}

func strPtr(s string) *string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return &s
}

// validateDeviceInput enforces the enum values and requires at least one
// device identity so a registry row is always resolvable at ingest time.
func validateDeviceInput(in DeviceInput) error {
	kind := strings.TrimSpace(in.Kind)
	if kind == "" {
		kind = KindSIM
	}
	switch kind {
	case KindSIM, KindGPSTracker, KindOBDDongle, KindMobileApp:
	default:
		return fmt.Errorf("%w: unknown kind %q", ErrInvalidInput, kind)
	}
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = StatusInventory
	}
	switch status {
	case StatusInventory, StatusAssigned, StatusActive, StatusSuspended, StatusRetired:
	default:
		return fmt.Errorf("%w: unknown status %q", ErrInvalidInput, status)
	}
	if strings.TrimSpace(in.IMEI) == "" && strings.TrimSpace(in.MSISDN) == "" && strings.TrimSpace(in.ICCID) == "" {
		return fmt.Errorf("%w: at least one of imei, msisdn or iccid is required", ErrInvalidInput)
	}
	return nil
}

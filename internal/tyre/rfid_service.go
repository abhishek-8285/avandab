package tyre

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// RFIDService owns reader registration, tag binding lifecycle, read
// classification and the mismatch exception queue.
type RFIDService struct {
	repo    RFIDRepository
	alerter RFIDMismatchAlerter
}

func NewRFIDService(repo RFIDRepository) *RFIDService {
	return &RFIDService{repo: repo}
}

// WithAlerter wires the alerts pipeline adapter; nil keeps mismatches
// recorded but unalerted (tests, read-only tooling).
func (s *RFIDService) WithAlerter(a RFIDMismatchAlerter) *RFIDService {
	s.alerter = a
	return s
}

// CreateReader registers a reader in the tenant's registry.
func (s *RFIDService) CreateReader(ctx context.Context, tenantID string, in CreateRFIDReaderInput) (*RFIDReader, error) {
	if err := in.Validate(); err != nil {
		return nil, err
	}
	reader := &RFIDReader{
		ID:           uuid.NewString(),
		TenantID:     tenantID,
		Code:         in.Code,
		ReaderType:   in.ReaderType,
		SerialNumber: in.SerialNumber,
		Status:       in.Status,
	}
	if in.FacilityID != "" {
		facility := in.FacilityID
		reader.FacilityID = &facility
	}
	if err := s.repo.CreateRFIDReader(ctx, reader); err != nil {
		return nil, err
	}
	return s.repo.GetRFIDReader(ctx, tenantID, reader.ID)
}

// ListReaders returns the tenant's reader registry ordered by code.
func (s *RFIDService) ListReaders(ctx context.Context, tenantID string) ([]RFIDReader, error) {
	return s.repo.ListRFIDReaders(ctx, tenantID)
}

// SetReaderStatus updates a reader's operational status. A reader from
// another tenant is indistinguishable from a missing one (404 at the edge).
func (s *RFIDService) SetReaderStatus(ctx context.Context, tenantID, readerID, status string) (*RFIDReader, error) {
	status = normalizeReaderStatus(status)
	if !containsString(RFIDReaderStatuses(), status) {
		return nil, errors.New("invalid status (must be active, inactive, or maintenance)")
	}
	ok, err := s.repo.SetRFIDReaderStatus(ctx, tenantID, readerID, status, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrRFIDReaderNotFound
	}
	return s.repo.GetRFIDReader(ctx, tenantID, readerID)
}

// BindTag binds an EPC to a tyre. The tyre's previous active tag is retired in
// the same transaction, so there is exactly one active tag per tyre and EPC.
func (s *RFIDService) BindTag(ctx context.Context, tenantID string, in BindRFIDTagInput) (*RFIDTag, error) {
	if err := in.Validate(); err != nil {
		return nil, err
	}
	tyre, err := s.repo.GetByID(ctx, tenantID, in.TyreID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && tyre == nil) {
		return nil, ErrRFIDTyreNotFound
	}
	if err != nil {
		return nil, err
	}

	tag := &RFIDTag{
		ID:       uuid.NewString(),
		TenantID: tenantID,
		TyreID:   in.TyreID,
		EPC:      in.EPC,
	}
	if in.TID != "" {
		tid := in.TID
		tag.TID = &tid
	}
	if err := s.repo.BindRFIDTag(ctx, tag, time.Now().UTC()); err != nil {
		return nil, err
	}

	tags, err := s.repo.ListRFIDTags(ctx, tenantID, in.TyreID)
	if err != nil {
		return nil, err
	}
	for i := range tags {
		if tags[i].ID == tag.ID {
			return &tags[i], nil
		}
	}
	return tag, nil
}

// ListTags returns tag binding history, optionally for one tyre.
func (s *RFIDService) ListTags(ctx context.Context, tenantID, tyreID string) ([]RFIDTag, error) {
	return s.repo.ListRFIDTags(ctx, tenantID, tyreID)
}

// RetireTag ends an active binding; the row stays as history.
func (s *RFIDService) RetireTag(ctx context.Context, tenantID, tagID string) error {
	ok, err := s.repo.RetireRFIDTag(ctx, tenantID, tagID, time.Now().UTC())
	if err != nil {
		return err
	}
	if !ok {
		return ErrRFIDTagNotFound
	}
	return nil
}

// IngestRead stores one reader observation idempotently and classifies it
// against the active tag bindings. A mismatch raises one deduplicated alert
// through the alerts pipeline; the returned bool reports whether the read was
// newly inserted (false = gateway retry, no second alert).
func (s *RFIDService) IngestRead(ctx context.Context, tenantID string, in IngestRFIDReadInput) (*RFIDRead, bool, error) {
	if err := in.Validate(); err != nil {
		return nil, false, err
	}
	reader, err := s.repo.GetRFIDReader(ctx, tenantID, in.ReaderID)
	if err != nil {
		return nil, false, err
	}
	if reader == nil {
		return nil, false, ErrRFIDReaderNotFound
	}

	readAt := time.Now().UTC()
	if in.ReadAt != nil {
		readAt = in.ReadAt.UTC()
	}

	tag, tyre, reason, err := s.classify(ctx, tenantID, in)
	if err != nil {
		return nil, false, err
	}

	read := &RFIDRead{
		ID:          uuid.NewString(),
		TenantID:    tenantID,
		ReaderID:    in.ReaderID,
		ReaderCode:  reader.Code,
		EPC:         in.EPC,
		ReadAt:      readAt,
		Direction:   in.Direction,
		RSSI:        in.RSSI,
		MatchStatus: RFIDMatchMatched,
	}
	if tag != nil {
		read.TyreID = &tag.TyreID
	}
	if tyre != nil {
		read.TyreSerial = tyre.SerialNumber
		read.VehicleID = tyre.VehicleID
	}
	if reason != "" {
		read.MatchStatus = RFIDMatchMismatch
		read.MismatchReason = reason
	}

	inserted, err := s.repo.InsertRFIDRead(ctx, read)
	if err != nil {
		return nil, false, err
	}
	if !inserted {
		existing, err := s.repo.GetRFIDReadByKey(ctx, tenantID, in.ReaderID, in.EPC, readAt)
		return existing, false, err
	}

	if reason != "" && s.alerter != nil {
		alert := RFIDMismatchAlert{
			TenantID: tenantID,
			ReaderID: in.ReaderID,
			EPC:      in.EPC,
			ReadID:   read.ID,
			Reason:   reason,
		}
		if tag != nil {
			alert.TyreID = tag.TyreID
		}
		if tyre != nil && tyre.VehicleID != nil {
			alert.VehicleID = *tyre.VehicleID
		}
		alertID, err := s.alerter.RaiseMismatch(ctx, alert)
		if err != nil {
			return read, true, err
		}
		if alertID != "" {
			if err := s.repo.SetRFIDReadAlert(ctx, tenantID, read.ID, alertID); err != nil {
				return read, true, err
			}
			read.AlertID = &alertID
		}
	}

	return read, true, nil
}

// classify resolves the read against active bindings and returns the mismatch
// reason ("" when matched).
func (s *RFIDService) classify(ctx context.Context, tenantID string, in IngestRFIDReadInput) (*RFIDTag, *Tyre, string, error) {
	tag, err := s.repo.GetActiveRFIDTagByEPC(ctx, tenantID, in.EPC)
	if err != nil {
		return nil, nil, "", err
	}
	if tag == nil {
		latest, err := s.repo.GetLatestRFIDTagByEPC(ctx, tenantID, in.EPC)
		if err != nil {
			return nil, nil, "", err
		}
		if latest != nil {
			return nil, nil, RFIDMismatchTagRetired, nil
		}
		return nil, nil, RFIDMismatchUnknownTag, nil
	}

	tyre, err := s.repo.GetByID(ctx, tenantID, tag.TyreID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && tyre == nil) {
		return tag, nil, RFIDMismatchUnknownTag, nil
	}
	if err != nil {
		return nil, nil, "", err
	}

	switch {
	case tyre.Status == TyreStatusScrapped:
		return tag, tyre, RFIDMismatchTyreScrapped, nil
	case in.VehicleID != "" && tyre.VehicleID != nil && *tyre.VehicleID != in.VehicleID:
		return tag, tyre, RFIDMismatchTyreOnOtherVehicle, nil
	case in.ExpectedTyreID != "" && tyre.ID != in.ExpectedTyreID:
		return tag, tyre, RFIDMismatchTagBoundToOtherTyre, nil
	}
	return tag, tyre, "", nil
}

// ListExceptions returns the mismatch queue (newest first) with its total.
func (s *RFIDService) ListExceptions(ctx context.Context, tenantID string, limit, offset int) ([]RFIDRead, int, error) {
	return s.repo.ListRFIDExceptions(ctx, tenantID, limit, offset)
}

func normalizeReaderStatus(status string) string {
	return strings.ToLower(strings.TrimSpace(status))
}

package tyre

import (
	"context"
	"errors"
	"strings"
	"time"
)

// RFID reader registry values mirror tyre_rfid_readers (migration 00222).
const (
	RFIDReaderFixed    = "fixed"
	RFIDReaderHandheld = "handheld"
	RFIDReaderGate     = "gate"
	RFIDReaderMobile   = "mobile"

	RFIDReaderActive      = "active"
	RFIDReaderInactive    = "inactive"
	RFIDReaderMaintenance = "maintenance"

	RFIDTagActive  = "active"
	RFIDTagRetired = "retired"

	RFIDDirectionIn      = "in"
	RFIDDirectionOut     = "out"
	RFIDDirectionUnknown = "unknown"

	RFIDMatchMatched  = "matched"
	RFIDMatchMismatch = "mismatch"
	RFIDMatchIgnored  = "ignored"
)

// RFID mismatch reasons. The DB stores free text; these constants keep the
// classification stable for the exception queue and alert dedupe.
const (
	RFIDMismatchUnknownTag          = "UNKNOWN_TAG"
	RFIDMismatchTagRetired          = "TAG_RETIRED"
	RFIDMismatchTyreScrapped        = "TYRE_SCRAPPED"
	RFIDMismatchTyreOnOtherVehicle  = "TYRE_ON_OTHER_VEHICLE"
	RFIDMismatchTagBoundToOtherTyre = "TAG_BOUND_TO_OTHER_TYRE"
)

var (
	ErrRFIDReaderNotFound = errors.New("tyre: RFID reader not found")
	ErrRFIDReaderExists   = errors.New("tyre: RFID reader code already registered")
	ErrRFIDTagNotFound    = errors.New("tyre: RFID tag not found")
	ErrRFIDTagEPCInUse    = errors.New("tyre: EPC is already bound to an active tag")
	ErrRFIDTyreNotFound   = errors.New("tyre: RFID tag tyre not found")
)

// RFIDReaderTypes lists the valid reader types.
func RFIDReaderTypes() []string {
	return []string{RFIDReaderFixed, RFIDReaderHandheld, RFIDReaderGate, RFIDReaderMobile}
}

// RFIDReaderStatuses lists the valid reader statuses.
func RFIDReaderStatuses() []string {
	return []string{RFIDReaderActive, RFIDReaderInactive, RFIDReaderMaintenance}
}

// RFIDReader is one tyre_rfid_readers row.
type RFIDReader struct {
	ID           string    `json:"id"`
	TenantID     string    `json:"tenant_id"`
	FacilityID   *string   `json:"facility_id,omitempty"`
	Code         string    `json:"code"`
	ReaderType   string    `json:"reader_type"`
	SerialNumber string    `json:"serial_number"`
	Status       string    `json:"status"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// RFIDTag is one tyre_rfid_tags row (active or retired binding history).
type RFIDTag struct {
	ID        string     `json:"id"`
	TenantID  string     `json:"tenant_id"`
	TyreID    string     `json:"tyre_id"`
	EPC       string     `json:"epc"`
	TID       *string    `json:"tid,omitempty"`
	Status    string     `json:"status"`
	BoundAt   time.Time  `json:"bound_at"`
	UnboundAt *time.Time `json:"unbound_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// RFIDRead is one tyre_rfid_reads row plus display joins.
type RFIDRead struct {
	ID             string    `json:"id"`
	TenantID       string    `json:"tenant_id"`
	ReaderID       string    `json:"reader_id"`
	ReaderCode     string    `json:"reader_code,omitempty"`
	EPC            string    `json:"epc"`
	TyreID         *string   `json:"tyre_id,omitempty"`
	TyreSerial     string    `json:"tyre_serial,omitempty"`
	VehicleID      *string   `json:"vehicle_id,omitempty"`
	ReadAt         time.Time `json:"read_at"`
	Direction      string    `json:"direction"`
	RSSI           *int      `json:"rssi,omitempty"`
	MatchStatus    string    `json:"match_status"`
	MismatchReason string    `json:"mismatch_reason,omitempty"`
	AlertID        *string   `json:"alert_id,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

// CreateRFIDReaderInput registers a fixed/handheld/gate reader.
type CreateRFIDReaderInput struct {
	FacilityID   string `json:"facility_id"`
	Code         string `json:"code"`
	ReaderType   string `json:"reader_type"`
	SerialNumber string `json:"serial_number"`
	Status       string `json:"status"`
}

func (in *CreateRFIDReaderInput) Validate() error {
	in.Code = strings.TrimSpace(in.Code)
	if in.Code == "" {
		return errors.New("code is required")
	}
	in.ReaderType = strings.ToLower(strings.TrimSpace(in.ReaderType))
	if in.ReaderType == "" {
		in.ReaderType = RFIDReaderFixed
	}
	if !containsString(RFIDReaderTypes(), in.ReaderType) {
		return errors.New("invalid reader_type (must be fixed, handheld, gate, or mobile)")
	}
	in.Status = strings.ToLower(strings.TrimSpace(in.Status))
	if in.Status == "" {
		in.Status = RFIDReaderActive
	}
	if !containsString(RFIDReaderStatuses(), in.Status) {
		return errors.New("invalid status (must be active, inactive, or maintenance)")
	}
	in.SerialNumber = strings.TrimSpace(in.SerialNumber)
	in.FacilityID = strings.TrimSpace(in.FacilityID)
	return nil
}

// BindRFIDTagInput binds an EPC to a tyre, retiring the tyre's previous tag.
type BindRFIDTagInput struct {
	TyreID string `json:"tyre_id"`
	EPC    string `json:"epc"`
	TID    string `json:"tid"`
}

func (in *BindRFIDTagInput) Validate() error {
	in.TyreID = strings.TrimSpace(in.TyreID)
	if in.TyreID == "" {
		return errors.New("tyre_id is required")
	}
	in.EPC = normalizeEPC(in.EPC)
	if in.EPC == "" {
		return errors.New("epc is required")
	}
	in.TID = strings.TrimSpace(in.TID)
	return nil
}

// IngestRFIDReadInput is one gateway/reader observation.
type IngestRFIDReadInput struct {
	ReaderID       string     `json:"reader_id"`
	EPC            string     `json:"epc"`
	ReadAt         *time.Time `json:"read_at,omitempty"`
	Direction      string     `json:"direction"`
	RSSI           *int       `json:"rssi,omitempty"`
	VehicleID      string     `json:"vehicle_id"`
	ExpectedTyreID string     `json:"expected_tyre_id"`
}

func (in *IngestRFIDReadInput) Validate() error {
	in.ReaderID = strings.TrimSpace(in.ReaderID)
	if in.ReaderID == "" {
		return errors.New("reader_id is required")
	}
	in.EPC = normalizeEPC(in.EPC)
	if in.EPC == "" {
		return errors.New("epc is required")
	}
	in.Direction = strings.ToLower(strings.TrimSpace(in.Direction))
	if in.Direction == "" {
		in.Direction = RFIDDirectionUnknown
	}
	switch in.Direction {
	case RFIDDirectionIn, RFIDDirectionOut, RFIDDirectionUnknown:
	default:
		return errors.New("invalid direction (must be in, out, or unknown)")
	}
	in.VehicleID = strings.TrimSpace(in.VehicleID)
	in.ExpectedTyreID = strings.TrimSpace(in.ExpectedTyreID)
	return nil
}

// RFIDMismatchAlert is the alert payload handed to the alerts pipeline.
type RFIDMismatchAlert struct {
	TenantID  string
	ReaderID  string
	EPC       string
	TyreID    string
	VehicleID string
	ReadID    string
	Reason    string
}

// RFIDMismatchAlerter raises a mismatch alert through the alerts pipeline and
// returns the canonical alert id (the same open alert when deduped).
type RFIDMismatchAlerter interface {
	RaiseMismatch(ctx context.Context, alert RFIDMismatchAlert) (alertID string, err error)
}

// RFIDRepository is the persistence seam for reader/tag/read operations.
type RFIDRepository interface {
	GetByID(ctx context.Context, tenantID, id string) (*Tyre, error)

	CreateRFIDReader(ctx context.Context, reader *RFIDReader) error
	GetRFIDReader(ctx context.Context, tenantID, readerID string) (*RFIDReader, error)
	ListRFIDReaders(ctx context.Context, tenantID string) ([]RFIDReader, error)
	SetRFIDReaderStatus(ctx context.Context, tenantID, readerID, status string, now time.Time) (bool, error)

	BindRFIDTag(ctx context.Context, tag *RFIDTag, now time.Time) error
	ListRFIDTags(ctx context.Context, tenantID, tyreID string) ([]RFIDTag, error)
	RetireRFIDTag(ctx context.Context, tenantID, tagID string, now time.Time) (bool, error)
	GetActiveRFIDTagByEPC(ctx context.Context, tenantID, epc string) (*RFIDTag, error)
	GetLatestRFIDTagByEPC(ctx context.Context, tenantID, epc string) (*RFIDTag, error)

	InsertRFIDRead(ctx context.Context, read *RFIDRead) (bool, error)
	GetRFIDReadByKey(ctx context.Context, tenantID, readerID, epc string, readAt time.Time) (*RFIDRead, error)
	SetRFIDReadAlert(ctx context.Context, tenantID, readID, alertID string) error
	ListRFIDExceptions(ctx context.Context, tenantID string, limit, offset int) ([]RFIDRead, int, error)
}

func normalizeEPC(epc string) string {
	return strings.ToUpper(strings.TrimSpace(epc))
}

func containsString(values []string, v string) bool {
	for _, value := range values {
		if value == v {
			return true
		}
	}
	return false
}

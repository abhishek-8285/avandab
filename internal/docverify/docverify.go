// Package docverify detects forged or tampered freight documents (invoice,
// e-way bill, LR/consignment, POD).
//
// It is honest about what it can prove offline: format, check digit, state
// code, arithmetic, date ordering, tenant-scoped duplicate fingerprints and
// master cross-checks produce PASS/FAIL. Anything that needs a live registry
// (GSTIN registration, RC ownership) is only attempted when a client is
// configured; otherwise the check reports UNVERIFIED, never "forged".
package docverify

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Domain errors.
var (
	ErrNotFound     = errors.New("docverify: verification not found")
	ErrInvalidInput = errors.New("docverify: invalid input")
)

// DocType is the kind of freight document under verification.
type DocType string

const (
	DocTypeInvoice  DocType = "invoice"
	DocTypeEWayBill DocType = "ewaybill"
	DocTypeLR       DocType = "lr"
	DocTypePOD      DocType = "pod"
)

// Valid reports whether d is a supported document type.
func (d DocType) Valid() bool {
	switch d {
	case DocTypeInvoice, DocTypeEWayBill, DocTypeLR, DocTypePOD:
		return true
	default:
		return false
	}
}

// Verdict is the aggregated outcome of a verification run.
type Verdict string

const (
	// VerdictPass: every applicable check passed.
	VerdictPass Verdict = "PASS"
	// VerdictSuspect: at least one check failed; the document needs a human.
	VerdictSuspect Verdict = "SUSPECT"
	// VerdictUnverified: nothing failed, but a check needs an external
	// registry that is not configured. Never treat this as forged.
	VerdictUnverified Verdict = "UNVERIFIED"
)

// CheckStatus is the outcome of one individual check.
type CheckStatus string

const (
	CheckPass       CheckStatus = "PASS"
	CheckFail       CheckStatus = "FAIL"
	CheckUnverified CheckStatus = "UNVERIFIED"
	CheckSkip       CheckStatus = "SKIP"
)

// Check names, stable across runs so the UI and alerts can group on them.
const (
	CheckGSTIN        = "gstin"
	CheckDocumentNo   = "document_number"
	CheckFingerprint  = "duplicate_fingerprint"
	CheckVehicle      = "vehicle"
	CheckAmounts      = "amount_arithmetic"
	CheckEWayBill     = "ewaybill"
	CheckPODHash      = "pod_attachment"
	CheckDriverMaster = "driver_master"
)

// Finding is one check's result with the reason shown to the reviewer.
type Finding struct {
	Check  string      `json:"check"`
	Status CheckStatus `json:"status"`
	Reason string      `json:"reason"`
}

// Input is the document data submitted for verification. Amounts are in INR.
type Input struct {
	DocType           DocType `json:"doc_type"`
	DocumentNumber    string  `json:"document_number"`
	DocumentDate      string  `json:"document_date,omitempty"`
	PartyGSTIN        string  `json:"party_gstin,omitempty"`
	SupplierStateCode string  `json:"supplier_state_code,omitempty"`
	VehicleNumber     string  `json:"vehicle_number,omitempty"`
	DriverRef         string  `json:"driver_ref,omitempty"`
	TaxableAmount     float64 `json:"taxable_amount,omitempty"`
	TaxAmount         float64 `json:"tax_amount,omitempty"`
	LineTotal         float64 `json:"line_total,omitempty"`
	TotalAmount       float64 `json:"total_amount,omitempty"`
	EWBNumber         string  `json:"ewb_number,omitempty"`
	EWBDate           string  `json:"ewb_date,omitempty"`
	EWBValidUntil     string  `json:"ewb_valid_until,omitempty"`
	AttachmentHash    string  `json:"attachment_hash,omitempty"`
}

// Normalize trims and upper-cases the identifier fields; amounts are kept
// exactly as submitted (the arithmetic check compares them).
func (in Input) Normalize() Input {
	in.DocumentNumber = normalizeDocNumber(in.DocumentNumber)
	in.PartyGSTIN = strings.ToUpper(strings.TrimSpace(in.PartyGSTIN))
	in.SupplierStateCode = strings.TrimSpace(in.SupplierStateCode)
	in.VehicleNumber = NormalizeVehicle(in.VehicleNumber)
	in.DriverRef = strings.TrimSpace(in.DriverRef)
	in.EWBNumber = strings.TrimSpace(in.EWBNumber)
	in.EWBDate = strings.TrimSpace(in.EWBDate)
	in.EWBValidUntil = strings.TrimSpace(in.EWBValidUntil)
	in.AttachmentHash = strings.ToLower(strings.TrimSpace(in.AttachmentHash))
	in.DocumentDate = strings.TrimSpace(in.DocumentDate)
	return in
}

// Validate rejects input that cannot be stored at all. Malformed document
// content is a finding, not an input error.
func (in Input) Validate() error {
	if !in.DocType.Valid() {
		return fmt.Errorf("%w: unsupported doc_type %q", ErrInvalidInput, in.DocType)
	}
	if strings.TrimSpace(in.DocumentNumber) == "" {
		return fmt.Errorf("%w: document_number is required", ErrInvalidInput)
	}
	return nil
}

// Facts are the lookups the service performs before evaluating the checks.
// Zero values mean "lookup not done / not available", which the checks treat
// honestly (unverified, never forged).
type Facts struct {
	Now time.Time
	// Tenant-scoped duplicate lookups.
	InvoiceFingerprintSeen bool
	PODHashSeen            bool
	// Cross-checks against the tenant's own masters.
	VehicleInMaster bool
	DriverInMaster  bool
	// External registry results. nil = not configured or unavailable.
	GSTINVerified   *bool
	GSTINStateCode  string
	GSTINNote       string
	VehicleVerified *bool
	VehicleNote     string
}

// Run is one immutable verification record: input, hashes, verdict and the
// per-check reasons. It is the audit trail.
type Run struct {
	ID       string `json:"id"`
	TenantID string `json:"tenant_id"`
	Input
	Fingerprint    string    `json:"fingerprint"`
	InputHash      string    `json:"input_hash"`
	Verdict        Verdict   `json:"verdict"`
	ExternalStatus string    `json:"external_status"`
	Findings       []Finding `json:"findings"`
	SubmittedBy    string    `json:"submitted_by,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

// Filter narrows the verification queue.
type Filter struct {
	Verdict string
	DocType string
	Search  string
	Limit   int
	Offset  int
}

// Fingerprint is the tenant-scoped duplicate key: invoice number + date +
// amount + party GSTIN. One tenant's invoice never collides with another's.
func Fingerprint(in Input) string {
	key := strings.Join([]string{
		normalizeDocNumber(in.DocumentNumber),
		strings.TrimSpace(in.DocumentDate),
		fmt.Sprintf("%.2f", in.TotalAmount),
		strings.ToUpper(strings.TrimSpace(in.PartyGSTIN)),
	}, "|")
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// InputHash hashes the whole normalized input so a stored run can be proven
// to match what was submitted.
func InputHash(in Input) string {
	b, err := json.Marshal(in.Normalize())
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// NormalizeVehicle upper-cases and strips spaces/dashes for master lookups.
func NormalizeVehicle(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, " ", "")
	return strings.ReplaceAll(s, "-", "")
}

func normalizeDocNumber(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	return strings.Join(strings.Fields(s), "")
}

// parseDate accepts YYYY-MM-DD and RFC3339 timestamps.
func parseDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{"2006-01-02", time.RFC3339, "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// invoiceNumberRe is the GST invoice-number shape: up to 16 chars, starting
// alphanumeric, then alphanumerics or / - .
var invoiceNumberRe = regexp.MustCompile(`^[A-Z0-9][A-Z0-9/-]{0,15}$`)

var (
	ewbNumberRe = regexp.MustCompile(`^\d{12}$`)
	sha256HexRe = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

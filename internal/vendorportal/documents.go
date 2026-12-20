package vendorportal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Document verification states mirror vendor_documents CHECK in 00215.
const (
	DocPending  = "PENDING"
	DocVerified = "VERIFIED"
	DocRejected = "REJECTED"
	DocExpired  = "EXPIRED"
)

// Expiry states are derived (not stored) for the UI badge and the sweep.
const (
	ExpiryNone        = "NO_EXPIRY"
	ExpiryValid       = "VALID"
	ExpirySoon        = "EXPIRING_SOON"
	ExpiryExpired     = "EXPIRED"
	expirySoonHorizon = 30 * 24 * time.Hour
)

var documentTypes = map[string]bool{
	"GST_CERTIFICATE": true, "PAN_CARD": true, "TRANSPORT_LICENSE": true, "INSURANCE": true,
	"AGREEMENT": true, "BANK_PROOF": true, "OTHER": true,
}

// VendorDocument is one compliance file uploaded by or for a vendor.
type VendorDocument struct {
	ID                 string
	TenantID           string
	VendorID           string
	DocumentType       string
	DocumentNumber     string
	FileURL            string
	IssuedAt           *time.Time
	ExpiresAt          *time.Time
	VerificationStatus string
	VerifiedBy         string
	VerifiedAt         *time.Time
	RejectionReason    string
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// DocumentInput is the portal upload payload.
type DocumentInput struct {
	DocumentType   string
	DocumentNumber string
	FileURL        string
	IssuedAt       *time.Time
	ExpiresAt      *time.Time
}

const documentColumns = `id, tenant_id, vendor_id, document_type, document_number, file_url,
	issued_at, expires_at, verification_status, COALESCE(verified_by,''), verified_at,
	rejection_reason, created_at, updated_at`

func scanDocument(r rowScanner) (VendorDocument, error) {
	var (
		d              VendorDocument
		issued, expiry sql.NullString
		verifiedAt     sql.NullTime
	)
	err := r.Scan(&d.ID, &d.TenantID, &d.VendorID, &d.DocumentType, &d.DocumentNumber, &d.FileURL,
		&issued, &expiry, &d.VerificationStatus, &d.VerifiedBy, &verifiedAt,
		&d.RejectionReason, &d.CreatedAt, &d.UpdatedAt)
	if issued.Valid {
		d.IssuedAt = parseDate(issued.String)
	}
	if expiry.Valid {
		d.ExpiresAt = parseDate(expiry.String)
	}
	if verifiedAt.Valid {
		t := verifiedAt.Time
		d.VerifiedAt = &t
	}
	return d, err
}

// AddDocument stores a document for a vendor that belongs to the tenant.
func (s *Service) AddDocument(ctx context.Context, tenantID, vendorID string, in DocumentInput) (*VendorDocument, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	if _, err := s.GetVendor(ctx, tenantID, vendorID); err != nil {
		return nil, err
	}
	in.DocumentType = strings.ToUpper(clean(in.DocumentType))
	if !documentTypes[in.DocumentType] {
		return nil, fmt.Errorf("%w: unknown document type %q", ErrInvalidInput, in.DocumentType)
	}
	if in.IssuedAt != nil && in.ExpiresAt != nil && in.ExpiresAt.Before(*in.IssuedAt) {
		return nil, fmt.Errorf("%w: expiry cannot be before issue date", ErrInvalidInput)
	}
	id := newID()
	now := nowUTC()
	status := DocPending
	if in.ExpiresAt != nil && in.ExpiresAt.Before(now) {
		status = DocExpired
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO vendor_documents (id, tenant_id, vendor_id, document_type, document_number,
			file_url, issued_at, expires_at, verification_status, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		id, tenantID, vendorID, in.DocumentType, clean(in.DocumentNumber), clean(in.FileURL),
		nullableDate(in.IssuedAt), nullableDate(in.ExpiresAt), status, now, now)
	if err != nil {
		return nil, fmt.Errorf("add vendor document: %w", err)
	}
	return s.GetDocument(ctx, tenantID, vendorID, id)
}

// GetDocument is tenant- and vendor-scoped: an id from another vendor is
// ErrNotFound, which is what keeps cross-vendor uploads readable only by owner.
func (s *Service) GetDocument(ctx context.Context, tenantID, vendorID, docID string) (*VendorDocument, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT `+documentColumns+` FROM vendor_documents WHERE id=$1 AND tenant_id=$2 AND vendor_id=$3`,
		docID, tenantID, vendorID)
	d, err := scanDocument(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get vendor document: %w", err)
	}
	return &d, nil
}

// ListDocuments returns a vendor's documents inside the tenant.
func (s *Service) ListDocuments(ctx context.Context, tenantID, vendorID string) ([]VendorDocument, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+documentColumns+` FROM vendor_documents
		 WHERE tenant_id=$1 AND vendor_id=$2 ORDER BY created_at DESC`, tenantID, vendorID)
	if err != nil {
		return nil, fmt.Errorf("list vendor documents: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []VendorDocument
	for rows.Next() {
		d, err := scanDocument(rows)
		if err != nil {
			return nil, fmt.Errorf("scan vendor document: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ReviewDocument moves a pending document to verified or rejected.
func (s *Service) ReviewDocument(ctx context.Context, tenantID, vendorID, docID, reviewerID, status, reason string) error {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return err
	}
	status = strings.ToUpper(clean(status))
	if status != DocVerified && status != DocRejected {
		return fmt.Errorf("%w: review status must be VERIFIED or REJECTED", ErrInvalidInput)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE vendor_documents SET verification_status=$1, verified_by=$2, verified_at=$3,
			rejection_reason=$4, updated_at=$5
		WHERE id=$6 AND tenant_id=$7 AND vendor_id=$8 AND verification_status != $9`,
		status, reviewerID, nowUTC(), clean(reason), nowUTC(), docID, tenantID, vendorID, DocExpired)
	if err != nil {
		return fmt.Errorf("review vendor document: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SweepExpiredDocuments marks pending/verified documents whose expiry date
// has passed. Scoped to one tenant so a sweep for tenant A can never touch
// tenant B's documents.
func (s *Service) SweepExpiredDocuments(ctx context.Context, tenantID string, now time.Time) (int64, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE vendor_documents SET verification_status=$1, updated_at=$2
		WHERE tenant_id=$3 AND expires_at IS NOT NULL AND expires_at < $4
			AND verification_status IN ($5,$6)`,
		DocExpired, nowUTC(), tenantID, now.Format("2006-01-02"), DocPending, DocVerified)
	if err != nil {
		return 0, fmt.Errorf("sweep vendor documents: %w", err)
	}
	return res.RowsAffected()
}

// SweepExpiredDocumentsAllTenants is the background-worker entry point: it
// discovers only tenants that actually have an expiring document and then
// reuses the tenant-scoped sweep for each. No request tenant is needed.
func (s *Service) SweepExpiredDocumentsAllTenants(ctx context.Context, now time.Time) (int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT tenant_id FROM vendor_documents
		WHERE expires_at IS NOT NULL AND expires_at < $1
			AND verification_status IN ($2,$3)`, now.Format("2006-01-02"), DocPending, DocVerified)
	if err != nil {
		return 0, fmt.Errorf("find expiring vendor documents: %w", err)
	}
	var tenants []string
	for rows.Next() {
		var tenantID string
		if err := rows.Scan(&tenantID); err != nil {
			_ = rows.Close()
			return 0, err
		}
		tenants = append(tenants, tenantID)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	var total int64
	for _, tenantID := range tenants {
		n, err := s.SweepExpiredDocuments(ctx, tenantID, now)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// ExpiryState derives the UI state for a document at a point in time.
func ExpiryState(d VendorDocument, now time.Time) string {
	if d.VerificationStatus == DocExpired {
		return ExpiryExpired
	}
	if d.ExpiresAt == nil {
		return ExpiryNone
	}
	if !d.ExpiresAt.After(now) {
		return ExpiryExpired
	}
	if d.ExpiresAt.Sub(now) <= expirySoonHorizon {
		return ExpirySoon
	}
	return ExpiryValid
}

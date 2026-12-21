package docverify

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Repository is the persistence seam. Every lookup is tenant-scoped: one
// tenant's invoices, POD hashes and masters are invisible to another.
type Repository interface {
	FingerprintSeen(ctx context.Context, tenantID, fingerprint string) (bool, error)
	PODHashSeen(ctx context.Context, tenantID, hash string) (bool, error)
	VehicleInMaster(ctx context.Context, tenantID, registration string) (bool, error)
	DriverInMaster(ctx context.Context, tenantID, ref string) (bool, error)

	CreateRun(ctx context.Context, run *Run) error
	GetRun(ctx context.Context, tenantID, id string) (*Run, error)
	ListRuns(ctx context.Context, tenantID string, f Filter) ([]Run, int, error)
}

// SQLRepository is the SQLite/Postgres implementation of Repository.
type SQLRepository struct {
	db *sql.DB
}

// NewSQLRepository wires the repository against the database.
func NewSQLRepository(db *sql.DB) *SQLRepository {
	return &SQLRepository{db: db}
}

// FingerprintSeen reports a prior invoice run with the same fingerprint
// inside this tenant only.
func (r *SQLRepository) FingerprintSeen(ctx context.Context, tenantID, fingerprint string) (bool, error) {
	return r.exists(ctx,
		`SELECT COUNT(*) FROM freight_document_verifications
		 WHERE tenant_id = $1 AND fingerprint = $2 AND doc_type = 'invoice'`,
		tenantID, fingerprint)
}

// PODHashSeen reports a reused POD attachment hash inside this tenant only.
func (r *SQLRepository) PODHashSeen(ctx context.Context, tenantID, hash string) (bool, error) {
	return r.exists(ctx,
		`SELECT COUNT(*) FROM freight_document_verifications
		 WHERE tenant_id = $1 AND attachment_hash = $2 AND attachment_hash != ''`,
		tenantID, hash)
}

// VehicleInMaster checks the tenant's own fleet register by registration or
// vehicle number (spaces/case normalised).
func (r *SQLRepository) VehicleInMaster(ctx context.Context, tenantID, registration string) (bool, error) {
	return r.exists(ctx,
		`SELECT COUNT(*) FROM vehicles
		 WHERE tenant_id = $1
		   AND (UPPER(REPLACE(registration_number, ' ', '')) = $2
		        OR UPPER(REPLACE(COALESCE(vehicle_number, ''), ' ', '')) = $2)`,
		tenantID, registration)
}

// DriverInMaster checks the tenant's driver master by id, driver_id or
// licence number.
func (r *SQLRepository) DriverInMaster(ctx context.Context, tenantID, ref string) (bool, error) {
	return r.exists(ctx,
		`SELECT COUNT(*) FROM drivers
		 WHERE tenant_id = $1 AND (id = $2 OR driver_id = $2 OR license_number = $2)`,
		tenantID, ref)
}

func (r *SQLRepository) exists(ctx context.Context, query string, args ...any) (bool, error) {
	var n int
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

const runColumns = `id, tenant_id, doc_type, document_number, document_date, party_gstin,
	supplier_state, vehicle_number, driver_ref, taxable_amount, tax_amount, line_total,
	total_amount, ewb_number, ewb_date, ewb_valid_until, attachment_hash, fingerprint,
	input_hash, verdict, external_status, findings_json, submitted_by, created_at`

// CreateRun appends one immutable verification record.
func (r *SQLRepository) CreateRun(ctx context.Context, run *Run) error {
	findings, err := json.Marshal(run.Findings)
	if err != nil {
		return err
	}
	if run.Findings == nil {
		findings = []byte("[]")
	}
	in := run.Input
	_, err = r.db.ExecContext(ctx, `INSERT INTO freight_document_verifications (
		id, tenant_id, doc_type, document_number, document_date, party_gstin,
		supplier_state, vehicle_number, driver_ref, taxable_amount, tax_amount, line_total,
		total_amount, ewb_number, ewb_date, ewb_valid_until, attachment_hash, fingerprint,
		input_hash, verdict, external_status, findings_json, submitted_by, created_at
	) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24)`,
		run.ID, run.TenantID, string(in.DocType), in.DocumentNumber, in.DocumentDate, in.PartyGSTIN,
		in.SupplierStateCode, in.VehicleNumber, in.DriverRef, in.TaxableAmount, in.TaxAmount, in.LineTotal,
		in.TotalAmount, in.EWBNumber, in.EWBDate, in.EWBValidUntil, in.AttachmentHash, run.Fingerprint,
		run.InputHash, string(run.Verdict), run.ExternalStatus, string(findings), run.SubmittedBy, run.CreatedAt,
	)
	return err
}

// GetRun reads one run inside the tenant; another tenant's id is ErrNotFound.
func (r *SQLRepository) GetRun(ctx context.Context, tenantID, id string) (*Run, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+runColumns+` FROM freight_document_verifications WHERE tenant_id = $1 AND id = $2`,
		tenantID, id)
	run, err := scanRun(row)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return run, nil
}

// ListRuns pages the tenant's verification queue.
func (r *SQLRepository) ListRuns(ctx context.Context, tenantID string, f Filter) ([]Run, int, error) {
	conditions := []string{"tenant_id = $1"}
	args := []any{tenantID}
	idx := 2
	if f.Verdict != "" {
		conditions = append(conditions, fmt.Sprintf("verdict = $%d", idx))
		args = append(args, f.Verdict)
		idx++
	}
	if f.DocType != "" {
		conditions = append(conditions, fmt.Sprintf("doc_type = $%d", idx))
		args = append(args, f.DocType)
		idx++
	}
	if f.Search != "" {
		conditions = append(conditions, fmt.Sprintf("(document_number LIKE $%d OR party_gstin LIKE $%d OR vehicle_number LIKE $%d)", idx, idx, idx))
		args = append(args, "%"+f.Search+"%")
	}
	where := "WHERE " + strings.Join(conditions, " AND ")

	var total int
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM freight_document_verifications "+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+runColumns+` FROM freight_document_verifications `+where+
			fmt.Sprintf(" ORDER BY created_at DESC LIMIT %d OFFSET %d", limit, offset), args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	var runs []Run
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, 0, err
		}
		runs = append(runs, *run)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return runs, total, nil
}

// scanner is satisfied by *sql.Row and *sql.Rows.
type scanner interface {
	Scan(dest ...any) error
}

func scanRun(s scanner) (*Run, error) {
	var (
		run          Run
		docType      string
		verdict      string
		findingsJSON string
		createdAt    time.Time
	)
	err := s.Scan(
		&run.ID, &run.TenantID, &docType, &run.DocumentNumber, &run.DocumentDate, &run.PartyGSTIN,
		&run.SupplierStateCode, &run.VehicleNumber, &run.DriverRef, &run.TaxableAmount, &run.TaxAmount, &run.LineTotal,
		&run.TotalAmount, &run.EWBNumber, &run.EWBDate, &run.EWBValidUntil, &run.AttachmentHash, &run.Fingerprint,
		&run.InputHash, &verdict, &run.ExternalStatus, &findingsJSON, &run.SubmittedBy, &createdAt,
	)
	if err != nil {
		return nil, err
	}
	run.DocType = DocType(docType)
	run.Verdict = Verdict(verdict)
	run.CreatedAt = createdAt
	if err := json.Unmarshal([]byte(findingsJSON), &run.Findings); err != nil {
		return nil, fmt.Errorf("docverify: decode findings for %s: %w", run.ID, err)
	}
	return &run, nil
}

package tyre

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// SQLRepository is the only RFIDRepository implementation.

func (r *SQLRepository) CreateRFIDReader(ctx context.Context, reader *RFIDReader) error {
	now := time.Now().UTC()
	if reader.CreatedAt.IsZero() {
		reader.CreatedAt = now
	}
	reader.UpdatedAt = now

	var facilityID any
	if reader.FacilityID != nil && *reader.FacilityID != "" {
		facilityID = *reader.FacilityID
	}

	_, err := r.db.ExecContext(ctx, `INSERT INTO tyre_rfid_readers (
		id, tenant_id, facility_id, code, reader_type, serial_number, status, created_at, updated_at
	) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		reader.ID, reader.TenantID, facilityID, reader.Code, reader.ReaderType,
		reader.SerialNumber, reader.Status, reader.CreatedAt, reader.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrRFIDReaderExists
		}
		return err
	}
	return nil
}

func (r *SQLRepository) GetRFIDReader(ctx context.Context, tenantID, readerID string) (*RFIDReader, error) {
	row := r.db.QueryRowContext(ctx, `SELECT
		id, tenant_id, facility_id, code, reader_type, serial_number, status, created_at, updated_at
	FROM tyre_rfid_readers WHERE tenant_id = $1 AND id = $2`, tenantID, readerID)

	var rd RFIDReader
	var facilityID sql.NullString
	err := row.Scan(&rd.ID, &rd.TenantID, &facilityID, &rd.Code, &rd.ReaderType,
		&rd.SerialNumber, &rd.Status, &rd.CreatedAt, &rd.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if facilityID.Valid {
		rd.FacilityID = &facilityID.String
	}
	return &rd, nil
}

func (r *SQLRepository) ListRFIDReaders(ctx context.Context, tenantID string) ([]RFIDReader, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT
		id, tenant_id, facility_id, code, reader_type, serial_number, status, created_at, updated_at
	FROM tyre_rfid_readers WHERE tenant_id = $1 ORDER BY code ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []RFIDReader
	for rows.Next() {
		var rd RFIDReader
		var facilityID sql.NullString
		if err := rows.Scan(&rd.ID, &rd.TenantID, &facilityID, &rd.Code, &rd.ReaderType,
			&rd.SerialNumber, &rd.Status, &rd.CreatedAt, &rd.UpdatedAt); err != nil {
			return nil, err
		}
		if facilityID.Valid {
			rd.FacilityID = &facilityID.String
		}
		out = append(out, rd)
	}
	return out, rows.Err()
}

func (r *SQLRepository) SetRFIDReaderStatus(ctx context.Context, tenantID, readerID, status string, now time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE tyre_rfid_readers
		SET status = $3, updated_at = $4
		WHERE tenant_id = $1 AND id = $2`, tenantID, readerID, status, now)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// BindRFIDTag retires the tyre's previous active tag and inserts the new one in
// one transaction. The partial unique indexes (active per EPC, active per tyre)
// are the final race guard.
func (r *SQLRepository) BindRFIDTag(ctx context.Context, tag *RFIDTag, now time.Time) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `UPDATE tyre_rfid_tags
		SET status = 'retired', unbound_at = $3
		WHERE tenant_id = $1 AND tyre_id = $2 AND status = 'active'`,
		tag.TenantID, tag.TyreID, now); err != nil {
		return err
	}

	var tid any
	if tag.TID != nil && *tag.TID != "" {
		tid = *tag.TID
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO tyre_rfid_tags (
		id, tenant_id, tyre_id, epc, tid, status, bound_at, created_at
	) VALUES ($1, $2, $3, $4, $5, 'active', $6, $6)`,
		tag.ID, tag.TenantID, tag.TyreID, tag.EPC, tid, now); err != nil {
		if isUniqueViolation(err) {
			return ErrRFIDTagEPCInUse
		}
		return err
	}

	return tx.Commit()
}

func (r *SQLRepository) ListRFIDTags(ctx context.Context, tenantID, tyreID string) ([]RFIDTag, error) {
	query := `SELECT id, tenant_id, tyre_id, epc, tid, status, bound_at, unbound_at, created_at
		FROM tyre_rfid_tags WHERE tenant_id = $1`
	args := []any{tenantID}
	if tyreID != "" {
		query += ` AND tyre_id = $2`
		args = append(args, tyreID)
	}
	query += ` ORDER BY bound_at DESC`

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []RFIDTag
	for rows.Next() {
		tag, err := scanRFIDTag(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *tag)
	}
	return out, rows.Err()
}

func (r *SQLRepository) RetireRFIDTag(ctx context.Context, tenantID, tagID string, now time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE tyre_rfid_tags
		SET status = 'retired', unbound_at = $3
		WHERE tenant_id = $1 AND id = $2 AND status = 'active'`, tenantID, tagID, now)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (r *SQLRepository) GetActiveRFIDTagByEPC(ctx context.Context, tenantID, epc string) (*RFIDTag, error) {
	row := r.db.QueryRowContext(ctx, `SELECT id, tenant_id, tyre_id, epc, tid, status, bound_at, unbound_at, created_at
		FROM tyre_rfid_tags
		WHERE tenant_id = $1 AND epc = $2 AND status = 'active'
		ORDER BY bound_at DESC LIMIT 1`, tenantID, epc)
	return scanRFIDTag(row)
}

func (r *SQLRepository) GetLatestRFIDTagByEPC(ctx context.Context, tenantID, epc string) (*RFIDTag, error) {
	row := r.db.QueryRowContext(ctx, `SELECT id, tenant_id, tyre_id, epc, tid, status, bound_at, unbound_at, created_at
		FROM tyre_rfid_tags
		WHERE tenant_id = $1 AND epc = $2
		ORDER BY bound_at DESC LIMIT 1`, tenantID, epc)
	return scanRFIDTag(row)
}

func (r *SQLRepository) InsertRFIDRead(ctx context.Context, read *RFIDRead) (bool, error) {
	if read.CreatedAt.IsZero() {
		read.CreatedAt = time.Now().UTC()
	}
	// (reader_id, epc, read_at) is the idempotency key: gateway retries collapse.
	res, err := r.db.ExecContext(ctx, `INSERT INTO tyre_rfid_reads (
		id, tenant_id, reader_id, epc, tyre_id, vehicle_id, read_at, direction,
		rssi, match_status, mismatch_reason, alert_id, created_at
	) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
	ON CONFLICT (reader_id, epc, read_at) DO NOTHING`,
		read.ID, read.TenantID, read.ReaderID, read.EPC, read.TyreID, read.VehicleID,
		read.ReadAt, read.Direction, read.RSSI, read.MatchStatus, nullIfEmptyString(read.MismatchReason),
		read.AlertID, read.CreatedAt)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

const rfidReadSelect = `SELECT
	rd.id, rd.tenant_id, rd.reader_id, COALESCE(rr.code, ''), rd.epc,
	rd.tyre_id, COALESCE(t.serial_number, ''), rd.vehicle_id, rd.read_at,
	rd.direction, rd.rssi, rd.match_status, COALESCE(rd.mismatch_reason, ''),
	rd.alert_id, rd.created_at
FROM tyre_rfid_reads rd
LEFT JOIN tyre_rfid_readers rr ON rr.id = rd.reader_id
LEFT JOIN tyres t ON t.id = rd.tyre_id`

func (r *SQLRepository) GetRFIDReadByKey(ctx context.Context, tenantID, readerID, epc string, readAt time.Time) (*RFIDRead, error) {
	row := r.db.QueryRowContext(ctx, rfidReadSelect+`
		WHERE rd.tenant_id = $1 AND rd.reader_id = $2 AND rd.epc = $3 AND rd.read_at = $4
		LIMIT 1`, tenantID, readerID, epc, readAt)
	return scanRFIDRead(row)
}

func (r *SQLRepository) SetRFIDReadAlert(ctx context.Context, tenantID, readID, alertID string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE tyre_rfid_reads
		SET alert_id = $3 WHERE tenant_id = $1 AND id = $2`, tenantID, readID, alertID)
	return err
}

func (r *SQLRepository) ListRFIDExceptions(ctx context.Context, tenantID string, limit, offset int) ([]RFIDRead, int, error) {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}

	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tyre_rfid_reads
		WHERE tenant_id = $1 AND match_status = 'mismatch'`, tenantID).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := r.db.QueryContext(ctx, rfidReadSelect+`
		WHERE rd.tenant_id = $1 AND rd.match_status = 'mismatch'
		ORDER BY rd.read_at DESC LIMIT $2 OFFSET $3`, tenantID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	var out []RFIDRead
	for rows.Next() {
		read, err := scanRFIDRead(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *read)
	}
	return out, total, rows.Err()
}

type rfidScannable interface {
	Scan(dest ...any) error
}

func scanRFIDTag(s rfidScannable) (*RFIDTag, error) {
	var tag RFIDTag
	var tid sql.NullString
	var unboundTime sql.NullTime
	err := s.Scan(&tag.ID, &tag.TenantID, &tag.TyreID, &tag.EPC, &tid, &tag.Status,
		&tag.BoundAt, &unboundTime, &tag.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if tid.Valid {
		tag.TID = &tid.String
	}
	if unboundTime.Valid {
		tag.UnboundAt = &unboundTime.Time
	}
	return &tag, nil
}

func scanRFIDRead(s rfidScannable) (*RFIDRead, error) {
	var read RFIDRead
	var tyreID, vehicleID, alertID sql.NullString
	var rssi sql.NullInt64
	err := s.Scan(&read.ID, &read.TenantID, &read.ReaderID, &read.ReaderCode, &read.EPC,
		&tyreID, &read.TyreSerial, &vehicleID, &read.ReadAt, &read.Direction, &rssi,
		&read.MatchStatus, &read.MismatchReason, &alertID, &read.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if tyreID.Valid {
		read.TyreID = &tyreID.String
	}
	if vehicleID.Valid {
		read.VehicleID = &vehicleID.String
	}
	if alertID.Valid {
		read.AlertID = &alertID.String
	}
	if rssi.Valid {
		v := int(rssi.Int64)
		read.RSSI = &v
	}
	return &read, nil
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") || strings.Contains(msg, "duplicate key")
}

func nullIfEmptyString(v string) any {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return v
}

package videotelematics

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"time"

	"github.com/google/uuid"
)

// rowScanner is satisfied by *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

const evidenceColumns = `id, tenant_id, event_id, vehicle_id, driver_id, trip_id,
	event_type, severity, event_time, clip_url, thumbnail_url,
	clip_sha256, thumbnail_sha256, snapshot_sha256, hash_scope,
	retention_class, legal_hold, legal_hold_reason, legal_hold_by, legal_hold_at,
	chain_head_hash, created_by, created_at`

func scanEvidence(row rowScanner) (*VideoEvidence, error) {
	var (
		e         VideoEvidence
		eventTime sql.NullTime
		holdAt    sql.NullTime
		legalHold int
	)
	if err := row.Scan(
		&e.ID, &e.TenantID, &e.EventID, &e.VehicleID, &e.DriverID, &e.TripID,
		&e.EventType, &e.Severity, &eventTime, &e.ClipURL, &e.ThumbnailURL,
		&e.ClipSHA256, &e.ThumbnailSHA256, &e.SnapshotSHA256, &e.HashScope,
		&e.RetentionClass, &legalHold, &e.LegalHoldReason, &e.LegalHoldBy, &holdAt,
		&e.ChainHeadHash, &e.CreatedBy, &e.CreatedAt,
	); err != nil {
		return nil, err
	}
	if eventTime.Valid {
		e.EventTime = &eventTime.Time
	}
	if holdAt.Valid {
		e.LegalHoldAt = &holdAt.Time
	}
	e.LegalHold = legalHold == 1
	return &e, nil
}

// CreateEvidenceWithChain inserts the immutable snapshot and its genesis
// custody entry in one transaction.
func (r *SQLRepository) CreateEvidenceWithChain(ctx context.Context, ev *VideoEvidence, detail string, at time.Time) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var eventTime, holdAt interface{}
	if ev.EventTime != nil {
		eventTime = *ev.EventTime
	}
	if ev.LegalHoldAt != nil {
		holdAt = *ev.LegalHoldAt
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO video_evidence (
		id, tenant_id, event_id, vehicle_id, driver_id, trip_id,
		event_type, severity, event_time, clip_url, thumbnail_url,
		clip_sha256, thumbnail_sha256, snapshot_sha256, hash_scope,
		retention_class, legal_hold, legal_hold_reason, legal_hold_by, legal_hold_at,
		chain_head_hash, created_by, created_at
	) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23)`,
		ev.ID, ev.TenantID, ev.EventID, ev.VehicleID, ev.DriverID, ev.TripID,
		ev.EventType, ev.Severity, eventTime, ev.ClipURL, ev.ThumbnailURL,
		ev.ClipSHA256, ev.ThumbnailSHA256, ev.SnapshotSHA256, ev.HashScope,
		ev.RetentionClass, boolInt(ev.LegalHold), ev.LegalHoldReason, ev.LegalHoldBy, holdAt,
		ev.ChainHeadHash, ev.CreatedBy, ev.CreatedAt,
	)
	if err != nil {
		return err
	}

	entry, err := appendChainTx(ctx, tx, ev.TenantID, ev.ID, EvidenceActionCreated, ev.CreatedBy, detail, at, EvidenceGenesisHash)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE video_evidence SET chain_head_hash = $3
		WHERE tenant_id = $1 AND id = $2`, ev.TenantID, ev.ID, entry.Hash); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	ev.ChainHeadHash = entry.Hash
	return nil
}

// GetEvidence returns one tenant-scoped evidence row (nil when absent).
func (r *SQLRepository) GetEvidence(ctx context.Context, tenantID, evidenceID string) (*VideoEvidence, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+evidenceColumns+` FROM video_evidence
		WHERE tenant_id = $1 AND id = $2`, tenantID, evidenceID)
	ev, err := scanEvidence(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return ev, err
}

// GetEvidenceByEvent returns the single snapshot archived for an event.
func (r *SQLRepository) GetEvidenceByEvent(ctx context.Context, tenantID, eventID string) (*VideoEvidence, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+evidenceColumns+` FROM video_evidence
		WHERE tenant_id = $1 AND event_id = $2`, tenantID, eventID)
	ev, err := scanEvidence(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return ev, err
}

// ListEvidence returns tenant-scoped evidence rows, newest first.
func (r *SQLRepository) ListEvidence(ctx context.Context, tenantID string, filter EvidenceFilter) ([]VideoEvidence, int, error) {
	where := `tenant_id = $1`
	args := []any{tenantID}
	if filter.EventID != "" {
		args = append(args, filter.EventID)
		where += ` AND event_id = $2`
	}
	if filter.LegalHold != nil {
		args = append(args, boolInt(*filter.LegalHold))
		where += ` AND legal_hold = $` + strconv.Itoa(len(args))
	}

	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM video_evidence WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	args = append(args, limit, offset)
	rows, err := r.db.QueryContext(ctx, `SELECT `+evidenceColumns+` FROM video_evidence WHERE `+where+`
		ORDER BY created_at DESC LIMIT $`+strconv.Itoa(len(args)-1)+` OFFSET $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	var out []VideoEvidence
	for rows.Next() {
		ev, err := scanEvidence(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *ev)
	}
	return out, total, rows.Err()
}

// AppendEvidenceChain adds one custody entry and advances the head.
func (r *SQLRepository) AppendEvidenceChain(ctx context.Context, tenantID, evidenceID, action, actor, detail string, at time.Time) (*EvidenceChainEntry, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var head string
	if err := tx.QueryRowContext(ctx, `SELECT chain_head_hash FROM video_evidence
		WHERE tenant_id = $1 AND id = $2`, tenantID, evidenceID).Scan(&head); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrEvidenceNotFound
		}
		return nil, err
	}
	entry, err := appendChainTx(ctx, tx, tenantID, evidenceID, action, actor, detail, at, head)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE video_evidence SET chain_head_hash = $3
		WHERE tenant_id = $1 AND id = $2`, tenantID, evidenceID, entry.Hash); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return entry, nil
}

func appendChainTx(ctx context.Context, tx *sql.Tx, tenantID, evidenceID, action, actor, detail string, at time.Time, prevHash string) (*EvidenceChainEntry, error) {
	var seq int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) + 1
		FROM video_evidence_chain WHERE evidence_id = $1`, evidenceID).Scan(&seq); err != nil {
		return nil, err
	}
	entry := &EvidenceChainEntry{
		ID:         uuid.NewString(),
		EvidenceID: evidenceID,
		TenantID:   tenantID,
		Seq:        seq,
		Action:     action,
		Actor:      actor,
		Detail:     detail,
		PrevHash:   prevHash,
		CreatedAt:  at,
	}
	entry.Hash = EvidenceChainHash(evidenceID, prevHash, seq, action, actor, detail, at)
	_, err := tx.ExecContext(ctx, `INSERT INTO video_evidence_chain
		(id, evidence_id, tenant_id, seq, action, actor, detail, prev_hash, hash, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		entry.ID, entry.EvidenceID, entry.TenantID, entry.Seq, entry.Action,
		entry.Actor, entry.Detail, entry.PrevHash, entry.Hash, entry.CreatedAt)
	if err != nil {
		return nil, err
	}
	return entry, nil
}

// ListEvidenceChain returns the chain in sequence order.
func (r *SQLRepository) ListEvidenceChain(ctx context.Context, tenantID, evidenceID string) ([]EvidenceChainEntry, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, evidence_id, tenant_id, seq, action, actor, detail, prev_hash, hash, created_at
		FROM video_evidence_chain WHERE tenant_id = $1 AND evidence_id = $2 ORDER BY seq ASC`, tenantID, evidenceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []EvidenceChainEntry
	for rows.Next() {
		var e EvidenceChainEntry
		if err := rows.Scan(&e.ID, &e.EvidenceID, &e.TenantID, &e.Seq, &e.Action, &e.Actor,
			&e.Detail, &e.PrevHash, &e.Hash, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// SetEvidenceHold places/releases a legal hold and records it in the chain in
// one transaction. Returns nil when the evidence is not in this tenant.
func (r *SQLRepository) SetEvidenceHold(ctx context.Context, tenantID, evidenceID string, hold bool, reason, actor string, at time.Time) (*VideoEvidence, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx, `SELECT `+evidenceColumns+` FROM video_evidence
		WHERE tenant_id = $1 AND id = $2`, tenantID, evidenceID)
	ev, err := scanEvidence(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if ev.LegalHold == hold {
		return ev, nil
	}

	retention := RetentionEvidence
	if hold {
		retention = RetentionLegalHold
	}
	var holdAt interface{}
	if hold {
		holdAt = at
		ev.LegalHoldReason = reason
		ev.LegalHoldBy = actor
		ev.LegalHoldAt = &at
	} else {
		ev.LegalHoldReason = ""
		ev.LegalHoldBy = ""
		ev.LegalHoldAt = nil
	}
	ev.LegalHold = hold
	ev.RetentionClass = retention

	if _, err := tx.ExecContext(ctx, `UPDATE video_evidence
		SET legal_hold = $3, legal_hold_reason = $4, legal_hold_by = $5, legal_hold_at = $6,
			retention_class = $7
		WHERE tenant_id = $1 AND id = $2`,
		tenantID, evidenceID, boolInt(hold), ev.LegalHoldReason, ev.LegalHoldBy, holdAt, retention); err != nil {
		return nil, err
	}

	action := EvidenceActionHoldReleased
	if hold {
		action = EvidenceActionHoldPlaced
	}
	detail, _ := json.Marshal(map[string]interface{}{"hold": hold, "reason": reason, "retention_class": retention})
	entry, err := appendChainTx(ctx, tx, tenantID, evidenceID, action, actor, string(detail), at, ev.ChainHeadHash)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE video_evidence SET chain_head_hash = $3
		WHERE tenant_id = $1 AND id = $2`, tenantID, evidenceID, entry.Hash); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	ev.ChainHeadHash = entry.Hash
	return ev, nil
}

// CreateEvidenceExport appends the export audit row.
func (r *SQLRepository) CreateEvidenceExport(ctx context.Context, export *EvidenceExport) error {
	ids, err := json.Marshal(export.EvidenceIDs)
	if err != nil {
		return err
	}
	if export.CreatedAt.IsZero() {
		export.CreatedAt = time.Now().UTC()
	}
	_, err = r.db.ExecContext(ctx, `INSERT INTO video_evidence_exports
		(id, tenant_id, evidence_ids, format, manifest_sha256, archive_sha256, exported_by, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		export.ID, export.TenantID, string(ids), export.Format,
		export.ManifestSHA256, export.ArchiveSHA256, export.ExportedBy, export.CreatedAt)
	return err
}

// GetTripAssignedDriver returns the trip's assigned driver. found=false means
// no trip row exists in this tenant (never confused with an unassigned trip).
func (r *SQLRepository) GetTripAssignedDriver(ctx context.Context, tenantID, tripID string) (*string, bool, error) {
	var driver sql.NullString
	err := r.db.QueryRowContext(ctx, `SELECT driver_id FROM trips WHERE tenant_id = $1 AND id = $2`,
		tenantID, tripID).Scan(&driver)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !driver.Valid || driver.String == "" {
		return nil, true, nil
	}
	return &driver.String, true, nil
}

// UpsertFaceMatchAssessment stores the driver/trip comparison and, when sent
// by the camera, the opaque embedding. It never stores a biometric verdict.
func (r *SQLRepository) UpsertFaceMatchAssessment(ctx context.Context, a *FaceMatchAssessment) error {
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now().UTC()
	}
	var embedding interface{}
	if len(a.FaceEmbedding) > 0 {
		b, err := json.Marshal(a.FaceEmbedding)
		if err != nil {
			return err
		}
		embedding = string(b)
	}
	_, err := r.db.ExecContext(ctx, `INSERT INTO video_face_match_assessments
		(event_id, tenant_id, driver_id, trip_id, trip_driver_id, driver_mismatch, reason,
		 face_embedding, face_embedding_dim, face_embedding_model, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		ON CONFLICT (event_id) DO UPDATE SET
			driver_id = EXCLUDED.driver_id,
			trip_id = EXCLUDED.trip_id,
			trip_driver_id = EXCLUDED.trip_driver_id,
			driver_mismatch = EXCLUDED.driver_mismatch,
			reason = EXCLUDED.reason,
			face_embedding = EXCLUDED.face_embedding,
			face_embedding_dim = EXCLUDED.face_embedding_dim,
			face_embedding_model = EXCLUDED.face_embedding_model`,
		a.EventID, a.TenantID, a.DriverID, a.TripID, a.TripDriverID, boolInt(a.DriverMismatch), a.Reason,
		embedding, a.FaceEmbeddingDim, a.FaceEmbeddingModel, a.CreatedAt)
	return err
}

// GetFaceMatchAssessment returns the tenant-scoped assessment (nil if absent).
func (r *SQLRepository) GetFaceMatchAssessment(ctx context.Context, tenantID, eventID string) (*FaceMatchAssessment, error) {
	var (
		a         FaceMatchAssessment
		mismatch  int
		embedding sql.NullString
	)
	err := r.db.QueryRowContext(ctx, `SELECT event_id, tenant_id, driver_id, trip_id, trip_driver_id,
		driver_mismatch, reason, face_embedding, face_embedding_dim, face_embedding_model, created_at
		FROM video_face_match_assessments WHERE tenant_id = $1 AND event_id = $2`,
		tenantID, eventID).Scan(
		&a.EventID, &a.TenantID, &a.DriverID, &a.TripID, &a.TripDriverID,
		&mismatch, &a.Reason, &embedding, &a.FaceEmbeddingDim, &a.FaceEmbeddingModel, &a.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.DriverMismatch = mismatch == 1
	a.BiometricMatch = false
	a.Note = FaceMatchNote
	if embedding.Valid && embedding.String != "" {
		if err := json.Unmarshal([]byte(embedding.String), &a.FaceEmbedding); err != nil {
			return nil, err
		}
	}
	return &a, nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

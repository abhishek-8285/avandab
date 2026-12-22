package videotelematics

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Evidence archive errors.
var (
	ErrSafetyEventNotFound  = errors.New("video telematics: safety event not found")
	ErrEvidenceNotFound     = errors.New("video telematics: evidence not found")
	ErrNoEvidenceSelected   = errors.New("video telematics: at least one evidence id is required")
	ErrLegalHoldReason      = errors.New("video telematics: legal_hold_reason is required to place a hold")
	ErrInvalidFaceEmbedding = errors.New("video telematics: face_embedding must be finite numbers and at most 1024 dimensions")
)

// EvidenceGenesisHash starts every custody chain.
const EvidenceGenesisHash = "0000000000000000000000000000000000000000000000000000000000000000"

// Evidence retention classes (exported to insurers/authorities as metadata).
const (
	RetentionEvidence  = "EVIDENCE"
	RetentionLegalHold = "LEGAL_HOLD"
	RetentionInsurance = "INSURANCE"
	RetentionAuthority = "AUTHORITY"
)

// Custody chain actions.
const (
	EvidenceActionCreated      = "CREATED"
	EvidenceActionHoldPlaced   = "HOLD_PLACED"
	EvidenceActionHoldReleased = "HOLD_RELEASED"
	EvidenceActionExported     = "EXPORTED"
)

// EvidenceHashScopeReference is the only hash scope shipped today: SHA-256
// covers the stored clip/thumbnail reference strings and the metadata
// snapshot, not the media bytes (media stays at the device/partner URL).
const EvidenceHashScopeReference = "REFERENCE"

// VideoEvidence is an immutable snapshot of a safety event's media
// references plus its custody state (migration 00235).
type VideoEvidence struct {
	ID              string     `json:"id"`
	TenantID        string     `json:"tenant_id"`
	EventID         string     `json:"event_id"`
	VehicleID       string     `json:"vehicle_id"`
	DriverID        *string    `json:"driver_id,omitempty"`
	TripID          *string    `json:"trip_id,omitempty"`
	EventType       string     `json:"event_type"`
	Severity        string     `json:"severity"`
	EventTime       *time.Time `json:"event_time,omitempty"`
	ClipURL         string     `json:"clip_url"`
	ThumbnailURL    string     `json:"thumbnail_url"`
	ClipSHA256      string     `json:"clip_sha256"`
	ThumbnailSHA256 string     `json:"thumbnail_sha256"`
	SnapshotSHA256  string     `json:"snapshot_sha256"`
	HashScope       string     `json:"hash_scope"`
	RetentionClass  string     `json:"retention_class"`
	LegalHold       bool       `json:"legal_hold"`
	LegalHoldReason string     `json:"legal_hold_reason"`
	LegalHoldBy     string     `json:"legal_hold_by"`
	LegalHoldAt     *time.Time `json:"legal_hold_at,omitempty"`
	ChainHeadHash   string     `json:"chain_head_hash"`
	CreatedBy       string     `json:"created_by"`
	CreatedAt       time.Time  `json:"created_at"`
}

// ClipHashShort is the template-safe truncated clip hash.
func (e VideoEvidence) ClipHashShort() string { return shortHash(e.ClipSHA256) }

// SnapshotHashShort is the template-safe truncated snapshot hash.
func (e VideoEvidence) SnapshotHashShort() string { return shortHash(e.SnapshotSHA256) }

func shortHash(h string) string {
	if len(h) <= 12 {
		return h
	}
	return h[:12]
}

// EvidenceChainEntry is one append-only custody record. Hash covers
// (evidence id, prev hash, seq, timestamp, action, actor, detail).
type EvidenceChainEntry struct {
	ID         string    `json:"id"`
	EvidenceID string    `json:"evidence_id"`
	TenantID   string    `json:"tenant_id"`
	Seq        int       `json:"seq"`
	Action     string    `json:"action"`
	Actor      string    `json:"actor"`
	Detail     string    `json:"detail"`
	PrevHash   string    `json:"prev_hash"`
	Hash       string    `json:"hash"`
	CreatedAt  time.Time `json:"created_at"`
}

// EvidenceBundle is one evidence record with its verified custody chain.
type EvidenceBundle struct {
	Evidence   VideoEvidence        `json:"evidence"`
	Chain      []EvidenceChainEntry `json:"chain"`
	ChainValid bool                 `json:"chain_valid"`
}

// EvidenceFilter narrows the evidence list.
type EvidenceFilter struct {
	EventID   string `json:"event_id"`
	LegalHold *bool  `json:"legal_hold,omitempty"`
	Limit     int    `json:"limit"`
	Offset    int    `json:"offset"`
}

// EvidenceExport is the audit row for one handed-out manifest/zip.
type EvidenceExport struct {
	ID             string    `json:"id"`
	TenantID       string    `json:"tenant_id"`
	EvidenceIDs    []string  `json:"evidence_ids"`
	Format         string    `json:"format"`
	ManifestSHA256 string    `json:"manifest_sha256"`
	ArchiveSHA256  string    `json:"archive_sha256"`
	ExportedBy     string    `json:"exported_by"`
	CreatedAt      time.Time `json:"created_at"`
}

// LegalHoldInput places or releases a hold. Holds block the retention purge.
type LegalHoldInput struct {
	Hold   bool   `json:"hold"`
	Reason string `json:"reason"`
	Actor  string `json:"actor"`
}

// EvidenceExportInput selects evidence for one export.
type EvidenceExportInput struct {
	EvidenceIDs []string `json:"evidence_ids"`
	ExportedBy  string   `json:"exported_by"`
}

// EvidenceManifest is the machine-readable half of an export. ManifestSHA256
// is the SHA-256 of the manifest with this field blank, so a receiver can
// verify it by re-hashing (the field cannot contain its own hash).
type EvidenceManifest struct {
	Format         string           `json:"format"`
	ExportID       string           `json:"export_id"`
	TenantID       string           `json:"tenant_id"`
	ExportedBy     string           `json:"exported_by"`
	GeneratedAt    time.Time        `json:"generated_at"`
	HashScope      string           `json:"hash_scope"`
	MediaNote      string           `json:"media_note"`
	Evidence       []EvidenceBundle `json:"evidence"`
	ManifestSHA256 string           `json:"manifest_sha256"`
}

// EvidenceManifestFormat identifies the export schema.
const EvidenceManifestFormat = "avandab-evidence-manifest/v1"

// EvidenceMediaNote documents what the hashes do and do not attest.
const EvidenceMediaNote = "SHA-256 hashes cover the stored clip/thumbnail reference strings and event metadata snapshot, not the media bytes; media remains at the original device/partner URL. Custody chain hashes cover every archive/hold/export action."

// Face-match assessment reasons (non-biometric: assignment records only).
const (
	FaceMatchReasonMatch                = "DRIVER_MATCHES_TRIP"
	FaceMatchReasonNoDriver             = "NO_DRIVER_ON_EVENT"
	FaceMatchReasonDriverTripMismatch   = "DRIVER_TRIP_MISMATCH"
	FaceMatchReasonNoTrip               = "NO_TRIP_TO_COMPARE"
	FaceMatchReasonTripNotFound         = "TRIP_NOT_FOUND"
	FaceMatchReasonTripDriverUnassigned = "TRIP_DRIVER_UNASSIGNED"
)

// FaceMatchNote is attached to every assessment so no consumer can mistake
// the stored embedding for a biometric identity match.
const FaceMatchNote = "non-biometric: driver_mismatch compares event driver vs trip assignment records. A camera face embedding is stored as opaque data for a future separately-authorized comparison; this platform performs no face recognition and asserts no identity."

// MaxFaceEmbeddingDim bounds the opaque vector we are willing to store.
const MaxFaceEmbeddingDim = 1024

// FaceMatchAssessment is the per-event accountability record. BiometricMatch
// and Note are computed on read and are always false / FaceMatchNote.
type FaceMatchAssessment struct {
	EventID            string    `json:"event_id"`
	TenantID           string    `json:"tenant_id"`
	DriverID           *string   `json:"driver_id,omitempty"`
	TripID             *string   `json:"trip_id,omitempty"`
	TripDriverID       *string   `json:"trip_driver_id,omitempty"`
	DriverMismatch     bool      `json:"driver_mismatch"`
	Reason             string    `json:"reason"`
	FaceEmbedding      []float64 `json:"face_embedding,omitempty"`
	FaceEmbeddingDim   int       `json:"face_embedding_dim"`
	FaceEmbeddingModel string    `json:"face_embedding_model"`
	BiometricMatch     bool      `json:"biometric_match"`
	Note               string    `json:"note"`
	CreatedAt          time.Time `json:"created_at"`
}

// DriverMismatch is what the alerts pipeline receives.
type DriverMismatch struct {
	TenantID     string
	EventID      string
	VehicleID    string
	DriverID     string
	TripDriverID string
	Reason       string
}

// MismatchAlerter feeds driver mismatch findings into the canonical alerts
// pipeline. It is optional: the assessment row is the durable record.
type MismatchAlerter interface {
	RaiseDriverMismatch(ctx context.Context, m DriverMismatch) error
}

// ---------------------------------------------------------------------------
// Hashing
// ---------------------------------------------------------------------------

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// hashReference hashes a stored media reference; empty stays empty so a
// missing clip is never presented as a hash of real content.
func hashReference(ref string) string {
	if ref == "" {
		return ""
	}
	return sha256Hex([]byte(ref))
}

type evidenceSnapshot struct {
	EventID      string     `json:"event_id"`
	VehicleID    string     `json:"vehicle_id"`
	DriverID     *string    `json:"driver_id"`
	TripID       *string    `json:"trip_id"`
	EventType    string     `json:"event_type"`
	Severity     string     `json:"severity"`
	EventTime    *time.Time `json:"event_time"`
	ClipURL      string     `json:"clip_url"`
	ThumbnailURL string     `json:"thumbnail_url"`
}

func snapshotOf(e *VideoEvidence) evidenceSnapshot {
	return evidenceSnapshot{
		EventID: e.EventID, VehicleID: e.VehicleID, DriverID: e.DriverID, TripID: e.TripID,
		EventType: e.EventType, Severity: e.Severity, EventTime: e.EventTime,
		ClipURL: e.ClipURL, ThumbnailURL: e.ThumbnailURL,
	}
}

// EvidenceSnapshotHash recomputes the metadata snapshot digest.
func EvidenceSnapshotHash(e *VideoEvidence) (string, error) {
	payload, err := json.Marshal(snapshotOf(e))
	if err != nil {
		return "", err
	}
	return sha256Hex(payload), nil
}

// EvidenceChainHash is the custody entry digest. Timestamps are hashed at
// second precision so a database round-trip cannot change the value.
func EvidenceChainHash(evidenceID, prevHash string, seq int, action, actor, detail string, at time.Time) string {
	payload, _ := json.Marshal([]interface{}{evidenceID, prevHash, seq, at.UTC().Unix(), action, actor, detail})
	return sha256Hex(payload)
}

// VerifyEvidenceChain recomputes every link and checks the head matches the
// evidence record. A tampered entry, reordered chain or stale head fails.
func VerifyEvidenceChain(e VideoEvidence, chain []EvidenceChainEntry) bool {
	prev := EvidenceGenesisHash
	for i, entry := range chain {
		if entry.EvidenceID != e.ID || entry.Seq != i+1 || entry.PrevHash != prev {
			return false
		}
		want := EvidenceChainHash(e.ID, prev, entry.Seq, entry.Action, entry.Actor, entry.Detail, entry.CreatedAt)
		if entry.Hash != want {
			return false
		}
		prev = entry.Hash
	}
	return prev == e.ChainHeadHash
}

// ---------------------------------------------------------------------------
// Service: evidence archive, holds, export
// ---------------------------------------------------------------------------

// ArchiveEvidence snapshots a reviewed/flagged event's media references into
// the evidence archive. Idempotent: one immutable snapshot per event.
func (s *Service) ArchiveEvidence(ctx context.Context, tenantID, eventID, createdBy string) (*VideoEvidence, error) {
	if existing, err := s.repo.GetEvidenceByEvent(ctx, tenantID, eventID); err != nil {
		return nil, err
	} else if existing != nil {
		return existing, nil
	}

	event, err := s.repo.GetSafetyEvent(ctx, tenantID, eventID)
	if err != nil {
		return nil, err
	}
	if event == nil {
		return nil, ErrSafetyEventNotFound
	}

	now := time.Now().UTC()
	ev := &VideoEvidence{
		ID:              uuid.NewString(),
		TenantID:        tenantID,
		EventID:         event.ID,
		VehicleID:       event.VehicleID,
		DriverID:        event.DriverID,
		TripID:          event.TripID,
		EventType:       event.EventType,
		Severity:        event.Severity,
		EventTime:       &event.EventTime,
		ClipURL:         event.MediaClipURL,
		ThumbnailURL:    event.ThumbnailURL,
		ClipSHA256:      hashReference(event.MediaClipURL),
		ThumbnailSHA256: hashReference(event.ThumbnailURL),
		HashScope:       EvidenceHashScopeReference,
		RetentionClass:  RetentionEvidence,
		ChainHeadHash:   EvidenceGenesisHash,
		CreatedBy:       createdBy,
		CreatedAt:       now,
	}
	digest, err := EvidenceSnapshotHash(ev)
	if err != nil {
		return nil, err
	}
	ev.SnapshotSHA256 = digest

	detail, err := json.Marshal(map[string]interface{}{
		"snapshot_sha256":  digest,
		"clip_sha256":      ev.ClipSHA256,
		"thumbnail_sha256": ev.ThumbnailSHA256,
		"hash_scope":       ev.HashScope,
		"event_type":       ev.EventType,
		"severity":         ev.Severity,
	})
	if err != nil {
		return nil, err
	}

	if err := s.repo.CreateEvidenceWithChain(ctx, ev, string(detail), now); err != nil {
		// A concurrent archive won the UNIQUE(event_id) race: return its row.
		if existing, getErr := s.repo.GetEvidenceByEvent(ctx, tenantID, eventID); getErr == nil && existing != nil {
			return existing, nil
		}
		return nil, err
	}
	return ev, nil
}

// ListEvidence returns tenant-scoped archive rows.
func (s *Service) ListEvidence(ctx context.Context, tenantID string, filter EvidenceFilter) ([]VideoEvidence, int, error) {
	return s.repo.ListEvidence(ctx, tenantID, filter)
}

// GetEvidence returns one archive row with its custody chain and verification
// result. A cross-tenant id is indistinguishable from a missing one (nil,nil).
func (s *Service) GetEvidence(ctx context.Context, tenantID, evidenceID string) (*EvidenceBundle, error) {
	ev, err := s.repo.GetEvidence(ctx, tenantID, evidenceID)
	if err != nil || ev == nil {
		return nil, err
	}
	chain, err := s.repo.ListEvidenceChain(ctx, tenantID, evidenceID)
	if err != nil {
		return nil, err
	}
	return &EvidenceBundle{Evidence: *ev, Chain: chain, ChainValid: VerifyEvidenceChain(*ev, chain)}, nil
}

// SetEvidenceLegalHold places or releases a hold. A held record is skipped by
// the retention purge and its chain records who did it and why.
func (s *Service) SetEvidenceLegalHold(ctx context.Context, tenantID, evidenceID string, in LegalHoldInput) (*VideoEvidence, error) {
	if in.Hold && strings.TrimSpace(in.Reason) == "" {
		return nil, ErrLegalHoldReason
	}
	ev, err := s.repo.SetEvidenceHold(ctx, tenantID, evidenceID, in.Hold, in.Reason, in.Actor, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if ev == nil {
		return nil, ErrEvidenceNotFound
	}
	return ev, nil
}

// ExportEvidence builds a zip (manifest.json + one chain file per evidence)
// for insurers/authorities and writes the export log row first, so a file is
// never handed out unlogged.
func (s *Service) ExportEvidence(ctx context.Context, tenantID string, in EvidenceExportInput) ([]byte, string, error) {
	ids := uniqueStrings(in.EvidenceIDs)
	if len(ids) == 0 {
		return nil, "", ErrNoEvidenceSelected
	}

	bundles := make([]EvidenceBundle, 0, len(ids))
	for _, id := range ids {
		bundle, err := s.GetEvidence(ctx, tenantID, id)
		if err != nil {
			return nil, "", err
		}
		if bundle == nil {
			return nil, "", ErrEvidenceNotFound
		}
		bundles = append(bundles, *bundle)
	}

	now := time.Now().UTC()
	exportID := uuid.NewString()
	manifest := EvidenceManifest{
		Format:      EvidenceManifestFormat,
		ExportID:    exportID,
		TenantID:    tenantID,
		ExportedBy:  in.ExportedBy,
		GeneratedAt: now,
		HashScope:   EvidenceHashScopeReference,
		MediaNote:   EvidenceMediaNote,
		Evidence:    bundles,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, "", err
	}
	manifestHash := sha256Hex(manifestBytes)
	// Embed the hash of the manifest-with-blank-field so a receiver can verify
	// by blanking manifest_sha256 and re-hashing.
	manifest.ManifestSHA256 = manifestHash
	manifestBytes, err = json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, "", err
	}

	export := &EvidenceExport{
		ID:             exportID,
		TenantID:       tenantID,
		EvidenceIDs:    ids,
		Format:         "ZIP",
		ManifestSHA256: manifestHash,
		ExportedBy:     in.ExportedBy,
		CreatedAt:      now,
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if err := addZipFile(zw, "manifest.json", manifestBytes); err != nil {
		return nil, "", err
	}
	for _, bundle := range bundles {
		chainBytes, err := json.MarshalIndent(bundle, "", "  ")
		if err != nil {
			return nil, "", err
		}
		if err := addZipFile(zw, "evidence/"+bundle.Evidence.ID+".json", chainBytes); err != nil {
			return nil, "", err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, "", err
	}
	export.ArchiveSHA256 = sha256Hex(buf.Bytes())

	if err := s.repo.CreateEvidenceExport(ctx, export); err != nil {
		return nil, "", err
	}
	for _, bundle := range bundles {
		detail, _ := json.Marshal(map[string]string{"export_id": exportID, "manifest_sha256": manifestHash})
		if _, err := s.repo.AppendEvidenceChain(ctx, tenantID, bundle.Evidence.ID, EvidenceActionExported, in.ExportedBy, string(detail), now); err != nil {
			return nil, "", err
		}
	}

	return buf.Bytes(), "evidence-" + exportID + ".zip", nil
}

func addZipFile(zw *zip.Writer, name string, data []byte) error {
	f, err := zw.Create(name)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return err
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// GetFaceMatchAssessment returns the tenant-scoped assessment for an event.
func (s *Service) GetFaceMatchAssessment(ctx context.Context, tenantID, eventID string) (*FaceMatchAssessment, error) {
	a, err := s.repo.GetFaceMatchAssessment(ctx, tenantID, eventID)
	if err != nil || a == nil {
		return nil, err
	}
	a.BiometricMatch = false
	a.Note = FaceMatchNote
	return a, nil
}

// assessFaceMatch is the honest, non-biometric accountability step: compare the
// event's driver with the trip's assigned driver and store any camera-provided
// embedding as opaque data. It never claims the embedding matched anyone.
func (s *Service) assessFaceMatch(ctx context.Context, tenantID string, event *VideoSafetyEvent, in *IngestSafetyEventInput) (*FaceMatchAssessment, error) {
	a := &FaceMatchAssessment{
		EventID:  event.ID,
		TenantID: tenantID,
		DriverID: event.DriverID,
		TripID:   event.TripID,
	}

	if len(in.FaceEmbedding) > 0 {
		if err := validateFaceEmbedding(in.FaceEmbedding); err != nil {
			return nil, err
		}
		a.FaceEmbedding = in.FaceEmbedding
		a.FaceEmbeddingDim = len(in.FaceEmbedding)
		a.FaceEmbeddingModel = in.FaceEmbeddingModel
	}

	switch {
	case event.DriverID == nil || strings.TrimSpace(*event.DriverID) == "":
		a.DriverMismatch = true
		a.Reason = FaceMatchReasonNoDriver
	case event.TripID == nil || strings.TrimSpace(*event.TripID) == "":
		a.Reason = FaceMatchReasonNoTrip
	default:
		tripDriver, found, err := s.repo.GetTripAssignedDriver(ctx, tenantID, *event.TripID)
		if err != nil {
			return nil, err
		}
		switch {
		case !found:
			a.Reason = FaceMatchReasonTripNotFound
		case tripDriver == nil:
			a.Reason = FaceMatchReasonTripDriverUnassigned
		default:
			a.TripDriverID = tripDriver
			if *tripDriver != *event.DriverID {
				a.DriverMismatch = true
				a.Reason = FaceMatchReasonDriverTripMismatch
			} else {
				a.Reason = FaceMatchReasonMatch
			}
		}
	}

	if err := s.repo.UpsertFaceMatchAssessment(ctx, a); err != nil {
		return nil, err
	}

	if a.DriverMismatch && s.alerter != nil {
		m := DriverMismatch{
			TenantID:  tenantID,
			EventID:   event.ID,
			VehicleID: event.VehicleID,
			Reason:    a.Reason,
		}
		if event.DriverID != nil {
			m.DriverID = *event.DriverID
		}
		if a.TripDriverID != nil {
			m.TripDriverID = *a.TripDriverID
		}
		// Best-effort: the assessment row is the durable record; an alert
		// outage must not reject the camera evidence upload.
		if err := s.alerter.RaiseDriverMismatch(ctx, m); err != nil && s.log != nil {
			s.log.Warn("video: driver mismatch alert failed", "event_id", event.ID, "error", err)
		}
	}

	a.BiometricMatch = false
	a.Note = FaceMatchNote
	return a, nil
}

func validateFaceEmbedding(v []float64) error {
	if len(v) > MaxFaceEmbeddingDim {
		return ErrInvalidFaceEmbedding
	}
	for _, x := range v {
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return ErrInvalidFaceEmbedding
		}
	}
	return nil
}

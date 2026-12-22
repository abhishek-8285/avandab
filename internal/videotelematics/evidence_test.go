package videotelematics_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/videotelematics"
)

type recordingMismatchAlerter struct {
	got []videotelematics.DriverMismatch
	err error
}

func (a *recordingMismatchAlerter) RaiseDriverMismatch(_ context.Context, m videotelematics.DriverMismatch) error {
	a.got = append(a.got, m)
	return a.err
}

func sha256Of(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// TestEvidence_ArchiveChainIntegrity proves the snapshot hashes both media
// references, the custody chain links genesis -> CREATED, re-archiving is
// idempotent, and the chain is append-only in the database.
func TestEvidence_ArchiveChainIntegrity(t *testing.T) {
	db := newTestVideoDB(t)
	repo := videotelematics.NewSQLRepository(db)
	svc := videotelematics.NewService(repo, "")
	ctx := context.Background()

	driverID := "drv-vid-1"
	event, err := svc.IngestSafetyEvent(ctx, "tenant-vid-a", videotelematics.IngestSafetyEventInput{
		VehicleID:    "veh-cam-1",
		DriverID:     &driverID,
		Category:     videotelematics.CategoryDMS,
		EventType:    videotelematics.EventTypeDrowsiness,
		MediaClipURL: "/media/clips/evt-1.mp4",
		ThumbnailURL: "/media/thumbs/evt-1.jpg",
	})
	require.NoError(t, err)

	ev, err := svc.ArchiveEvidence(ctx, "tenant-vid-a", event.ID, "admin-user")
	require.NoError(t, err)
	require.NotNil(t, ev)
	assert.Equal(t, sha256Of("/media/clips/evt-1.mp4"), ev.ClipSHA256)
	assert.Equal(t, sha256Of("/media/thumbs/evt-1.jpg"), ev.ThumbnailSHA256)
	assert.NotEmpty(t, ev.SnapshotSHA256)
	assert.NotEqual(t, videotelematics.EvidenceGenesisHash, ev.ChainHeadHash)
	assert.False(t, ev.LegalHold)
	assert.Equal(t, videotelematics.EvidenceHashScopeReference, ev.HashScope)

	bundle, err := svc.GetEvidence(ctx, "tenant-vid-a", ev.ID)
	require.NoError(t, err)
	require.NotNil(t, bundle)
	require.Len(t, bundle.Chain, 1)
	assert.Equal(t, videotelematics.EvidenceActionCreated, bundle.Chain[0].Action)
	assert.Equal(t, videotelematics.EvidenceGenesisHash, bundle.Chain[0].PrevHash)
	assert.True(t, bundle.ChainValid, "genesis chain must verify")

	// Idempotent: one immutable snapshot per event, no second chain entry.
	again, err := svc.ArchiveEvidence(ctx, "tenant-vid-a", event.ID, "admin-user")
	require.NoError(t, err)
	assert.Equal(t, ev.ID, again.ID)
	bundle, err = svc.GetEvidence(ctx, "tenant-vid-a", ev.ID)
	require.NoError(t, err)
	assert.Len(t, bundle.Chain, 1)

	// In-memory tamper fails verification...
	tampered := bundle.Chain[0]
	tampered.Detail = "rewritten"
	assert.False(t, videotelematics.VerifyEvidenceChain(bundle.Evidence, []videotelematics.EvidenceChainEntry{tampered}))

	// ...and the database refuses to rewrite custody rows at all.
	_, err = db.Exec(`UPDATE video_evidence_chain SET detail = 'rewritten' WHERE evidence_id = $1`, ev.ID)
	assert.Error(t, err, "append-only trigger must reject UPDATE")
	_, err = db.Exec(`DELETE FROM video_evidence_chain WHERE evidence_id = $1`, ev.ID)
	assert.Error(t, err, "append-only trigger must reject DELETE")
}

// TestEvidence_ReviewArchivesAndTenantIsolation proves review creates the
// snapshot and that every read/write path is tenant-scoped (foreign id == 404
// semantics: nil/not found, never the row).
func TestEvidence_ReviewArchivesAndTenantIsolation(t *testing.T) {
	db := newTestVideoDB(t)
	repo := videotelematics.NewSQLRepository(db)
	svc := videotelematics.NewService(repo, "")
	ctx := context.Background()

	driverID := "drv-vid-1"
	event, err := svc.IngestSafetyEvent(ctx, "tenant-vid-a", videotelematics.IngestSafetyEventInput{
		VehicleID:    "veh-cam-1",
		DriverID:     &driverID,
		EventType:    videotelematics.EventTypeDrowsiness,
		MediaClipURL: "/media/clips/review.mp4",
	})
	require.NoError(t, err)

	_, err = svc.ReviewSafetyEvent(ctx, "tenant-vid-a", event.ID, videotelematics.ReviewSafetyEventInput{
		ReviewStatus: videotelematics.ReviewEscalated,
		CoachingNote: "Escalated for investigation.",
		ReviewedBy:   "safety-admin",
	})
	require.NoError(t, err)

	archived, err := repo.GetEvidenceByEvent(ctx, "tenant-vid-a", event.ID)
	require.NoError(t, err)
	require.NotNil(t, archived, "review/flag must snapshot evidence")

	// Tenant B cannot see, hold, or export tenant A's evidence.
	cross, err := svc.GetEvidence(ctx, "tenant-vid-b", archived.ID)
	require.NoError(t, err)
	assert.Nil(t, cross)

	list, total, err := svc.ListEvidence(ctx, "tenant-vid-b", videotelematics.EvidenceFilter{})
	require.NoError(t, err)
	assert.Zero(t, total)
	assert.Empty(t, list)

	_, err = svc.SetEvidenceLegalHold(ctx, "tenant-vid-b", archived.ID, videotelematics.LegalHoldInput{Hold: true, Reason: "probe"})
	assert.ErrorIs(t, err, videotelematics.ErrEvidenceNotFound)

	_, _, err = svc.ExportEvidence(ctx, "tenant-vid-b", videotelematics.EvidenceExportInput{EvidenceIDs: []string{archived.ID}})
	assert.ErrorIs(t, err, videotelematics.ErrEvidenceNotFound)

	// Frozen snapshot: later event edits cannot change the archived references.
	_, err = db.Exec(`UPDATE video_safety_events SET media_clip_url = '/media/clips/replaced.mp4' WHERE id = $1`, event.ID)
	require.NoError(t, err)
	fresh, err := repo.GetEvidence(ctx, "tenant-vid-a", archived.ID)
	require.NoError(t, err)
	assert.Equal(t, "/media/clips/review.mp4", fresh.ClipURL)
	assert.Equal(t, sha256Of("/media/clips/review.mp4"), fresh.ClipSHA256)
	digest, err := videotelematics.EvidenceSnapshotHash(fresh)
	require.NoError(t, err)
	assert.Equal(t, fresh.SnapshotSHA256, digest, "stored snapshot digest must survive a DB round-trip")
}

// TestEvidence_LegalHoldCustody proves a hold requires a reason, switches the
// retention class, appends HOLD_PLACED/HOLD_RELEASED links, and stays verifiable.
func TestEvidence_LegalHoldCustody(t *testing.T) {
	db := newTestVideoDB(t)
	repo := videotelematics.NewSQLRepository(db)
	svc := videotelematics.NewService(repo, "")
	ctx := context.Background()

	event, err := svc.IngestSafetyEvent(ctx, "tenant-vid-a", videotelematics.IngestSafetyEventInput{
		VehicleID: "veh-cam-1",
		EventType: videotelematics.EventTypePanicSOS,
	})
	require.NoError(t, err)
	ev, err := svc.ArchiveEvidence(ctx, "tenant-vid-a", event.ID, "admin")
	require.NoError(t, err)

	_, err = svc.SetEvidenceLegalHold(ctx, "tenant-vid-a", ev.ID, videotelematics.LegalHoldInput{Hold: true})
	assert.ErrorIs(t, err, videotelematics.ErrLegalHoldReason)

	held, err := svc.SetEvidenceLegalHold(ctx, "tenant-vid-a", ev.ID, videotelematics.LegalHoldInput{
		Hold: true, Reason: "Court order 42/2026", Actor: "legal-officer",
	})
	require.NoError(t, err)
	assert.True(t, held.LegalHold)
	assert.Equal(t, videotelematics.RetentionLegalHold, held.RetentionClass)
	assert.Equal(t, "Court order 42/2026", held.LegalHoldReason)

	bundle, err := svc.GetEvidence(ctx, "tenant-vid-a", ev.ID)
	require.NoError(t, err)
	require.Len(t, bundle.Chain, 2)
	assert.Equal(t, videotelematics.EvidenceActionHoldPlaced, bundle.Chain[1].Action)
	assert.Equal(t, bundle.Chain[0].Hash, bundle.Chain[1].PrevHash)
	assert.True(t, bundle.ChainValid)

	released, err := svc.SetEvidenceLegalHold(ctx, "tenant-vid-a", ev.ID, videotelematics.LegalHoldInput{
		Hold: false, Actor: "legal-officer",
	})
	require.NoError(t, err)
	assert.False(t, released.LegalHold)
	assert.Equal(t, videotelematics.RetentionEvidence, released.RetentionClass)

	bundle, err = svc.GetEvidence(ctx, "tenant-vid-a", ev.ID)
	require.NoError(t, err)
	require.Len(t, bundle.Chain, 3)
	assert.Equal(t, videotelematics.EvidenceActionHoldReleased, bundle.Chain[2].Action)
	assert.True(t, bundle.ChainValid)
}

// TestEvidence_ExportManifestContent proves the zip carries a verifiable
// manifest (refs + hashes + chain), the export is logged, and the export link
// lands in the custody chain.
func TestEvidence_ExportManifestContent(t *testing.T) {
	db := newTestVideoDB(t)
	repo := videotelematics.NewSQLRepository(db)
	svc := videotelematics.NewService(repo, "")
	ctx := context.Background()

	event, err := svc.IngestSafetyEvent(ctx, "tenant-vid-a", videotelematics.IngestSafetyEventInput{
		VehicleID:    "veh-cam-1",
		EventType:    videotelematics.EventTypeHarshBraking,
		MediaClipURL: "/media/clips/export.mp4",
		ThumbnailURL: "/media/thumbs/export.jpg",
	})
	require.NoError(t, err)
	ev, err := svc.ArchiveEvidence(ctx, "tenant-vid-a", event.ID, "admin")
	require.NoError(t, err)

	data, filename, err := svc.ExportEvidence(ctx, "tenant-vid-a", videotelematics.EvidenceExportInput{
		EvidenceIDs: []string{ev.ID},
		ExportedBy:  "insurance-desk",
	})
	require.NoError(t, err)
	assert.Contains(t, filename, ".zip")

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	manifestFile, err := zr.Open("manifest.json")
	require.NoError(t, err)
	manifestBytes, err := io.ReadAll(manifestFile)
	require.NoError(t, err)

	var manifest videotelematics.EvidenceManifest
	require.NoError(t, json.Unmarshal(manifestBytes, &manifest))
	assert.Equal(t, videotelematics.EvidenceManifestFormat, manifest.Format)
	assert.Equal(t, "tenant-vid-a", manifest.TenantID)
	assert.Equal(t, "insurance-desk", manifest.ExportedBy)
	assert.Equal(t, videotelematics.EvidenceHashScopeReference, manifest.HashScope)
	require.Len(t, manifest.Evidence, 1)
	assert.Equal(t, ev.ID, manifest.Evidence[0].Evidence.ID)
	assert.Equal(t, "/media/clips/export.mp4", manifest.Evidence[0].Evidence.ClipURL)
	assert.Equal(t, sha256Of("/media/clips/export.mp4"), manifest.Evidence[0].Evidence.ClipSHA256)
	assert.True(t, manifest.Evidence[0].ChainValid)
	require.Len(t, manifest.Evidence[0].Chain, 1)

	// The manifest carries its own hash: blank the field and re-hash.
	claimed := manifest.ManifestSHA256
	require.NotEmpty(t, claimed)
	manifest.ManifestSHA256 = ""
	recomputed, err := json.MarshalIndent(manifest, "", "  ")
	require.NoError(t, err)
	assert.Equal(t, claimed, sha256Of(string(recomputed)))

	// Export log exists with the same manifest hash.
	var loggedManifest, loggedArchive, loggedIDs string
	require.NoError(t, db.QueryRow(`SELECT manifest_sha256, archive_sha256, evidence_ids FROM video_evidence_exports WHERE id = $1`,
		manifest.ExportID).Scan(&loggedManifest, &loggedArchive, &loggedIDs))
	assert.Equal(t, claimed, loggedManifest)
	assert.Equal(t, sha256Of(string(data)), loggedArchive)
	assert.Contains(t, loggedIDs, ev.ID)

	// The export is itself a custody event.
	bundle, err := svc.GetEvidence(ctx, "tenant-vid-a", ev.ID)
	require.NoError(t, err)
	require.Len(t, bundle.Chain, 2)
	assert.Equal(t, videotelematics.EvidenceActionExported, bundle.Chain[1].Action)
	assert.Contains(t, bundle.Chain[1].Detail, manifest.ExportID)
	assert.True(t, bundle.ChainValid)
}

// TestFaceMatch_DriverTripRules covers the honest (non-biometric) rules:
// driver==trip driver matches; different driver or no driver flags a mismatch;
// no trip is unverifiable; a foreign/absent trip is reported as not found;
// embeddings are stored but never claimed as a biometric result.
func TestFaceMatch_DriverTripRules(t *testing.T) {
	db := newTestVideoDB(t)
	repo := videotelematics.NewSQLRepository(db)
	alerter := &recordingMismatchAlerter{}
	svc := videotelematics.NewService(repo, "", alerter)
	ctx := context.Background()

	_, err := db.Exec(`INSERT INTO trips (id, trip_number, route_id, departure_time, tenant_id, driver_id)
		VALUES ('trip-fm-1', 'TRIP-FM-1', 'route-1', datetime('now'), 'tenant-vid-a', 'drv-vid-1')`)
	require.NoError(t, err)

	ingest := func(driverID *string, tripID *string, embedding []float64) *videotelematics.VideoSafetyEvent {
		t.Helper()
		ev, err := svc.IngestSafetyEvent(ctx, "tenant-vid-a", videotelematics.IngestSafetyEventInput{
			VehicleID:          "veh-cam-1",
			DriverID:           driverID,
			TripID:             tripID,
			EventType:          videotelematics.EventTypeFaceMismatch,
			FaceEmbedding:      embedding,
			FaceEmbeddingModel: "camera-embed-v1",
		})
		require.NoError(t, err)
		return ev
	}
	matchDriver := "drv-vid-1"
	trip := "trip-fm-1"
	matched := ingest(&matchDriver, &trip, []float64{0.1, 0.2, 0.3})
	a, err := svc.GetFaceMatchAssessment(ctx, "tenant-vid-a", matched.ID)
	require.NoError(t, err)
	require.NotNil(t, a)
	assert.False(t, a.DriverMismatch)
	assert.Equal(t, videotelematics.FaceMatchReasonMatch, a.Reason)
	assert.Equal(t, "drv-vid-1", *a.TripDriverID)
	assert.Len(t, a.FaceEmbedding, 3)
	assert.Equal(t, 3, a.FaceEmbeddingDim)
	assert.Equal(t, "camera-embed-v1", a.FaceEmbeddingModel)
	assert.False(t, a.BiometricMatch, "embedding storage is not a biometric match")
	assert.Equal(t, videotelematics.FaceMatchNote, a.Note)

	otherDriver := "drv-vid-2"
	mismatched := ingest(&otherDriver, &trip, nil)
	a, err = svc.GetFaceMatchAssessment(ctx, "tenant-vid-a", mismatched.ID)
	require.NoError(t, err)
	assert.True(t, a.DriverMismatch)
	assert.Equal(t, videotelematics.FaceMatchReasonDriverTripMismatch, a.Reason)
	assert.Equal(t, "drv-vid-1", *a.TripDriverID)

	noDriver := ingest(nil, &trip, nil)
	a, err = svc.GetFaceMatchAssessment(ctx, "tenant-vid-a", noDriver.ID)
	require.NoError(t, err)
	assert.True(t, a.DriverMismatch)
	assert.Equal(t, videotelematics.FaceMatchReasonNoDriver, a.Reason)

	noTrip := ingest(&matchDriver, nil, nil)
	a, err = svc.GetFaceMatchAssessment(ctx, "tenant-vid-a", noTrip.ID)
	require.NoError(t, err)
	assert.False(t, a.DriverMismatch)
	assert.Equal(t, videotelematics.FaceMatchReasonNoTrip, a.Reason)

	foreignTrip := "trip-other-tenant"
	notFound := ingest(&matchDriver, &foreignTrip, nil)
	a, err = svc.GetFaceMatchAssessment(ctx, "tenant-vid-a", notFound.ID)
	require.NoError(t, err)
	assert.False(t, a.DriverMismatch)
	assert.Equal(t, videotelematics.FaceMatchReasonTripNotFound, a.Reason)

	// Alerts: one per flagged mismatch (driver mismatch + no driver).
	require.Len(t, alerter.got, 2)
	assert.Equal(t, mismatched.ID, alerter.got[0].EventID)
	assert.Equal(t, videotelematics.FaceMatchReasonDriverTripMismatch, alerter.got[0].Reason)
	assert.Equal(t, "drv-vid-1", alerter.got[0].TripDriverID)
	assert.Equal(t, noDriver.ID, alerter.got[1].EventID)

	// Non-finite embedding is rejected at the Go boundary.
	bad, err := svc.IngestSafetyEvent(ctx, "tenant-vid-a", videotelematics.IngestSafetyEventInput{
		VehicleID:     "veh-cam-1",
		FaceEmbedding: []float64{0.1, math.NaN()},
	})
	assert.ErrorIs(t, err, videotelematics.ErrInvalidFaceEmbedding)
	assert.Nil(t, bad)

	// Cross-tenant assessment read is nil, never the row.
	cross, err := svc.GetFaceMatchAssessment(ctx, "tenant-vid-b", matched.ID)
	require.NoError(t, err)
	assert.Nil(t, cross)
}

// TestEvidence_RejectsOversizedEmbedding keeps the opaque vector bounded.
func TestEvidence_RejectsOversizedEmbedding(t *testing.T) {
	db := newTestVideoDB(t)
	repo := videotelematics.NewSQLRepository(db)
	svc := videotelematics.NewService(repo, "")
	ctx := context.Background()
	big := make([]float64, videotelematics.MaxFaceEmbeddingDim+1)
	_, err := svc.IngestSafetyEvent(ctx, "tenant-vid-a", videotelematics.IngestSafetyEventInput{
		VehicleID:     "veh-cam-1",
		FaceEmbedding: big,
	})
	assert.ErrorIs(t, err, videotelematics.ErrInvalidFaceEmbedding)
}

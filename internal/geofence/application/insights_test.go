package application

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/geofence/domain"
	"transport-app/internal/shared"
	"transport-app/internal/shared/ports"
)

func stop(vehicle string, at time.Time, lat, lng float64, dwell time.Duration) domain.StopRun {
	return domain.StopRun{
		VehicleID: vehicle, Lat: lat, Lng: lng,
		StartedAt: at, EndedAt: at.Add(dwell), PointCount: 5,
	}
}

func testZone(id string, lat, lng, radius float64) domain.Geofence {
	return domain.Geofence{
		ID: id, TenantID: "1", Name: id, Kind: domain.KindDepot,
		Shape: domain.ShapeCircle, CenterLat: lat, CenterLng: lng, RadiusM: radius, IsActive: true,
	}
}

func TestClusterStops_GroupsNearbyAndSplitsFarApart(t *testing.T) {
	cfg := DefaultInsightConfig()
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	stops := []domain.StopRun{
		stop("v1", base, 12.9700, 77.5900, 12*time.Minute),
		stop("v2", base.Add(time.Hour), 12.9705, 77.5905, 8*time.Minute),    // ~70m away
		stop("v1", base.Add(2*time.Hour), 12.9750, 77.5900, 15*time.Minute), // ~550m away
		stop("v2", base.Add(3*time.Hour), 12.9752, 77.5901, 5*time.Minute),
	}
	clusters := ClusterStops(stops, cfg)
	require.Len(t, clusters, 2)
	assert.Equal(t, 4, len(clusters[0].Stops)+len(clusters[1].Stops))
	// Sorted by dwell: the near pair is 20m, the far pair is also 20m; stable
	// order keeps the first-seen cluster first.
	assert.Equal(t, int64(20*time.Minute/time.Second), clusters[0].DwellSeconds())
	assert.Equal(t, int64(20*time.Minute/time.Second), clusters[1].DwellSeconds())
	assert.Len(t, clusters[0].VehicleIDs, 2)
	assert.GreaterOrEqual(t, clusters[0].RadiusM, cfg.MinRadiusM)
	assert.LessOrEqual(t, clusters[0].RadiusM, cfg.MaxRadiusM)
}

func TestClusterStops_DropsSingletonWhenMinStops(t *testing.T) {
	cfg := DefaultInsightConfig()
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	clusters := ClusterStops([]domain.StopRun{stop("v1", base, 12.97, 77.59, 20*time.Minute)}, cfg)
	assert.Empty(t, clusters)
}

func TestStopsOutsideZones_SkipsCoveredStops(t *testing.T) {
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	zones := []domain.Geofence{testZone("z1", 12.97, 77.59, 200)}
	stops := []domain.StopRun{
		stop("v1", base, 12.9701, 77.5901, 20*time.Minute), // inside
		stop("v1", base.Add(time.Hour), 12.99, 77.60, 20*time.Minute),
	}
	out := StopsOutsideZones(stops, zones)
	require.Len(t, out, 1)
	assert.InDelta(t, 12.99, out[0].Lat, 1e-9)
}

func TestClusterOverlapsZone_CircleAndPolygon(t *testing.T) {
	c := StopCluster{CenterLat: 12.97, CenterLng: 77.59, RadiusM: 100}
	assert.True(t, ClusterOverlapsZone(c, testZone("z", 12.9702, 77.5902, 50)))
	assert.False(t, ClusterOverlapsZone(c, testZone("z", 12.98, 77.60, 50)))

	poly := domain.Geofence{
		Shape: domain.ShapePolygon, IsActive: true,
		Polygon: []domain.Point{
			{Lat: 12.96, Lng: 77.58}, {Lat: 12.96, Lng: 77.60}, {Lat: 12.98, Lng: 77.60}, {Lat: 12.98, Lng: 77.58},
		},
	}
	assert.True(t, ClusterOverlapsZone(c, poly), "cluster centre inside polygon")
}

func TestBuildStoppageReport_KnownZoneVsUnknownCluster(t *testing.T) {
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	zones := []domain.Geofence{testZone("depot-1", 12.97, 77.59, 200)}
	pending := []domain.GeofenceSuggestion{{
		ID: "sug-1", TenantID: "1", Name: "Auto zone", CenterLat: 13.10, CenterLng: 77.70, RadiusM: 120,
	}}
	stops := []domain.StopRun{
		stop("v1", from.Add(time.Hour), 12.9701, 77.5901, 20*time.Minute),   // known
		stop("v1", from.Add(3*time.Hour), 13.1001, 77.7001, 10*time.Minute), // unknown near suggestion
		stop("v2", from.Add(4*time.Hour), 13.1002, 77.7002, 15*time.Minute),
	}
	report := BuildStoppageReport("1", "v1", from, to, stops, zones, pending, DefaultInsightConfig())

	assert.Equal(t, int64(20*60), report.KnownSeconds)
	assert.Equal(t, int64(25*60), report.UnknownSeconds)
	require.Len(t, report.Rows, 2)
	unknown := report.Rows[0]
	assert.Equal(t, domain.StoppageKindUnknown, unknown.Kind)
	assert.Equal(t, "sug-1", unknown.SuggestionID)
	assert.Equal(t, 2, unknown.StopCount)
	assert.Equal(t, 2, unknown.VehicleCount)
	known := report.Rows[1]
	assert.Equal(t, domain.StoppageKindZone, known.Kind)
	assert.Equal(t, "depot-1", known.ZoneID)
}

// ── use-case fakes ───────────────────────────────────────────────────────────

type fakeSuggestionRepo struct {
	stops       []domain.StopRun
	suggestions []domain.GeofenceSuggestion
	inserted    []domain.GeofenceSuggestion
	marks       []string
}

func (f *fakeSuggestionRepo) ListStopRuns(context.Context, domain.StopQuery) ([]domain.StopRun, error) {
	return f.stops, nil
}
func (f *fakeSuggestionRepo) ListSuggestions(_ context.Context, _, status string) ([]domain.GeofenceSuggestion, error) {
	var out []domain.GeofenceSuggestion
	for _, s := range f.suggestions {
		if status == "" || s.Status == status {
			out = append(out, s)
		}
	}
	return out, nil
}
func (f *fakeSuggestionRepo) FindSuggestion(_ context.Context, _, id string) (*domain.GeofenceSuggestion, error) {
	for i := range f.suggestions {
		if f.suggestions[i].ID == id {
			return &f.suggestions[i], nil
		}
	}
	return nil, assert.AnError
}
func (f *fakeSuggestionRepo) InsertSuggestion(_ context.Context, s domain.GeofenceSuggestion) error {
	f.inserted = append(f.inserted, s)
	return nil
}
func (f *fakeSuggestionRepo) MarkSuggestion(_ context.Context, _, id, status string, geofenceID, _ *string, _ time.Time) (bool, error) {
	for i := range f.suggestions {
		if f.suggestions[i].ID != id {
			continue
		}
		if f.suggestions[i].Status != domain.SuggestionPending {
			return false, nil
		}
		f.suggestions[i].Status = status
		f.suggestions[i].GeofenceID = geofenceID
		f.marks = append(f.marks, id)
		return true, nil
	}
	return false, nil
}

type fakeZoneAdminRepo struct {
	zones []domain.Geofence
}

func (f *fakeZoneAdminRepo) Create(_ context.Context, z domain.Geofence) error {
	f.zones = append(f.zones, z)
	return nil
}
func (f *fakeZoneAdminRepo) Update(context.Context, domain.Geofence) error    { return nil }
func (f *fakeZoneAdminRepo) SoftDelete(context.Context, string, string) error { return nil }
func (f *fakeZoneAdminRepo) ListAll(context.Context, string) ([]domain.Geofence, error) {
	return f.zones, nil
}
func (f *fakeZoneAdminRepo) Find(_ context.Context, _, id string) (*domain.Geofence, error) {
	for i := range f.zones {
		if f.zones[i].ID == id {
			return &f.zones[i], nil
		}
	}
	return nil, assert.AnError
}

type fakeUOW struct{}

func (fakeUOW) Execute(ctx context.Context, fn func(txCtx ports.TxContext) error) error {
	return fn(fakeTxCtx{ctx})
}

type fakeTxCtx struct{ context.Context }

func (fakeTxCtx) Repositories() ports.RepositoryProvider { return nil }

type fixedIDs struct{ n int }

func (f *fixedIDs) GenerateUUID() string            { f.n++; return "id-" + string(rune('0'+f.n)) }
func (f *fixedIDs) GenerateDisplayID(string) string { return "" }

func newTestInsightUseCase(repo *fakeSuggestionRepo, zones *fakeZoneAdminRepo) *InsightUseCase {
	uc := NewInsightUseCase(fakeUOW{}, repo, zones, &fixedIDs{})
	uc.now = func() time.Time { return time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC) }
	return uc
}

func TestInsightUseCase_GenerateDedupesAgainstZonesAndPending(t *testing.T) {
	base := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	repo := &fakeSuggestionRepo{
		stops: []domain.StopRun{
			stop("v1", base, 12.9700, 77.5900, 15*time.Minute),                  // inside existing
			stop("v1", base.Add(time.Hour), 13.1000, 77.7000, 15*time.Minute),   // pending overlap
			stop("v1", base.Add(2*time.Hour), 13.1002, 77.7001, 12*time.Minute), // pending overlap
			stop("v2", base.Add(3*time.Hour), 14.5000, 78.1000, 20*time.Minute), // new
			stop("v2", base.Add(4*time.Hour), 14.5003, 78.1002, 10*time.Minute), // new (same cluster)
		},
		suggestions: []domain.GeofenceSuggestion{{
			ID: "pending-1", TenantID: "1", Status: domain.SuggestionPending,
			CenterLat: 13.1001, CenterLng: 77.7000, RadiusM: 100,
		}},
	}
	zones := &fakeZoneAdminRepo{zones: []domain.Geofence{testZone("depot", 12.97, 77.59, 200)}}
	uc := newTestInsightUseCase(repo, zones)

	res, err := uc.Generate(context.Background(), shared.TenantID("1"), 48*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 1, res.Created)
	require.Len(t, repo.inserted, 1)
	got := repo.inserted[0]
	assert.InDelta(t, 14.5001, got.CenterLat, 1e-3)
	assert.Equal(t, domain.SuggestionPending, got.Status)
	assert.Equal(t, 2, got.StopCount)
	assert.Equal(t, 1, got.VehicleCount)
}

func TestInsightUseCase_ApproveCreatesZoneOnce(t *testing.T) {
	repo := &fakeSuggestionRepo{suggestions: []domain.GeofenceSuggestion{{
		ID: "sug-1", TenantID: "1", Name: "Yard", Kind: domain.KindDepot,
		Shape: domain.ShapeCircle, CenterLat: 12.97, CenterLng: 77.59, RadiusM: 120,
		Status: domain.SuggestionPending,
	}}}
	zones := &fakeZoneAdminRepo{}
	uc := newTestInsightUseCase(repo, zones)

	id, err := uc.Approve(context.Background(), shared.TenantID("1"), "sug-1", "admin-1")
	require.NoError(t, err)
	require.Len(t, zones.zones, 1)
	assert.Equal(t, id, zones.zones[0].ID)
	assert.Equal(t, "Yard", zones.zones[0].Name)
	assert.Equal(t, domain.SuggestionApproved, repo.suggestions[0].Status)
	require.NotNil(t, repo.suggestions[0].GeofenceID)
	assert.Equal(t, id, *repo.suggestions[0].GeofenceID)

	// Second approve must not create a second zone.
	_, err = uc.Approve(context.Background(), shared.TenantID("1"), "sug-1", "admin-2")
	assert.ErrorIs(t, err, ErrSuggestionNotPending)
	assert.Len(t, zones.zones, 1)
}

func TestInsightUseCase_RejectDoesNotCreateZone(t *testing.T) {
	repo := &fakeSuggestionRepo{suggestions: []domain.GeofenceSuggestion{{
		ID: "sug-1", TenantID: "1", Status: domain.SuggestionPending,
	}}}
	zones := &fakeZoneAdminRepo{}
	uc := newTestInsightUseCase(repo, zones)

	require.NoError(t, uc.Reject(context.Background(), shared.TenantID("1"), "sug-1", "admin-1"))
	assert.Empty(t, zones.zones)
	assert.Equal(t, domain.SuggestionRejected, repo.suggestions[0].Status)
	assert.ErrorIs(t, uc.Reject(context.Background(), shared.TenantID("1"), "sug-1", "admin-1"), ErrSuggestionNotPending)
}

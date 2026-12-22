// Package application contains the geofence dwell state machine and the
// tracking insights built on top of it (auto-geofencing, unknown-POI report).
package application

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"transport-app/internal/geofence/domain"
	"transport-app/internal/shared"
	"transport-app/internal/shared/ports"
)

// ErrSuggestionNotPending means another reviewer already approved/rejected the
// candidate; the caller must not create a second geofence.
var ErrSuggestionNotPending = errors.New("geofence suggestion is no longer pending")

// InsightConfig tunes stop clustering. Defaults are deliberately small-scale
// (urban depots and customer yards) and are overridable via WithConfig.
type InsightConfig struct {
	MinDwell      time.Duration // a stop shorter than this is traffic, not a POI
	JoinRadiusM   float64       // stops within this distance join one cluster
	MinRadiusM    float64       // candidate zone never smaller than this
	MaxRadiusM    float64       // candidate zone never larger than this
	RadiusPadding float64       // slack added to the observed spread
	MinStops      int           // stops required before a candidate is suggested
	Window        time.Duration // default look-back for generation
	StopSpeedKMH  float64       // speed at/below which a fix counts as stopped
	MaxStopGap    time.Duration // fixes further apart split a stop run
	PointLimit    int           // max historical fixes folded per query
}

// DefaultInsightConfig returns the production defaults.
func DefaultInsightConfig() InsightConfig {
	return InsightConfig{
		MinDwell:      10 * time.Minute,
		JoinRadiusM:   150,
		MinRadiusM:    40,
		MaxRadiusM:    500,
		RadiusPadding: 25,
		MinStops:      2,
		Window:        7 * 24 * time.Hour,
		StopSpeedKMH:  5,
		MaxStopGap:    30 * time.Minute,
		PointLimit:    200000,
	}
}

// StopCluster is a group of stops that should become one zone.
type StopCluster struct {
	CenterLat  float64
	CenterLng  float64
	RadiusM    float64
	Stops      []domain.StopRun
	VehicleIDs []string
	FirstSeen  time.Time
	LastSeen   time.Time
}

// DwellSeconds is the summed dwell of every stop in the cluster.
func (c StopCluster) DwellSeconds() int64 {
	var total time.Duration
	for _, s := range c.Stops {
		total += s.Dwell()
	}
	return int64(total.Seconds())
}

// FilterMinDwell drops stops shorter than min.
func FilterMinDwell(stops []domain.StopRun, min time.Duration) []domain.StopRun {
	out := make([]domain.StopRun, 0, len(stops))
	for _, s := range stops {
		if s.Dwell() >= min {
			out = append(out, s)
		}
	}
	return out
}

// StopsOutsideZones drops stops already covered by an active zone: a known
// depot must never generate a duplicate candidate.
func StopsOutsideZones(stops []domain.StopRun, zones []domain.Geofence) []domain.StopRun {
	out := make([]domain.StopRun, 0, len(stops))
	for _, s := range stops {
		covered := false
		for i := range zones {
			if zones[i].ContainsEntry(s.Lat, s.Lng, 0) {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, s)
		}
	}
	return out
}

// ClusterStops greedily groups nearby stops into candidate zones. Stops join
// the nearest existing cluster when they are within JoinRadiusM and the
// cluster would stay within MaxRadiusM; otherwise they start a new cluster.
// Only clusters with at least MinStops stops are returned.
func ClusterStops(stops []domain.StopRun, cfg InsightConfig) []StopCluster {
	if cfg.JoinRadiusM <= 0 {
		cfg.JoinRadiusM = DefaultInsightConfig().JoinRadiusM
	}
	if cfg.MinRadiusM <= 0 {
		cfg.MinRadiusM = DefaultInsightConfig().MinRadiusM
	}
	if cfg.MaxRadiusM <= 0 {
		cfg.MaxRadiusM = DefaultInsightConfig().MaxRadiusM
	}
	if cfg.MinStops <= 0 {
		cfg.MinStops = 1
	}

	sorted := append([]domain.StopRun(nil), stops...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].StartedAt.Before(sorted[j].StartedAt) })

	type acc struct {
		sumLat, sumLng float64
		count          int
		maxDist        float64
		stops          []domain.StopRun
	}
	var clusters []*acc
	for _, s := range sorted {
		best := -1
		bestDist := cfg.JoinRadiusM
		for i, c := range clusters {
			clat, clng := c.sumLat/float64(c.count), c.sumLng/float64(c.count)
			d := domain.Haversine(clat, clng, s.Lat, s.Lng)
			if d > bestDist {
				continue
			}
			// Project the radius after joining: the centroid moves a little,
			// so allow the padding as slack before rejecting.
			if max64(c.maxDist, d)+cfg.RadiusPadding > cfg.MaxRadiusM {
				continue
			}
			best, bestDist = i, d
		}
		if best < 0 {
			clusters = append(clusters, &acc{
				sumLat: s.Lat, sumLng: s.Lng, count: 1, maxDist: 0,
				stops: []domain.StopRun{s},
			})
			continue
		}
		c := clusters[best]
		c.sumLat += s.Lat
		c.sumLng += s.Lng
		c.count++
		c.stops = append(c.stops, s)
		if d := domain.Haversine(c.sumLat/float64(c.count), c.sumLng/float64(c.count), s.Lat, s.Lng); d > c.maxDist {
			c.maxDist = d
		}
	}

	out := make([]StopCluster, 0, len(clusters))
	for _, c := range clusters {
		if len(c.stops) < cfg.MinStops {
			continue
		}
		centerLat, centerLng := c.sumLat/float64(c.count), c.sumLng/float64(c.count)
		maxDist := 0.0
		seen := map[string]struct{}{}
		first := c.stops[0].StartedAt
		last := c.stops[0].EndedAt
		for _, s := range c.stops {
			if d := domain.Haversine(centerLat, centerLng, s.Lat, s.Lng); d > maxDist {
				maxDist = d
			}
			seen[s.VehicleID] = struct{}{}
			if s.StartedAt.Before(first) {
				first = s.StartedAt
			}
			if s.EndedAt.After(last) {
				last = s.EndedAt
			}
		}
		radius := maxDist + cfg.RadiusPadding
		if radius < cfg.MinRadiusM {
			radius = cfg.MinRadiusM
		}
		if radius > cfg.MaxRadiusM {
			radius = cfg.MaxRadiusM
		}
		ids := make([]string, 0, len(seen))
		for id := range seen {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		out = append(out, StopCluster{
			CenterLat: centerLat, CenterLng: centerLng, RadiusM: radius,
			Stops: c.stops, VehicleIDs: ids, FirstSeen: first, LastSeen: last,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].DwellSeconds() > out[j].DwellSeconds()
	})
	return out
}

// ClusterOverlapsZone reports whether a candidate intersects an existing zone.
func ClusterOverlapsZone(c StopCluster, z domain.Geofence) bool {
	return z.ContainsEntry(c.CenterLat, c.CenterLng, c.RadiusM)
}

// ClusterOverlapsSuggestion reports whether a candidate intersects a pending
// suggestion, so repeated scans do not queue the same zone twice.
func ClusterOverlapsSuggestion(c StopCluster, s domain.GeofenceSuggestion) bool {
	return domain.Haversine(c.CenterLat, c.CenterLng, s.CenterLat, s.CenterLng) <= c.RadiusM+s.RadiusM
}

// GenerateResult summarises one auto-geofencing scan.
type GenerateResult struct {
	StopsScanned   int
	StopsEligible  int
	Clusters       int
	Created        int
	SkippedOverlap int
}

// InsightUseCase owns the review lifecycle and the stoppage report. The SQL
// lives in the SuggestionRepository; this layer only applies domain rules.
type InsightUseCase struct {
	uow   ports.UnitOfWork
	repo  domain.SuggestionRepository
	zones domain.GeofenceAdminRepository
	idGen ports.IDGenerator
	cfg   InsightConfig
	now   func() time.Time
}

// NewInsightUseCase constructs an InsightUseCase with the default config.
func NewInsightUseCase(uow ports.UnitOfWork, repo domain.SuggestionRepository, zones domain.GeofenceAdminRepository, idGen ports.IDGenerator) *InsightUseCase {
	return &InsightUseCase{
		uow: uow, repo: repo, zones: zones, idGen: idGen,
		cfg: DefaultInsightConfig(), now: func() time.Time { return time.Now().UTC() },
	}
}

// WithConfig overrides the clustering config (tests / per-tenant tuning).
func (uc *InsightUseCase) WithConfig(cfg InsightConfig) *InsightUseCase {
	uc.cfg = cfg
	return uc
}

// Generate clusters the tenant's historical stops and stores non-overlapping
// candidates for review. window <= 0 uses the configured default.
func (uc *InsightUseCase) Generate(ctx context.Context, tenantID shared.TenantID, window time.Duration) (GenerateResult, error) {
	var res GenerateResult
	if tenantID == "" {
		return res, errors.New("tenant is required")
	}
	if window <= 0 {
		window = uc.cfg.Window
	}
	to := uc.now()
	from := to.Add(-window)

	stops, err := uc.repo.ListStopRuns(ctx, domain.StopQuery{
		TenantID: string(tenantID), From: from, To: to,
		MaxSpeedKMH: uc.cfg.StopSpeedKMH, MaxGap: uc.cfg.MaxStopGap, Limit: uc.cfg.PointLimit,
	})
	if err != nil {
		return res, err
	}
	res.StopsScanned = len(stops)

	allZones, err := uc.zones.ListAll(ctx, string(tenantID))
	if err != nil {
		return res, err
	}
	active := make([]domain.Geofence, 0, len(allZones))
	for _, z := range allZones {
		if z.IsActive {
			active = append(active, z)
		}
	}
	pending, err := uc.repo.ListSuggestions(ctx, string(tenantID), domain.SuggestionPending)
	if err != nil {
		return res, err
	}

	eligible := StopsOutsideZones(FilterMinDwell(stops, uc.cfg.MinDwell), active)
	res.StopsEligible = len(eligible)
	clusters := ClusterStops(eligible, uc.cfg)
	res.Clusters = len(clusters)

	var accepted []StopCluster
	var toInsert []domain.GeofenceSuggestion
	for _, c := range clusters {
		overlap := false
		for i := range active {
			if ClusterOverlapsZone(c, active[i]) {
				overlap = true
				break
			}
		}
		if !overlap {
			for _, s := range pending {
				if ClusterOverlapsSuggestion(c, s) {
					overlap = true
					break
				}
			}
		}
		if !overlap {
			for _, other := range accepted {
				if domain.Haversine(c.CenterLat, c.CenterLng, other.CenterLat, other.CenterLng) <= c.RadiusM+other.RadiusM {
					overlap = true
					break
				}
			}
		}
		if overlap {
			res.SkippedOverlap++
			continue
		}
		accepted = append(accepted, c)
		toInsert = append(toInsert, suggestionFromCluster(tenantID, c, uc.idGen.GenerateUUID()))
	}

	if len(toInsert) == 0 {
		return res, nil
	}
	err = uc.uow.Execute(ctx, func(txCtx ports.TxContext) error {
		for _, s := range toInsert {
			if err := uc.repo.InsertSuggestion(txCtx, s); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	res.Created = len(toInsert)
	return res, nil
}

func suggestionFromCluster(tenantID shared.TenantID, c StopCluster, id string) domain.GeofenceSuggestion {
	first, last := c.FirstSeen, c.LastSeen
	return domain.GeofenceSuggestion{
		ID: id, TenantID: string(tenantID),
		Name:      fmt.Sprintf("Auto zone %.4f, %.4f", c.CenterLat, c.CenterLng),
		Kind:      domain.KindDepot,
		Shape:     domain.ShapeCircle,
		CenterLat: c.CenterLat, CenterLng: c.CenterLng, RadiusM: c.RadiusM,
		StopCount: len(c.Stops), DwellSeconds: c.DwellSeconds(),
		VehicleCount: len(c.VehicleIDs), SampleVehicleIDs: strings.Join(c.VehicleIDs, ","),
		FirstSeen: &first, LastSeen: &last, Status: domain.SuggestionPending,
	}
}

// List returns suggestions for one status ("" = all).
func (uc *InsightUseCase) List(ctx context.Context, tenantID shared.TenantID, status string) ([]domain.GeofenceSuggestion, error) {
	if tenantID == "" {
		return nil, errors.New("tenant is required")
	}
	return uc.repo.ListSuggestions(ctx, string(tenantID), status)
}

// Approve creates the real geofence for a pending candidate. Zone creation and
// the status transition share one transaction, and the pending predicate is
// re-checked inside it, so a double click cannot create two zones.
func (uc *InsightUseCase) Approve(ctx context.Context, tenantID shared.TenantID, id, reviewerID string) (string, error) {
	if tenantID == "" || id == "" {
		return "", errors.New("tenant and suggestion id are required")
	}
	var createdID string
	err := uc.uow.Execute(ctx, func(txCtx ports.TxContext) error {
		s, err := uc.repo.FindSuggestion(txCtx, string(tenantID), id)
		if err != nil {
			return err
		}
		if s.Status != domain.SuggestionPending {
			return ErrSuggestionNotPending
		}
		zone := domain.Geofence{
			ID: uc.idGen.GenerateUUID(), TenantID: string(tenantID),
			Name: s.Name, Kind: s.Kind, Shape: s.Shape,
			CenterLat: s.CenterLat, CenterLng: s.CenterLng, RadiusM: s.RadiusM,
			IsActive: true, CreatedBy: &reviewerID,
		}
		if err := validateZoneShape(zone.Shape, zone.CenterLat, zone.CenterLng, zone.RadiusM, zone.Polygon); err != nil {
			return err
		}
		if !validKind(zone.Kind) {
			return errors.New("invalid zone kind")
		}
		if err := uc.zones.Create(txCtx, zone); err != nil {
			return err
		}
		ok, err := uc.repo.MarkSuggestion(txCtx, string(tenantID), id, domain.SuggestionApproved, &zone.ID, &reviewerID, uc.now())
		if err != nil {
			return err
		}
		if !ok {
			return ErrSuggestionNotPending
		}
		createdID = zone.ID
		return nil
	})
	if err != nil {
		return "", err
	}
	return createdID, nil
}

// Reject dismisses a pending candidate without creating a zone.
func (uc *InsightUseCase) Reject(ctx context.Context, tenantID shared.TenantID, id, reviewerID string) error {
	if tenantID == "" || id == "" {
		return errors.New("tenant and suggestion id are required")
	}
	return uc.uow.Execute(ctx, func(txCtx ports.TxContext) error {
		ok, err := uc.repo.MarkSuggestion(txCtx, string(tenantID), id, domain.SuggestionRejected, nil, &reviewerID, uc.now())
		if err != nil {
			return err
		}
		if !ok {
			return ErrSuggestionNotPending
		}
		return nil
	})
}

// StoppageReport groups dwell time by known zone vs unknown stop clusters for
// one vehicle (or the whole fleet) over a date range.
func (uc *InsightUseCase) StoppageReport(ctx context.Context, tenantID shared.TenantID, vehicleID string, from, to time.Time) (domain.StoppageReport, error) {
	if tenantID == "" {
		return domain.StoppageReport{}, errors.New("tenant is required")
	}
	if to.IsZero() {
		to = uc.now()
	}
	if from.IsZero() {
		from = to.Add(-24 * time.Hour)
	}
	if !from.Before(to) {
		return domain.StoppageReport{}, errors.New("from must be before to")
	}
	stops, err := uc.repo.ListStopRuns(ctx, domain.StopQuery{
		TenantID: string(tenantID), VehicleID: vehicleID, From: from, To: to,
		MaxSpeedKMH: uc.cfg.StopSpeedKMH, MaxGap: uc.cfg.MaxStopGap, Limit: uc.cfg.PointLimit,
	})
	if err != nil {
		return domain.StoppageReport{}, err
	}
	zones, err := uc.zones.ListAll(ctx, string(tenantID))
	if err != nil {
		return domain.StoppageReport{}, err
	}
	active := make([]domain.Geofence, 0, len(zones))
	for _, z := range zones {
		if z.IsActive {
			active = append(active, z)
		}
	}
	pending, err := uc.repo.ListSuggestions(ctx, string(tenantID), domain.SuggestionPending)
	if err != nil {
		return domain.StoppageReport{}, err
	}
	return BuildStoppageReport(string(tenantID), vehicleID, from, to, stops, active, pending, uc.cfg), nil
}

// BuildStoppageReport is the pure grouping behind StoppageReport: a stop in a
// known zone counts there; everything else is clustered and labelled as an
// unknown POI, linked to a pending suggestion when one already covers it.
func BuildStoppageReport(tenantID, vehicleID string, from, to time.Time, stops []domain.StopRun, zones []domain.Geofence, suggestions []domain.GeofenceSuggestion, cfg InsightConfig) domain.StoppageReport {
	report := domain.StoppageReport{TenantID: tenantID, VehicleID: vehicleID, From: from, To: to}

	type acc struct {
		row      domain.StoppageRow
		vehicles map[string]struct{}
	}
	known := map[string]*acc{}
	var unknown []domain.StopRun
	for _, s := range stops {
		var hit *domain.Geofence
		for i := range zones {
			if zones[i].ContainsEntry(s.Lat, s.Lng, 0) {
				hit = &zones[i]
				break
			}
		}
		if hit == nil {
			unknown = append(unknown, s)
			continue
		}
		a := known[hit.ID]
		if a == nil {
			a = &acc{
				row: domain.StoppageRow{
					Kind: domain.StoppageKindZone, ZoneID: hit.ID, Name: hit.Name,
					Lat: hit.CenterLat, Lng: hit.CenterLng,
				},
				vehicles: map[string]struct{}{},
			}
			known[hit.ID] = a
		}
		a.row.StopCount++
		a.row.DwellSeconds += int64(s.Dwell().Seconds())
		a.vehicles[s.VehicleID] = struct{}{}
	}

	clusterCfg := cfg
	clusterCfg.MinStops = 1
	for _, c := range ClusterStops(unknown, clusterCfg) {
		row := domain.StoppageRow{
			Kind: domain.StoppageKindUnknown,
			Name: fmt.Sprintf("Unknown POI %.4f, %.4f", c.CenterLat, c.CenterLng),
			Lat:  c.CenterLat, Lng: c.CenterLng,
			StopCount: len(c.Stops), DwellSeconds: c.DwellSeconds(),
			VehicleCount: len(c.VehicleIDs), VehicleIDs: c.VehicleIDs,
		}
		for _, s := range suggestions {
			if ClusterOverlapsSuggestion(c, s) {
				row.SuggestionID = s.ID
				row.Name = s.Name
				break
			}
		}
		report.Rows = append(report.Rows, row)
	}
	for _, a := range known {
		a.row.VehicleCount = len(a.vehicles)
		for v := range a.vehicles {
			a.row.VehicleIDs = append(a.row.VehicleIDs, v)
		}
		sort.Strings(a.row.VehicleIDs)
		report.Rows = append(report.Rows, a.row)
	}
	for _, row := range report.Rows {
		if row.Kind == domain.StoppageKindZone {
			report.KnownSeconds += row.DwellSeconds
		} else {
			report.UnknownSeconds += row.DwellSeconds
		}
	}
	sort.SliceStable(report.Rows, func(i, j int) bool {
		return report.Rows[i].DwellSeconds > report.Rows[j].DwellSeconds
	})
	if report.Rows == nil {
		report.Rows = []domain.StoppageRow{}
	}
	return report
}

func max64(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

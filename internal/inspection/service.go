package inspection

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Service owns the inspection rules: versioned templates, snapshot runs,
// mandatory/photo/signature enforcement, result computation and the
// maintenance work-order hook for failed high/critical items.
type Service struct {
	repo Repository
}

// NewService wires the service against a repository.
func NewService(repo Repository) *Service {
	return &Service{repo: repo}
}

// TemplateItemInput is one checklist line supplied by the template editor.
type TemplateItemInput struct {
	Label         string `json:"label"`
	ItemType      string `json:"item_type"`
	Mandatory     bool   `json:"mandatory"`
	PhotoRequired bool   `json:"photo_required"`
	FailSeverity  string `json:"fail_severity"`
	HelpText      string `json:"help_text"`
}

// TemplateInput is the editable template shape.
type TemplateInput struct {
	Name           string              `json:"name"`
	AssetClass     string              `json:"asset_class"`
	InspectionType string              `json:"inspection_type"`
	Description    string              `json:"description"`
	Items          []TemplateItemInput `json:"items"`
}

// ItemInput is one answer from the inspection form.
type ItemInput struct {
	ItemID string `json:"item_id"`
	Answer string `json:"answer"`
	Passed *bool  `json:"passed"`
	Notes  string `json:"notes"`
}

// AnswersInput carries the form fields common to draft saves and submits.
type AnswersInput struct {
	Answers               []ItemInput `json:"answers"`
	OdometerKM            *float64    `json:"odometer_km"`
	EngineHours           *float64    `json:"engine_hours"`
	GPSLat                *float64    `json:"gps_lat"`
	GPSLng                *float64    `json:"gps_lng"`
	DriverSignatureURL    string      `json:"driver_signature_url"`
	InspectorSignatureURL string      `json:"inspector_signature_url"`
}

// StartInput selects the template and asset for a new run.
type StartInput struct {
	TemplateID  string   `json:"template_id"`
	VehicleID   string   `json:"vehicle_id"`
	DriverID    string   `json:"driver_id"`
	TripID      string   `json:"trip_id"`
	OdometerKM  *float64 `json:"odometer_km"`
	EngineHours *float64 `json:"engine_hours"`
	GPSLat      *float64 `json:"gps_lat"`
	GPSLng      *float64 `json:"gps_lng"`
}

// MediaInput records one evidence reference for a run.
type MediaInput struct {
	ItemID     string     `json:"item_id"`
	FileURL    string     `json:"file_url"`
	MediaType  string     `json:"media_type"`
	CapturedAt *time.Time `json:"captured_at"`
}

// CreateTemplate validates and stores a new template version. Creating a
// template deactivates the previous active one for the same tenant, asset
// class and inspection type.
func (s *Service) CreateTemplate(ctx context.Context, tenantID, createdBy string, in TemplateInput) (*Template, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, fmt.Errorf("%w: tenant is required", ErrValidation)
	}
	t := &Template{
		ID:             uuid.NewString(),
		TenantID:       tenantID,
		Name:           strings.TrimSpace(in.Name),
		AssetClass:     strings.TrimSpace(in.AssetClass),
		InspectionType: strings.TrimSpace(in.InspectionType),
		Description:    strings.TrimSpace(in.Description),
		Active:         true,
		CreatedBy:      createdBy,
	}
	if t.AssetClass == "" {
		t.AssetClass = "prime_mover"
	}
	if t.InspectionType == "" {
		t.InspectionType = "pre_trip"
	}
	items, err := normalizeTemplateItems(in.Items)
	if err != nil {
		return nil, err
	}
	if t.Name == "" {
		return nil, fmt.Errorf("%w: template name is required", ErrValidation)
	}
	if !ValidAssetClass(t.AssetClass) {
		return nil, fmt.Errorf("%w: unknown asset class %q", ErrValidation, t.AssetClass)
	}
	if !ValidInspectionType(t.InspectionType) {
		return nil, fmt.Errorf("%w: unknown inspection type %q", ErrValidation, t.InspectionType)
	}
	t.Items = items
	if err := s.repo.CreateTemplate(ctx, t); err != nil {
		return nil, err
	}
	return s.repo.GetTemplate(ctx, tenantID, t.ID)
}

// UpdateTemplate edits an unused template. Once an inspection references it,
// the template is immutable and the caller must create a new version.
func (s *Service) UpdateTemplate(ctx context.Context, tenantID, id string, in TemplateInput) (*Template, error) {
	t, err := s.repo.GetTemplate(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	used, err := s.repo.TemplateUsed(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if used {
		return nil, ErrTemplateInUse
	}
	if name := strings.TrimSpace(in.Name); name != "" {
		t.Name = name
	}
	t.Description = strings.TrimSpace(in.Description)
	items, err := normalizeTemplateItems(in.Items)
	if err != nil {
		return nil, err
	}
	t.Items = items
	if err := s.repo.UpdateTemplate(ctx, t); err != nil {
		return nil, err
	}
	return s.repo.GetTemplate(ctx, tenantID, id)
}

// GetTemplate returns one tenant-scoped template.
func (s *Service) GetTemplate(ctx context.Context, tenantID, id string) (*Template, error) {
	return s.repo.GetTemplate(ctx, tenantID, id)
}

// VehicleOptions lists the tenant's vehicles for the inspection form pickers.
func (s *Service) VehicleOptions(ctx context.Context, tenantID string) ([]Option, error) {
	return s.repo.VehicleOptions(ctx, tenantID)
}

// DriverOptions lists the tenant's drivers for the inspection form pickers.
func (s *Service) DriverOptions(ctx context.Context, tenantID string) ([]Option, error) {
	return s.repo.DriverOptions(ctx, tenantID)
}

// ListTemplates returns the tenant's templates, optionally filtered.
func (s *Service) ListTemplates(ctx context.Context, tenantID, assetClass, inspectionType string, activeOnly bool) ([]Template, error) {
	return s.repo.ListTemplates(ctx, tenantID, assetClass, inspectionType, activeOnly)
}

func normalizeTemplateItems(in []TemplateItemInput) ([]TemplateItem, error) {
	if len(in) == 0 {
		return nil, fmt.Errorf("%w: a template needs at least one item", ErrValidation)
	}
	out := make([]TemplateItem, 0, len(in))
	for idx, raw := range in {
		it := TemplateItem{
			ID:            uuid.NewString(),
			Seq:           idx + 1,
			Label:         strings.TrimSpace(raw.Label),
			ItemType:      strings.TrimSpace(raw.ItemType),
			Mandatory:     raw.Mandatory,
			PhotoRequired: raw.PhotoRequired,
			FailSeverity:  strings.TrimSpace(raw.FailSeverity),
			HelpText:      strings.TrimSpace(raw.HelpText),
		}
		if it.Label == "" {
			return nil, fmt.Errorf("%w: item %d has no label", ErrValidation, idx+1)
		}
		if it.ItemType == "" {
			it.ItemType = "pass_fail"
		}
		if !ValidItemType(it.ItemType) {
			return nil, fmt.Errorf("%w: item %q has unknown type %q", ErrValidation, it.Label, it.ItemType)
		}
		if it.FailSeverity == "" {
			it.FailSeverity = "medium"
		}
		if !ValidFailSeverity(it.FailSeverity) {
			return nil, fmt.Errorf("%w: item %q has unknown severity %q", ErrValidation, it.Label, it.FailSeverity)
		}
		out = append(out, it)
	}
	return out, nil
}

// StartInspection opens a draft run and snapshots every template item label.
func (s *Service) StartInspection(ctx context.Context, tenantID string, in StartInput) (*Inspection, error) {
	if strings.TrimSpace(in.TemplateID) == "" || strings.TrimSpace(in.VehicleID) == "" {
		return nil, fmt.Errorf("%w: template and vehicle are required", ErrValidation)
	}
	tpl, err := s.repo.GetTemplate(ctx, tenantID, in.TemplateID)
	if err != nil {
		return nil, err
	}
	if !tpl.Active {
		return nil, fmt.Errorf("%w: template is not active", ErrValidation)
	}
	ok, err := s.repo.VehicleExists(ctx, tenantID, in.VehicleID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	insp := &Inspection{
		ID:          uuid.NewString(),
		TenantID:    tenantID,
		TemplateID:  tpl.ID,
		VehicleID:   in.VehicleID,
		Status:      "draft",
		OdometerKM:  in.OdometerKM,
		EngineHours: in.EngineHours,
		GPSLat:      in.GPSLat,
		GPSLng:      in.GPSLng,
	}
	if in.DriverID != "" {
		ok, err := s.repo.DriverExists(ctx, tenantID, in.DriverID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrNotFound
		}
		insp.DriverID = &in.DriverID
	}
	if in.TripID != "" {
		ok, err := s.repo.TripExists(ctx, tenantID, in.TripID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrNotFound
		}
		insp.TripID = &in.TripID
	}
	if err := validateReadings(insp); err != nil {
		return nil, err
	}
	for _, ti := range tpl.Items {
		item := InspectionItem{
			TemplateItemID: strPtr(ti.ID),
			Seq:            ti.Seq,
			Label:          ti.Label,
			ItemType:       ti.ItemType,
			Severity:       strPtr(ti.FailSeverity),
		}
		insp.Items = append(insp.Items, item)
	}
	if err := s.repo.CreateInspection(ctx, insp); err != nil {
		return nil, err
	}
	return s.repo.GetInspection(ctx, tenantID, insp.ID)
}

// GetInspection returns one tenant-scoped run (foreign ids are ErrNotFound).
func (s *Service) GetInspection(ctx context.Context, tenantID, id string) (*Inspection, error) {
	return s.repo.GetInspection(ctx, tenantID, id)
}

// ListInspections returns a page of runs plus the total.
func (s *Service) ListInspections(ctx context.Context, f InspectionFilter) ([]Inspection, int, error) {
	return s.repo.ListInspections(ctx, f)
}

// SaveDraft persists partial answers while keeping the run editable.
func (s *Service) SaveDraft(ctx context.Context, tenantID, id string, in AnswersInput) (*Inspection, error) {
	insp, err := s.repo.GetInspection(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if insp.Status != "draft" {
		return nil, ErrInvalidState
	}
	if err := applyAnswers(insp, in.Answers); err != nil {
		return nil, err
	}
	applyHeader(insp, in)
	if err := validateReadings(insp); err != nil {
		return nil, err
	}
	if err := s.repo.SaveInspectionDraft(ctx, insp); err != nil {
		return nil, err
	}
	return s.repo.GetInspection(ctx, tenantID, id)
}

// Submit enforces mandatory items, required photos and signatures, computes
// the overall result and opens/reuses a maintenance job card for failed
// high/critical items before finalizing the run.
func (s *Service) Submit(ctx context.Context, tenantID, id string, in AnswersInput) (*Inspection, error) {
	insp, err := s.repo.GetInspection(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if insp.Status != "draft" {
		return nil, ErrInvalidState
	}
	tpl, err := s.repo.GetTemplate(ctx, tenantID, insp.TemplateID)
	if err != nil {
		return nil, err
	}
	if err := applyAnswers(insp, in.Answers); err != nil {
		return nil, err
	}
	applyHeader(insp, in)
	if err := validateReadings(insp); err != nil {
		return nil, err
	}
	insp.DriverSignatureURL = strings.TrimSpace(in.DriverSignatureURL)
	insp.InspectorSignatureURL = strings.TrimSpace(in.InspectorSignatureURL)

	media, err := s.repo.ListMedia(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	photoCounts := map[string]int{}
	for _, m := range media {
		if m.MediaType == "photo" && m.InspectionItemID != nil {
			photoCounts[*m.InspectionItemID]++
		}
	}
	tplItems := map[string]TemplateItem{}
	for _, ti := range tpl.Items {
		tplItems[ti.ID] = ti
	}
	if err := validateForSubmit(insp, tplItems, photoCounts); err != nil {
		return nil, err
	}

	result := computeResult(insp.Items, tplItems)
	insp.Result = &result
	if err := s.ensureFailureWorkOrder(ctx, insp, tpl); err != nil {
		return nil, err
	}
	if err := s.repo.SubmitInspection(ctx, insp); err != nil {
		return nil, err
	}
	return s.repo.GetInspection(ctx, tenantID, id)
}

// Review approves or rejects a submitted run.
func (s *Service) Review(ctx context.Context, tenantID, id, reviewerID string, approve bool, notes string) (*Inspection, error) {
	if _, err := s.repo.GetInspection(ctx, tenantID, id); err != nil {
		return nil, err
	}
	status := "rejected"
	if approve {
		status = "approved"
	}
	if err := s.repo.ReviewInspection(ctx, tenantID, id, reviewerID, status, strings.TrimSpace(notes)); err != nil {
		return nil, err
	}
	return s.repo.GetInspection(ctx, tenantID, id)
}

// AddMedia attaches photo/signature evidence to a draft run.
func (s *Service) AddMedia(ctx context.Context, tenantID, inspectionID string, in MediaInput) (*Media, error) {
	insp, err := s.repo.GetInspection(ctx, tenantID, inspectionID)
	if err != nil {
		return nil, err
	}
	if insp.Status != "draft" {
		return nil, ErrInvalidState
	}
	fileURL := strings.TrimSpace(in.FileURL)
	if fileURL == "" {
		return nil, fmt.Errorf("%w: file_url is required", ErrValidation)
	}
	mediaType := strings.TrimSpace(in.MediaType)
	if mediaType == "" {
		mediaType = "photo"
	}
	if !ValidMediaType(mediaType) {
		return nil, fmt.Errorf("%w: unknown media type %q", ErrValidation, mediaType)
	}
	var itemID *string
	if in.ItemID != "" {
		found := false
		for _, it := range insp.Items {
			if it.ID == in.ItemID {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("%w: item does not belong to this inspection", ErrValidation)
		}
		itemID = &in.ItemID
	}
	m := &Media{
		ID:               uuid.NewString(),
		TenantID:         tenantID,
		InspectionID:     inspectionID,
		InspectionItemID: itemID,
		FileURL:          fileURL,
		MediaType:        mediaType,
		CapturedAt:       in.CapturedAt,
	}
	if err := s.repo.AddMedia(ctx, m); err != nil {
		return nil, err
	}
	return m, nil
}

// applyAnswers maps form answers onto the run's item snapshot.
func applyAnswers(insp *Inspection, answers []ItemInput) error {
	byID := make(map[string]*InspectionItem, len(insp.Items))
	for i := range insp.Items {
		byID[insp.Items[i].ID] = &insp.Items[i]
	}
	for _, a := range answers {
		it, ok := byID[a.ItemID]
		if !ok {
			return fmt.Errorf("%w: unknown inspection item %q", ErrValidation, a.ItemID)
		}
		it.Notes = strings.TrimSpace(a.Notes)
		answer := strings.TrimSpace(a.Answer)
		passed := a.Passed
		switch it.ItemType {
		case "pass_fail":
			if passed == nil {
				switch strings.ToLower(answer) {
				case "pass", "passed", "ok":
					passed = boolPtr(true)
				case "fail", "failed":
					passed = boolPtr(false)
				}
			}
			if passed != nil {
				if *passed {
					answer = "pass"
				} else {
					answer = "fail"
				}
			}
		case "yes_no":
			if passed == nil {
				switch strings.ToLower(answer) {
				case "yes":
					passed = boolPtr(true)
				case "no":
					passed = boolPtr(false)
				}
			}
			if passed != nil {
				if *passed {
					answer = "yes"
				} else {
					answer = "no"
				}
			}
		default:
			// Numeric/text/photo/signature items carry no pass/fail verdict.
			passed = nil
		}
		it.Answer = answer
		it.Passed = passed
	}
	return nil
}

func applyHeader(insp *Inspection, in AnswersInput) {
	if in.OdometerKM != nil {
		insp.OdometerKM = in.OdometerKM
	}
	if in.EngineHours != nil {
		insp.EngineHours = in.EngineHours
	}
	if in.GPSLat != nil {
		insp.GPSLat = in.GPSLat
	}
	if in.GPSLng != nil {
		insp.GPSLng = in.GPSLng
	}
}

func validateForSubmit(insp *Inspection, tplItems map[string]TemplateItem, photoCounts map[string]int) error {
	for _, it := range insp.Items {
		ti, known := tplItems[derefStr(it.TemplateItemID)]
		mandatory := !known || ti.Mandatory
		photoRequired := known && ti.PhotoRequired
		photos := photoCounts[it.ID]

		switch it.ItemType {
		case "pass_fail", "yes_no":
			if it.Passed == nil && strings.ToLower(it.Answer) != "na" && mandatory {
				return fmt.Errorf("%w: item %q must be answered pass/fail", ErrValidation, it.Label)
			}
		default:
			if mandatory && strings.TrimSpace(it.Answer) == "" && photos == 0 {
				return fmt.Errorf("%w: item %q is required", ErrValidation, it.Label)
			}
		}
		if photoRequired && photos == 0 {
			return fmt.Errorf("%w: item %q requires a photo", ErrValidation, it.Label)
		}
	}
	if strings.TrimSpace(insp.InspectorSignatureURL) == "" {
		return fmt.Errorf("%w: inspector signature is required", ErrValidation)
	}
	if insp.DriverID != nil && strings.TrimSpace(insp.DriverSignatureURL) == "" {
		return fmt.Errorf("%w: driver signature is required", ErrValidation)
	}
	return nil
}

// computeResult: a failed mandatory item fails the run; any other failure
// downgrades it to conditional. Unknown template items fail closed.
func computeResult(items []InspectionItem, tplItems map[string]TemplateItem) string {
	result := "pass"
	for _, it := range items {
		if !it.Failed() {
			continue
		}
		ti, known := tplItems[derefStr(it.TemplateItemID)]
		if !known || ti.Mandatory {
			return "fail"
		}
		result = "conditional"
	}
	return result
}

// ensureFailureWorkOrder links every failed high/critical item to one open job
// card, reusing the vehicle's existing card when there is one (the 00194
// partial unique index is the concurrency guard).
func (s *Service) ensureFailureWorkOrder(ctx context.Context, insp *Inspection, tpl *Template) error {
	var failed []*InspectionItem
	for i := range insp.Items {
		it := &insp.Items[i]
		if !it.Failed() {
			continue
		}
		sev := derefStr(it.Severity)
		if sev == "high" || sev == "critical" {
			failed = append(failed, it)
		}
	}
	if len(failed) == 0 {
		return nil
	}
	woID, err := s.repo.FindOpenWorkOrder(ctx, insp.TenantID, insp.VehicleID)
	if err != nil {
		return err
	}
	if woID == "" {
		labels := make([]string, 0, len(failed))
		for _, it := range failed {
			labels = append(labels, it.Label)
		}
		title := "Inspection failure: " + truncate(failed[0].Label, 60)
		desc := fmt.Sprintf("Auto-opened from %s inspection %s (%s). Failed items: %s",
			tpl.InspectionType, insp.ID, tpl.Name, strings.Join(labels, "; "))
		woID, err = s.repo.CreateWorkOrder(ctx, insp.TenantID, insp.VehicleID, title, desc)
		if err != nil {
			// A concurrent opener won the open-card unique index: attach to it.
			existing, ferr := s.repo.FindOpenWorkOrder(ctx, insp.TenantID, insp.VehicleID)
			if ferr != nil || existing == "" {
				return err
			}
			woID = existing
		}
	}
	for _, it := range failed {
		id := woID
		it.WorkOrderID = &id
	}
	return nil
}

func validateReadings(i *Inspection) error {
	if i.OdometerKM != nil && *i.OdometerKM < 0 {
		return fmt.Errorf("%w: odometer cannot be negative", ErrValidation)
	}
	if i.EngineHours != nil && *i.EngineHours < 0 {
		return fmt.Errorf("%w: engine hours cannot be negative", ErrValidation)
	}
	return validateGPS(i.GPSLat, i.GPSLng)
}

func validateGPS(lat, lng *float64) error {
	if lat != nil && (*lat < -90 || *lat > 90) {
		return fmt.Errorf("%w: gps_lat out of range", ErrValidation)
	}
	if lng != nil && (*lng < -180 || *lng > 180) {
		return fmt.Errorf("%w: gps_lng out of range", ErrValidation)
	}
	return nil
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

func strPtr(s string) *string { return &s }

func boolPtr(b bool) *bool { return &b }

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// Interface guard: a compile error here means Repository grew a method the
// SQL implementation forgot.
var _ Repository = (*SQLRepository)(nil)

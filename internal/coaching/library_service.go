package coaching

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Module library application layer (00197/00199): module authoring, localized
// variants, risk-event mapping, asset registration and idempotent seeding.
// Handlers only parse forms; every rule lives here.

func (s *Service) LibraryModules(ctx context.Context, tenantID string, f ModuleFilter) ([]Module, error) {
	if tenantID == "" {
		return nil, ErrInvalidInput
	}
	if f.Status != "" && !ValidModuleStatus(f.Status) {
		return nil, fmt.Errorf("%w: unknown status %q", ErrInvalidInput, f.Status)
	}
	if f.Category != "" && !ValidModuleCategory(f.Category) {
		return nil, fmt.Errorf("%w: unknown category %q", ErrInvalidInput, f.Category)
	}
	return s.repo.ListLibraryModules(ctx, tenantID, f)
}

func (s *Service) ModuleDetail(ctx context.Context, tenantID, moduleID string) (*ModuleDetail, error) {
	if tenantID == "" || moduleID == "" {
		return nil, ErrInvalidInput
	}
	m, err := s.repo.GetModule(ctx, tenantID, moduleID)
	if err != nil {
		return nil, err
	}
	locs, err := s.repo.ListLocalizations(ctx, tenantID, moduleID)
	if err != nil {
		return nil, err
	}
	risks, err := s.repo.ListRiskEvents(ctx, tenantID, moduleID)
	if err != nil {
		return nil, err
	}
	assets, err := s.repo.ListAssets(ctx, tenantID, moduleID)
	if err != nil {
		return nil, err
	}
	return &ModuleDetail{Module: m, Localizations: locs, RiskEvents: risks, Assets: assets}, nil
}

// CreateModule authors a module (custom by default) in DRAFT. Code is unique
// per tenant; the pre-check gives a clean error and the UNIQUE constraint
// closes the race.
func (s *Service) CreateModule(ctx context.Context, tenantID, createdBy string, in ModuleInput) (*Module, error) {
	if tenantID == "" {
		return nil, ErrInvalidInput
	}
	in, err := normalizeModuleInput(in)
	if err != nil {
		return nil, err
	}
	if _, err := s.repo.GetModuleByCode(ctx, tenantID, in.Code); err == nil {
		return nil, fmt.Errorf("%w: module code %q already exists", ErrDuplicate, in.Code)
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	m := &Module{
		ID: newID(), TenantID: tenantID, Code: in.Code, Title: in.Title,
		Description: in.Description, Category: in.Category, Source: in.Source,
		DefaultLocale: in.DefaultLocale, DurationSeconds: in.DurationSeconds,
		ContentJSON: in.ContentJSON, QuizPassPercent: in.QuizPassPercent,
		AcknowledgementRequired: in.AcknowledgementRequired, Status: ModuleDraft,
	}
	if err := s.repo.InsertModule(ctx, m, createdBy, s.now().UTC()); err != nil {
		if isDuplicateErr(err) {
			return nil, fmt.Errorf("%w: module code %q already exists", ErrDuplicate, in.Code)
		}
		return nil, err
	}
	return m, nil
}

// UpdateModule edits the authoring fields. Source and status are deliberately
// not writable here: status has its own transition method and source records
// where the module came from.
func (s *Service) UpdateModule(ctx context.Context, tenantID, moduleID string, in ModuleInput) (*Module, error) {
	if tenantID == "" || moduleID == "" {
		return nil, ErrInvalidInput
	}
	existing, err := s.repo.GetModule(ctx, tenantID, moduleID)
	if err != nil {
		return nil, err
	}
	in, err = normalizeModuleInput(in)
	if err != nil {
		return nil, err
	}
	if in.Code != existing.Code {
		if other, err := s.repo.GetModuleByCode(ctx, tenantID, in.Code); err == nil && other.ID != existing.ID {
			return nil, fmt.Errorf("%w: module code %q already exists", ErrDuplicate, in.Code)
		} else if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}
	existing.Code = in.Code
	existing.Title = in.Title
	existing.Description = in.Description
	existing.Category = in.Category
	existing.DefaultLocale = in.DefaultLocale
	existing.DurationSeconds = in.DurationSeconds
	existing.ContentJSON = in.ContentJSON
	existing.QuizPassPercent = in.QuizPassPercent
	existing.AcknowledgementRequired = in.AcknowledgementRequired
	if err := s.repo.UpdateModule(ctx, existing, s.now().UTC()); err != nil {
		if isDuplicateErr(err) {
			return nil, fmt.Errorf("%w: module code %q already exists", ErrDuplicate, in.Code)
		}
		return nil, err
	}
	return existing, nil
}

// SetModuleStatus moves a module through DRAFT/PUBLISHED/ARCHIVED. Publishing
// validates the content document so a broken module is never assignable.
func (s *Service) SetModuleStatus(ctx context.Context, tenantID, moduleID, status string) (*Module, error) {
	if tenantID == "" || moduleID == "" {
		return nil, ErrInvalidInput
	}
	status = strings.ToUpper(strings.TrimSpace(status))
	if !ValidModuleStatus(status) {
		return nil, fmt.Errorf("%w: unknown status %q", ErrInvalidInput, status)
	}
	m, err := s.repo.GetModule(ctx, tenantID, moduleID)
	if err != nil {
		return nil, err
	}
	if status == ModulePublished {
		if _, err := ParseContentSteps(m.ContentJSON); err != nil {
			return nil, err
		}
	}
	ok, err := s.repo.SetModuleStatus(ctx, tenantID, moduleID, status, s.now().UTC())
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	m.Status = status
	return m, nil
}

// ---- localizations ----

func (s *Service) ListLocalizations(ctx context.Context, tenantID, moduleID string) ([]Localization, error) {
	if err := s.requireModule(ctx, tenantID, moduleID); err != nil {
		return nil, err
	}
	return s.repo.ListLocalizations(ctx, tenantID, moduleID)
}

// UpsertLocalization writes exactly one variant per module+locale.
func (s *Service) UpsertLocalization(ctx context.Context, tenantID, moduleID string, in LocalizationInput) (*Localization, error) {
	if err := s.requireModule(ctx, tenantID, moduleID); err != nil {
		return nil, err
	}
	in.Locale = strings.ToLower(strings.TrimSpace(in.Locale))
	in.Title = strings.TrimSpace(in.Title)
	in.Description = strings.TrimSpace(in.Description)
	if in.Locale == "" || in.Title == "" {
		return nil, fmt.Errorf("%w: locale and title are required", ErrInvalidInput)
	}
	if strings.TrimSpace(in.ContentJSON) == "" || strings.TrimSpace(in.ContentJSON) == "[]" {
		in.ContentJSON = "[]" // delivery falls back to the module content
	} else if _, err := ParseContentSteps(in.ContentJSON); err != nil {
		return nil, err
	}
	if err := s.repo.UpsertLocalization(ctx, tenantID, moduleID, in, s.now().UTC()); err != nil {
		return nil, err
	}
	return &Localization{ModuleID: moduleID, Locale: in.Locale, Title: in.Title,
		Description: in.Description, ContentJSON: in.ContentJSON}, nil
}

func (s *Service) DeleteLocalization(ctx context.Context, tenantID, moduleID, locale string) error {
	if err := s.requireModule(ctx, tenantID, moduleID); err != nil {
		return err
	}
	ok, err := s.repo.DeleteLocalization(ctx, tenantID, moduleID, strings.ToLower(strings.TrimSpace(locale)))
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	return nil
}

// LocalizationFor resolves locale with fallback to the module default locale.
// Nil is not an error: callers render the module's own (default) content.
func (s *Service) LocalizationFor(ctx context.Context, tenantID, moduleID, locale string) (*Localization, error) {
	if tenantID == "" || moduleID == "" {
		return nil, ErrInvalidInput
	}
	m, err := s.repo.GetModule(ctx, tenantID, moduleID)
	if err != nil {
		return nil, err
	}
	variants, err := s.repo.ListLocalizations(ctx, tenantID, moduleID)
	if err != nil {
		return nil, err
	}
	return ResolveLocalization(m, locale, variants), nil
}

// ---- risk-event mapping ----

func (s *Service) ListRiskEvents(ctx context.Context, tenantID, moduleID string) ([]ModuleRiskEvent, error) {
	if err := s.requireModule(ctx, tenantID, moduleID); err != nil {
		return nil, err
	}
	return s.repo.ListRiskEvents(ctx, tenantID, moduleID)
}

// MapRiskEvent validates the event against the videotelematics enums and
// dedupes: a repeated mapping reports false without an error.
func (s *Service) MapRiskEvent(ctx context.Context, tenantID, moduleID, source, eventType string) (bool, error) {
	if err := s.requireModule(ctx, tenantID, moduleID); err != nil {
		return false, err
	}
	source = strings.ToUpper(strings.TrimSpace(source))
	eventType = strings.ToUpper(strings.TrimSpace(eventType))
	if !ValidRiskEvent(source, eventType) {
		return false, fmt.Errorf("%w: unknown risk event %s/%s", ErrInvalidInput, source, eventType)
	}
	return s.repo.InsertRiskEvent(ctx, tenantID, moduleID, source, eventType)
}

func (s *Service) UnmapRiskEvent(ctx context.Context, tenantID, moduleID, source, eventType string) error {
	if err := s.requireModule(ctx, tenantID, moduleID); err != nil {
		return err
	}
	ok, err := s.repo.DeleteRiskEvent(ctx, tenantID, moduleID,
		strings.ToUpper(strings.TrimSpace(source)), strings.ToUpper(strings.TrimSpace(eventType)))
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	return nil
}

// ---- assets ----

func (s *Service) ListAssets(ctx context.Context, tenantID, moduleID string) ([]ModuleAsset, error) {
	if err := s.requireModule(ctx, tenantID, moduleID); err != nil {
		return nil, err
	}
	return s.repo.ListAssets(ctx, tenantID, moduleID)
}

// RegisterAsset records media metadata; storage_key is unique per module so
// the same object cannot be registered twice.
func (s *Service) RegisterAsset(ctx context.Context, tenantID, moduleID string, in AssetInput) (*ModuleAsset, error) {
	if err := s.requireModule(ctx, tenantID, moduleID); err != nil {
		return nil, err
	}
	in.AssetType = strings.ToUpper(strings.TrimSpace(in.AssetType))
	in.StorageKey = strings.TrimSpace(in.StorageKey)
	in.MimeType = strings.TrimSpace(in.MimeType)
	in.Checksum = strings.TrimSpace(in.Checksum)
	in.Locale = strings.ToLower(strings.TrimSpace(in.Locale))
	if in.Locale == "" {
		in.Locale = "en"
	}
	if !ValidAssetType(in.AssetType) {
		return nil, fmt.Errorf("%w: unknown asset type %q", ErrInvalidInput, in.AssetType)
	}
	if in.StorageKey == "" {
		return nil, fmt.Errorf("%w: storage key is required", ErrInvalidInput)
	}
	if in.SizeBytes < 0 || in.DurationSeconds < 0 {
		return nil, fmt.Errorf("%w: size and duration cannot be negative", ErrInvalidInput)
	}
	a := &ModuleAsset{
		ID: newID(), TenantID: tenantID, ModuleID: moduleID, AssetType: in.AssetType,
		StorageKey: in.StorageKey, MimeType: in.MimeType, SizeBytes: in.SizeBytes,
		DurationSeconds: in.DurationSeconds, Checksum: in.Checksum, Locale: in.Locale,
	}
	ok, err := s.repo.InsertAsset(ctx, a)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: asset %q is already registered", ErrDuplicate, in.StorageKey)
	}
	return a, nil
}

func (s *Service) DeleteAsset(ctx context.Context, tenantID, moduleID, assetID string) error {
	if err := s.requireModule(ctx, tenantID, moduleID); err != nil {
		return err
	}
	ok, err := s.repo.DeleteAsset(ctx, tenantID, moduleID, assetID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	return nil
}

// ---- library seeding ----

// SeedLibrary inserts the built-in library modules for a tenant, idempotent by
// code: re-running creates nothing and never overwrites a tenant's edits.
func (s *Service) SeedLibrary(ctx context.Context, tenantID string) (int, error) {
	if tenantID == "" {
		return 0, ErrInvalidInput
	}
	created := 0
	now := s.now().UTC()
	for _, def := range seedLibraryDefinitions() {
		if _, err := s.repo.GetModuleByCode(ctx, tenantID, def.Code); err == nil {
			continue
		} else if !errors.Is(err, ErrNotFound) {
			return created, err
		}
		content, err := EncodeContentSteps(def.Steps)
		if err != nil {
			return created, err
		}
		m := &Module{
			ID: newID(), TenantID: tenantID, Code: def.Code, Title: def.Title,
			Description: def.Description, Category: def.Category, Source: ModuleSourceLibrary,
			DefaultLocale: "en", DurationSeconds: def.DurationSeconds, ContentJSON: content,
			QuizPassPercent: def.QuizPassPercent, AcknowledgementRequired: def.Acknowledgement,
			Status: ModulePublished,
		}
		if err := s.repo.InsertModule(ctx, m, "system", now); err != nil {
			if isDuplicateErr(err) {
				continue // another writer seeded it first
			}
			return created, err
		}
		created++
	}
	return created, nil
}

type librarySeedModule struct {
	Code            string
	Title           string
	Description     string
	Category        string
	DurationSeconds int
	QuizPassPercent int
	Acknowledgement bool
	Steps           []ContentStep
}

// seedLibraryDefinitions is the built-in coaching library. Codes are stable
// because idempotent seeding keys on them.
func seedLibraryDefinitions() []librarySeedModule {
	return []librarySeedModule{
		{
			Code: "SAFE-FOLLOWING", Title: "Safe following distance",
			Description: "Keep a three-second gap and read the road ahead.",
			Category:    CategorySafety, DurationSeconds: 240, QuizPassPercent: 80, Acknowledgement: true,
			Steps: []ContentStep{
				{Type: StepVideo, Title: "Watch: the three-second rule", Body: "Pick a fixed object; count three seconds after the vehicle ahead passes it."},
				{Type: StepPolicy, Title: "Fleet policy", Body: "Maintain at least a three-second gap, doubled in rain or low light."},
				{Type: StepQuiz, Title: "Check your understanding", Question: "Minimum gap at highway speed in dry weather?", Options: []string{"One second", "Three seconds", "Half a second"}, CorrectIndex: 1},
				{Type: StepAck, Title: "I understand", Body: "I will keep a three-second gap and increase it in poor conditions."},
			},
		},
		{
			Code: "SAFE-DROWSY", Title: "Drowsy driving",
			Description: "Spot fatigue early and stop before it becomes a crash risk.",
			Category:    CategorySafety, DurationSeconds: 180, QuizPassPercent: 80, Acknowledgement: true,
			Steps: []ContentStep{
				{Type: StepVideo, Title: "Watch: warning signs", Body: "Yawning, heavy eyelids, drifting between lanes."},
				{Type: StepPolicy, Title: "Fleet policy", Body: "Stop at the next safe place and rest for 20 minutes; do not push through."},
				{Type: StepQuiz, Title: "Check your understanding", Question: "What is the right response to drowsiness?", Options: []string{"Open the window", "Stop and rest", "Drive faster"}, CorrectIndex: 1},
				{Type: StepAck, Title: "I understand", Body: "I will stop and rest when I feel drowsy."},
			},
		},
		{
			Code: "FUEL-IDLE", Title: "Idle reduction",
			Description: "Cut unnecessary idling to save fuel and engine hours.",
			Category:    CategoryFuel, DurationSeconds: 150, QuizPassPercent: 70, Acknowledgement: false,
			Steps: []ContentStep{
				{Type: StepPolicy, Title: "Why it matters", Body: "Idling burns fuel and adds engine wear with zero kilometres moved."},
				{Type: StepPolicy, Title: "Fleet policy", Body: "Switch off when parked for more than five minutes, except in traffic."},
				{Type: StepQuiz, Title: "Check your understanding", Question: "When should you switch the engine off?", Options: []string{"Parked over five minutes", "At every red light", "Never"}, CorrectIndex: 0},
			},
		},
	}
}

// ---- helpers ----

func (s *Service) requireModule(ctx context.Context, tenantID, moduleID string) error {
	if tenantID == "" || moduleID == "" {
		return ErrInvalidInput
	}
	_, err := s.repo.GetModule(ctx, tenantID, moduleID)
	return err
}

func normalizeModuleInput(in ModuleInput) (ModuleInput, error) {
	in.Code = strings.ToUpper(strings.TrimSpace(in.Code))
	in.Title = strings.TrimSpace(in.Title)
	in.Description = strings.TrimSpace(in.Description)
	in.Category = strings.ToUpper(strings.TrimSpace(in.Category))
	in.Source = strings.ToUpper(strings.TrimSpace(in.Source))
	in.DefaultLocale = strings.ToLower(strings.TrimSpace(in.DefaultLocale))
	if in.Code == "" || len(in.Code) > 64 {
		return in, fmt.Errorf("%w: code is required (max 64 chars)", ErrInvalidInput)
	}
	if in.Title == "" {
		return in, fmt.Errorf("%w: title is required", ErrInvalidInput)
	}
	if in.Category == "" {
		in.Category = CategorySafety
	}
	if !ValidModuleCategory(in.Category) {
		return in, fmt.Errorf("%w: unknown category %q", ErrInvalidInput, in.Category)
	}
	if in.Source == "" {
		in.Source = ModuleSourceCustom
	}
	if in.Source != ModuleSourceLibrary && in.Source != ModuleSourceCustom {
		return in, fmt.Errorf("%w: unknown source %q", ErrInvalidInput, in.Source)
	}
	if in.DefaultLocale == "" {
		in.DefaultLocale = "en"
	}
	if in.DurationSeconds < 0 {
		return in, fmt.Errorf("%w: duration cannot be negative", ErrInvalidInput)
	}
	if err := ValidatePassPercent(in.QuizPassPercent); err != nil {
		return in, err
	}
	content := strings.TrimSpace(in.ContentJSON)
	if content == "" || content == "null" {
		content = "[]"
	}
	if content != "[]" {
		steps, err := ParseContentSteps(content)
		if err != nil {
			return in, err
		}
		encoded, err := EncodeContentSteps(steps)
		if err != nil {
			return in, err
		}
		content = encoded
	}
	in.ContentJSON = content
	return in, nil
}

// isDuplicateErr maps a UNIQUE violation from either SQLite or Postgres to the
// domain duplicate rule.
func isDuplicateErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") ||
		strings.Contains(msg, "duplicate key") ||
		strings.Contains(msg, "23505")
}

// RegisterUploadedFile records a stored coaching asset blob in the shared
// files table (the handler owns the bytes, the repository owns the SQL).
func (s *Service) RegisterUploadedFile(ctx context.Context, tenantID, moduleID, name, originalName, relPath, mime string, size int64) error {
	return s.repo.RegisterUploadedFile(ctx, tenantID, moduleID, name, originalName, relPath, mime, size)
}

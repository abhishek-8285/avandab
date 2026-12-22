package coaching

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"transport-app/internal/videotelematics"
)

// Module statuses mirror coaching_modules.status. Only PUBLISHED modules can
// be assigned to a driver.
const (
	ModuleDraft     = "DRAFT"
	ModulePublished = "PUBLISHED"
	ModuleArchived  = "ARCHIVED"
)

// Module sources mirror coaching_modules.source.
const (
	ModuleSourceLibrary = "LIBRARY"
	ModuleSourceCustom  = "CUSTOM"
)

// Module categories mirror coaching_modules.category.
const (
	CategorySafety     = "SAFETY"
	CategoryCompliance = "COMPLIANCE"
	CategoryFuel       = "FUEL"
	CategoryCustomer   = "CUSTOMER"
	CategoryOther      = "OTHER"
)

// Asset types mirror coaching_module_assets.asset_type.
const (
	AssetVideo          = "VIDEO"
	AssetPolicyDocument = "POLICY_DOCUMENT"
	AssetImage          = "IMAGE"
	AssetSubtitle       = "SUBTITLE"
)

// Risk event sources mirror coaching_module_risk_events.event_source.
const (
	RiskSourceVideo     = "VIDEO"
	RiskSourceBehaviour = "BEHAVIOUR"
)

// ModuleFilter narrows the library grid.
type ModuleFilter struct {
	Status   string
	Category string
	Source   string
	Search   string
	Limit    int
	Offset   int
}

// ModuleInput is the authoring form for a module (create or update).
type ModuleInput struct {
	Code                    string
	Title                   string
	Description             string
	Category                string
	Source                  string
	DefaultLocale           string
	DurationSeconds         int
	ContentJSON             string
	QuizPassPercent         int
	AcknowledgementRequired bool
}

// LocalizationInput is one localized variant of a module.
type LocalizationInput struct {
	Locale      string
	Title       string
	Description string
	ContentJSON string
}

// AssetInput registers media metadata for a module. StorageKey is the object
// storage key (relative path); bytes are never stored in this table.
type AssetInput struct {
	AssetType       string `json:"asset_type"`
	StorageKey      string `json:"storage_key"`
	MimeType        string `json:"mime_type"`
	SizeBytes       int64  `json:"size_bytes"`
	DurationSeconds int    `json:"duration_seconds"`
	Checksum        string `json:"checksum"`
	Locale          string `json:"locale"`
}

// ModuleRiskEvent maps a module to one videotelematics event type.
type ModuleRiskEvent struct {
	ID          string
	TenantID    string
	ModuleID    string
	EventSource string
	EventType   string
}

// ModuleAsset is a coaching_module_assets row.
type ModuleAsset struct {
	ID              string
	TenantID        string
	ModuleID        string
	AssetType       string
	StorageKey      string
	MimeType        string
	SizeBytes       int64
	DurationSeconds int
	Checksum        string
	Locale          string
	CreatedAt       time.Time
}

// ModuleDetail is everything the editor needs for one module.
type ModuleDetail struct {
	Module        *Module
	Localizations []Localization
	RiskEvents    []ModuleRiskEvent
	Assets        []ModuleAsset
}

// ModuleStatuses lists the valid statuses in workflow order.
func ModuleStatuses() []string { return []string{ModuleDraft, ModulePublished, ModuleArchived} }

// ModuleCategories lists the valid categories.
func ModuleCategories() []string {
	return []string{CategorySafety, CategoryCompliance, CategoryFuel, CategoryCustomer, CategoryOther}
}

// ModuleSources lists the valid sources.
func ModuleSources() []string { return []string{ModuleSourceLibrary, ModuleSourceCustom} }

// AssetTypes lists the valid asset types.
func AssetTypes() []string {
	return []string{AssetVideo, AssetPolicyDocument, AssetImage, AssetSubtitle}
}

// RiskEventSources lists the valid event sources.
func RiskEventSources() []string { return []string{RiskSourceVideo, RiskSourceBehaviour} }

// RiskEventTypes returns the videotelematics event enum the risk mapping may
// reference. Event types are shared by both sources; the source records where
// the event was observed (camera vs telematics behaviour stream).
func RiskEventTypes() []string {
	return []string{
		videotelematics.EventTypeDrowsiness,
		videotelematics.EventTypeCellphone,
		videotelematics.EventTypeSeatbeltUnbuckled,
		videotelematics.EventTypeSmoking,
		videotelematics.EventTypeYawning,
		videotelematics.EventTypeFaceMismatch,
		videotelematics.EventTypeCameraObstruction,
		videotelematics.EventTypeFCW,
		videotelematics.EventTypeLDW,
		videotelematics.EventTypeTailgating,
		videotelematics.EventTypePCW,
		videotelematics.EventTypeHarshCornering,
		videotelematics.EventTypeHarshBraking,
		videotelematics.EventTypePanicSOS,
	}
}

// ValidRiskEvent reports whether source/eventType match the videotelematics
// event enums.
func ValidRiskEvent(source, eventType string) bool {
	validSource := false
	for _, s := range RiskEventSources() {
		if s == source {
			validSource = true
			break
		}
	}
	if !validSource {
		return false
	}
	for _, e := range RiskEventTypes() {
		if e == eventType {
			return true
		}
	}
	return false
}

// ValidModuleStatus reports whether status is writable.
func ValidModuleStatus(status string) bool {
	for _, s := range ModuleStatuses() {
		if s == status {
			return true
		}
	}
	return false
}

// ValidModuleCategory reports whether category is one of the schema values.
func ValidModuleCategory(category string) bool {
	for _, c := range ModuleCategories() {
		if c == category {
			return true
		}
	}
	return false
}

// ValidAssetType reports whether assetType is one of the schema values.
func ValidAssetType(assetType string) bool {
	for _, a := range AssetTypes() {
		if a == assetType {
			return true
		}
	}
	return false
}

// ValidatePassPercent enforces coaching_modules.quiz_pass_percent's 0..100.
func ValidatePassPercent(percent int) error {
	if percent < 0 || percent > 100 {
		return fmt.Errorf("%w: quiz pass percent must be between 0 and 100", ErrInvalidInput)
	}
	return nil
}

// ValidateContentSteps enforces an ordered, renderable VIDEO/POLICY/QUIZ/ACK
// document: at least one step, every step a known kind, and every quiz
// complete (question, at least two non-empty options, in-range answer).
func ValidateContentSteps(steps []ContentStep) error {
	if len(steps) == 0 {
		return fmt.Errorf("%w: module content needs at least one step", ErrInvalidInput)
	}
	for i, s := range steps {
		switch s.Type {
		case StepVideo, StepPolicy, StepAck:
		case StepQuiz:
			if strings.TrimSpace(s.Question) == "" {
				return fmt.Errorf("%w: step %d quiz has no question", ErrInvalidInput, i)
			}
			if len(s.Options) < 2 {
				return fmt.Errorf("%w: step %d quiz needs at least two options", ErrInvalidInput, i)
			}
			for j, opt := range s.Options {
				if strings.TrimSpace(opt) == "" {
					return fmt.Errorf("%w: step %d option %d is empty", ErrInvalidInput, i, j)
				}
			}
			if s.CorrectIndex < 0 || s.CorrectIndex >= len(s.Options) {
				return fmt.Errorf("%w: step %d correct index is out of range", ErrInvalidInput, i)
			}
		default:
			return fmt.Errorf("%w: step %d has unknown type %q", ErrInvalidInput, i, s.Type)
		}
	}
	return nil
}

// ParseContentSteps decodes and validates a content_json document.
func ParseContentSteps(raw string) ([]ContentStep, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return nil, fmt.Errorf("%w: module content is empty", ErrInvalidInput)
	}
	var steps []ContentStep
	if err := json.Unmarshal([]byte(trimmed), &steps); err != nil {
		return nil, fmt.Errorf("%w: content_json: %v", ErrInvalidInput, err)
	}
	if err := ValidateContentSteps(steps); err != nil {
		return nil, err
	}
	return steps, nil
}

// EncodeContentSteps validates and serializes an ordered step document.
func EncodeContentSteps(steps []ContentStep) (string, error) {
	if err := ValidateContentSteps(steps); err != nil {
		return "", err
	}
	raw, err := json.Marshal(steps)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// ResolveLocalization picks the variant for locale, falling back to the
// module's default locale. Nil when neither exists (callers use the module).
func ResolveLocalization(module *Module, locale string, variants []Localization) *Localization {
	if module == nil {
		return nil
	}
	locale = strings.TrimSpace(strings.ToLower(locale))
	var fallback *Localization
	for i := range variants {
		v := &variants[i]
		l := strings.ToLower(v.Locale)
		if l == locale {
			return v
		}
		if l == strings.ToLower(module.DefaultLocale) {
			fallback = v
		}
	}
	return fallback
}

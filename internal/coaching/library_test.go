package coaching

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validModuleInput(code string) ModuleInput {
	return ModuleInput{
		Code: code, Title: "Module " + code, Description: "desc",
		Category: CategorySafety, DefaultLocale: "en", DurationSeconds: 120,
		QuizPassPercent: 80, AcknowledgementRequired: true,
		ContentJSON: `[
			{"type":"video","title":"Watch","body":"Clip"},
			{"type":"policy","title":"Policy","body":"Keep distance."},
			{"type":"quiz","title":"Check","question":"Safe gap?","options":["One second","Three seconds"],"correct_index":1},
			{"type":"ack","title":"Ack","body":"I will."}
		]`,
	}
}

func (f *fixture) createModule(t *testing.T, tenantID, code string) *Module {
	t.Helper()
	m, err := f.svc.CreateModule(context.Background(), tenantID, "user-"+tenantID, validModuleInput(code))
	require.NoError(t, err)
	return m
}

func TestCoachingLibrary_ContentValidation(t *testing.T) {
	valid := []ContentStep{
		{Type: StepVideo, Title: "v"},
		{Type: StepPolicy, Title: "p"},
		{Type: StepQuiz, Title: "q", Question: "Q?", Options: []string{"a", "b"}, CorrectIndex: 1},
		{Type: StepAck, Title: "a"},
	}
	require.NoError(t, ValidateContentSteps(valid))

	cases := []struct {
		name  string
		steps []ContentStep
	}{
		{"empty", nil},
		{"unknown type", []ContentStep{{Type: "carousel", Title: "x"}}},
		{"quiz no options", []ContentStep{{Type: StepQuiz, Title: "q", Question: "Q?"}}},
		{"quiz one option", []ContentStep{{Type: StepQuiz, Title: "q", Question: "Q?", Options: []string{"a"}, CorrectIndex: 0}}},
		{"quiz empty option", []ContentStep{{Type: StepQuiz, Title: "q", Question: "Q?", Options: []string{"a", " "}, CorrectIndex: 0}}},
		{"quiz no question", []ContentStep{{Type: StepQuiz, Title: "q", Options: []string{"a", "b"}, CorrectIndex: 0}}},
		{"quiz index out of range", []ContentStep{{Type: StepQuiz, Title: "q", Question: "Q?", Options: []string{"a", "b"}, CorrectIndex: 2}}},
		{"quiz negative index", []ContentStep{{Type: StepQuiz, Title: "q", Question: "Q?", Options: []string{"a", "b"}, CorrectIndex: -1}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorIs(t, ValidateContentSteps(tc.steps), ErrInvalidInput)
		})
	}

	assert.NoError(t, ValidatePassPercent(0))
	assert.NoError(t, ValidatePassPercent(100))
	assert.ErrorIs(t, ValidatePassPercent(-1), ErrInvalidInput)
	assert.ErrorIs(t, ValidatePassPercent(101), ErrInvalidInput)

	// Malformed JSON and empty documents are rejected by the parser.
	_, err := ParseContentSteps(`not json`)
	assert.ErrorIs(t, err, ErrInvalidInput)
	_, err = ParseContentSteps(`[]`)
	assert.ErrorIs(t, err, ErrInvalidInput)

	encoded, err := EncodeContentSteps(valid)
	require.NoError(t, err)
	decoded, err := ParseContentSteps(encoded)
	require.NoError(t, err)
	assert.Len(t, decoded, 4)
}

func TestCoachingLibrary_UniqueCodePerTenant(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	m := f.createModule(t, "tenant-A", "SAFE-UNIQUE")
	assert.Equal(t, ModuleDraft, m.Status)
	assert.Equal(t, ModuleSourceCustom, m.Source)

	_, err := f.svc.CreateModule(ctx, "tenant-A", "user-A", validModuleInput("safe-unique"))
	assert.ErrorIs(t, err, ErrDuplicate, "code is normalized and unique per tenant")

	// The same code is fine in another tenant.
	other := f.createModule(t, "tenant-B", "SAFE-UNIQUE")
	assert.Equal(t, "tenant-B", other.TenantID)

	// The DB constraint is the race-safe backstop behind the service check.
	_, err = f.db.Exec(`INSERT INTO coaching_modules (id, tenant_id, code, title)
		VALUES ('dup-1','tenant-A','SAFE-UNIQUE','dup')`)
	assert.Error(t, err)
}

func TestCoachingLibrary_LocalizationFallback(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	m := f.createModule(t, "tenant-A", "LOC-1")

	_, err := f.svc.UpsertLocalization(ctx, "tenant-A", m.ID, LocalizationInput{Locale: "en", Title: "English"})
	require.NoError(t, err)
	_, err = f.svc.UpsertLocalization(ctx, "tenant-A", m.ID, LocalizationInput{Locale: "hi", Title: "Hindi", ContentJSON: `[{"type":"policy","title":"नीति","body":"दूरी"}]`})
	require.NoError(t, err)

	// One variant per module+locale: the second write updates in place.
	_, err = f.svc.UpsertLocalization(ctx, "tenant-A", m.ID, LocalizationInput{Locale: "hi", Title: "Hindi v2"})
	require.NoError(t, err)
	locs, err := f.svc.ListLocalizations(ctx, "tenant-A", m.ID)
	require.NoError(t, err)
	require.Len(t, locs, 2)
	assert.Equal(t, "Hindi v2", ResolveLocalization(m, "hi", locs).Title)

	// Exact match, then fallback to default_locale, then nil.
	got, err := f.svc.LocalizationFor(ctx, "tenant-A", m.ID, "hi")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "hi", got.Locale)
	got, err = f.svc.LocalizationFor(ctx, "tenant-A", m.ID, "ta")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "en", got.Locale)
	assert.Nil(t, ResolveLocalization(m, "ta", nil))

	// Cross-tenant access is indistinguishable from missing.
	_, err = f.svc.LocalizationFor(ctx, "tenant-B", m.ID, "hi")
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = f.svc.UpsertLocalization(ctx, "tenant-B", m.ID, LocalizationInput{Locale: "hi", Title: "x"})
	assert.ErrorIs(t, err, ErrNotFound)

	// Empty localization content falls back to the module content at delivery.
	assert.Equal(t, "[]", locs[0].ContentJSON)
}

func TestCoachingLibrary_OnlyPublishedAssignable(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	m := f.createModule(t, "tenant-A", "PUB-1")

	_, err := f.svc.Assign(ctx, "tenant-A", AssignInput{DriverID: "drv-A", ModuleID: m.ID})
	assert.ErrorIs(t, err, ErrInvalidInput, "a DRAFT module cannot be assigned")

	_, err = f.svc.SetModuleStatus(ctx, "tenant-A", m.ID, ModulePublished)
	require.NoError(t, err)
	a, err := f.svc.Assign(ctx, "tenant-A", AssignInput{DriverID: "drv-A", ModuleID: m.ID})
	require.NoError(t, err)

	_, err = f.svc.SetModuleStatus(ctx, "tenant-A", m.ID, ModuleArchived)
	require.NoError(t, err)
	_, err = f.svc.Assign(ctx, "tenant-A", AssignInput{DriverID: "drv-A", ModuleID: m.ID})
	assert.ErrorIs(t, err, ErrInvalidInput, "an ARCHIVED module cannot be assigned even with an open assignment")

	// Publishing without valid content is refused.
	_, err = f.db.Exec(`UPDATE coaching_modules SET content_json = '[]' WHERE id = $1`, m.ID)
	require.NoError(t, err)
	_, err = f.svc.SetModuleStatus(ctx, "tenant-A", m.ID, ModulePublished)
	assert.ErrorIs(t, err, ErrInvalidInput)

	// Unknown status is rejected.
	_, err = f.svc.SetModuleStatus(ctx, "tenant-A", m.ID, "LIVE")
	assert.ErrorIs(t, err, ErrInvalidInput)
	assert.NotNil(t, a)
}

func TestCoachingLibrary_RiskMappingDedupe(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	m := f.createModule(t, "tenant-A", "RISK-1")

	inserted, err := f.svc.MapRiskEvent(ctx, "tenant-A", m.ID, RiskSourceVideo, "DROWSINESS")
	require.NoError(t, err)
	assert.True(t, inserted)
	inserted, err = f.svc.MapRiskEvent(ctx, "tenant-A", m.ID, RiskSourceVideo, "DROWSINESS")
	require.NoError(t, err)
	assert.False(t, inserted, "a repeated mapping is deduped, not an error")

	_, err = f.svc.MapRiskEvent(ctx, "tenant-A", m.ID, RiskSourceBehaviour, "HARSH_BRAKING")
	require.NoError(t, err)
	rows, err := f.svc.ListRiskEvents(ctx, "tenant-A", m.ID)
	require.NoError(t, err)
	require.Len(t, rows, 2)

	_, err = f.svc.MapRiskEvent(ctx, "tenant-A", m.ID, "SENSOR", "DROWSINESS")
	assert.ErrorIs(t, err, ErrInvalidInput)
	_, err = f.svc.MapRiskEvent(ctx, "tenant-A", m.ID, RiskSourceVideo, "NOT_AN_EVENT")
	assert.ErrorIs(t, err, ErrInvalidInput)

	require.NoError(t, f.svc.UnmapRiskEvent(ctx, "tenant-A", m.ID, RiskSourceVideo, "DROWSINESS"))
	rows, err = f.svc.ListRiskEvents(ctx, "tenant-A", m.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)

	_, err = f.svc.MapRiskEvent(ctx, "tenant-B", m.ID, RiskSourceVideo, "DROWSINESS")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestCoachingLibrary_AssetUniqueness(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	m := f.createModule(t, "tenant-A", "ASSET-1")
	m2 := f.createModule(t, "tenant-A", "ASSET-2")

	in := AssetInput{AssetType: AssetVideo, StorageKey: "coaching/m1/clip.mp4", MimeType: "video/mp4", SizeBytes: 1024, DurationSeconds: 30}
	a, err := f.svc.RegisterAsset(ctx, "tenant-A", m.ID, in)
	require.NoError(t, err)
	assert.NotEmpty(t, a.ID)
	assert.Equal(t, "en", a.Locale)

	_, err = f.svc.RegisterAsset(ctx, "tenant-A", m.ID, in)
	assert.ErrorIs(t, err, ErrDuplicate, "storage key is unique per module")

	// Same key is fine on another module.
	_, err = f.svc.RegisterAsset(ctx, "tenant-A", m2.ID, in)
	require.NoError(t, err)

	_, err = f.svc.RegisterAsset(ctx, "tenant-A", m.ID, AssetInput{AssetType: "AUDIO", StorageKey: "x"})
	assert.ErrorIs(t, err, ErrInvalidInput)
	_, err = f.svc.RegisterAsset(ctx, "tenant-A", m.ID, AssetInput{AssetType: AssetImage, StorageKey: " "})
	assert.ErrorIs(t, err, ErrInvalidInput)
	_, err = f.svc.RegisterAsset(ctx, "tenant-A", m.ID, AssetInput{AssetType: AssetImage, StorageKey: "neg", SizeBytes: -2})
	assert.ErrorIs(t, err, ErrInvalidInput)

	// Cross-tenant reads and deletes are 404.
	_, err = f.svc.ListAssets(ctx, "tenant-B", m.ID)
	assert.ErrorIs(t, err, ErrNotFound)
	assert.ErrorIs(t, f.svc.DeleteAsset(ctx, "tenant-B", m.ID, a.ID), ErrNotFound)
	require.NoError(t, f.svc.DeleteAsset(ctx, "tenant-A", m.ID, a.ID))
}

func TestCoachingLibrary_TenantIsolation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	m := f.createModule(t, "tenant-A", "ISO-1")

	_, err := f.svc.ModuleDetail(ctx, "tenant-B", m.ID)
	assert.ErrorIs(t, err, ErrNotFound)

	in := validModuleInput("ISO-1")
	in.Title = "hijacked"
	_, err = f.svc.UpdateModule(ctx, "tenant-B", m.ID, in)
	assert.ErrorIs(t, err, ErrNotFound)

	_, err = f.svc.SetModuleStatus(ctx, "tenant-B", m.ID, ModulePublished)
	assert.ErrorIs(t, err, ErrNotFound)

	_, err = f.svc.ListLocalizations(ctx, "tenant-B", m.ID)
	assert.ErrorIs(t, err, ErrNotFound)

	rows, err := f.svc.LibraryModules(ctx, "tenant-B", ModuleFilter{})
	require.NoError(t, err)
	assert.Empty(t, rows)

	// tenant-A still sees its module untouched.
	detail, err := f.svc.ModuleDetail(ctx, "tenant-A", m.ID)
	require.NoError(t, err)
	assert.Equal(t, m.Title, detail.Module.Title)
}

func TestCoachingLibrary_SeedIdempotent(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	first, err := f.svc.SeedLibrary(ctx, "tenant-A")
	require.NoError(t, err)
	require.NotZero(t, first)

	second, err := f.svc.SeedLibrary(ctx, "tenant-A")
	require.NoError(t, err)
	assert.Zero(t, second, "seeding is idempotent by code")

	mods, err := f.svc.LibraryModules(ctx, "tenant-A", ModuleFilter{Source: ModuleSourceLibrary})
	require.NoError(t, err)
	assert.Len(t, mods, first)
	for _, m := range mods {
		assert.Equal(t, ModulePublished, m.Status)
		_, err := ParseContentSteps(m.ContentJSON)
		assert.NoError(t, err, "seeded module %s has valid content", m.Code)
	}

	// A tenant edit to a seeded module survives reseeding.
	require.NoError(t, func() error {
		_, err := f.svc.UpdateModule(ctx, "tenant-A", mods[0].ID, ModuleInput{
			Code: mods[0].Code, Title: "Tenant edited", Category: mods[0].Category,
			DefaultLocale: "en", QuizPassPercent: 80, ContentJSON: mods[0].ContentJSON,
		})
		return err
	}())
	_, err = f.svc.SeedLibrary(ctx, "tenant-A")
	require.NoError(t, err)
	got, err := f.svc.ModuleDetail(ctx, "tenant-A", mods[0].ID)
	require.NoError(t, err)
	assert.Equal(t, "Tenant edited", got.Module.Title)
}

func TestCoachingLibrary_CustomAuthoring(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	m := f.createModule(t, "tenant-A", "CUSTOM-1")
	assert.Equal(t, ModuleSourceCustom, m.Source)
	assert.Equal(t, ModuleDraft, m.Status)

	in := validModuleInput("CUSTOM-1")
	in.Title = "Edited title"
	in.Source = ModuleSourceLibrary // not writable through update
	edited, err := f.svc.UpdateModule(ctx, "tenant-A", m.ID, in)
	require.NoError(t, err)
	assert.Equal(t, "Edited title", edited.Title)
	assert.Equal(t, ModuleSourceCustom, edited.Source)

	published, err := f.svc.SetModuleStatus(ctx, "tenant-A", m.ID, ModulePublished)
	require.NoError(t, err)
	assert.Equal(t, ModulePublished, published.Status)

	// Changing the code to one already used by another module is a duplicate.
	m2 := f.createModule(t, "tenant-A", "CUSTOM-2")
	dup := validModuleInput("CUSTOM-2")
	_, err = f.svc.UpdateModule(ctx, "tenant-A", m.ID, dup)
	assert.ErrorIs(t, err, ErrDuplicate)
	assert.NotNil(t, m2)
}

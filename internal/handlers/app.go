package handlers

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"transport-app/internal/alerts/repository"
	alertsqlite "transport-app/internal/alerts/repository/sqlite"
	"transport-app/internal/auth"
	"transport-app/internal/cache"
	"transport-app/internal/collection"
	"transport-app/internal/config"
	"transport-app/internal/domain"
	"transport-app/internal/experiments"
	"transport-app/internal/features"
	"transport-app/internal/fuel"
	fuelapp "transport-app/internal/fuel/application"
	"transport-app/internal/i18n"
	"transport-app/internal/operations/notifications"
	"transport-app/internal/podsign"
	"transport-app/internal/service"
	"transport-app/internal/shared"
	"transport-app/internal/sto"
	"transport-app/internal/sustainability"
	esgapp "transport-app/internal/sustainability/application"

	"github.com/go-chi/chi/v5"
)

const datastarRequestHeader = "Datastar-Request"

// App holds shared handler dependencies.
type App struct {
	Services    *service.Services
	Config      *config.Config
	AuthStore   *auth.SessionStore
	DB          *sql.DB
	Templates   *template.Template
	TemplatesHI *template.Template // Hindi set; nil falls back to Templates
	// Features is the per-org feature-flag registry; nil disables gating.
	Features *features.Registry
	AuthSrv  auth.AuthorizationService

	// ResetTokens issues and verifies single-use password-reset tokens.
	ResetTokens *auth.ResetTokenStore

	// VerifyTokens issues single-use email-verification tokens. Separate
	// namespace from ResetTokens on purpose: a verify link must never redeem
	// as a password reset and vice versa. Nil disables /verify-email with a
	// clear error (same convention as OTPStore).
	VerifyTokens *auth.ResetTokenStore

	// OTPStore issues and verifies one-time SMS passcodes (Phase 4 phone
	// verification). Nil disables /api/v1/auth/otp/* with a generic 500.
	OTPStore *auth.OTPStore

	// Notify delivers outbound email/SMS (nil-safe: handlers check
	// EmailConfigured/SMSConfigured before offering delivery UX).
	Notify *notifications.Service

	// GoogleOAuth is the "Sign in with Google" client config; nil or an
	// empty ClientID disables the flow (routes redirect to /login, UI
	// button hidden). Zero-cost identity plan Phase 1.
	GoogleOAuth *auth.OAuthConfig

	// Cache is the config-selected cache backend (none | memory | redis).
	// Hot reads should go through it instead of hitting the DB directly.
	Cache cache.Cache

	// Experiments records A/B experiment events (best-effort).
	Experiments *experiments.Recorder

	// Turnstile validates Cloudflare Turnstile bot verification.
	Turnstile auth.TurnstileVerifier

	// PODSigner issues short-lived HMAC signatures for public POD asset
	// URLs (/uploads/pod/*). Nil = unsigned URLs (dev/legacy); when set,
	// handlers sign every POD/signature URL before rendering or returning
	// it, and the public mount only serves verified requests. See audit
	// 2026-09-16.
	PODSigner *podsign.Signer

	// Handler groups
	Auth      *AuthHandlers
	OTP       *OTPHandlers
	Dashboard *DashboardHandlers
	Users     *UserHandlers
	Drivers   *DriverHandlers
	Vehicles  *VehicleHandlers
	Customers *CustomerHandlers
	// VendorPortal serves the vendor/carrier collaboration portal (internal
	// admin + external vendor-user surfaces).
	VendorPortal *VendorPortalHandlers
	Routes       *RouteHandlers
	Bookings  *BookingHandlers
	Trips     *TripHandlers
	Invoices  *InvoiceHandlers
	Payments  *PaymentHandlers
	// Reconciliation matches settlement/bank rows to invoices and payments.
	Reconciliation *ReconciliationHandlers
	Reports        *ReportHandlers
	SettingsH      *SettingsHandlers
	AuditLogs      *AuditLogHandlers
	Contact        *ContactHandlers
	Kharcha        *KharchaHandlers
	Collections    *CollectionHandlers
	Assistant      *AssistantHandlers
	AgentAdmin     *AgentAdminHandlers
	// OpsErrors powers the /ops/errors triage page + /api/v1/errors API (Spec 16 §4, §5.5).
	OpsErrors *OpsErrorsHandler
	// TelemetryDevices powers the device registry / provisioning / quarantine UI.
	TelemetryDevices *TelemetryDeviceHandlers
	// Geofences powers the geofence CRUD + drawing UI (Spec 02 §8).
	Geofences *GeofenceHandlers
	// FuelAudit powers the fuel claim audit queue + review (Spec 03 §6.1).
	FuelAudit *FuelAuditHandlers
	// Scorecard powers the driver scorecard leaderboard + settlement bonus
	// (Spec 03 §6.1, §7).
	Scorecard *ScorecardHandlers
	// Tracking powers the live fleet map page (Spec 04 §1.3).
	Tracking *TrackingHandlers
	// Share powers trip share link generation, public viewing & admin management (Spec 04 §4).
	Share *ShareHandlers
	// MQTTCredentials provisions per-driver broker credentials for the
	// hardened MQTT broker (docs/13 §5.2).
	MQTTCredentials *MQTTCredentialsHandlers
	// Maintenance powers preventive maintenance schedules, DTCs, and records (Spec 04 §6).
	Maintenance *MaintenanceHandlers
	// Inspections is the paperless pre/post-trip inspection slice (00219).
	Inspections *InspectionHandlers
	// Alerts repository and operational alerts handler (Spec 05 §3).
	AlertsRepo repository.AlertRepository
	Alerts     *AlertHandlers
	// PNLService backs the console money strip (Spec 22 §2.2); nil when the
	// service layer is unavailable.
	PNLService *service.PNLService
	// Compliance handler (Spec 05 §5).
	Compliance *ComplianceHandlers
	// E-Way Bill handler (Spec 07 §2).
	EWayBill *EWayBillHandlers
	// FASTag handler (Spec 07 §5).
	FASTag *FASTagHandlers
	// Accounting sync & reconcile handler (Spec 08 §2.2).
	Accounting *AccountingHandlers
	// SAP sync status, trigger and message log handler.
	SAP *SAPHandlers
	// Settlements handler (Spec 08 §2.1).
	Settlements *SettlementHandlers
	// Document vault handler (Spec 08 §2.3).
	Documents *DocumentHandlers
	// FilesAPI powers the Fleetbase-style generic file/image upload API.
	FilesAPI *FilesAPIHandlers
	// PNL daily snapshot handler (Spec 16 §2).
	PNL *PNLHandlers
	// Operational alerts handler (Spec 16 §4).
	OpsAlerts *OpsAlertHandlers
	// ABExperiments powers the A/B experiment framework + feature flag API (Spec 16 §5).
	ABExperiments *ExperimentHandlers
	// Founder powers the founder signals + audit visibility layer (Spec 16 §6, §7).
	Founder *FounderHandlers
	// SOS powers the driver panic/emergency SOS endpoint (Phase 8 §P3A).
	SOS *SOSHandlers
	// Facilities powers the facility master catalog (ZFID sync, TMS SOP pp.1-2, B6).
	Facilities *FacilityHandlers
	// Yard powers gate operations, slot occupancy and the weighbridge (00214).
	Yard *YardHandlers
	// Backhaul powers the return-corridor matching engine and dispatch offers (B7).
	Backhaul *BackhaulHandlers
	// STO powers Stock Transfer Orders and Load Board syndication (B8).
	STO *STOHandlers
	// FuelCards powers commercial fuel cards and accounting sync (B10).
	FuelCards *FuelCardHandlers
	// ESG powers Scope 3 carbon emission snapshots and BRSR reporting (B11).
	ESG *ESGHandlers
	// Tyres powers tyre management, axle tracking, retreading, and CPKM (P3 3.1).
	Tyres *TyreHandlers
	// Inventory powers parts catalog, multi-store stock, purchase bills, and movements (P3 3.2).
	Inventory *InventoryHandlers
	// FreightAudit powers freight audit, rate cards, GPS/weight variance, and deductions (P3 3.3).
	FreightAudit *FreightAuditHandlers
	// MasterImport powers CSV master imports with mapping templates and
	// per-row validation for vehicles/drivers/customers/routes/freight rates.
	MasterImport *MasterImportHandlers
	// ReportBuilder powers custom fleet report builder and scheduled delivery (P3 3.4).
	ReportBuilder *ReportBuilderHandlers
	// RFQ powers Request For Quotation lane bidding and multi-round counter-offers (P3 3.5).
	RFQ *RFQHandlers
	// ControlTower powers the operations cockpit and multi-stop tracking (P3 3.9).
	ControlTower *ControlTowerHandlers
	// EV powers EV fleet telematics, battery SoC/SoH tracking, and charging sessions (P3 3.10).
	EV *EVHandlers
	// ColdChain powers reefer telematics, thermal excursions, door sensors, and HACCP/GDP compliance (P3 3.11).
	ColdChain *ColdChainHandlers
	// Video powers AI dashcam DMS/ADAS, live stream session brokering, and driver safety coaching (P3 3.12).
	Video *VideoTelematicsHandlers
}

// NewApp creates a new handler app with all handler groups initialized.
func NewApp(svc *service.Services, cfg *config.Config, authStore *auth.SessionStore, db *sql.DB, authSrv auth.AuthorizationService, resetTokens *auth.ResetTokenStore) *App {
	templates, err := parseTemplates(authSrv)
	if err != nil {
		slog.Error("failed to parse templates; serving with minimal template set", "error", err)
		templates = template.New("")
	}
	templatesHI, errHI := parseTemplatesLang(authSrv, "hi")
	if errHI != nil {
		slog.Warn("Hindi template set unavailable; web UI stays English", "error", errHI)
		templatesHI = nil
	}

	app := &App{
		Services:    svc,
		Config:      cfg,
		AuthStore:   authStore,
		DB:          db,
		Templates:   templates,
		TemplatesHI: templatesHI,
		AuthSrv:     authSrv,
		ResetTokens: resetTokens,
		Features:    features.NewRegistry(db, nil),
	}

	app.Experiments = experiments.NewRecorder(db)
	app.Turnstile = auth.NewTurnstileVerifier(cfg.Turnstile.SecretKey)

	// POD asset URLs served to anonymous viewers are signed so a leaked link
	// stops working after the TTL. A too-short/absent secret is logged and
	// left nil: the public mount then 404s unsigned requests, which fails
	// closed instead of crashing.
	if signer, err := podsign.New([]byte(cfg.CookieSecret), podsign.DefaultTTL); err == nil {
		app.PODSigner = signer
	} else {
		slog.Error("POD signing disabled: CookieSecret too short; public POD URLs will be unsigned and blocked", "error", err)
	}

	app.Auth = &AuthHandlers{App: app}
	app.OTP = &OTPHandlers{App: app}
	app.Dashboard = &DashboardHandlers{App: app}
	app.Users = &UserHandlers{App: app}
	app.Drivers = &DriverHandlers{App: app}
	app.Vehicles = &VehicleHandlers{App: app}
	app.Customers = &CustomerHandlers{App: app}
	// Vendor portal: internal admin routes + vendor-user portal. Invite links
	// live in auth_one_time_tokens under their own purpose, so a vendor invite
	// can never redeem as a password reset.
	vendorInvites := auth.NewResetTokenStore(72 * time.Hour).WithPersistence(db, "vendor_invite")
	app.VendorPortal = NewVendorPortalHandlers(app, vendorInvites)
	app.Routes = &RouteHandlers{App: app}
	app.Bookings = &BookingHandlers{App: app}
	app.Trips = &TripHandlers{App: app}
	app.Invoices = &InvoiceHandlers{App: app}
	app.Payments = &PaymentHandlers{App: app}
	app.Reconciliation = &ReconciliationHandlers{App: app}
	app.Reports = &ReportHandlers{App: app}
	app.SettingsH = &SettingsHandlers{App: app}
	app.AuditLogs = &AuditLogHandlers{App: app}
	app.Contact = &ContactHandlers{App: app}
	app.Kharcha = &KharchaHandlers{App: app}
	app.Collections = NewCollectionHandlers(app, collection.NewService(db))
	app.Assistant = &AssistantHandlers{App: app}
	// Device registry / provisioning / quarantine admin UI.
	app.TelemetryDevices = NewTelemetryDeviceHandlers(app, db, cfg.Telemetry.DeviceSecretPepper)
	// Geofence CRUD + drawing UI.
	app.Geofences = NewGeofenceHandlers(app, db)
	// Fuel claim audit queue + review (Spec 03 §6.1).
	app.FuelAudit = &FuelAuditHandlers{App: app}
	// Driver scorecard leaderboard + fraud resolve (Spec 03 §6.1).
	app.Scorecard = &ScorecardHandlers{App: app}
	// Live fleet tracking map (Spec 04 §1.3).
	app.Tracking = &TrackingHandlers{App: app}
	// Trip share links (Spec 04 §4).
	app.Share = NewShareHandlers(app, db)
	// Per-driver MQTT broker credentials (docs/13 §5.2).
	app.MQTTCredentials = NewMQTTCredentialsHandlers(app, db)
	// Preventive maintenance (Spec 04 §6).
	app.Maintenance = NewMaintenanceHandlers(app, db)
	app.Inspections = &InspectionHandlers{App: app}
	// Operational alerts (Spec 05 §3).
	app.AlertsRepo = alertsqlite.NewAlertRepository(db)
	app.Alerts = NewAlertHandlers(app, app.AlertsRepo)
	// Compliance (Spec 05 §5).
	if svc != nil {
		app.Compliance = NewComplianceHandlers(app, svc.Compliance)
	}
	// PNL daily snapshot (Spec 16 §2).
	if svc != nil && svc.PNL != nil {
		app.PNL = NewPNLHandlers(app, svc.PNL, authSrv)
		app.PNLService = svc.PNL
	}
	// Operational alerts (Spec 16 §4).
	if svc != nil && svc.OpsAlerts != nil {
		app.OpsAlerts = NewOpsAlertHandlers(app, svc.OpsAlerts, authSrv)
	}
	// A/B experiments (Spec 16 §5).
	if svc != nil && svc.Experiments != nil {
		app.ABExperiments = NewExperimentHandlers(app, svc.Experiments, authSrv)
	}
	// Founder signals + audit (Spec 16 §6, §7).
	if svc != nil && svc.FounderSignals != nil && svc.FounderAudit != nil {
		app.Founder = NewFounderHandlers(app, svc.FounderSignals, svc.FounderAudit, authSrv)
		// Spec 22 §10-S12 — pilot KPI scorecard source.
		app.Founder.KPIs = service.NewKPIService(app.DB)
	}

	app.SOS = NewSOSHandlers(app, db)
	app.Facilities = &FacilityHandlers{App: app}
	app.Yard = NewYardHandlers(app)
	app.Backhaul = &BackhaulHandlers{App: app, BackhaulSvc: service.NewBackhaulService(db)}
	stoRepo := sto.NewSQLRepository(db)
	app.STO = &STOHandlers{App: app, STOSvc: sto.NewService(stoRepo, db)}
	fuelCardRepo := fuel.NewSQLFuelCardRepository(db)
	fuelCardUseCase := fuelapp.NewFuelCardUseCase(fuelCardRepo)
	app.FuelCards = NewFuelCardHandlers(app, fuelCardUseCase)
	esgRepo := sustainability.NewSQLESGRepository(db)
	esgUseCase := esgapp.NewESGUsecase(esgRepo)
	app.ESG = NewESGHandlers(app, esgUseCase)
	app.Tyres = &TyreHandlers{App: app}
	app.Inventory = &InventoryHandlers{App: app}
	app.FreightAudit = &FreightAuditHandlers{App: app}
	app.MasterImport = NewMasterImportHandlers(app)
	app.ReportBuilder = &ReportBuilderHandlers{App: app}
	app.RFQ = &RFQHandlers{App: app}
	app.ControlTower = NewControlTowerHandlers(app, nil)
	app.EV = NewEVHandlers(app)
	app.ColdChain = NewColdChainHandlers(app)
	app.Video = NewVideoTelematicsHandlers(app)

	return app
}

// parseTemplates loads and parses all HTML templates with custom functions.
// The English set; parseTemplatesLang builds a set whose `t` func translates
// into the given language (App keeps one set per language, so the shared
// *template.Template instances stay read-only and race-free).
func parseTemplates(authSrv auth.AuthorizationService) (*template.Template, error) {
	return parseTemplatesLang(authSrv, "en")
}

func parseTemplatesLang(authSrv auth.AuthorizationService, lang string) (*template.Template, error) {
	nlang := i18n.Normalize(lang)
	tmpl := template.New("").Funcs(template.FuncMap{
		"t": func(key string) string { return i18n.T(nlang, key) },
		"can": func(user interface{}, resource string, action string) bool {
			if user == nil {
				return false
			}
			var uid string
			switch u := user.(type) {
			case *auth.SessionData:
				if u == nil {
					return false
				}
				uid = u.UserID
			case auth.SessionData:
				uid = u.UserID
			case string:
				uid = u
			default:
				return false
			}
			return authSrv.Can(uid, resource, action)
		},
		"formatDateTime": formatDateTime,
		"formatDate":     formatDate,
		"formatOdometer": formatOdometer,
		"formatKmpl":     formatKmpl,
		"derefNum":       derefNum,
		"datetime": func(t time.Time) string {
			return t.Format("02-01-2006 15:04")
		},
		"date_only": func(t time.Time) string {
			return t.Format("02-01-2006")
		},
		"date_only_opt": func(t *time.Time) string {
			if t == nil || t.IsZero() {
				return ""
			}
			return t.Format("2006-01-02")
		},
		"lower":         strings.ToLower,
		"upper":         strings.ToUpper,
		"replace":       func(s, old, new string, n int) string { return strings.Replace(s, old, new, n) },
		"join":          strings.Join,
		"safeHTML":      func(s string) template.HTML { return template.HTML(s) },
		"icon":          icon,
		"iconWithClass": iconWithClass,
		"json": func(v interface{}) template.JS {
			b, err := json.Marshal(v)
			if err != nil {
				return template.JS("null")
			}
			return template.JS(strings.ReplaceAll(string(b), "</", "<\\/"))
		},
		"abbr":    abbrString,
		"fileExt": filepath.Ext,
		// Template arithmetic coerces int/int64/float mixes: dashboards pass
		// int64 counts, pagination passes ints, geofences pass float64 radii.
		// Strict (int,int) signatures 500'd every page the moment real data
		// flowed through a guarded branch (e.g. nonzero trip counts).
		"add": func(a, b any) any {
			x, y, f := tmplNums(a, b)
			if f {
				return x + y
			}
			return int64(x) + int64(y)
		},
		"sub": func(a, b any) any {
			x, y, f := tmplNums(a, b)
			if f {
				return x - y
			}
			return int64(x) - int64(y)
		},
		"mul": func(a, b any) any {
			x, y, f := tmplNums(a, b)
			if f {
				return x * y
			}
			return int64(x) * int64(y)
		},
		"div": func(a, b any) any {
			x, y, f := tmplNums(a, b)
			if y == 0 {
				return int64(0)
			}
			if f {
				return x / y
			}
			return int64(x) / int64(y)
		},
		"statusBadge": statusBadgeClass,
		"inDate":      inDate,
		"auditBadge":  auditResultBadge,
		"tierBadge":   tierBadgeClass,
		"priceFormat": func(f float64) string { return fmt.Sprintf("%.2f", f) },
		"derefFloat": func(f *float64) float64 {
			if f == nil {
				return 0
			}
			return *f
		},
		"yesNo": func(b bool) string {
			if b {
				return "Yes"
			}
			return "No"
		},
		"nullString": func(s *string) string {
			if s == nil {
				return ""
			}
			return *s
		},
		"slice": func(s string, i, j int) string {
			r := []rune(s)
			if i < 0 {
				i = 0
			}
			if j > len(r) {
				j = len(r)
			}
			if i >= j {
				return ""
			}
			return string(r[i:j])
		},
		"derefTime": func(t *time.Time) string {
			if t == nil {
				return ""
			}
			return t.Format("2006-01-02 15:04")
		},
		"chips": func(pairs ...interface{}) []map[string]interface{} {
			out := make([]map[string]interface{}, 0, len(pairs)/2)
			for i := 0; i+1 < len(pairs); i += 2 {
				out = append(out, map[string]interface{}{"Label": pairs[i], "Value": pairs[i+1]})
			}
			return out
		},
		"default": func(def interface{}, v interface{}) interface{} {
			switch x := v.(type) {
			case nil:
				return def
			case string:
				if x == "" {
					return def
				}
				return x
			default:
				return v
			}
		},
		"dict": func(values ...interface{}) (map[string]interface{}, error) {
			if len(values)%2 != 0 {
				return nil, fmt.Errorf("dict needs even args")
			}
			m := make(map[string]interface{}, len(values)/2)
			for i := 0; i < len(values); i += 2 {
				k, ok := values[i].(string)
				if !ok {
					return nil, fmt.Errorf("dict key must be string")
				}
				m[k] = values[i+1]
			}
			return m, nil
		},
		"list": func(values ...interface{}) []interface{} { return values },
	})

	// Support TEMPLATES_DIR env var for deployments where CWD != repo root
	templatesDir := os.Getenv("TEMPLATES_DIR")
	if templatesDir == "" {
		templatesDir = "internal/templates"
		if _, err := os.Stat(templatesDir); os.IsNotExist(err) {
			for _, cand := range []string{"../../internal/templates", "../internal/templates", "./internal/templates"} {
				if _, err := os.Stat(cand); err == nil {
					templatesDir = cand
					break
				}
			}
		}
	}
	partialsDir := filepath.Join(templatesDir, "partials")

	_, err := tmpl.ParseGlob(filepath.Join(templatesDir, "*.html"))
	if err != nil {
		return nil, fmt.Errorf("failed to parse templates from %q: %w", templatesDir, err)
	}
	// Parse partial templates from subdirectories
	if _, err := tmpl.ParseGlob(filepath.Join(partialsDir, "*.html")); err != nil {
		return nil, fmt.Errorf("failed to parse partial templates from %q: %w", partialsDir, err)
	}
	return tmpl, nil
}

// statusBadgeClass maps a domain status to a status-badge utility.
//
// It returns semantic `badge-*` utilities (defined in src/input.css) rather
// than raw palette classes. Two reasons:
//  1. Raw `bg-*-100 text-*-800` pairs cannot respond to `.dark`, so every
//     badge was a light chip on a dark surface in dark mode.
//  2. These strings are emitted from Go, so Tailwind cannot discover them by
//     scanning templates — hence the `@source inline` safelist in input.css.
//     Adding a NEW tone here without adding it there yields a silently
//     unstyled badge.
func statusBadgeClass(status interface{}) string {
	s := fmt.Sprintf("%v", status)
	if cls, ok := statusBadgeClasses[s]; ok {
		return cls
	}
	return "badge-neutral"
}

// statusBadgeClasses is package-level so hot table renders don't allocate
// a map per badge.
var statusBadgeClasses = map[string]string{
	"pending":        "badge-warning",
	"confirmed":      "badge-info",
	"completed":      "badge-success",
	"cancelled":      "badge-alert",
	"draft":          "badge-neutral",
	"scheduled":      "badge-accent",
	"assigned":       "badge-accent",
	"started":        "badge-warning",
	"reached_pickup": "badge-info",
	"in_transit":     "badge-accent",
	"delivered":      "badge-success",
	"available":      "badge-success",
	"on_trip":        "badge-warning",
	"maintenance":    "badge-warning",
	"running":        "badge-info",
	"inactive":       "badge-neutral",
	"paid":           "badge-success",
	"partially_paid": "badge-warning",
}

// tmplNums coerces template arithmetic operands. Returns float values plus
// whether either operand was floating-point (drives int64 vs float64 result).
func tmplNums(a, b any) (x, y float64, isFloat bool) {
	toF := func(v any) (float64, bool) {
		switch n := v.(type) {
		case int:
			return float64(n), false
		case int8:
			return float64(n), false
		case int16:
			return float64(n), false
		case int32:
			return float64(n), false
		case int64:
			return float64(n), false
		case uint:
			return float64(n), false
		case uint8:
			return float64(n), false
		case uint16:
			return float64(n), false
		case uint32:
			return float64(n), false
		case uint64:
			return float64(n), false
		case float32:
			return float64(n), true
		case float64:
			return n, true
		default:
			return 0, false
		}
	}
	x, fx := toF(a)
	y, fy := toF(b)
	return x, y, fx || fy
}

func (a *App) getUserFromContext(r *http.Request) (*auth.SessionData, bool) {
	data, ok := r.Context().Value(auth.ContextUser).(*auth.SessionData)
	return data, ok
}

func isDatastarRequest(r *http.Request) bool {
	return r.Header.Get(datastarRequestHeader) == "true" ||
		r.Header.Get("HX-Request") == "true" ||
		r.URL.Query().Get("_fragment") == "true"
}

// SessionOf exposes the session user for vertical-slice presentation
// packages, which cannot reach getUserFromContext.
func SessionOf(a *App, r *http.Request) *auth.SessionData {
	session, _ := a.getUserFromContext(r)
	return session
}

// IsDatastarRequest exposes isDatastarRequest for vertical-slice packages.
func IsDatastarRequest(r *http.Request) bool { return isDatastarRequest(r) }

// RenderPage exposes renderPage for vertical-slice presentation packages.
func (a *App) RenderPage(w http.ResponseWriter, r *http.Request, name string, data PageData) {
	a.renderPage(w, r, name, data)
}

// Indian display convention: DD-MM-YYYY. Input controls stay ISO (YYYY-MM-DD)
// so native date pickers and parsing keep working; these helpers are display-only.
func formatDateTime(t time.Time) string {
	return t.Format("02-01-2006 15:04")
}

func formatDate(t time.Time) string {
	return t.Format("02-01-2006")
}

// formatOdometer renders the vehicle odometer for display. CurrentMileage is
// *float64 (nil = never recorded) and Odometer is a plain float64 (0 =
// unset), so templates must NOT pass the pointer straight to printf: Go
// formats a *float64 as %!f(*float64=0x...) — the "%{...} km" garbage seen on
// the Vehicle View page. Nil/zero everywhere renders "—", never raw syntax.
func formatOdometer(current *float64, odo float64) string {
	// A non-nil CurrentMileage is an explicit reading — even 0 km is real
	// data ("0 km"), distinct from "never recorded" (nil + zero → "—").
	if current != nil {
		return groupThousands(int64(math.Round(*current))) + " km"
	}
	if odo == 0 {
		return "—"
	}
	return groupThousands(int64(math.Round(odo))) + " km"
}

// formatKmpl renders an optional KMPL norm: nil = no norm ("—").
func formatKmpl(f *float64) string {
	if f == nil {
		return "—"
	}
	return fmt.Sprintf("%.2f", *f)
}

// derefNum unwraps an optional *float64 for value position (edit-form
// prefill): nil/false → "" so blank stays blank instead of printing a
// pointer address or 0. Non-pointer values pass through untouched.
func derefNum(v any) any {
	if p, ok := v.(*float64); ok {
		if p == nil {
			return ""
		}
		return *p
	}
	return v
}

// groupThousands formats an integer with "," separators ("12345" → "12,345").
func groupThousands(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		s = "-" + s
	}
	return s
}

// PageData is the base data passed to all page templates.
type PageData struct {
	Title          string
	Version        string
	User           *auth.SessionData
	UserDetail     interface{}
	Roles          interface{}
	Settings       interface{}
	FlashError     string
	FlashSuccess   string
	RazorpayKeyID  string
	PWAEnabled     bool
	CanonicalPath  string
	NoIndex        bool
	SEODescription string
	OGImage        string
	OGType         string
	SEOJSONLD      template.HTML
	Extra          map[string]interface{}
}

// PaginationData contains pagination data for templates.
type PaginationData struct {
	Page       int
	PerPage    int
	Total      int64
	TotalPages int
	HasPrev    bool
	HasNext    bool
	BasePath   string
	From       string
	To         string
}

// PaginationParams holds pagination and search parameters.
type PaginationParams struct {
	Query    string
	Status   string
	Limit    int
	Page     int
	Offset   int
	DateFrom string
	DateTo   string
	// DateFilterError is set when from/to held something that is not a real
	// date. The value is dropped from the query (the SQL window must never see
	// garbage) but the page has to SAY so: silently returning unfiltered rows
	// reads as "nothing matched" and already produced wrong list totals.
	DateFilterError string
}

// dateLayout is the accepted format for from/to list filters (YYYY-MM-DD).
const dateLayout = "2006-01-02"

// dateLayoutIN is the Indian display format accepted alongside ISO (DD-MM-YYYY).
const dateLayoutIN = "02-01-2006"

func parseDateParam(raw string) string {
	if raw == "" {
		return ""
	}
	if _, err := time.Parse(dateLayout, raw); err == nil {
		return raw
	}
	if t, err := time.Parse(dateLayoutIN, raw); err == nil {
		return t.Format(dateLayout)
	}
	return ""
}

// parseDateParamStrict is parseDateParam plus the "was this a real date?"
// answer, so callers can surface a rejected filter instead of dropping it.
// An empty value is not an error — it means "no bound".
func parseDateParamStrict(raw string) (value string, ok bool) {
	if strings.TrimSpace(raw) == "" {
		return "", true
	}
	v := parseDateParam(raw)
	return v, v != ""
}

// inDate renders an ISO date (YYYY-MM-DD) in Indian format (DD-MM-YYYY)
// for display in filter inputs. Unparseable input passes through unchanged.
func inDate(v interface{}) string {
	s, ok := v.(string)
	if !ok || s == "" {
		return ""
	}
	if t, err := time.Parse(dateLayout, s); err == nil {
		return t.Format(dateLayoutIN)
	}
	return s
}

func parsePaginationParams(r *http.Request) PaginationParams {
	query := r.URL.Query().Get("q")
	status := r.URL.Query().Get("status")
	if status == "all" {
		status = ""
	}
	limit := 20
	_, _ = fmt.Sscanf(r.URL.Query().Get("limit"), "%d", &limit)
	if limit < 1 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	page := 1
	_, _ = fmt.Sscanf(r.URL.Query().Get("page"), "%d", &page)
	if page < 1 {
		page = 1
	}
	offset := (page - 1) * limit
	from, okFrom := parseDateParamStrict(r.URL.Query().Get("from"))
	to, okTo := parseDateParamStrict(r.URL.Query().Get("to"))
	dateErr := ""
	if !okFrom || !okTo {
		// The bound is dropped, so the page must say the filter was rejected.
		dateErr = "That date range was not applied — enter real dates as dd-mm-yyyy."
	}
	if from != "" && to != "" && from > to {
		from, to = to, from
	}
	return PaginationParams{Query: query, Status: status, Limit: limit, Page: page, Offset: offset, DateFrom: from, DateTo: to, DateFilterError: dateErr}
}

func newPaginationData(pp PaginationParams, total int64, basePath string) PaginationData {
	totalPages := int(total / int64(pp.Limit))
	if total%int64(pp.Limit) > 0 {
		totalPages++
	}
	if totalPages < 1 {
		totalPages = 1
	}
	return PaginationData{
		Page:       pp.Page,
		PerPage:    pp.Limit,
		Total:      total,
		TotalPages: totalPages,
		HasPrev:    pp.Page > 1,
		HasNext:    pp.Page < totalPages,
		BasePath:   basePath,
	}
}

// AppVersion holds the build version string populated from environment or fallback
var AppVersion = func() string {
	if v := os.Getenv("APP_VERSION"); v != "" {
		return v
	}
	return fmt.Sprintf("%d", time.Now().Unix())
}()

// buildTemplateData creates a flat map for templates from PageData.
func buildTemplateData(data PageData) map[string]interface{} {
	v := data.Version
	if v == "" {
		v = AppVersion
	}
	m := map[string]interface{}{
		"Title":          data.Title,
		"Version":        v,
		"User":           data.User,
		"UserDetail":     data.UserDetail,
		"Roles":          data.Roles,
		"Settings":       data.Settings,
		"FlashError":     data.FlashError,
		"FlashSuccess":   data.FlashSuccess,
		"PWAEnabled":     data.PWAEnabled,
		"CanonicalPath":  data.CanonicalPath,
		"NoIndex":        data.NoIndex,
		"SEODescription": data.SEODescription,
		"OGImage":        data.OGImage,
		"OGType":         data.OGType,
		"SEOJSONLD":      data.SEOJSONLD,
	}
	for k, v := range data.Extra {
		m[k] = v
	}
	return m
}

// renderPage renders a full page with the layout.
func (a *App) renderPage(w http.ResponseWriter, r *http.Request, name string, data PageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	layout := a.templatesFor(r).Lookup("layout.html")
	if layout == nil {
		slog.Error("template not found", "template", "layout.html")
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	contentTmpl := a.templatesFor(r).Lookup(name)
	if contentTmpl == nil {
		a.renderError(w, http.StatusNotFound, "Page Not Found", "The requested page could not be located.", data.User)
		return
	}

	pwaEnabled := data.PWAEnabled
	if a.Config != nil && !pwaEnabled {
		pwaEnabled = a.Config.PWAEnabled
	}
	if data.Extra != nil {
		if extraPWA, ok := data.Extra["PWAEnabled"].(bool); ok {
			pwaEnabled = extraPWA
		}
	}
	data.PWAEnabled = pwaEnabled
	if data.CanonicalPath == "" && r != nil {
		data.CanonicalPath = r.URL.Path
	}
	if data.CanonicalPath != "" {
		// Authenticated app pages are private; tell crawlers not to index them.
		data.NoIndex = true
	}

	if data.FlashSuccess == "" && r != nil {
		if c, err := r.Cookie("flash_success"); err == nil && c.Value != "" {
			data.FlashSuccess = c.Value
			http.SetCookie(w, &http.Cookie{Name: "flash_success", Value: "", Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: -1})
		}
	}
	if data.FlashError == "" && r != nil {
		if c, err := r.Cookie("flash_error"); err == nil && c.Value != "" {
			data.FlashError = c.Value
			http.SetCookie(w, &http.Cookie{Name: "flash_error", Value: "", Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: -1})
		}
	}

	templateData := buildTemplateData(data)
	templateData["Lang"] = langOf(r)

	// Per-org feature snapshot for nav visibility + upsell locks.
	// Cached 60s/tenant in App.Cache (renderPage is the hottest read path);
	// the map is precomputed because templates iterate it. Cache misses
	// degrade to a direct Snapshot() call, so no behavior change when
	// CACHE_DRIVER=none (nil cache) or on backend errors.
	if a.Features != nil {
		on := map[string]bool{}
		// Unresolved viewers (public pages) get no snapshot — never the
		// bootstrap org's flags.
		if tid := string(shared.TenantIDFromContext(r.Context())); tid != "" {
			key := "features:snapshot:" + tid
			cached := false
			if a.Cache != nil {
				if raw, ok, err := a.Cache.Get(r.Context(), key); err == nil && ok {
					if json.Unmarshal(raw, &on) == nil {
						cached = true
					}
				}
			}
			if !cached {
				for _, e := range a.Features.Snapshot(r.Context(), tid) {
					on[e.Key] = e.Enabled
				}
				if a.Cache != nil {
					if raw, err := json.Marshal(on); err == nil {
						_ = a.Cache.Set(r.Context(), key, raw, time.Minute)
					}
				}
			}
		}
		templateData["Features"] = on
	}

	var buf strings.Builder
	if err := contentTmpl.Execute(&buf, templateData); err != nil {
		slog.Error("content template execution failed", "template", name, "error", err)
		a.renderError(w, http.StatusInternalServerError, "Template Execution Error", "An internal error occurred while rendering this page.", data.User)
		return
	}

	// NOTE: This branch is reachable when a client sends X-SPA-Request: true
	// (set by SPAMiddleware). The current SPA router does NOT send this header;
	// it is a dormant fast-path for future native-SPA clients. Do not delete
	// unless the team decides to remove SPA support entirely.
	if s, ok := w.(interface{ IsSPARequest() bool }); ok && s.IsSPARequest() {
		w.Header().Set("X-Page-Title", data.Title+" - Avandab")
		_, _ = w.Write([]byte(buf.String()))
		return
	}

	var notificationsFeed interface{}
	var unreadCount int
	if a.AlertsRepo != nil && r != nil {
		userID := ""
		if user, ok := a.getUserFromContext(r); ok && user != nil {
			userID = user.UserID
		}
		if count, err := a.AlertsRepo.UnreadCount(r.Context(), userID); err == nil {
			unreadCount = count
		}
		if recent, err := a.AlertsRepo.Recent(r.Context(), userID, 5); err == nil {
			notificationsFeed = recent
		}
	}
	if unreadCount > 99 {
		unreadCount = 99
	}

	pd := struct {
		Title          string
		Content        template.HTML
		User           *auth.SessionData
		Query          string
		Notifications  interface{}
		UnreadCount    int
		HasUnread      bool
		FlashError     string
		FlashSuccess   string
		Version        string
		PWAEnabled     bool
		Features       map[string]bool
		Extra          map[string]interface{}
		CanonicalPath  string
		NoIndex        bool
		SEODescription string
		OGImage        string
		OGType         string
		SEOJSONLD      template.HTML
		Lang           string
	}{
		Title:   data.Title,
		Content: template.HTML(buf.String()),
		User:    data.User,
		Lang:    langOf(r),
		Query: func() string {
			if q, ok := templateData["Query"].(string); ok {
				return q
			}
			return ""
		}(),
		Notifications: notificationsFeed,
		UnreadCount:   unreadCount,
		HasUnread:     unreadCount > 0,
		Features: func() map[string]bool {
			if m, ok := templateData["Features"].(map[string]bool); ok {
				return m
			}
			return nil
		}(),
		FlashError:     data.FlashError,
		FlashSuccess:   data.FlashSuccess,
		Version:        AppVersion,
		PWAEnabled:     pwaEnabled,
		Extra:          data.Extra,
		CanonicalPath:  data.CanonicalPath,
		NoIndex:        data.NoIndex,
		SEODescription: data.SEODescription,
		OGImage:        data.OGImage,
		OGType:         data.OGType,
		SEOJSONLD:      data.SEOJSONLD,
	}

	if err := layout.Execute(w, pd); err != nil {
		templateFailure(w, "layout.html", err)
	}
}

// renderAuthPage renders a full page with the auth layout (no sidebar).
func (a *App) renderAuthPage(w http.ResponseWriter, r *http.Request, name string, data PageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "0")

	tmplSet := a.templatesFor(r)
	authLayout := tmplSet.Lookup("auth_layout.html")
	if authLayout == nil {
		slog.Error("template not found", "template", "auth_layout.html")
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	contentTmpl := tmplSet.Lookup(name)
	if contentTmpl == nil {
		slog.Error("template not found", "template", name)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	templateData := buildTemplateData(data)
	templateData["Lang"] = langOf(r)

	var buf strings.Builder
	if err := contentTmpl.Execute(&buf, templateData); err != nil {
		templateFailure(w, name, err)
		return
	}

	pd := struct {
		Title          string
		Content        template.HTML
		User           *auth.SessionData
		FlashError     string
		FlashSuccess   string
		Version        string
		PWAEnabled     bool
		CanonicalPath  string
		NoIndex        bool
		SEODescription string
		OGImage        string
		OGType         string
		SEOJSONLD      template.HTML
		Lang           string
	}{
		Title:          data.Title,
		Content:        template.HTML(buf.String()),
		User:           data.User,
		Lang:           langOf(r),
		FlashError:     data.FlashError,
		FlashSuccess:   data.FlashSuccess,
		Version:        AppVersion,
		PWAEnabled:     a.Config != nil && a.Config.PWAEnabled,
		CanonicalPath:  data.CanonicalPath,
		NoIndex:        data.NoIndex,
		SEODescription: data.SEODescription,
		OGImage:        data.OGImage,
		OGType:         data.OGType,
		SEOJSONLD:      data.SEOJSONLD,
	}

	if err := authLayout.Execute(w, pd); err != nil {
		templateFailure(w, "auth_layout.html", err)
	}
}

// renderFragment renders a fragment or template safely.
// templatesFor picks the template set for the request's language cookie.
// A nil request (error-render paths) falls back to the default set.
// langOf returns "hi" when the request carries the Hindi cookie, else "en".
func langOf(r *http.Request) string {
	if r != nil {
		if c, err := r.Cookie("lang"); err == nil && i18n.Normalize(c.Value) == "hi" {
			return "hi"
		}
	}
	return "en"
}

func (a *App) templatesFor(r *http.Request) *template.Template {
	if r != nil {
		if c, err := r.Cookie("lang"); err == nil && i18n.Normalize(c.Value) == "hi" && a.TemplatesHI != nil {
			return a.TemplatesHI
		}
	}
	return a.Templates
}

// SetLang switches the web UI language: GET /lang?to=hi&next=/bookings sets a
// year-long cookie and redirects back. Open redirect is blocked by requiring a
// same-origin path.
func (a *App) SetLang(w http.ResponseWriter, r *http.Request) {
	to := i18n.Normalize(r.URL.Query().Get("to"))
	next := shared.SafeRedirect(r.URL.Query().Get("next"))
	if next == "" {
		next = "/"
	}
	http.SetCookie(w, &http.Cookie{
		Name: "lang", Value: to, Path: "/", MaxAge: 365 * 24 * 3600,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (a *App) renderFragment(w http.ResponseWriter, r *http.Request, name string, data interface{}) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	tmplSet := a.templatesFor(r)
	tmpl := tmplSet.Lookup(name)
	if tmpl == nil {
		// Fallback: strip _table suffix if present and attempt main template lookup
		fallbackName := strings.Replace(name, "_table.html", ".html", 1)
		tmpl = tmplSet.Lookup(fallbackName)
	}
	if tmpl == nil {
		slog.Error("template not found", "template", name)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	// If data is PageData, flatten it
	if pd, ok := data.(PageData); ok {
		data = buildTemplateData(pd)
	}

	if err := tmpl.Execute(w, data); err != nil {
		templateFailure(w, name, err)
	}
}

// renderForm renders a form template (full page or fragment).
func (a *App) renderForm(w http.ResponseWriter, r *http.Request, name string, data PageData) {
	if isDatastarRequest(r) {
		a.renderFragment(w, r, name, data)
		return
	}
	a.renderPage(w, r, name, data)
}

const homeCacheTTL = 15 * time.Minute

var (
	homeCacheMu    sync.Mutex
	cachedHomeHTML map[string][]byte
	cachedHomeAt   map[string]time.Time
)

func homeCacheKey(lang, version string) string { return lang + "|" + version }

// seoFAQJSONLD builds a FAQPage JSON-LD block from feature FAQs.
func seoFAQJSONLD(faq []FAQItem) template.HTML {
	if len(faq) == 0 {
		return ""
	}
	type qa struct {
		Type           string            `json:"@type"`
		Name           string            `json:"name"`
		AcceptedAnswer map[string]string `json:"acceptedAnswer"`
	}
	type faqPage struct {
		Context    string `json:"@context"`
		Type       string `json:"@type"`
		MainEntity []qa   `json:"mainEntity"`
	}
	fp := faqPage{Context: "https://schema.org", Type: "FAQPage"}
	for _, f := range faq {
		fp.MainEntity = append(fp.MainEntity, qa{
			Type:           "Question",
			Name:           f.Question,
			AcceptedAnswer: map[string]string{"@type": "Answer", "text": f.Answer},
		})
	}
	b, err := json.Marshal(fp)
	if err != nil {
		return ""
	}
	return template.HTML(`<script type="application/ld+json">` + string(b) + `</script>`)
}

// Marketing renders the landing homepage using an in-memory cache with TTL.
func (a *App) Marketing(w http.ResponseWriter, r *http.Request) {
	lang := langOf(r)
	key := homeCacheKey(lang, AppVersion)

	// Fast path under read lock; render happens outside any lock so one
	// cold/TTL-expiry render never blocks concurrent home hits.
	homeCacheMu.Lock()
	if cachedHomeHTML == nil {
		cachedHomeHTML = map[string][]byte{}
		cachedHomeAt = map[string]time.Time{}
	}
	pageHTML, ok := cachedHomeHTML[key]
	cachedAt, okAt := cachedHomeAt[key]
	homeCacheMu.Unlock()
	if !ok || !okAt || time.Since(cachedAt) > homeCacheTTL {
		tmpl := a.templatesFor(r).Lookup("home.html")
		if tmpl != nil {
			var buf bytes.Buffer
			if err := tmpl.Execute(&buf, a.homeData(lang)); err == nil {
				homeCacheMu.Lock()
				cachedHomeHTML[key] = buf.Bytes()
				cachedHomeAt[key] = time.Now()
				pageHTML = cachedHomeHTML[key]
				homeCacheMu.Unlock()
			}
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=0, must-revalidate")
	// The cached page varies by language cookie — shared caches must key on it.
	w.Header().Set("Vary", "Cookie")
	if len(pageHTML) > 0 {
		_, _ = w.Write(pageHTML)
		return
	}

	tmpl := a.templatesFor(r).Lookup("home.html")
	if tmpl == nil {
		slog.Error("template not found", "template", "home.html")
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	if err := tmpl.Execute(w, a.homeData(lang)); err != nil {
		templateFailure(w, "home.html", err)
	}
}

// PolicyPage renders a static legal/policy page template by file name.
func (a *App) PolicyPage(w http.ResponseWriter, r *http.Request, name string) {
	tmpl := a.templatesFor(r).Lookup(name)
	if tmpl == nil {
		slog.Error("template not found", "template", name)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=0, must-revalidate")
	seo := map[string]map[string]string{
		"privacy.html":             {"Title": "Privacy Policy", "Desc": "Avandab Privacy Policy — how we collect, use and protect fleet, driver and customer data under India's DPDP Act, 2023.", "Path": "/privacy"},
		"terms.html":               {"Title": "Terms of Service", "Desc": "Avandab Terms of Service — service, payment, cancellation, liability and dispute terms for fleet operations.", "Path": "/terms"},
		"refunds.html":             {"Title": "Refund Policy", "Desc": "Avandab Refund Policy — eligibility, submission window and processing for undelivered services.", "Path": "/refunds"},
		"consumer_compliance.html": {"Title": "Consumer Compliance", "Desc": "Avandab Consumer Compliance — E-Commerce Amendment 2026 disclosures, grievance SLAs and dark-pattern self-audit certificate.", "Path": "/consumer-compliance"},
		"faq.html":                 {"Title": "Frequently Asked Questions", "Desc": "Avandab FAQ — setup, tracking, ePOD, billing, data protection and support answers for fleet owners.", "Path": "/faq"},
		"pricing.html":             {"Title": "Pricing & SLA", "Desc": "Avandab Fleet & TMS Pricing — transparent plans for growing fleets and enterprise 3PLs, with a 99.9% uptime target and documented support terms.", "Path": "/pricing"},
		"status.html":              {"Title": "System Status", "Desc": "Avandab system status: live subsystem checks and measured API latency. Availability history is not yet measured.", "Path": "/status"},
	}
	meta := seo[name]
	title, desc, path := name, "", "/"
	if meta != nil {
		title, desc, path = meta["Title"], meta["Desc"], meta["Path"]
	}
	data := map[string]interface{}{
		"Version":        AppVersion,
		"Title":          title,
		"SEODescription": desc,
		"CanonicalPath":  path,
		"NoIndex":        false,
		"OGType":         "website",
		"PWAEnabled":     a.Config != nil && a.Config.PWAEnabled,
		"Lang":           langOf(r),
	}
	if err := tmpl.Execute(w, data); err != nil {
		templateFailure(w, name, err)
	}
}

// Privacy serves the DPDPA privacy policy page.
func (a *App) Privacy(w http.ResponseWriter, r *http.Request) {
	a.PolicyPage(w, r, "privacy.html")
}

// Terms serves the B2B terms of service page.
func (a *App) Terms(w http.ResponseWriter, r *http.Request) {
	a.PolicyPage(w, r, "terms.html")
}

// Refunds serves the refund policy page.
func (a *App) Refunds(w http.ResponseWriter, r *http.Request) {
	a.PolicyPage(w, r, "refunds.html")
}

// ConsumerCompliance serves the E-Commerce Amendment 2026 disclosures page.
func (a *App) ConsumerCompliance(w http.ResponseWriter, r *http.Request) {
	a.PolicyPage(w, r, "consumer_compliance.html")
}

// FAQ serves the public frequently-asked-questions page.
func (a *App) FAQ(w http.ResponseWriter, r *http.Request) {
	a.PolicyPage(w, r, "faq.html")
}

// Pricing serves the public pricing and SLA commitment page (Plan P5 item 5.8).
func (a *App) Pricing(w http.ResponseWriter, r *http.Request) {
	a.PolicyPage(w, r, "pricing.html")
}

// FeaturePage serves a public, login-free explainer for a single product
// feature. Unknown slugs return a native 404 (never a redirect to /login).
func (a *App) FeaturePage(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	fc, ok := GetFeature(slug)
	if !ok {
		a.NotFoundHandler(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=0, must-revalidate")
	related := make([]FeatureContent, 0, len(fc.Related))
	for _, slug := range fc.Related {
		if rf, ok := GetFeature(slug); ok {
			related = append(related, rf)
		}
	}
	data := map[string]interface{}{
		"Version":         AppVersion,
		"Feature":         fc,
		"RelatedFeatures": related,
		"Title":           fc.Title,
		"SEODescription":  fc.Summary,
		"CanonicalPath":   "/features/" + fc.Slug,
		"NoIndex":         false,
		"OGType":          "article",
		"SEOJSONLD":       seoFAQJSONLD(fc.FAQ),
		"PWAEnabled":      a.Config != nil && a.Config.PWAEnabled,
	}
	tmpl := a.templatesFor(r).Lookup("feature.html")
	if tmpl == nil {
		slog.Error("template not found", "template", "feature.html")
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	if err := tmpl.Execute(w, data); err != nil {
		templateFailure(w, "feature.html", err)
	}
}

// DownloadFile serves an uploaded file by ID with authentication and ownership authorization.
func (a *App) DownloadFile(w http.ResponseWriter, r *http.Request) {
	session, ok := a.getUserFromContext(r)
	if !ok || session == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	id := filepath.Base(r.URL.Path)
	if !isValidFileID(id) {
		a.renderError(w, http.StatusBadRequest, "Invalid File ID", "The requested file identifier is invalid.", nil)
		return
	}
	file, err := a.Services.Files.GetFile(r.Context(), domain.FileID(id))
	if err != nil {
		a.renderError(w, http.StatusNotFound, "File Not Found", "The requested document or file does not exist.", nil)
		return
	}

	// Authorization check:
	// - Users with "files:read" permission have broad access.
	// - Public tenant assets ("company_logo", "logo") are accessible to all authenticated users.
	// - Specific uploads owned by the user (matching UploadableID).
	isAllowed := false
	if a.AuthSrv != nil {
		isAllowed = a.AuthSrv.Can(session.UserID, "files", "read")
	} else {
		isAllowed = session.Role == "admin" || session.Role == "dispatcher" || session.Role == "accountant"
	}
	isPublicAsset := file.UploadableType == "company_logo" || file.UploadableType == "logo"
	isOwner := file.UploadableID != nil && *file.UploadableID == session.UserID

	if !isAllowed && !isPublicAsset && !isOwner {
		a.renderError(w, http.StatusForbidden, "Access Denied", "You do not have permission to access this file.", nil)
		return
	}

	w.Header().Set("X-Content-Type-Options", "nosniff")
	if a.Services != nil && a.Services.Files != nil {
		if rc, err := a.Services.Files.OpenFile(r.Context(), file); err == nil {
			defer func() { _ = rc.Close() }()
			if file.MimeType != "" {
				w.Header().Set("Content-Type", file.MimeType)
			}
			_, _ = io.Copy(w, rc)
			return
		}
	}

	uploadDir := filepath.Clean(a.Config.UploadDir)
	if uploadDir == "." {
		uploadDir = ""
	}
	filePath := filepath.Clean(filepath.Join(uploadDir, file.Path))
	if uploadDir != "" && !strings.HasPrefix(filePath, uploadDir+string(os.PathSeparator)) && filePath != uploadDir {
		a.renderError(w, http.StatusBadRequest, "Invalid File Path", "The requested file path is invalid.", nil)
		return
	}
	http.ServeFile(w, r, filePath)
}

func isValidFileID(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	return !strings.ContainsAny(id, `/\`) && !strings.Contains(id, "..")
}

// ErrorInfo encapsulates full diagnostic context for error rendering and API responses.
type ErrorInfo struct {
	StatusCode int
	Title      string
	Message    string
	ErrorCode  string
	Model      string
	Path       string
	RequestID  string
	User       *auth.SessionData
}

func defaultErrorCode(statusCode int, model string) string {
	prefix := "ERR_"
	if model != "" {
		sanitized := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(model), " ", "_"))
		prefix = "ERR_" + sanitized + "_"
	}
	switch statusCode {
	case http.StatusBadRequest:
		if model != "" {
			return prefix + "INVALID"
		}
		return "ERR_BAD_REQUEST"
	case http.StatusUnauthorized:
		return "ERR_UNAUTHORIZED"
	case http.StatusForbidden:
		return "ERR_FORBIDDEN"
	case http.StatusNotFound:
		if model != "" {
			return prefix + "NOT_FOUND"
		}
		return "ERR_NOT_FOUND"
	case http.StatusMethodNotAllowed:
		return "ERR_METHOD_NOT_ALLOWED"
	case http.StatusConflict:
		if model != "" {
			return prefix + "CONFLICT"
		}
		return "ERR_CONFLICT"
	case http.StatusGone:
		if model != "" {
			return prefix + "EXPIRED"
		}
		return "ERR_GONE"
	case http.StatusTooManyRequests:
		return "ERR_RATE_LIMITED"
	default:
		if model != "" {
			return prefix + "ERROR"
		}
		return "ERR_INTERNAL_SERVER"
	}
}

func isAPIRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		return true
	}
	accept := r.Header.Get("Accept")
	if strings.Contains(accept, "application/json") && !strings.Contains(accept, "text/html") {
		return true
	}
	return false
}

// renderErrorInfo renders an error with full error identification (code, model, request ID).
func (a *App) renderErrorInfo(w http.ResponseWriter, r *http.Request, info ErrorInfo) {
	if info.StatusCode == 0 {
		info.StatusCode = http.StatusInternalServerError
	}
	if info.Title == "" {
		info.Title = http.StatusText(info.StatusCode)
	}
	if info.ErrorCode == "" {
		info.ErrorCode = defaultErrorCode(info.StatusCode, info.Model)
	}
	if info.RequestID == "" && r != nil {
		if reqID, ok := r.Context().Value(auth.ContextReqID).(string); ok {
			info.RequestID = reqID
		}
	}
	if info.Path == "" && r != nil {
		info.Path = r.URL.Path
	}
	if info.User == nil && r != nil {
		info.User, _ = a.getUserFromContext(r)
	}

	// API / JSON clients
	if r != nil && isAPIRequest(r) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(info.StatusCode)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"code":        info.ErrorCode,
				"model":       info.Model,
				"message":     info.Message,
				"status_code": info.StatusCode,
				"path":        info.Path,
				"request_id":  info.RequestID,
				"timestamp":   time.Now().UTC().Format(time.RFC3339),
			},
		})
		return
	}

	// HTML clients
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(info.StatusCode)

	escapedTitle := html.EscapeString(info.Title)
	escapedMessage := html.EscapeString(info.Message)
	fallback := fmt.Sprintf("<!DOCTYPE html><html><head><title>%d - %s</title></head><body><h1>%d - %s</h1><p>%s</p><p><small>Error ID: %s | Request ID: %s</small></p></body></html>",
		info.StatusCode, escapedTitle, info.StatusCode, escapedTitle, escapedMessage, info.ErrorCode, info.RequestID)

	errTmpl := a.templatesFor(r).Lookup("error.html")
	if errTmpl == nil {
		_, _ = w.Write([]byte(fallback))
		return
	}

	var buf strings.Builder
	if err := errTmpl.Execute(&buf, map[string]interface{}{
		"StatusCode": info.StatusCode,
		"Title":      info.Title,
		"Message":    info.Message,
		"ErrorCode":  info.ErrorCode,
		"Model":      info.Model,
		"Path":       info.Path,
		"RequestID":  info.RequestID,
		"User":       info.User,
	}); err != nil {
		slog.Error("error template execution failed", "statusCode", info.StatusCode, "title", info.Title, "error", err)
		_, _ = w.Write([]byte(fallback))
		return
	}

	layoutName := "layout.html"
	if info.User == nil {
		layoutName = "auth_layout.html"
	}
	layout := a.templatesFor(r).Lookup(layoutName)
	if layout == nil {
		layout = a.Templates.Lookup(layoutName)
	}
	if layout == nil {
		_, _ = w.Write([]byte(buf.String()))
		return
	}

	pwaEnabled := false
	if a.Config != nil {
		pwaEnabled = a.Config.PWAEnabled
	}

	if err := layout.Execute(w, struct {
		Title          string
		Content        template.HTML
		User           *auth.SessionData
		Query          string
		Notifications  interface{}
		UnreadCount    int
		HasUnread      bool
		FlashError     string
		FlashSuccess   string
		Version        string
		PWAEnabled     bool
		Features       map[string]bool
		Extra          map[string]interface{}
		CanonicalPath  string
		NoIndex        bool
		SEODescription string
		OGImage        string
		OGType         string
		SEOJSONLD      template.HTML
		Lang           string
	}{
		Title:          info.Title,
		Content:        template.HTML(buf.String()),
		User:           info.User,
		Version:        AppVersion,
		PWAEnabled:     pwaEnabled,
		Features:       nil,
		Extra:          map[string]interface{}{},
		CanonicalPath:  "",
		NoIndex:        true,
		SEODescription: "An error occurred — Avandab Operations Platform",
		Lang:           langOf(r),
	}); err != nil {
		slog.Error("error layout execution failed", "statusCode", info.StatusCode, "title", info.Title, "error", err)
		_, _ = w.Write([]byte(fallback))
	}
}

// renderError renders a friendly user-facing error screen using error.html and layout.html.
func (a *App) renderError(w http.ResponseWriter, statusCode int, title string, message string, user *auth.SessionData) {
	a.renderErrorInfo(w, nil, ErrorInfo{
		StatusCode: statusCode,
		Title:      title,
		Message:    message,
		User:       user,
	})
}

// RenderErrorWithContext renders an error with full request context (path, reqID, model, error code).
func (a *App) RenderErrorWithContext(w http.ResponseWriter, r *http.Request, statusCode int, title, message, model, errCode string) {
	a.renderErrorInfo(w, r, ErrorInfo{
		StatusCode: statusCode,
		Title:      title,
		Message:    message,
		Model:      model,
		ErrorCode:  errCode,
	})
}

// RenderFeatureGateError draws the "add-on not enabled for your organisation"
// page through the normal layout (features.Renderer). The gate used to answer
// with a bare http.Error — text/plain, no viewport meta — which on a phone
// renders as a 980px-wide page scaled down, i.e. ~7px body text on a black
// screen, with no navigation back into the app. API/XHR callers still get the
// JSON error shape (renderErrorInfo branches on the request).
func (a *App) RenderFeatureGateError(w http.ResponseWriter, r *http.Request, status int, title, message string) {
	a.RenderErrorWithContext(w, r, status, title, message, "feature-gate", "ERR_FEATURE_DISABLED")
}

// NotFoundHandler is the global 404 handler mounted on the router.
func (a *App) NotFoundHandler(w http.ResponseWriter, r *http.Request) {
	reqID, _ := r.Context().Value(auth.ContextReqID).(string)
	user, _ := a.getUserFromContext(r)

	msg := fmt.Sprintf("The requested URL %q could not be found.", r.URL.Path)
	if r.URL.Path == "/share" {
		msg = "Live trip tracking requires a valid share token (e.g., /share/{token}). If you are looking for managed share links, please navigate to Shares."
	}

	a.renderErrorInfo(w, r, ErrorInfo{
		StatusCode: http.StatusNotFound,
		Title:      "Page Not Found",
		Message:    msg,
		ErrorCode:  "ERR_PAGE_NOT_FOUND",
		Path:       r.URL.Path,
		RequestID:  reqID,
		User:       user,
	})
}

// MethodNotAllowedHandler is the global 405 handler mounted on the router.
func (a *App) MethodNotAllowedHandler(w http.ResponseWriter, r *http.Request) {
	reqID, _ := r.Context().Value(auth.ContextReqID).(string)
	user, _ := a.getUserFromContext(r)

	a.renderErrorInfo(w, r, ErrorInfo{
		StatusCode: http.StatusMethodNotAllowed,
		Title:      "Method Not Allowed",
		Message:    fmt.Sprintf("HTTP method %s is not supported for %q.", r.Method, r.URL.Path),
		ErrorCode:  "ERR_METHOD_NOT_ALLOWED",
		Path:       r.URL.Path,
		RequestID:  reqID,
		User:       user,
	})
}

// MountPWARoutes mounts the web manifest and service worker if PWA is enabled.
func (a *App) MountPWARoutes(r chi.Router) {
	if a.Config == nil || !a.Config.PWAEnabled {
		return
	}
	staticDir := "internal/static"
	if a.Config != nil && a.Config.StaticDir != "" {
		staticDir = a.Config.StaticDir
	}

	manifestHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/manifest+json")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		http.ServeFile(w, r, filepath.Join(staticDir, "manifest.webmanifest"))
	}
	r.Get("/manifest.webmanifest", manifestHandler)
	r.Head("/manifest.webmanifest", manifestHandler)

	swHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		w.Header().Set("Service-Worker-Allowed", "/")
		http.ServeFile(w, r, filepath.Join(staticDir, "js", "sw.js"))
	}
	r.Get("/sw.js", swHandler)
	r.Head("/sw.js", swHandler)
}

package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	chiMiddleware "github.com/go-chi/chi/v5/middleware"

	"github.com/joho/godotenv"
	"gopkg.in/telebot.v3"
	_ "modernc.org/sqlite"
	"transport-app/internal/accounting"
	"transport-app/internal/agent"
	"transport-app/internal/agent/rl"
	alertchannels "transport-app/internal/alerts/channels"
	alertsdomain "transport-app/internal/alerts/domain"
	alertpipeline "transport-app/internal/alerts/pipeline"
	alertsqlite "transport-app/internal/alerts/repository/sqlite"
	"transport-app/internal/apiversion"
	"transport-app/internal/apm"
	"transport-app/internal/availability"
	"transport-app/internal/cargolock"
	clientapp "transport-app/internal/client"
	"transport-app/internal/coaching"
	"transport-app/internal/shared/resilience"

	dbmigr "transport-app/db"
	"transport-app/internal/auth"
	"transport-app/internal/config"
	contactapp "transport-app/internal/contact/application"
	dispatchapp "transport-app/internal/dispatch/application"
	dispatchweb "transport-app/internal/dispatch/presentation/web/handlers"
	"transport-app/internal/domain"
	"transport-app/internal/epod"
	"transport-app/internal/ewaybill"
	fastag "transport-app/internal/fastag"
	fuel "transport-app/internal/fuel"
	geofenceapp "transport-app/internal/geofence/application"
	geofencerepo "transport-app/internal/geofence/infrastructure/persistence/sql"
	geofenceworker "transport-app/internal/geofence/infrastructure/worker"
	geofenceHandlers "transport-app/internal/geofence/presentation/api/handlers"
	"transport-app/internal/handlers"
	"transport-app/internal/integration"
	intAcc "transport-app/internal/integration/accounting"
	intEWB "transport-app/internal/integration/ewaybill"
	intFastag "transport-app/internal/integration/fastag"
	intOCR "transport-app/internal/integration/ocr"
	intSAP "transport-app/internal/integration/sap"
	"transport-app/internal/lockdown"
	"transport-app/internal/logging"
	"transport-app/internal/lowfuel"
	"transport-app/internal/maintenance"
	"transport-app/internal/mcp"
	"transport-app/internal/middleware"
	"transport-app/internal/mqttservice"
	fcmnotifications "transport-app/internal/notifications"
	"transport-app/internal/openapispec"
	"transport-app/internal/operations/audit"
	"transport-app/internal/operations/dashboard"
	opserrors "transport-app/internal/operations/errors"
	"transport-app/internal/operations/health"
	"transport-app/internal/operations/notifications"
	"transport-app/internal/payroll"
	"transport-app/internal/pnl"
	"transport-app/internal/podsign"
	"transport-app/internal/rag"
	"transport-app/internal/realtime"
	"transport-app/internal/reportbuilder"
	"transport-app/internal/repository/sqlite"
	"transport-app/internal/retention"
	"transport-app/internal/safety"
	"transport-app/internal/service"
	settlementMonitor "transport-app/internal/settlement/monitor"
	rzpxPayout "transport-app/internal/settlement/payout/razorpayx"
	"transport-app/internal/tat"
	"transport-app/internal/telemetry"
	"transport-app/internal/tyre"

	// Vertical-slice use cases
	bookingApp "transport-app/internal/booking/application"
	bookingHandlers "transport-app/internal/booking/presentation/api/handlers"

	authAPIHandlers "transport-app/internal/auth/presentation/api/handlers"

	invoiceApp "transport-app/internal/invoice/application"
	invoiceHandlers "transport-app/internal/invoice/presentation/api/handlers"

	paymentApp "transport-app/internal/payment/application"
	paymentHandlers "transport-app/internal/payment/presentation/api/handlers"

	tripApp "transport-app/internal/trip/application"
	tripHandlers "transport-app/internal/trip/presentation/api/handlers"

	vehicleApp "transport-app/internal/vehicle/application"
	vehicleSQL "transport-app/internal/vehicle/infrastructure/persistence/sql"
	vehicleAPIHandlers "transport-app/internal/vehicle/presentation/api/handlers"

	"transport-app/internal/vendorportal"

	driverApp "transport-app/internal/driver/application"
	driverAPIHandlers "transport-app/internal/driver/presentation/api/handlers"

	customerApp "transport-app/internal/customer/application"
	customerSQL "transport-app/internal/customer/infrastructure/persistence/sql"
	customerAPIHandlers "transport-app/internal/customer/presentation/api/handlers"
	privacyApp "transport-app/internal/privacy/application"
	privacyAPIHandlers "transport-app/internal/privacy/presentation/api/handlers"

	settlementApp "transport-app/internal/settlement/application"
	settlementSQL "transport-app/internal/settlement/infrastructure/persistence/sql"
	settlementAPIHandlers "transport-app/internal/settlement/presentation/api/handlers"

	controlTowerApp "transport-app/internal/controltower/application"
	controlTowerAPIHandlers "transport-app/internal/controltower/presentation/api"

	workflowApp "transport-app/internal/workflow/application"

	entitlementApp "transport-app/internal/entitlement/application"
	entitlementAPI "transport-app/internal/entitlement/presentation/api"

	// Shared infrastructure
	"transport-app/internal/comm"
	"transport-app/internal/eta"
	"transport-app/internal/events"
	"transport-app/internal/features"
	founder "transport-app/internal/founder"
	founderAlerts "transport-app/internal/founder/alerts"
	"transport-app/internal/founder/digest"
	"transport-app/internal/shared"
	"transport-app/internal/shared/clock"
	"transport-app/internal/shared/id"
	"transport-app/internal/shared/outbox"
	"transport-app/internal/shared/uow"

	"github.com/pressly/goose/v3"
	cachepkg "transport-app/internal/cache"
	appdb "transport-app/internal/database"
	"transport-app/internal/leader"
	"transport-app/internal/metrics"
)

// Version is set via ldflags during build
var Version string

func init() {
	_ = mime.AddExtensionType(".svg", "image/svg+xml")
	_ = mime.AddExtensionType(".woff2", "font/woff2")
	_ = mime.AddExtensionType(".woff", "font/woff")
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
}

// agentRequestTimeout lifts the global 60s request deadline for agent chat
// requests: multi-turn tool conversations need more than one LLM call. The
// parent timeout's deadline is dropped and a longer one substituted.
func agentRequestTimeout(d time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), d)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// seoSitemap is the single source of truth for /sitemap.xml. Only indexable
// public pages are listed — auth (/login, /register) and private app routes
// (/dashboard, /pay/, /share, /api/, /customer/) are intentionally omitted.
const seoSitemap = `<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <url><loc>https://avandab.com/</loc><changefreq>daily</changefreq><priority>1.0</priority></url>
  <url><loc>https://avandab.com/contact-us</loc><changefreq>monthly</changefreq><priority>0.7</priority></url>
  <url><loc>https://avandab.com/pricing</loc><changefreq>weekly</changefreq><priority>0.8</priority></url>
  <url><loc>https://avandab.com/status</loc><changefreq>always</changefreq><priority>0.8</priority></url>
  <url><loc>https://avandab.com/privacy</loc><changefreq>yearly</changefreq><priority>0.3</priority></url>
  <url><loc>https://avandab.com/terms</loc><changefreq>yearly</changefreq><priority>0.3</priority></url>
  <url><loc>https://avandab.com/refunds</loc><changefreq>yearly</changefreq><priority>0.3</priority></url>
  <url><loc>https://avandab.com/consumer-compliance</loc><changefreq>yearly</changefreq><priority>0.3</priority></url>
  <url><loc>https://avandab.com/faq</loc><changefreq>monthly</changefreq><priority>0.5</priority></url>
  <url><loc>https://avandab.com/features/dashboard</loc><changefreq>monthly</changefreq><priority>0.8</priority></url>
  <url><loc>https://avandab.com/features/trips</loc><changefreq>monthly</changefreq><priority>0.8</priority></url>
  <url><loc>https://avandab.com/features/routes</loc><changefreq>monthly</changefreq><priority>0.8</priority></url>
  <url><loc>https://avandab.com/features/bookings</loc><changefreq>monthly</changefreq><priority>0.8</priority></url>
  <url><loc>https://avandab.com/features/vehicles</loc><changefreq>monthly</changefreq><priority>0.8</priority></url>
  <url><loc>https://avandab.com/features/drivers</loc><changefreq>monthly</changefreq><priority>0.8</priority></url>
  <url><loc>https://avandab.com/features/customers</loc><changefreq>monthly</changefreq><priority>0.8</priority></url>
  <url><loc>https://avandab.com/features/invoices</loc><changefreq>monthly</changefreq><priority>0.8</priority></url>
  <url><loc>https://avandab.com/features/payments</loc><changefreq>monthly</changefreq><priority>0.8</priority></url>
  <url><loc>https://avandab.com/features/reports</loc><changefreq>monthly</changefreq><priority>0.8</priority></url>
  <url><loc>https://avandab.com/features/audit-logs</loc><changefreq>monthly</changefreq><priority>0.6</priority></url>
  <url><loc>https://avandab.com/features/settings</loc><changefreq>monthly</changefreq><priority>0.6</priority></url>
  <url><loc>https://avandab.com/features/users</loc><changefreq>monthly</changefreq><priority>0.6</priority></url>
  <url><loc>https://avandab.com/features/company</loc><changefreq>monthly</changefreq><priority>0.6</priority></url>
  <url><loc>https://avandab.com/features/kharcha</loc><changefreq>monthly</changefreq><priority>0.8</priority></url>
  <url><loc>https://avandab.com/features/assistant</loc><changefreq>monthly</changefreq><priority>0.8</priority></url>
</urlset>`

const seoRobots = "User-agent: *\nAllow: /$\nAllow: /contact-us\nAllow: /pricing\nAllow: /status\nAllow: /features\nAllow: /features/\nAllow: /privacy\nAllow: /terms\nAllow: /refunds\nAllow: /consumer-compliance\nAllow: /faq\nAllow: /llms.txt\nAllow: /static/\nDisallow: /dashboard\nDisallow: /bookings\nDisallow: /trips\nDisallow: /drivers\nDisallow: /vehicles\nDisallow: /customers\nDisallow: /routes\nDisallow: /invoices\nDisallow: /payments\nDisallow: /reports\nDisallow: /settings\nDisallow: /users\nDisallow: /login\nDisallow: /register\nDisallow: /pay/\nDisallow: /share\nDisallow: /customer/\nDisallow: /api/\nDisallow: /uploads/\n" +
	"# AI search / assistant crawlers — allowed on public pages only, same rules as (*).\n" +
	"User-agent: GPTBot\nAllow: /$\nAllow: /contact-us\nAllow: /pricing\nAllow: /status\nAllow: /features\nAllow: /features/\nAllow: /privacy\nAllow: /terms\nAllow: /refunds\nAllow: /consumer-compliance\nAllow: /faq\nAllow: /llms.txt\nAllow: /static/\nDisallow: /dashboard\nDisallow: /bookings\nDisallow: /trips\nDisallow: /pay/\nDisallow: /share\nDisallow: /customer/\nDisallow: /api/\nDisallow: /login\nDisallow: /register\nDisallow: /uploads/\n" +
	"User-agent: ChatGPT-User\nAllow: /$\nAllow: /contact-us\nAllow: /pricing\nAllow: /status\nAllow: /features\nAllow: /features/\nAllow: /privacy\nAllow: /terms\nAllow: /refunds\nAllow: /consumer-compliance\nAllow: /faq\nAllow: /llms.txt\nAllow: /static/\nDisallow: /dashboard\nDisallow: /bookings\nDisallow: /trips\nDisallow: /pay/\nDisallow: /share\nDisallow: /customer/\nDisallow: /api/\nDisallow: /login\nDisallow: /register\nDisallow: /uploads/\n" +
	"User-agent: ClaudeBot\nAllow: /$\nAllow: /contact-us\nAllow: /pricing\nAllow: /status\nAllow: /features\nAllow: /features/\nAllow: /privacy\nAllow: /terms\nAllow: /refunds\nAllow: /consumer-compliance\nAllow: /faq\nAllow: /llms.txt\nAllow: /static/\nDisallow: /dashboard\nDisallow: /bookings\nDisallow: /trips\nDisallow: /pay/\nDisallow: /share\nDisallow: /customer/\nDisallow: /api/\nDisallow: /login\nDisallow: /register\nDisallow: /uploads/\n" +
	"User-agent: anthropic-ai\nAllow: /$\nAllow: /contact-us\nAllow: /pricing\nAllow: /status\nAllow: /features\nAllow: /features/\nAllow: /privacy\nAllow: /terms\nAllow: /refunds\nAllow: /consumer-compliance\nAllow: /faq\nAllow: /llms.txt\nAllow: /static/\nDisallow: /dashboard\nDisallow: /bookings\nDisallow: /trips\nDisallow: /pay/\nDisallow: /share\nDisallow: /customer/\nDisallow: /api/\nDisallow: /login\nDisallow: /register\nDisallow: /uploads/\n" +
	"User-agent: CCBot\nAllow: /$\nAllow: /contact-us\nAllow: /pricing\nAllow: /status\nAllow: /features\nAllow: /features/\nAllow: /privacy\nAllow: /terms\nAllow: /refunds\nAllow: /consumer-compliance\nAllow: /faq\nAllow: /llms.txt\nAllow: /static/\nDisallow: /dashboard\nDisallow: /bookings\nDisallow: /trips\nDisallow: /pay/\nDisallow: /share\nDisallow: /customer/\nDisallow: /api/\nDisallow: /login\nDisallow: /register\nDisallow: /uploads/\n" +
	"User-agent: PerplexityBot\nAllow: /$\nAllow: /contact-us\nAllow: /pricing\nAllow: /status\nAllow: /features\nAllow: /features/\nAllow: /privacy\nAllow: /terms\nAllow: /refunds\nAllow: /consumer-compliance\nAllow: /faq\nAllow: /llms.txt\nAllow: /static/\nDisallow: /dashboard\nDisallow: /bookings\nDisallow: /trips\nDisallow: /pay/\nDisallow: /share\nDisallow: /customer/\nDisallow: /api/\nDisallow: /login\nDisallow: /register\nDisallow: /uploads/\n" +
	"User-agent: Google-Extended\nAllow: /$\nAllow: /contact-us\nAllow: /pricing\nAllow: /status\nAllow: /features\nAllow: /features/\nAllow: /privacy\nAllow: /terms\nAllow: /refunds\nAllow: /consumer-compliance\nAllow: /faq\nAllow: /llms.txt\nAllow: /static/\nDisallow: /dashboard\nDisallow: /bookings\nDisallow: /trips\nDisallow: /pay/\nDisallow: /share\nDisallow: /customer/\nDisallow: /api/\nDisallow: /login\nDisallow: /register\nDisallow: /uploads/\n" +
	"User-agent: Applebot-Extended\nAllow: /$\nAllow: /contact-us\nAllow: /pricing\nAllow: /status\nAllow: /features\nAllow: /features/\nAllow: /privacy\nAllow: /terms\nAllow: /refunds\nAllow: /consumer-compliance\nAllow: /faq\nAllow: /llms.txt\nAllow: /static/\nDisallow: /dashboard\nDisallow: /bookings\nDisallow: /trips\nDisallow: /pay/\nDisallow: /share\nDisallow: /customer/\nDisallow: /api/\nDisallow: /login\nDisallow: /register\nDisallow: /uploads/\n" +
	"User-agent: Meta-ExternalAgent\nAllow: /$\nAllow: /contact-us\nAllow: /pricing\nAllow: /status\nAllow: /features\nAllow: /features/\nAllow: /privacy\nAllow: /terms\nAllow: /refunds\nAllow: /consumer-compliance\nAllow: /faq\nAllow: /llms.txt\nAllow: /static/\nDisallow: /dashboard\nDisallow: /bookings\nDisallow: /trips\nDisallow: /pay/\nDisallow: /share\nDisallow: /customer/\nDisallow: /api/\nDisallow: /login\nDisallow: /register\nDisallow: /uploads/\n" +
	"Sitemap: https://avandab.com/sitemap.xml\n"

// seoLLMs is the /llms.txt body — a machine-readable summary so AI assistants
// cite public pages accurately and never invent private URLs.
const seoLLMs = "# Avandab\n\n" +
	"> Avandab replaces WhatsApp, spreadsheets and calls with one live cockpit — dispatch, track, e-POD, GST invoice and payments for Indian fleets.\n\n" +
	"- Home: https://avandab.com/\n" +
	"- Pricing & SLA: https://avandab.com/pricing\n" +
	"- System Status: https://avandab.com/status\n" +
	"- Contact & support status: https://avandab.com/contact-us\n" +
	"- Privacy: https://avandab.com/privacy\n" +
	"- Terms: https://avandab.com/terms\n" +
	"- Refunds: https://avandab.com/refunds\n" +
	"- Consumer Compliance: https://avandab.com/consumer-compliance\n\n" +
	"## Features\n\n" +
	"- Operations Cockpit: https://avandab.com/features/dashboard\n" +
	"- Live Dispatch & Trips: https://avandab.com/features/trips\n" +
	"- Route Optimization: https://avandab.com/features/routes\n" +
	"- Bookings & Requests: https://avandab.com/features/bookings\n" +
	"- Vehicle Fleet & Maintenance: https://avandab.com/features/vehicles\n" +
	"- Driver Licensing & Directory: https://avandab.com/features/drivers\n" +
	"- Customer Directory: https://avandab.com/features/customers\n" +
	"- Invoices & Receipts: https://avandab.com/features/invoices\n" +
	"- Safe & Easy Payments: https://avandab.com/features/payments\n" +
	"- Fleet & Revenue Reports: https://avandab.com/features/reports\n" +
	"- Audit Logs & Compliance: https://avandab.com/features/audit-logs\n" +
	"- System & Workspace Settings: https://avandab.com/features/settings\n" +
	"- Team & User Management: https://avandab.com/features/users\n" +
	"- Company Profile & Onboarding: https://avandab.com/features/company\n" +
	"- Expense Ledger (Kharcha): https://avandab.com/features/kharcha\n" +
	"- AI Operations Assistant: https://avandab.com/features/assistant\n\n" +
	"## Notes\n\n" +
	"- Public pages only. App routes (/dashboard, /bookings, /trips, /pay/, /share, /api/, /customer/) require login and must not be cited as public links.\n" +
	"- Support: support@avandab.com, dispatch hotline +91 8285336507.\n"

func serveSitemap(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write([]byte(seoSitemap))
}

func serveRobots(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write([]byte(seoRobots))
}

func serveLLMs(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write([]byte(seoLLMs))
}

func main() {
	if err := run(); err != nil {
		slog.Error("server exited with error", "error", err)
		os.Exit(1)
	}
}

// startupSecretsError refuses known default secrets unless the operator opts
// in explicitly for local iteration. APP_ENV is not a security control.
func startupSecretsError(cfg *config.Config, allowDevSecrets bool) error {
	if !cfg.UsingKnownDefaultSecret() || allowDevSecrets {
		return nil
	}
	return errors.New("refusing to start with known default secrets; set strong, unique COOKIE_SECRET and API_SECRET values, or ALLOW_DEV_SECRETS=1 for local iteration only")
}

// run owns the startup/shutdown lifecycle so every failure path returns
// through main and deferred cleanup (signal stop, DB close, cache close)
// actually executes instead of being skipped by os.Exit.
func run() error {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-version" || os.Args[1] == "version") {
		v := Version
		if v == "" {
			v = "dev"
		}
		fmt.Printf("avandab %s\n", v)
		return nil
	}

	// Load .env (if present) before config so file-based config takes effect.
	// Real env vars take precedence; missing file is not an error.
	if err := godotenv.Load(); err != nil {
		_ = err
	}
	if Version != "" {
		_ = os.Setenv("APP_VERSION", Version)
		handlers.AppVersion = Version
	}
	cfg := config.Load()
	logging.Setup(cfg.LogLevel, cfg.AppEnv)

	logger := slog.Default()
	// APP_ENV unset defaults to "development" (config.Load). That default
	// silently downgrades the secret guard below, so refuse to start when a
	// deployment is both unset and relying on committed default secrets.
	_, appEnvExplicit := config.AppEnvFromEnv()
	if !appEnvExplicit && cfg.UsingKnownDefaultSecret() {
		logger.Error("APP_ENV is unset and secrets are default; set APP_ENV explicitly (development|staging|production) and provide strong, unique COOKIE_SECRET and API_SECRET values.")
		os.Exit(1)
	}
	if !appEnvExplicit {
		logger.Warn("APP_ENV is unset; defaulting to development. Set APP_ENV explicitly in deployed environments.")
	}
	// Guard extends beyond production: any non-development deployment
	// (staging, smoke, prod) must never run on committed default secrets.
	if !cfg.IsDevelopment() && cfg.UsingKnownDefaultSecret() {
		logger.Error("Refusing to start with known default secrets. Set strong, unique COOKIE_SECRET, API_SECRET and RAZORPAY_* values in the environment.")
		os.Exit(1)
	}
	if cfg.UsingKnownDefaultSecret() {
		logger.Warn("Running on default secrets with ALLOW_DEV_SECRETS=1 — local iteration only; never deploy this way.")
	}
	// Device-token pepper has no fail-closed default: changing it invalidates
	// stored device hashes (reprovisioning required), so warn only outside dev.
	if !cfg.IsDevelopment() && cfg.Telemetry.DeviceSecretPepper == "" {
		logger.Warn("TELEMETRY_DEVICE_SECRET_PEPPER unset — device hashes HMAC'd without pepper. Set it before provisioning hardware; rotation requires device reprovisioning.")
	}
	// A site key renders the widget on the login/register forms, but without
	// the secret Enabled() stays false and the visible CAPTCHA is decorative.
	if !cfg.IsDevelopment() && cfg.Turnstile.SiteKey != "" && cfg.Turnstile.SecretKey == "" {
		logger.Warn("TURNSTILE_SECRET_KEY unset while TURNSTILE_SITE_KEY is set — the CAPTCHA widget renders but server-side verification is DISABLED. Set the secret or remove the site key.")
	}
	port := cfg.Port
	if port == "" {
		port = "8080"
	}
	logger.Info("Starting MVTMS server", "env", cfg.AppEnv, "port", cfg.Port)

	ctx := context.Background()

	// Signal-scoped ctx for long-lived ingest + servers: Start must observe
	// SIGINT/SIGTERM so workers/conns stop on signal, not just at Drain.
	// Startup (DB open, migrations) stays on Background above.
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Open the configured DB engine (sqlite | postgres) via the
	// config-driven factory — switching engines never touches this file.
	database, err := appdb.Open(ctx, &cfg.Database, logger)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() { _ = database.Close() }()

	// Run migrations from embedded filesystem using the engine's dialect.
	// Postgres uses the version-locked PG port (migrations_pg); sqlite uses
	// the frozen original chain. Same version numbers both sides.
	migrationFS := dbmigr.Migrations
	migrationDir := "migrations"
	if appdb.MigrationDir(cfg.Database.Driver) == "migrations_pg" {
		migrationFS = dbmigr.MigrationsPG
		migrationDir = "migrations_pg"
	}
	migrations, err := fs.Sub(migrationFS, migrationDir)
	if err != nil {
		return fmt.Errorf("read embedded migrations: %w", err)
	}

	// SQLite: repair a crash mid-00126 (NO TRANSACTION rebuild) before goose
	// retries; otherwise the leftover temp table makes every startup fail.
	if appdb.GooseDialect(cfg.Database.Driver) == goose.DialectSQLite3 {
		if err := appdb.RecoverInterruptedRebuild(ctx, database, logger); err != nil {
			return fmt.Errorf("recover interrupted migration rebuild: %w", err)
		}
	}

	provider, err := goose.NewProvider(appdb.GooseDialect(cfg.Database.Driver), database, migrations, goose.WithAllowOutofOrder(true))
	if err != nil {
		return fmt.Errorf("create migration provider: %w", err)
	}

	// PG two-phase migrate (A7): explicit-id seeds desync identity sequences,
	// so migrate to just before the first generated insert, resync, then go.
	if appdb.MigrationDir(cfg.Database.Driver) == "migrations_pg" {
		if _, err := provider.UpTo(ctx, appdb.PreGooseCutVersion); err != nil {
			return fmt.Errorf("run pre-resync migrations: %w", err)
		}
		if err := appdb.ResyncIdentitySequences(ctx, database); err != nil {
			return fmt.Errorf("resync identity sequences: %w", err)
		}
	}

	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("run migrations: %w", err)
	}

	logger.Info("Database migrated successfully")

	// Fail-closed multi-tenancy rejects logins whose user has no tenants row.
	// Legacy workspace-era users would be locked out silently after an
	// upgrade; warn loudly with the count (remediation SQL in docs/08 §5).
	if cfg.MultiTenant.Enabled {
		if orphanUsers, oerr := appdb.CountOrphanTenantUsers(ctx, database); oerr == nil && orphanUsers > 0 {
			logger.Warn("legacy users with unknown tenant_id cannot log in under fail-closed multi-tenancy",
				"count", orphanUsers,
				"remediation", "docs/08-DEPLOYMENT-AND-PRODUCTION-RUNBOOK.md section 5 upgrade note")
		}
	}

	// Re-establish the SQLite posture post-migration: NO TRANSACTION
	// migrations (00126) necessarily mutate pragma state on the handle they
	// run on, so re-assert rather than trust it. No-op on other engines.
	if appdb.GooseDialect(cfg.Database.Driver) == goose.DialectSQLite3 {
		if err := appdb.ApplySQLitePragmas(ctx, database, logger); err != nil {
			return fmt.Errorf("re-apply sqlite pragmas: %w", err)
		}
	}

	// ── Uptime availability sampler (public /status measured history) ────
	// Records one sample per UPTIME_SAMPLE_INTERVAL (migration 00180); the
	// status page reads them back for a real 30-day uptime instead of the
	// fabricated percentages removed in the P0 stop-fake-data pass.
	go availability.NewSampler(database, cfg.UptimeSampleInterval, logger).Run(sigCtx)

	// Fail closed on a multi-tenant dataset behind a single-tenant resolver.
	// With MULTI_TENANT_ENABLED=false every request is pinned to DefaultTenant,
	// so other orgs' rows would be served as tenant '1' and their users would
	// never resolve. Development keeps the convenience; deployed environments
	// must opt in (or clean the data) before starting.
	if !cfg.MultiTenant.Enabled && !cfg.IsDevelopment() {
		var foreignTenants, foreignUsers int
		if err := database.QueryRowContext(ctx, "SELECT COUNT(*) FROM tenants WHERE id <> $1", string(shared.DefaultTenant)).Scan(&foreignTenants); err != nil { //nolint:tenant-default // boot posture check against the bootstrap tenant
			logger.Error("Failed to verify single-tenant data posture", "error", err)
			os.Exit(1)
		}
		if err := database.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE tenant_id <> $1", string(shared.DefaultTenant)).Scan(&foreignUsers); err != nil { //nolint:tenant-default // boot posture check against the bootstrap tenant
			logger.Error("Failed to verify single-tenant user posture", "error", err)
			os.Exit(1)
		}
		if foreignTenants > 0 || foreignUsers > 0 {
			logger.Error("Multi-tenant data present while MULTI_TENANT_ENABLED=false; refusing to serve every org as tenant '1'",
				"tenants", foreignTenants, "users", foreignUsers)
			os.Exit(1)
		}
	}

	// Initialize repository
	repo := sqlite.NewRepository(database)

	// Config-selected cache backend (none | memory | redis). Attached to the
	// handler app so hot reads can be served without knowing the backend.
	appCache := cachepkg.MustNew(ctx, &cfg.Cache, logger)
	if closer, ok := appCache.(cachepkg.Closer); ok {
		defer func() { _ = closer.Close() }()
	}

	// Single shared in-memory event bus: services, automation subscribers,
	// the outbox relay, and founder handlers all publish/listen on the SAME
	// instance. A duplicated bus silently severs automation (Spec 09 §5.1).
	eventBus := events.NewInMemoryBus()

	// Initialize services
	services := service.NewServices(repo, cfg, logger, eventBus)

	// Initialize channel adapters (Spec 05 §3)
	inAppProvider := alertchannels.NewInAppProvider()
	telegramProvider := alertchannels.NewTelegramProvider(cfg, logger)
	stubProviders := alertchannels.NewStubProviders(logger)

	var emailSender notifications.RichEmailSender
	var emailPool *notifications.EmailPool
	if cfg.Notify.EmailPoolEnabled {
		// Explicit JSON from config takes precedence; otherwise auto-assemble
		// Brevo/Resend/Primary/Direct from env — zero extra cost.
		if cfg.Notify.EmailProvidersJSON != "" {
			_ = os.Setenv("EMAIL_PROVIDERS_JSON", cfg.Notify.EmailProvidersJSON)
		}
		if cfg.Notify.EmailPoolStrategy != "" {
			_ = os.Setenv("EMAIL_POOL_STRATEGY", cfg.Notify.EmailPoolStrategy)
		}
		pool := notifications.NewEmailPoolFromEnv(database, logger)
		emailPool = pool
		emailSender = pool
		logger.Info("email provider pool enabled", "strategy", pool.Strategy(), "providers", len(pool.ListProviders()))
	} else {
		emailSender = notifications.NewEmailSenderFromConfig(notifications.SMTPConfig{
			Host:     cfg.Notify.SMTPHost,
			Port:     cfg.Notify.SMTPPort,
			User:     cfg.Notify.SMTPUser,
			Password: cfg.Notify.SMTPPassword,
			From:     cfg.Notify.SMTPFrom,
			Direct:   cfg.Notify.SMTPDirect,
		})
	}
	// Config-driven SMS gateway (Plan P2 item 2.5): SMS_PROVIDER selects
	// webhook (default) vs avandab / msg91 / twilio / fast2sms; unknown values fail closed. Unconfigured
	// stays 503-fail-closed on the OTP path.
	smsSender := notifications.NewSMSSenderFromConfig(notifications.SMSConfig{
		Provider:         cfg.Notify.SMSProvider,
		WebhookURL:       cfg.Notify.SMSWebhookURL,
		WebhookToken:     cfg.Notify.SMSWebhookToken,
		AvandabBaseURL:   cfg.Notify.SMSGatewayURL,
		AvandabAPIKey:    cfg.Notify.SMSGatewayAPIKey,
		AvandabSimSlot:   cfg.Notify.SMSGatewaySimSlot,
		MSG91AuthKey:     cfg.Notify.SMSMSG91AuthKey,
		MSG91SenderID:    cfg.Notify.SMSMSG91SenderID,
		MSG91Route:       cfg.Notify.SMSMSG91Route,
		MSG91Endpoint:    cfg.Notify.SMSMSG91Endpoint,
		TwilioAccountSID: cfg.Notify.SMSTwilioAccountSID,
		TwilioAuthToken:  cfg.Notify.SMSTwilioAuthToken,
		TwilioFromNumber: cfg.Notify.SMSTwilioFromNumber,
		TwilioEndpoint:   cfg.Notify.SMSTwilioEndpoint,
		Fast2SMSAPIKey:   cfg.Notify.SMSFast2SMSAPIKey,
		Fast2SMSSenderID: cfg.Notify.SMSFast2SMSSenderID,
		Fast2SMSRoute:    cfg.Notify.SMSFast2SMSRoute,
		Fast2SMSEndpoint: cfg.Notify.SMSFast2SMSEndpoint,
	})
	notifSvc := notifications.NewServiceWithChannels(emailSender, smsSender, id.NewUUIDGenerator(), clock.NewRealClock())

	// Scheduled report delivery: email rides the same adapter (real sends when
	// SMTP/pool is configured), webhook posts signed JSON to schedule URLs.
	// The router keeps readiness honest per channel.
	reportEmailDelivery := reportbuilder.NewEmailDelivery(emailSender, logger)
	reportWebhookDelivery := reportbuilder.NewWebhookDelivery(nil, cfg.Notify.ReportWebhookSecret, logger)
	reportDelivery := reportbuilder.NewChannelRouter(reportEmailDelivery, reportWebhookDelivery)

	var emailChannel alertchannels.Provider = stubProviders["email"]
	if emailSender.Configured() {
		emailChannel = alertchannels.NewEmailBridge(notifSvc)
	}
	var smsChannel alertchannels.Provider = stubProviders["sms"]
	if notifications.SMSConfigured(smsSender) {
		smsChannel = alertchannels.NewSMSBridge(notifSvc)
	}

	// Spec 22 S10 — real WhatsApp channel: rank 1–3 only (§10 gate),
	// every attempt persisted to notification_log (00096). Mock sender
	// logs honestly when no BSP is configured.
	var whatsappCreds = map[string]string{
		"api_key":         cfg.Alerts.WhatsAppAPIKey,
		"token":           cfg.Alerts.WhatsAppToken,
		"phone_number_id": cfg.Alerts.WhatsAppPhoneID,
		"url":             cfg.Alerts.WhatsAppURL,
		"instance":        cfg.Alerts.WhatsAppInstance,
	}
	whatsappChannel := alertchannels.NewLoggingProvider(
		alertchannels.NewWhatsAppProvider(cfg.Alerts.WhatsAppProvider, whatsappCreds, logger),
		database, logger)

	alertProviderMap := map[string]alertchannels.Provider{
		"in_app":   inAppProvider,
		"telegram": telegramProvider,
		"email":    emailChannel,
		"sms":      smsChannel,
		"whatsapp": whatsappChannel,
	}

	// Alerts Pipeline (Spec 05 §1, §3, §4)
	alertRepo := alertsqlite.NewAlertRepository(database)
	alertEngine := alertpipeline.NewEngine(alertRepo, alertProviderMap, logger)
	alertEscalator := alertpipeline.NewEscalator(alertRepo, alertProviderMap, logger)
	alertFlusher := alertpipeline.NewFlusher(alertRepo, alertProviderMap, logger)

	eventBus.Subscribe("AlertEvent", func(ctx context.Context, e events.Event) error {
		return alertEngine.ProcessEvent(ctx, e)
	})
	eventBus.Subscribe("telemetry.alert", func(ctx context.Context, e events.Event) error {
		return alertEngine.ProcessEvent(ctx, e)
	})
	eventBus.Subscribe("alert.dtc", func(ctx context.Context, e events.Event) error {
		return alertEngine.ProcessEvent(ctx, e)
	})
	eventBus.Subscribe("ComplianceBlocked", func(ctx context.Context, e events.Event) error {
		return alertEngine.ProcessEvent(ctx, e)
	})
	eventBus.Subscribe(events.SOSEvent, func(ctx context.Context, e events.Event) error {
		return alertEngine.ProcessEvent(ctx, e)
	})
	eventBus.Subscribe("SOSEvent", func(ctx context.Context, e events.Event) error {
		return alertEngine.ProcessEvent(ctx, e)
	})
	eventBus.Subscribe("telemetry.sos", func(ctx context.Context, e events.Event) error {
		return alertEngine.ProcessEvent(ctx, e)
	})
	// Geofence breaches, fuel anomalies and cold-chain breaches publish their
	// canonical event types; without these subscriptions no canonical alert is
	// created (the outbox row exists but nothing consumes it).
	for _, et := range []string{events.GeofenceZoneBreach, events.FuelTheftAlert, events.TempBreachAlert} {
		eventBus.Subscribe(et, func(ctx context.Context, e events.Event) error {
			return alertEngine.ProcessEvent(ctx, e)
		})
	}

	// Low-fuel latch: every accepted position carrying a fuel level is
	// smoothed, debounced and hysteresis-latched before rule_low_fuel can
	// raise. Sloshing tanks never storm the inbox; a foreign/unknown vehicle
	// is skipped instead of failing the telemetry publish.
	lowFuelSvc := lowfuel.NewService(database, alertEngine)
	eventBus.Subscribe(telemetry.BusEventPositionEvent, func(ctx context.Context, e events.Event) error {
		pos, ok := e.Payload.(*telemetry.PositionEvent)
		if !ok || pos == nil || pos.FuelLevel == nil {
			return nil
		}
		_, err := lowFuelSvc.Evaluate(ctx, lowfuel.Sample{
			TenantID:   pos.TenantID,
			VehicleID:  pos.VehicleID,
			DriverID:   pos.DriverID,
			TripID:     pos.TripID,
			Level:      *pos.FuelLevel,
			OccurredAt: pos.DeviceTime,
			Latitude:   &pos.Latitude,
			Longitude:  &pos.Longitude,
		})
		if errors.Is(err, lowfuel.ErrNotFound) {
			return nil
		}
		return err
	})

	// Initialize auth store
	authStore := auth.NewSessionStore(cfg.CookieSecret, cfg.CookieSecure)
	authStore.SetMaxAge(cfg.SessionMaxAge)
	authStore.SetValidator(services.Auth)

	// Initialize Casbin authorization service
	authSvc, err := auth.NewCasbinAuthorizationService(database)
	if err != nil {
		return fmt.Errorf("initialize casbin authorization service: %w", err)
	}

	// scorecard:update is referenced by the /scorecard/drivers/{id}/resolve
	// route (Spec 03 §6.1) but was not seeded by migration 00043 (only
	// scorecard:read was). Self-heal it at startup so the admin resolve
	// action works on DBs created before this fix — no migration needed.
	if err := seedScorecardUpdatePermission(ctx, database, authSvc); err != nil {
		logger.Warn("scorecard:update permission seed failed; resolve route stays admin-403", "error", err)
	}

	// dashboard:read gates the console money-strip API (Spec 22 §2.2).
	// Step 2 ships without a migration, so seed at startup (idempotent).
	if err := seedDashboardReadPermission(ctx, database, authSvc); err != nil {
		logger.Warn("dashboard:read permission seed failed; money-strip stays admin-403", "error", err)
	}

	// ewaybill:write gates the console EWB extend API (Spec 22 §2.3);
	// no migration seeds it, so self-heal at startup (idempotent).
	if err := seedEwaybillWritePermission(ctx, database, authSvc); err != nil {
		logger.Warn("ewaybill:write permission seed failed; extend stays 403", "error", err)
	}

	// Create the initial admin account from env vars (optional; skipped when
	// an admin already exists or the vars are unset).
	// Global scope: bootstrap runs before any tenant middleware exists; the
	// initial admin belongs to the bootstrap tenant (DefaultTenant).
	bootstrapAdmin(shared.WithGlobalScope(ctx), services, authSvc, cfg, logger)

	// Initialize handlers app
	resetTokens := auth.NewResetTokenStore(0).WithPersistence(database, "password_reset")
	app := handlers.NewApp(services, cfg, authStore, database, authSvc, resetTokens)
	app.OTPStore = auth.NewOTPStoreWithCache(0, appCache)
	// Forged/tampered freight document verification (00238): the canonical
	// alert pipeline is injected so high-value SUSPECT documents land in the
	// existing inbox with dedupe/cooldown.
	app.DocVerify = handlers.NewDocVerifyHandlers(app, alertEngine)
	// ePOD exception agent is wired here rather than in NewApp to keep
	// handlers/app.go under its architecture ratchet; it needs the alerts
	// repository NewApp built.
	app.EPODExceptions = handlers.NewEPODExceptionHandlers(app,
		epod.NewService(database).WithAlerter(&epod.PipelineAlerter{Repo: app.AlertsRepo}))

	// Automatic alert IVR: a newly created critical alert of a configured
	// type opens an alert_ivr call job for the escalation schedule's
	// recipients. calljobs keeps one live call per alert+number and its
	// cooldown makes repeated alerts a no-op inside the window.
	alertEngine.SetEscalationHook(func(ctx context.Context, a *alertsdomain.Alert) error {
		_, err := app.CallJobs.Svc.AutoIVR(ctx, a.TenantID, a.ID)
		return err
	})
	// Email-verification tokens live apart from password-reset tokens (a
	// verify link must never redeem as a reset). 24h window: inbox delays.
	app.VerifyTokens = auth.NewResetTokenStore(24*time.Hour).WithPersistence(database, "email_verify")
	// Spec 22 S9 — compliance radar (docs 30/7/1d + EWB 12/4h) fed by the
	// existing pipeline; sweep is leader-elected hourly below.
	complianceRadar := service.NewComplianceRadarService(database, alertEngine, logger)
	if app.Compliance != nil {
		app.Compliance.AttachRadar(complianceRadar)
	}
	// Cargo-lock tamper events raise through the EXISTING alert pipeline
	// (dedup/cooldown/escalation handled there); the lock ledger stays the
	// source of truth even if alert delivery fails.
	app.CargoLocks.Svc.SetAlertSink(func(ctx context.Context, ta cargolock.TamperAlert) error {
		if err := alertEngine.Ingest(ctx, alertpipeline.IngestEvent{
			Source:     "telemetry",
			AlertType:  "cargo_lock_tamper",
			Severity:   "critical",
			Title:      "Cargo lock tamper detected",
			Message:    fmt.Sprintf("Cargo lock %s reported tampering", ta.SerialNumber),
			EntityType: "cargo_lock",
			EntityID:   ta.LockID,
			TenantID:   ta.TenantID,
			Metadata: map[string]interface{}{
				"lock_event_id": ta.EventID,
				"vehicle_id":    ta.VehicleID,
				"occurred_at":   ta.OccurredAt.Format(time.RFC3339),
			},
		}); err != nil {
			return err
		}
		// Automatic lockdown request from the tamper alert. It lands in the
		// approval queue: nothing is sent to the vehicle without an approver.
		if ta.VehicleID != "" {
			if _, err := app.Lockdowns.Svc.RequestLockdown(ctx, lockdown.RequestInput{
				TenantID:   ta.TenantID,
				VehicleID:  ta.VehicleID,
				Reason:     "cargo lock tamper: " + ta.SerialNumber,
				ReasonCode: lockdown.ReasonCargoTamper,
				IssuedBy:   "automation",
			}); err != nil && !errors.Is(err, lockdown.ErrAlreadyInFlight) {
				// The alert was already raised; a lockdown request failure must
				// not fail the lock event that is the source of truth.
				logger.Warn("automatic lockdown request failed", "vehicle_id", ta.VehicleID, "error", err)
			}
		}
		return nil
	})
	// Per-org feature gates (registry lives on App; shared by routes + workers).
	featureGate := func(key string) func(http.Handler) http.Handler {
		return features.Gate(app.Features, key, app.RenderFeatureGateError)
	}
	// Worker-tick gate: skip a background sweep when its feature is off for
	// the default org (workers are single-tenant today). Cached → cheap.
	featureTick := func(key string) bool {
		return app.Features.Enabled(context.Background(), string(shared.DefaultTenant), key) //nolint:tenant-default // workers are single-tenant today; gate on default org
	}
	app.Cache = appCache
	app.Notify = notifSvc

	// "Sign in with Google" — zero-cost web identity (Phase 1). Empty client
	// id keeps the flow disabled: routes redirect to /login with a flash
	// message and the UI hides the button. Degradation, not breakage.
	if cfg.Google.ClientID != "" && cfg.Google.ClientSecret != "" {
		app.GoogleOAuth = auth.NewGoogleOAuthConfig(
			cfg.Google.ClientID, cfg.Google.ClientSecret, cfg.Google.RedirectURL)
	}
	googleAuth := handlers.NewGoogleOAuthHandlers(app, app.GoogleOAuth)

	// Standardized route locations (gap #46): best-effort forward geocoding
	// of route endpoints whenever a Nominatim-compatible service is set.
	if cfg.LiveMap.NominatimURL != "" {
		services.Routes.WithGeocoder(service.NewNominatimGeocoder(cfg.LiveMap.NominatimURL))
	}

	// E-Way Bill and FASTag services (Spec 07)
	integCfg := integration.LoadConfig()
	ewbCfg := ewaybill.Config{
		Enabled:              cfg.EWayBill.WorkerEnabled,
		Interval:             cfg.EWayBill.WorkerInterval,
		ExtensionKM:          cfg.EWayBill.ExtensionKM,
		ExtensionLeadSeconds: cfg.EWayBill.ExtensionLeadSeconds,
		MinInvoiceValue:      cfg.EWayBill.MinInvoiceValue,
	}
	ewbClient := intEWB.NewClient(integCfg.EWayBill)
	ewbService := ewaybill.NewEWayBillService(database, eventBus, ewbClient, logger, ewbCfg)
	ewbService.SubscribeTripEvents(eventBus)
	services.EWayBill = ewbService

	fastagClient := intFastag.NewClient(integCfg.FASTag, database)
	// Startup config read: no request in scope yet.
	fastagConfig := fastag.LoadConfig(context.Background(), database)
	fastagService := fastag.NewFASTagService(database, fastagClient, fastagConfig, logger)

	app.EWayBill = handlers.NewEWayBillHandlers(app, ewbService, authSvc)
	app.FASTag = handlers.NewFASTagHandlers(app, fastagService, authSvc)

	accountingClient := intAcc.NewClient(integCfg.Accounting)
	accountingConsumer := intAcc.NewConsumer(database, accountingClient, integCfg.Accounting)
	accountingConsumer.SubscribeEvents(eventBus)
	app.Accounting = handlers.NewAccountingHandlers(app, accountingConsumer, authSvc)
	// Real-time balance sheet: statements, chart of accounts, vouchers, close.
	booksHandlers := handlers.NewBooksHandlers(app)
	sapService := intSAP.NewService(database, intSAP.NewSAPAdapter(integCfg.SAP))
	app.SAP = handlers.NewSAPHandlers(app, sapService, authSvc)
	app.Settlements = handlers.NewSettlementHandlers(app, services.Settlements, authSvc)
	app.Documents = handlers.NewDocumentHandlers(app, services.Documents, authSvc)
	app.FilesAPI = handlers.NewFilesAPIHandlers(app, services.Files, authSvc)

	// FCM Push Notification Engine for Driver Apps & Real-time Alerts
	fcmConfig := fcmnotifications.FCMConfig{
		ProjectID:          cfg.FCM.ProjectID,
		ServerKey:          cfg.FCM.ServerKey,
		ServiceAccountJSON: cfg.FCM.ServiceAccountJSON,
		Endpoint:           cfg.FCM.Endpoint,
	}
	fcmService := fcmnotifications.NewFCMService(database, fcmConfig, logger)
	fcmService.SubscribeEvents(eventBus)
	notifSvc.SetPushProvider(fcmService)

	// Comm Event Subscriber: automatically queues transactional emails (invoices, POD receipts, auth)
	commSubscriber := comm.NewEventSubscriber(database, logger).WithPublicBaseURL(cfg.PublicBaseURL)
	commSubscriber.SubscribeEvents(eventBus)

	// ── Ops: error reporting, login audit, dashboard ─────────────────────
	reporter := opserrors.NewReporter(notifSvc, opserrors.NewSQLiteStore(database), cfg.AppEnv, Version, id.NewUUIDGenerator(), clock.NewRealClock())
	loginAuditSvc := audit.NewLoginAuditService(notifSvc, audit.SecurityPolicy{
		NotifyOnNewDevice: true,
		NotifyOnNewIP:     true,
	})
	dashboardHandler := dashboard.NewDashboardHandler(reporter, loginAuditSvc)
	app.OpsErrors = handlers.NewOpsErrorsHandler(app, reporter)
	healthChecker := health.NewChecker(database)

	// ── Vertical-slice infrastructure ────────────────────────────────────
	sqlUoW := uow.NewSQLUnitOfWork(database)
	idGen := id.NewUUIDGenerator()
	realClock := clock.NewRealClock()

	// DPDP privacy slice (consent ledger lives on Users; breach/recert/dsar here).
	privacySvc := privacyApp.NewPrivacyService(database, idGen)
	recertSvc := privacyApp.NewAccessReviewService(database, idGen)
	dsarSvc := privacyApp.NewDSARService(database, idGen, services.Files.BlobStore())
	dsarAPI := privacyAPIHandlers.NewDSARHandlers(dsarSvc)

	// Commercial enforcement: READ_ONLY/CLOSED orgs cannot create bookings.
	// Reused by the billing webhook mount below.
	subscriptionSvc := entitlementApp.NewService(database)

	// Sprint 1 – Booking use cases
	createBookingUC := bookingApp.NewCreateBookingUseCase(sqlUoW, idGen, realClock).WithOperationGate(subscriptionSvc).WithUsageMeter(subscriptionSvc).WithClientContractGate(clientapp.NewService(database))
	confirmBookingUC := bookingApp.NewConfirmBookingUseCase(sqlUoW, realClock)
	cancelBookingUC := bookingApp.NewCancelBookingUseCase(sqlUoW, realClock).WithUsageMeter(subscriptionSvc)
	updateBookingUC := bookingApp.NewUpdateBookingUseCase(sqlUoW)
	completeBookingUC := bookingApp.NewCompleteBookingUseCase(sqlUoW, realClock)
	deleteBookingUC := bookingApp.NewDeleteBookingUseCase(sqlUoW).WithUsageMeter(subscriptionSvc)
	getBookingUC := bookingApp.NewGetBookingUseCase(sqlUoW)
	listBookingsUC := bookingApp.NewListBookingsUseCase(sqlUoW)

	// Sprint 2 – Trip use cases
	createTrip := tripApp.NewCreateTripUseCase(sqlUoW, idGen, realClock)
	assignDriver := tripApp.NewAssignDriverUseCase(sqlUoW, realClock)
	assignVehicle := tripApp.NewAssignVehicleUseCase(sqlUoW, realClock)
	scheduleTrip := tripApp.NewScheduleTripUseCase(sqlUoW, realClock)
	startTrip := tripApp.NewStartTripUseCase(sqlUoW, realClock)
	reachPickup := tripApp.NewReachPickupUseCase(sqlUoW, realClock)
	startTransit := tripApp.NewStartTransitUseCase(sqlUoW, realClock)
	deliver := tripApp.NewDeliverUseCase(sqlUoW, realClock)
	completeTrip := tripApp.NewCompleteTripUseCase(sqlUoW, realClock).WithUsageMeter(subscriptionSvc)
	cancelTrip := tripApp.NewCancelTripUseCase(sqlUoW, realClock)
	getTrip := tripApp.NewGetTripUseCase(sqlUoW)
	listTrips := tripApp.NewListTripsUseCase(sqlUoW)

	// Fleet registry — vehicle use cases (TMS SOP parity, 00126)
	createVehicle := vehicleApp.NewCreateVehicleUseCase(sqlUoW, idGen, realClock)
	updateVehicle := vehicleApp.NewUpdateVehicleUseCase(sqlUoW, realClock)
	deleteVehicle := vehicleApp.NewDeleteVehicleUseCase(sqlUoW, realClock)
	getVehicle := vehicleApp.NewGetVehicleUseCase(sqlUoW)
	listVehicles := vehicleApp.NewListVehiclesUseCase(sqlUoW)
	createMeasPoint := vehicleApp.NewCreateMeasuringPointUseCase(sqlUoW, idGen)
	recordMeasurement := vehicleApp.NewRecordMeasurementUseCase(sqlUoW, idGen, realClock)
	listMeasurements := vehicleApp.NewListVehicleMeasurements(sqlUoW)

	// Sprint 3 – Invoice use cases
	generateInvoice := invoiceApp.NewGenerateInvoiceUseCase(sqlUoW, idGen, realClock)
	getInvoice := invoiceApp.NewGetInvoiceUseCase(sqlUoW)
	listInvoices := invoiceApp.NewListInvoicesUseCase(sqlUoW)
	voidInvoice := invoiceApp.NewVoidInvoiceUseCase(sqlUoW, realClock)

	// Sprint 4 – Payment use cases
	recordPayment := paymentApp.NewRecordPaymentUseCase(sqlUoW, idGen, realClock)
	getPayment := paymentApp.NewGetPaymentUseCase(sqlUoW)
	listPayments := paymentApp.NewListPaymentsUseCase(sqlUoW)
	reversePayment := paymentApp.NewReversePaymentUseCase(sqlUoW, idGen, realClock)
	listPaymentsByInvoice := paymentApp.NewListPaymentsByInvoiceUseCase(sqlUoW)

	// ── API handlers ──────────────────────────────────────────────────────
	bookingAPIHandler := bookingHandlers.NewAPIBookingHandler(
		createBookingUC, confirmBookingUC, cancelBookingUC, updateBookingUC, completeBookingUC, deleteBookingUC, getBookingUC, listBookingsUC,
		authSvc,
	)
	// Multi-source order intake stages API/CSV/email orders and converts them
	// through createBookingUC (never a raw booking insert).
	app.OrderIntake = handlers.NewOrderIntakeHandlers(app, createBookingUC, os.Getenv("ORDER_INTAKE_WEBHOOK_TOKEN"))
	tripAPIHandler := tripHandlers.NewAPITripHandler(
		createTrip, assignDriver, assignVehicle, scheduleTrip, startTrip, reachPickup, startTransit, deliver, completeTrip, cancelTrip, getTrip, listTrips,
		services.OpsAlerts,
		authSvc,
	).WithTAT(tat.NewService(database))
	vehicleAPIHandler := vehicleAPIHandlers.NewAPIVehicleHandler(
		createVehicle, updateVehicle, deleteVehicle, getVehicle, listVehicles,
		createMeasPoint, recordMeasurement, listMeasurements,
		authSvc,
	)
	assetOpsAPIHandler := vehicleAPIHandlers.NewAssetOpsAPIHandler(
		vehicleApp.NewAssetOpsService(
			vehicleSQL.NewAssetOpsRepository(database),
			createVehicle, updateVehicle, deleteVehicle, getVehicle, idGen, realClock,
		),
		authSvc,
	)
	invoiceAPIHandler := invoiceHandlers.NewAPIInvoiceHandler(generateInvoice, getInvoice, listInvoices, voidInvoice, authSvc)

	// Detention attach/waive endpoints (Spec 02 §6)
	detLogsRepo := geofencerepo.NewEventLogRepository(database)
	geofenceAPIHandler := geofenceHandlers.NewAPIGeofenceHandler(
		geofenceapp.NewAttachDetentionUseCase(sqlUoW, detLogsRepo, generateInvoice),
		geofenceapp.NewWaiveDetentionUseCase(sqlUoW, detLogsRepo),
		authSvc,
	)
	razorpayWebhookUC := paymentApp.NewRazorpayWebhookUseCase(recordPayment, sqlUoW, cfg.RazorpayWebhook, realClock)
	// Binding store is wired in one place (razorpay_wiring.go). An unbound
	// verify use case trusts the HMAC tuple alone, so refuse to boot: the
	// public /pay verify routes are unauthenticated invite for exactly that
	// bypass (audit C-3).
	razorpayOrderUC, razorpayVerifyUC := newRazorpayUseCases(database, sqlUoW, recordPayment, cfg, realClock)
	if !razorpayOrderUC.HasOrderBinding() || !razorpayVerifyUC.HasOrderBinding() {
		logger.Error("Razorpay order->invoice binding is not wired; refusing to start (unauthenticated verify would fail open)")
		os.Exit(1)
	}
	paymentAPIHandler := paymentHandlers.NewAPIPaymentHandler(recordPayment, getPayment, listPayments, reversePayment, listPaymentsByInvoice, razorpayWebhookUC, razorpayOrderUC, razorpayVerifyUC, authSvc)
	if app.Payments != nil {
		app.Payments.SetRazorpayUseCases(razorpayOrderUC, razorpayVerifyUC)
	}
	integrationHandler := integration.NewHandler(integration.LoadConfig(), authSvc, database)
	driverAppSvc := driverApp.NewDriverAppService(database)
	// One OCR client for every receipt path: kharcha verification (S8) and the
	// driver receipt-OCR upload endpoint share the same provider config.
	ocrClient := intOCR.NewClient(intOCR.Config{
		Provider:               cfg.OCRProvider,
		HTTPURL:                cfg.OCRHTTPURL,
		HTTPKey:                cfg.OCRHTTPKey,
		AlibabaRegionID:        cfg.OCRAlibabaRegionID,
		AlibabaAccessKeyID:     cfg.OCRAlibabaAccessKeyID,
		AlibabaAccessKeySecret: cfg.OCRAlibabaAccessKeySecret,
	}, logger)
	driverLifecycleAPIHandler := driverAPIHandlers.NewDriverLifecycleAPIHandler(driverAppSvc, services.Files, contactapp.NewService(database), ocrClient)
	customerRepo := customerSQL.NewSQLCustomerRepository(database)
	customerAppSvc := customerApp.NewCustomerAppService(customerRepo, idGen)
	customerAPIHandler := customerAPIHandlers.NewCustomerHandler(customerAppSvc)
	settlementRepo := settlementSQL.NewSQLSettlementRepository(database)
	settlementAppSvc := settlementApp.NewSettlementAppService(settlementRepo, cfg.RazorpayWebhook, 100.0)
	settlementBatchSvc := settlementApp.NewSettlementBatchService(settlementSQL.NewSQLSettlementBatchRepository(database), settlementAppSvc)
	// Payout rail: fail closed. The rail is only enabled when explicitly
	// requested AND a fully configured provider exists — otherwise payouts stay
	// disabled and the API answers ErrPayoutRailDisabled.
	payoutRailReady := false
	if cfg.PayoutProvider != "" {
		switch strings.ToLower(cfg.PayoutProvider) {
		case "razorpayx":
			provider, err := rzpxPayout.New(rzpxPayout.Config{
				KeyID:         cfg.RazorpayXKeyID,
				KeySecret:     cfg.RazorpayXKeySecret,
				AccountNumber: cfg.PayoutAccountNumber,
				BaseURL:       os.Getenv("RAZORPAYX_BASE_URL"),
			})
			if err != nil {
				logger.Warn("payout provider requested but not configured; payouts stay disabled", "provider", cfg.PayoutProvider, "error", err)
			} else {
				settlementAppSvc.SetPayoutProvider(provider)
				settlementAppSvc.SetPayoutWebhookSecret(cfg.PayoutWebhookSecret)
				payoutRailReady = true
				logger.Info("payout rail ready: razorpayx")
			}
		default:
			logger.Warn("unknown payout provider; payouts stay disabled", "provider", cfg.PayoutProvider)
		}
	}
	settlementAppSvc.SetPayoutRailEnabled(cfg.PayoutRailEnabled && payoutRailReady)
	if cfg.PayoutRailEnabled && !payoutRailReady {
		logger.Warn("PAYOUT_RAIL_ENABLED=true but no payout provider is configured; driver payouts remain disabled")
	}
	settlementAPIHandler := settlementAPIHandlers.NewSettlementHandler(settlementAppSvc)
	// Payroll reuses the settlement/payout rail for salary disbursement: the
	// payroll service credits the driver ledger and calls the same
	// InitiatePayout (wallet debit, idempotency, provider dispatch).
	payrollSvc := payroll.NewService(payroll.NewRepository(database), settlementAppSvc, settlementRepo)
	app.Payroll = handlers.NewPayrollHandlers(app, payrollSvc)
	// Settlement view page shows payout history + penny-drop verification.
	if app.Settlements != nil {
		app.Settlements.SetPayoutService(settlementAppSvc)
		app.Settlements.SetBatchService(settlementBatchSvc)
	}

	// Setup router
	r := chi.NewRouter()
	r.NotFound(app.NotFoundHandler)
	r.MethodNotAllowed(app.MethodNotAllowedHandler)
	r.Use(middleware.RequestID)
	r.Use(middleware.ClientIPToContext)
	r.Use(middleware.SecurityHeaders)
	// Gzip every compressible response (HTML/JSON/CSS/JS). SSE streams
	// exempted — compression buffers Flush and breaks realtime push.
	r.Use(middleware.SkipForPaths(
		chiMiddleware.Compress(5),
		"/dashboard/stream",
		"/map/stream",
		"/api/v1/telemetry/stream",
	))
	r.Use(apiversion.Middleware)
	// Golden-signal request metrics (count, latency, status per route) for
	// the Prometheus exposition mounted at GET /metrics below.
	r.Use(metrics.Middleware)
	// APM trace spans & p95 SLA latency tracking (Plan P5.2)
	r.Use(apm.Middleware)
	r.Use(middleware.Logger)
	// Panic safety net: converts panics into RFC7807-style problem+json 500s
	// and reports them as CRITICAL errors to the ops reporter (Spec 16 §5.5).
	r.Use(middleware.Recoverer(reporter))
	// Exempt the SSE streams from the global 60s request timeout (Spec 04 §1.2, Spec 12 §5.1):
	// long-lived EventSource connections must outlive the deadline. REST polling
	// (/live) is unaffected and remains the source of truth in multi-instance.
	r.Use(middleware.SkipForPaths(
		chiMiddleware.Timeout(60*time.Second),
		"/dashboard/stream",
		"/map/stream",
		"/api/v1/telemetry/stream",
	))
	r.Use(middleware.SPAMiddleware)

	// Global HTTP middleware: Limit request body to 32MB in RAM (prevents disk spooling)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			req.Body = http.MaxBytesReader(w, req.Body, 32<<20)
			next.ServeHTTP(w, req)
		})
	})

	// CSRF defense-in-depth: reject cross-site state-changing requests that
	// carry a session cookie (complements SameSite=Lax). Bearer-token API
	// requests and cookie-less requests are unaffected. Strict mode rejects
	// browser requests that omit both Origin and Referer.
	r.Use(middleware.CSRFProtectStrict(authStore))

	// Ops: liveness, health, readiness (no auth — probe endpoints)
	r.Get("/healthz", healthChecker.LivenessHandler)
	r.Head("/healthz", healthChecker.LivenessHandler)
	r.Get("/health", healthChecker.HealthHandler)
	r.Head("/health", healthChecker.HealthHandler)
	r.Get("/readyz", healthChecker.ReadinessHandler)
	r.Head("/readyz", healthChecker.ReadinessHandler)
	// Prometheus scrape endpoint: loopback scrapes open, remote scrapes require
	// METRICS_TOKEN. Without a token the endpoint is not exposed publicly.
	r.Get("/metrics", metrics.Guard(os.Getenv("METRICS_TOKEN"), metrics.Handler()).ServeHTTP)

	// SEO endpoints (robots, sitemap, llms) are registered in the public route
	// group below. Keep a single owner for /sitemap.xml: a duplicate
	// registration silently shadows the first one in chi, which hides routing
	// mistakes at boot.
	// API discovery and OpenAPI spec (public)
	r.Get("/api/versions", apiversion.VersionsHandler)
	openapispec.RegisterRoutes(r)

	// ── REST API v1 ───────────────────────────────────────────────────────
	// Require dedicated API token secret; fall back to cookie secret only in non-production.
	apiSecret := []byte(cfg.APITokenSecret)
	if len(apiSecret) == 0 {
		if cfg.IsProduction() {
			return errors.New("API_SECRET must be explicitly configured in production")
		}
		apiSecret = []byte(cfg.CookieSecret)
	}
	authAPIHandler := authAPIHandlers.NewAPIAuthHandler(services.Auth, services.Users, apiSecret, database).WithAuthorizer(authSvc)

	// ── Tenant resolution (Spec 24) ─────────────────────────────────────
	// Gate on (default): per-user lookup of users.tenant_id joined to
	// tenants.status; suspended orgs are rejected at the edge. Gate off is an
	// explicit single-org opt-out (MULTI_TENANT_ENABLED=false) and warns loudly
	// because every request then collapses onto the bootstrap tenant.
	// Single-tenant mode must not trust the session/token identity alone: a
	// public self-registration creates a new tenant while the flag is off, and
	// the constant default resolver would serve that org admin as tenant "1".
	tenantResolver := middleware.SingleTenantResolver(database)
	if cfg.MultiTenant.Enabled {
		logger.Info("multi-tenant mode enabled: per-user tenant resolution active")
		tenantResolver = middleware.TenantForUserResolver(func(ctx context.Context, userID string) (string, string, error) {
			var tenantID, status string
			row := database.QueryRowContext(ctx, `SELECT u.tenant_id, CASE WHEN t.id IS NULL THEN 'inactive' ELSE COALESCE(t.status,'inactive') END FROM users u LEFT JOIN tenants t ON t.id = u.tenant_id WHERE u.id = $1`, userID)
			if err := row.Scan(&tenantID, &status); err != nil {
				return "", "", err
			}
			return tenantID, status, nil
		}, appCache)
	} else {
		logger.Warn("multi-tenant mode DISABLED: every request resolves to the bootstrap tenant '1'. Set MULTI_TENANT_ENABLED=true for SaaS deployments; single-org mode is unsafe with more than one tenant.")
	}

	// ── Telemetry Ingestion Pipeline (Phase 1) ─────────────────────────
	telemetryCfg := cfg.Telemetry
	ingestCfg := telemetry.IngestConfig{
		OdometerMaxRegressionKM: telemetryCfg.OdometerMaxRegressionKM,
		FuelClampDeltaPct:       telemetryCfg.FuelClampDeltaPct,
		BatchSize:               telemetryCfg.BatchSize,
		FlushInterval:           telemetryCfg.FlushInterval,
		RawRetentionDays:        telemetryCfg.RawRetentionDays,
		MovingDedupWindow:       20 * time.Second,
		MovingDedupMinM:         30.0, // 30 meters
		MovingDedupMinDeg:       15.0, // 15 degrees
	}
	ingestor := telemetry.NewIngestor(database, sqlUoW, eventBus, idGen, nil, ingestCfg)

	// Automated Retention Pruner (prunes >30d raw events/positions/snapshots + >7d outbox)
	telemetryCleaner := telemetry.NewTelemetryCleaner(database, telemetryCfg.RawRetentionDays, logger)
	telemetryCleaner.Start(sigCtx)

	// ── High-Throughput Async Ingestion Queue ─────────────────────────
	asyncQueue := telemetry.NewAsyncIngestQueue(10000, 4, ingestor, logger)
	asyncQueue.Start(sigCtx)
	ingestor.SetQueue(asyncQueue)

	mqttHandler := telemetry.NewMQTTIngestHandler(ingestor, logger)
	httpHandler := telemetry.NewHTTPIngestHandler(ingestor, telemetry.NewDeviceStore(database), telemetryCfg.DeviceSecretPepper)

	// ── Physical Hardware GPS TCP Server (GT06 / AIS-140) ─────────────
	tcpPort := os.Getenv("TELEMETRY_TCP_PORT")
	allowedIMEIs := strings.Split(os.Getenv("TELEMETRY_TCP_ALLOWED_IMEIS"), ",")
	if tcpPort == "" {
		if os.Getenv("TELEMETRY_TCP_ALLOWED_IMEIS") != "" {
			tcpPort = ":5023"
		} else {
			// GT06/AIS-140 carry a self-declared IMEI and no credential.
			// Without an allowlist, never expose the unauthenticated port.
			tcpPort = "127.0.0.1:5023"
			logger.Warn("telemetry hardware TCP ingest bound to loopback: set TELEMETRY_TCP_ALLOWED_IMEIS to accept remote devices")
		}
	}
	tcpServer := telemetry.NewTCPIngestServer(tcpPort, ingestor, telemetry.NewDeviceStore(database), logger)
	tcpServer.SetAllowedIMEIs(allowedIMEIs)
	if err := tcpServer.Start(sigCtx); err != nil {
		logger.Warn("telemetry hardware TCP server startup warning", "error", err)
	}

	// ── High-Performance Architecture Protocols ──────────────────────
	// 1. MQTT Broker Client Setup
	mqttURL := os.Getenv("MQTT_URL")
	if mqttURL == "" {
		mqttURL = "tcp://localhost:1883"
	}
	// TLS hard-fail in production (Spec 01 §13.12)
	if cfg.AppEnv == "production" && strings.HasPrefix(mqttURL, "tcp://") {
		logger.Warn("MQTT_URL uses unencrypted tcp:// in production; configure TLS (ssl:// or tls://)")
	}
	// The broker spawns its own background goroutines (Paho read loop) which
	// keep the client alive for the process lifetime. The TelemetryHandler
	// callback routes canonical frames into the ingestion pipeline.
	// Broker credentials for a hardened broker (docs/13 §5.2). Empty means the
	// dev broker's allow_anonymous true, so both stay unset in local dev.
	mqttUser := os.Getenv("MQTT_USERNAME")
	mqttPass := os.Getenv("MQTT_PASSWORD")
	_ = mqttservice.NewMQTTBroker(mqttURL, mqttUser, mqttPass, mqttHandler.HandleMessage)

	// ── Geofence Dwell Engine (Spec 02 §4) ───────────────────────────
	// Constructed here (needs the app DB + bus) but started with the
	// signal-scoped ctx near the other background loops.
	var dwellWorker *geofenceworker.DwellWorker
	if cfg.Telemetry.Enabled {
		dwellWorker = geofenceworker.NewDwellWorker(database, sqlUoW,
			geofenceapp.NewConfigReader(database), eventBus, logger)
		dwellWorker.WithTripTransitions(reachPickup, startTransit)
	}

	// ── Fuel Anomaly Engine (Spec 03 §1.2) ───────────────────────────
	// Single-instance, in-memory per-vehicle state replayed on startup
	// (package internal/fuel godoc). Runs only when telemetry is enabled —
	// the engine is a consumer of telemetry_snapshots.
	var fuelEngine *fuel.FuelEngine
	if cfg.Telemetry.Enabled {
		fuelEngine = fuel.NewEngine(database, sqlUoW, fuel.NewConfigReader(database), logger)
		// Per-tenant self-gating inside Tick (one org off stops only its
		// vehicles — the old featureTick("fuel_audit") checked the bootstrap
		// org and gated everyone).
		fuelEngine.WithFeatureGate(func(tenantID string) bool {
			return app.Features.Enabled(context.Background(), tenantID, "fuel_audit")
		})
	}

	// ── Safety Event Engine (Spec 03 §4.1 producers, roadmap M2) ─────
	// Consumes telemetry_snapshots like the fuel engine; emits the five
	// missing scorecard feeds (speeding/harsh_braking/harsh_accel/idling/
	// night_driving) into driver_behaviour_events + SAFETY alerts.
	var safetyEngine *safety.Engine
	if cfg.Telemetry.Enabled {
		safetyEngine = safety.NewEngine(database, sqlUoW, fuel.NewConfigReader(database), logger)
		// Per-tenant self-gating inside Tick (same reason as fuel/dwell).
		safetyEngine.WithFeatureGate(func(tenantID string) bool {
			return app.Features.Enabled(context.Background(), tenantID, "scorecard")
		})
	}

	// ── RAG (codebase search) ────────────────────────────────────────────
	// Created before the protected group below so its routes mount behind RequireAPIAuth.
	var ragHandler *rag.Handler
	if cfg.RAG.Enabled {
		ragStore, err := rag.NewVectorStore(cfg.RAG.VectorDBPath)
		if err != nil {
			logger.Warn("RAG vector store init failed, RAG disabled", "error", err)
		} else {
			var embedder rag.Embedder
			if cfg.RAG.EmbeddingAPIKey != "" {
				embedder = rag.NewOpenAIEmbedder(cfg.RAG.EmbeddingAPIKey, cfg.RAG.EmbeddingBaseURL, cfg.RAG.EmbeddingModel)
			} else {
				embedder = rag.NewHashEmbedder(384)
				logger.Warn("RAG: no embedding API key configured, using hash-based embeddings (lower quality)")
			}
			ragSvc := rag.NewService(embedder, ragStore, cfg.RAG.ChunkSize, cfg.RAG.ChunkOverlap, cfg.UploadDir)
			ragHandler = rag.NewHandler(ragSvc).WithAllowedDirs(cfg.RAG.IndexDirs).
				WithPermissionGuards(
					middleware.RequirePermission(authSvc, "rag", "read"),
					middleware.RequirePermission(authSvc, "rag", "write"),
				)

			// Auto-index on startup if dirs configured
			if len(cfg.RAG.IndexDirs) > 0 {
				go func() {
					for _, dir := range cfg.RAG.IndexDirs {
						if count, err := ragSvc.IndexDirectory(context.Background(), dir); err != nil {
							logger.Error("RAG auto-index failed", "dir", dir, "error", err)
						} else {
							logger.Info("RAG auto-indexed", "dir", dir, "chunks", count)
						}
					}
				}()
			}

			logger.Info("RAG enabled", "dirs", cfg.RAG.IndexDirs, "vector_db", cfg.RAG.VectorDBPath)
		}
	}

	// Public: token endpoint (no auth required) — rate-limited against brute force
	authAPIHandler.Register(r.With(middleware.RateLimitDistributed(appCache, 10)))

	// Public: mobile/API password reset (JSON, anti-enumeration generic response) — rate-limited
	r.With(middleware.RateLimitDistributed(appCache, 10)).Post("/api/v1/auth/forgot-password", app.Auth.ForgotPasswordAPI)
	r.With(middleware.RateLimitDistributed(appCache, 10)).Post("/api/v1/auth/reset-password", app.Auth.ResetPasswordAPI)

	// Public: SMS OTP phone verification (Phase 4) — rate-limited against
	// free-tier SMS credits abuse (30s throttle also enforced in OTPStore.
	r.With(middleware.RateLimitDistributed(appCache, 5)).Post("/api/v1/auth/otp/send", app.OTP.SendOTP)
	r.With(middleware.RateLimitDistributed(appCache, 15)).Post("/api/v1/auth/otp/verify", app.OTP.VerifyOTP)

	// Public: DPDP transparency disclosures (retention schedule & sub-processors)
	r.Get("/api/v1/privacy/retention-schedule", dsarAPI.RetentionScheduleAPI)
	r.Get("/api/v1/privacy/sub-processors", dsarAPI.SubProcessorsAPI)

	// ── AI Agent (operations assistant) — built after RAG below ─────────
	var agentAPI *agent.Handler
	var approvalSvc *agent.ApprovalService

	// Public: Razorpay webhook — signature-verified, rate-limited against flood attacks
	r.With(middleware.RateLimitDistributed(appCache, 30)).Post("/api/v1/payments/razorpay-webhook", paymentAPIHandler.RazorpayWebhook)
	// Public: payout provider callbacks (payout.processed/failed/reversed and
	// fund_account.validation.*) — signature-verified inside the service, and
	// deliberately outside RequireAPIAuth because providers cannot authenticate.
	r.With(middleware.RateLimitDistributed(appCache, 30)).Post("/api/v1/webhooks/payouts/razorpay", settlementAPIHandler.RazorpayPayoutWebhook)
	// Public: voice provider callback for AI dispatch calls. Authenticated by
	// the X-Twilio-Signature HMAC inside the handler (fail-closed when the
	// provider has no auth token); providers cannot hold a session token.
	r.With(middleware.RateLimitDistributed(appCache, 30)).Post("/api/v1/call-jobs/webhook/twilio", app.CallJobs.TwilioWebhook)

	// Public: inbound email order intake. A mail provider posts raw email JSON
	// (from/subject/body/attachments) here; the handler verifies the shared
	// X-Intake-Token and scopes the row by X-Tenant-ID. No IMAP dependency.
	r.With(middleware.RateLimitDistributed(appCache, 30)).Post("/api/v1/webhooks/order-intake/email", app.OrderIntake.EmailWebhook)

	// Public: Razorpay SUBSCRIPTION webhook — activates plan upgrades,
	// downgrades on cancel/expiry, and PAST_DUE on payment failure. Dead
	// route before P4: paid events never reached the entitlement service.
	// Linkage: admin records provider_subscription_id via /tenants/{id}/plan.
	subscriptionWebhook := entitlementAPI.NewWebhookHandler(subscriptionSvc, cfg.RazorpayWebhook)
	r.With(middleware.RateLimitDistributed(appCache, 30)).Post("/api/v1/billing/webhooks/razorpay", subscriptionWebhook.ServeHTTP)
	// Public: device GPS ingestion (own hardware + mobile app) — authenticated via
	// X-Device-Token header (HMAC-SHA256), not session/Bearer token.
	if cfg.Telemetry.Enabled {
		httpHandler.RegisterRoutes(r.With(middleware.RateLimitDistributed(appCache, 30)))
	}

	// SSE hub (single-process, in-memory fan-out, Spec 04 §1.2)
	sseHub := realtime.NewHub(cfg.LiveMap.SSEKeepaliveSec, logger)
	realtime.AttachToBus(eventBus, sseHub)

	// ETA service (pure read path, Spec 04 §5, 3D) + history recorder (Spec 18 Wave A bridge)
	etaService := eta.NewEtaService(database, cfg.LiveMap.EtaStaleMin, cfg.LiveMap.EtaWindowMin, cfg.LiveMap.EtaGuardMaxRegressMin, idGen, realClock)
	if app.Share != nil {
		app.Share.EtaService = etaService
	}
	// Bridge: TripCompleted → eta_history segments (must be before Wave B backhaul)
	etaService.SubscribeTripEvents(eventBus, logger)

	// Owner Command Center handlers (Spec 22) — shared by the protected API
	// group (money strip) and web routes (console page).
	consoleHandlers := handlers.NewConsoleHandlers(app, app.AlertsRepo, services.PNL, database, etaService, appCache).
		WithEwayBillAdapter(ewbClient, cfg.EWayBill.ExtendEnabled)
	controlTowerSvc := controlTowerApp.NewService(database, etaService, time.Duration(cfg.LiveMap.TelemetryStaleMin)*time.Minute)
	controlTowerAPIHandler := controlTowerAPIHandlers.NewHandler(controlTowerSvc, authSvc)
	app.ControlTower = handlers.NewControlTowerHandlers(app, controlTowerSvc)

	// Branch approval workflows (maker-checker). SLA breaches feed the same
	// alert pipeline as every other operational alert.
	workflowSvc := workflowApp.NewService(database,
		workflowApp.WithAlertEmitter(workflowApp.NewPipelineAlertEmitter(alertEngine)))
	workflowHandlers := handlers.NewWorkflowHandlers(app, workflowSvc)
	// Gear-usage insights, gearbox profile admin and coaching (00220). Built
	// here instead of on App to keep handlers/app.go at its line ratchet.
	gearHandlers := &handlers.GearHandlers{App: app}
	// Coaching module delivery (00197-00200): assignments, hashed-token
	// WhatsApp/SMS invitations and the public landing page.
	coachingHandlers := handlers.NewCoachingHandlers(app)
	// SIM-based tracking (00216): registry UI, carrier ingest and the
	// low-accuracy map fallback.
	simHandlers := handlers.NewSimTrackingHandlers(app, database)

	// Dimension P&L rollups + AI report drafts. The LLM completer is attached
	// later, once the agent client exists; without it reports fail closed to
	// the deterministic numbers with an explicit unavailable flag.
	pnlRollups := pnl.NewRollupService(database)
	pnlAIReports := pnl.NewAIService(database, pnlRollups)

	// Protected: Telemetry, and all /api/v1/* routes require a valid session or Bearer token
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireAPIAuth(authStore, apiSecret, tenantResolver))
		r.Use(middleware.RateLimitTenantDistributed(appCache, 0)) // noisy-neighbor cap per tenant/min
		r.With(featureGate("telemetry")).Group(func(r chi.Router) {
			telemetry.RegisterTelemetryRoutes(r, ingestor, database, time.Duration(cfg.LiveMap.TelemetryStaleMin)*time.Minute, time.Duration(cfg.LiveMap.TelemetryStaleMinMobile)*time.Minute, etaService)
			telemetry.RegisterGeocodeRoute(r, cfg.LiveMap.NominatimURL)
			simHandlers.RegisterAPIRoutes(r)
		})
		// Device-reported FOTA progress: bearer auth only (TenantResolver
		// scopes every read/write), no permission gate.
		r.Route("/api/v1/fota", app.FOTA.RegisterAPIRoutes)
		r.Route("/api/v1/voice-alerts", app.VoiceAlerts.RegisterAPIRoutes)
		r.Route("/api/v1/ptt", app.PTT.RegisterAPIRoutes)
		r.Get("/api/v1/telemetry/stream", realtime.StreamHandler(sseHub, cfg.LiveMap.SSEEnabled))
		// Tracking insights + map assignment: auto-geofence review, unknown-POI
		// dwell report and driver assignment (reuses geofences/vehicles guards).
		app.Tracking.RegisterAPIRoutes(r)
		r.With(featureGate("pnl")).Group(func(r chi.Router) {
			pnl.RegisterRoutes(r, pnl.NewService(database), authSvc)
			pnl.RegisterRollupAIRoutes(r, pnlRollups, pnlAIReports, authSvc)
			if app.PNL != nil {
				app.PNL.RegisterRoutes(r)
			}
		})
		if app.OpsAlerts != nil {
			app.OpsAlerts.RegisterRoutes(r)
		}
		// Durable mobile outbox batch — handler + spec existed but the route
		// was never mounted. Bearer-auth only (no per-route permission gate).
		handlers.NewOutboxBatchHandler(database).Register(r)
		if app.ABExperiments != nil {
			r.With(featureGate("experiments")).Group(app.ABExperiments.RegisterRoutes)
		}
		if app.Founder != nil {
			r.With(featureGate("founder")).Group(app.Founder.RegisterRoutes)
		}
		// Ops error reports API (Spec 16 §4) — errors:read / errors:update
		// permissions seeded by migration 00083.
		r.With(middleware.ResourcePermission(authSvc, "errors", "read")).Get("/api/v1/errors", app.OpsErrors.APIList)
		r.With(middleware.ResourcePermission(authSvc, "errors", "read")).Get("/api/v1/errors/{fingerprint}", app.OpsErrors.APIGetError)
		r.With(middleware.ResourcePermission(authSvc, "errors", "read")).Get("/api/v1/errors/incidents", app.OpsErrors.APIListIncidents)
		r.With(middleware.ResourcePermission(authSvc, "errors", "update")).Post("/api/v1/errors/incidents/{incidentID}/resolve", app.OpsErrors.APIResolveIncident)
		// Consumer grievance triage (E-Commerce Amendment 2026) — users:manage
		// admin gate, like plans price updates. First touch stamps acknowledged_at.
		r.With(middleware.RequirePermission(authSvc, "users", "manage")).Get("/api/v1/support/tickets", app.Contact.ListTickets)
		r.With(middleware.RequirePermission(authSvc, "users", "manage")).Post("/api/v1/support/tickets/{ticket}/status", app.Contact.UpdateStatus)
		// Client-side error capture (breadcrumbs + window.onerror reports).
		r.Post("/api/v1/errors/client", app.OpsErrors.APIClientReport)
		bookingAPIHandler.Register(r)
		// Multi-source order intake JSON API (API/CSV ingest, inbox, convert).
		app.OrderIntake.RegisterAPIRoutes(r)
		tripAPIHandler.Register(r)
		vehicleAPIHandler.Register(r)
		assetOpsAPIHandler.Register(r)
		invoiceAPIHandler.Register(r)
		paymentAPIHandler.Register(r)
		integrationHandler.Register(r)
		geofenceAPIHandler.Register(r)
		driverLifecycleAPIHandler.RegisterRoutes(r)
		// Driver "SHARE LIVE" (mobile DispatchScreen). The web mount at
		// /trips/{id}/share sits behind shares:create, which the driver role
		// deliberately does not hold — this one is self-scoped: ShareMyTrip
		// mints only for the trip the caller is assigned to.
		r.With(middleware.RequirePermission(authSvc, "driver", "write-self")).
			Post("/api/v1/drivers/me/trips/{id}/share", app.Share.ShareMyTrip)
		// Per-driver MQTT broker credentials (docs/13 §5.2). The hardened
		// broker refuses anonymous clients, so a phone needs a credential whose
		// ACL entry only unlocks its own GPS topic. Self-scoped like ShareMyTrip:
		// the credential is always the caller's own.
		r.With(middleware.RequirePermission(authSvc, "driver", "write-self")).
			Get("/api/v1/telemetry/mqtt-credentials", app.MQTTCredentials.Get)
		r.With(middleware.RequirePermission(authSvc, "driver", "write-self")).
			Post("/api/v1/telemetry/mqtt-credentials/rotate", app.MQTTCredentials.Rotate)
		customerAPIHandler.RegisterRoutes(r)
		settlementAPIHandler.RegisterRoutes(r, authSvc)
		app.Payroll.RegisterAPIRoutes(r)
		controlTowerAPIHandler.Register(r)
		// Commercial plan catalog (C3 live pricing): list for any authed
		// caller, price updates admin-gated (users:manage, like email pool).
		plansAPIHandler := entitlementAPI.NewPlansHandler(subscriptionSvc)
		r.Get("/api/v1/plans", plansAPIHandler.ListPlans)
		r.With(middleware.RequirePermission(authSvc, "users", "manage")).Put("/api/v1/plans/{id}", plansAPIHandler.UpdatePlanPrice)
		// Work orders (job cards) JSON API — tenant-scoped, maintenance RBAC.
		app.Maintenance.RegisterAPIRoutes(r)
		// Maintenance plans (IP41 SOP parity) JSON API — tenant-scoped, maintenance RBAC.
		app.Maintenance.RegisterPlanAPIRoutes(r)
		// Paperless inspections JSON API (00219) — tenant-scoped, vehicles/maintenance RBAC.
		app.Inspections.RegisterAPIRoutes(r)
		// Fuel issues (TMS_SOP p.9 parity) JSON API — tenant-scoped, fuel RBAC.
		app.FuelAudit.RegisterFuelIssueAPIRoutes(r)
		// ZMOTM_MR fleet & operational reports JSON API — tenant-scoped, reports RBAC.
		app.Reports.RegisterAPIRoutes(r)
		// Real-time balance sheet JSON API — accounting RBAC.
		r.Route("/api/v1/books", booksHandlers.APIRoutes)
		// Facilities master (ZFID TMS_SOP pp.1-2 parity) JSON API — tenant-scoped, facilities RBAC.
		app.Facilities.RegisterAPIRoutes(r)
		// Branch approval workflows JSON API — definitions (settings RBAC),
		// inbox/decisions (documents RBAC).
		workflowHandlers.RegisterAPIRoutes(r)
		// Yard management (gate visits, slots, weighbridge) JSON API — facilities RBAC.
		app.Yard.RegisterAPIRoutes(r)
		// Backhaul matching engine (B7) JSON API — tenant-scoped, trips RBAC.
		app.Backhaul.RegisterAPIRoutes(r)
		// STO portal and load board syndication (B8) JSON API — tenant-scoped, STO/loadboard RBAC.
		app.STO.RegisterAPIRoutes(r)
		// Transport document chain JSON API (LR, hire slip, challan, arrival) — documents RBAC.
		app.LRDocs.RegisterAPIRoutes(r)
		// Fuel cards and accounting reconciliation (B10) JSON API — tenant-scoped, fuel RBAC.
		app.FuelCards.RegisterAPIRoutes(r)
		// ESG carbon snapshots and BRSR reporting (B11) JSON API — tenant-scoped, esg RBAC.
		app.ESG.RegisterAPIRoutes(r)
		// Tyre management and CPKM lifecycle (P3 3.1) JSON API — tenant-scoped, tyres RBAC.
		app.Tyres.RegisterAPIRoutes(r)
		// Parts and spares inventory (P3 3.2) JSON API — tenant-scoped, inventory RBAC.
		app.Inventory.RegisterAPIRoutes(r)
		// Freight audit and overbilling deductions (P3 3.3) JSON API — tenant-scoped, freight_audit RBAC.
		app.FreightAudit.RegisterAPIRoutes(r)
		// 3PL client hierarchy JSON API — tenant-scoped, reuses customers RBAC.
		r.Route("/api/v1/clients", handlers.NewClientHandlers(app).Routes)
		// Freight document verification (00238) JSON API — tenant-scoped, documents RBAC.
		app.DocVerify.RegisterAPIRoutes(r)
		// Master import desk JSON API — tenant-scoped, reuses master RBAC.
		app.MasterImport.RegisterAPIRoutes(r)
		// Report builder and scheduled delivery (P3 3.4) JSON API — tenant-scoped, reports RBAC.
		app.ReportBuilder.RegisterAPIRoutes(r)
		// RFQ lane bidding and counter-offer negotiation (P3 3.5) JSON API — tenant-scoped, rfq RBAC.
		app.RFQ.RegisterAPIRoutes(r)
		// EV telematics, battery management, and charging sessions (P3 3.10) JSON API — tenant-scoped, ev RBAC.
		app.EV.RegisterAPIRoutes(r)
		// Cold chain telematics, multi-zone probes, and excursion audits (P3 3.11) JSON API — tenant-scoped, coldchain RBAC.
		app.ColdChain.RegisterAPIRoutes(r)
		// Video telematics, AI Dashcam DMS/ADAS, live stream session brokering, and safety coaching (P3 3.12) JSON API — tenant-scoped, video RBAC.
		app.Video.RegisterAPIRoutes(r)
		// Gear-usage insights, gearbox profiles and driver coaching (00220) JSON API — tenant-scoped, reuses scorecard/vehicles RBAC.
		gearHandlers.RegisterAPIRoutes(r)
		// Coaching delivery (00200) JSON API — tenant-scoped, reuses drivers RBAC.
		coachingHandlers.RegisterAPIRoutes(r)
		// Weekly coaching reports (00198) JSON API — tenant-scoped, reuses scorecard RBAC.
		app.CoachingReports.RegisterAPIRoutes(r)
		// Hours of service board, duty records and violations JSON API —
		// tenant-scoped, reuses drivers RBAC.
		app.HOS.RegisterAPIRoutes(r)
		// Spec 18 Wave A — route optimization API (tenant-scoped, permission-gated)
		r.With(middleware.ResourcePermission(authSvc, "routes", "create")).Post("/api/v1/routes/optimize", app.Routes.Optimize)
		r.With(middleware.ResourcePermission(authSvc, "routes", "read")).Get("/api/v1/routes/optimize/jobs", app.Routes.OptimizeJobs)
		r.With(middleware.ResourcePermission(authSvc, "routes", "read")).Get("/api/v1/routes/optimize/jobs/{jobID}", app.Routes.OptimizeJobStatus)
		// Dispatch planner API (Spec D2 §4) — tenant-scoped, permission-gated
		dispatchAPI := &dispatchweb.DispatchHandlers{
			App: app, Planner: dispatchapp.NewPlannerService(database, nil), Tuner: dispatchapp.NewTunerService(database),
		}
		r.Route("/api/v1/dispatch", dispatchAPI.Routes)
		r.Get("/api/v1/hsn-sac/search", app.Invoices.SearchHSNSAC)
		r.Get("/api/v1/drivers/me", app.Drivers.GetMe)
		r.Put("/api/v1/drivers/me", app.Drivers.UpdateMe)
		r.Post("/api/v1/drivers/me", app.Drivers.UpdateMe)
		r.Post("/api/v1/drivers/me/status", app.Drivers.UpdateMyStatus)
		r.Get("/api/v1/drivers/me/issues", app.Drivers.ListMyIssues)
		r.Post("/api/v1/drivers/me/issues", app.Drivers.ReportIssue)
		r.Post("/api/v1/trips/{id}/deliver-pod", app.Kharcha.DeliverWithPOD)
		// E-Way Bill for the driver's own trip (mobile EWB surface). The web
		// /trips/{id}/ewaybill page needs ewaybill:read, which drivers do not
		// hold; this mount uses trips:read and self-scopes inside the handler.
		r.With(middleware.ResourcePermission(authSvc, "trips", "read")).
			Get("/api/v1/trips/{id}/ewaybill", app.EWayBill.GetForTripDriver)
		r.With(middleware.ResourcePermission(authSvc, "trips", "update")).Post("/api/v1/driver/trips/{id}/stops/{stopId}/pod", app.Trips.SubmitStopPOD)
		r.With(middleware.ResourcePermission(authSvc, "trips", "update")).Post("/api/v1/trips/{id}/stops/{stopId}/pod", app.Trips.SubmitStopPOD)
		// Multistop reach/complete over the Bearer API: the mobile app posts
		// here (offline queue + POD screen). The /trips/... twins are
		// session-cookie web routes — Bearer calls there 303 to /login,
		// which fetch follows into a false-success 200 (POD silently lost).
		r.With(middleware.ResourcePermission(authSvc, "trips", "update")).Post("/api/v1/trips/{id}/stops/{stopId}/reach", app.Trips.ReachStop)
		r.With(middleware.ResourcePermission(authSvc, "trips", "update")).Post("/api/v1/trips/{id}/stops/{stopId}/complete", app.Trips.CompleteStop)
		r.Post("/api/v1/sos", app.SOS.TriggerSOS)
		r.Post("/api/sos", app.SOS.TriggerSOS)
		// Driver expense claims from mobile (Spec 13) — same trips:update
		// gate as the web /kharcha/create form.
		r.With(middleware.ResourcePermission(authSvc, "trips", "update")).Post("/api/v1/kharcha/expense", app.Kharcha.CreateExpenseAPI)
		// Manager/Owner Mobile App (P3.7) endpoints
		r.With(middleware.ResourcePermission(authSvc, "trips", "read")).Get("/api/v1/manager/dashboard", app.Dashboard.SummaryAPI)
		r.With(middleware.ResourcePermission(authSvc, "kharcha", "read")).Get("/api/v1/kharcha/pending", app.Kharcha.PendingAPI)
		r.With(middleware.ResourcePermission(authSvc, "kharcha", "approve")).Post("/api/v1/kharcha/{id}/approve", app.Kharcha.ApproveAPI)
		r.With(middleware.ResourcePermission(authSvc, "kharcha", "approve")).Post("/api/v1/kharcha/{id}/reject", app.Kharcha.RejectAPI)
		r.Get("/api/v1/users/me/preferences", app.Users.GetMyPreferences)
		r.Patch("/api/v1/users/me/preferences", app.Users.UpdateMyPreferences)
		r.Post("/api/v1/users/me/preferences", app.Users.UpdateMyPreferences)
		// DPDP consent ledger (00153): self-service only, session identity is
		// the scope — no extra permission.
		r.Get("/api/v1/consent", app.Auth.ConsentStatusAPI)
		r.Post("/api/v1/consent/grant", app.Auth.GrantConsentAPI)
		r.Post("/api/v1/consent/withdraw", app.Auth.WithdrawConsentAPI)
		// DPDP Act 2023 §11–15 Data Principal Rights (DSAR export & erasure, request ledger)
		r.Post("/api/v1/privacy/dsar/export", dsarAPI.ExportDSARAPI)
		r.Post("/api/v1/privacy/dsar/erase", dsarAPI.EraseDSARAPI)
		// DPDP breach-notice ledger (00154) + access re-certification (00155):
		// vertical slice (internal/privacy), org/platform admins only.
		privacyAPI := privacyAPIHandlers.NewPrivacyHandlers(privacySvc)
		privacyGuard := middleware.RequirePermission(authSvc, "privacy", "manage")
		r.With(privacyGuard).Get("/api/v1/privacy/breaches", privacyAPI.ListBreachesAPI)
		r.With(privacyGuard).Post("/api/v1/privacy/breaches", privacyAPI.ReportBreachAPI)
		r.With(privacyGuard).Get("/api/v1/privacy/breaches/{id}", privacyAPI.GetBreachAPI)
		r.With(privacyGuard).Post("/api/v1/privacy/breaches/{id}/notify", privacyAPI.NotifyBreachAPI)
		r.With(privacyGuard).Post("/api/v1/privacy/breaches/{id}/detail", privacyAPI.DetailBreachAPI)
		r.With(privacyGuard).Post("/api/v1/privacy/breaches/{id}/close", privacyAPI.CloseBreachAPI)
		r.With(privacyGuard).Get("/api/v1/privacy/dsar/requests", dsarAPI.ListDSARRequestsAPI)
		// Access re-certification ledger (00155): same governance surface.
		accessAPI := privacyAPIHandlers.NewAccessReviewHandlers(recertSvc)
		r.With(privacyGuard).Get("/api/v1/access-reviews/due", accessAPI.ListDueReviewsAPI)
		r.With(privacyGuard).Post("/api/v1/access-reviews/open", accessAPI.OpenReviewAPI)
		r.With(privacyGuard).Get("/api/v1/access-reviews/{id}", accessAPI.GetReviewAPI)
		r.With(privacyGuard).Post("/api/v1/access-reviews/{id}/certify", accessAPI.CertifyReviewAPI)
		r.With(privacyGuard).Post("/api/v1/access-reviews/{id}/revoke", accessAPI.RevokeReviewAPI)
		if ragHandler != nil {
			r.With(featureGate("rag")).Group(ragHandler.RegisterRoutes)
		}
		// Spec 22 S1 — ranked alert inbox API (flag: ALERT_INBOX_ENABLED).
		alertInbox := handlers.NewAlertInboxHandlers(app.AlertsRepo)
		r.With(featureGate("alert_inbox")).Group(func(r chi.Router) {
			r.With(middleware.RequirePermission(authSvc, "alerts", "read")).Get("/api/alerts/inbox", alertInbox.List)
			r.With(middleware.RequirePermission(authSvc, "alerts", "write")).Post("/api/alerts/{id}/ack", alertInbox.Ack)
			r.With(middleware.RequirePermission(authSvc, "alerts", "write")).Post("/api/alerts/{id}/snooze", alertInbox.Snooze)
			r.With(middleware.RequirePermission(authSvc, "alerts", "write")).Post("/api/alerts/snooze-all", alertInbox.SnoozeAll)
		})
		// Spec 22 S2 — money strip API (flag: COMMAND_CENTER_ENABLED).
		// Spec 22 S2 — console money strip (flag: COMMAND_CENTER_ENABLED).
		// dashboard:read is self-heal seeded at startup (no migration in S2).
		r.With(featureGate("command_center"),
			middleware.RequirePermission(authSvc, "dashboard", "read")).
			Get("/api/dashboard/money-strip", consoleHandlers.MoneyStrip)
		// Spec 22 S3 — fleet strip + per-vehicle context panel.
		r.With(featureGate("command_center")).Group(func(r chi.Router) {
			r.With(middleware.RequirePermission(authSvc, "vehicles", "read")).Get("/api/fleet", consoleHandlers.Fleet)
			r.With(middleware.RequirePermission(authSvc, "vehicles", "read")).Get("/api/fleet/{vehicleId}/context", consoleHandlers.VehicleContext)
		})
		// Spec 22 S4 — one-tap EWB extend from the console context panel.
		r.With(middleware.RequirePermission(authSvc, "ewaybill", "write")).
			Post("/api/ewaybill/{id}/extend", consoleHandlers.ExtendEwayBill)
		// Spec 22 S6 — universal search API (result-scoped by permission,
		// tenant-scoped from context).
		r.Get("/api/search", app.SearchAPI)
		// Spec 22 S7 — driver Paisa tab (flag: DRIVER_MONEY_ENABLED).
		driverBalanceSvc := service.NewDriverBalanceService(database, appCache)
		driverMoney := handlers.NewDriverMoneyHandlers(app, database, driverBalanceSvc)
		r.With(featureGate("driver_money")).Group(func(r chi.Router) {
			r.Get("/api/driver/balance", driverMoney.Balance)
			r.Get("/api/driver/settlements", driverMoney.Settlements)
			r.Get("/api/driver/advances", driverMoney.ListAdvances)
			r.Post("/api/driver/advances", driverMoney.RequestAdvance)
			r.With(middleware.RequirePermission(authSvc, "kharcha", "approve")).
				Post("/api/driver/advances/{id}/decision", driverMoney.DecideAdvance)
		})
		// Spec 22 S8 — kharcha verification: async verifier off the bus +
		// on-demand OCR + flagged queue API.
		kharchaVerifier := service.NewKharchaVerifyService(database, logger, ocrClient)
		kharchaVerifier.SubscribeExpenseCreated(eventBus)
		kharchaVerifyHandlers := handlers.NewKharchaVerifyHandlers(app, kharchaVerifier)
		r.With(middleware.RequirePermission(authSvc, "trips", "update")).
			Post("/api/expenses/{id}/ocr", kharchaVerifyHandlers.OCRExtract)
		r.With(middleware.RequirePermission(authSvc, "kharcha", "approve")).
			Get("/api/expenses/flagged", kharchaVerifyHandlers.FlaggedQueue)

		// JSON APIs split out of the web RequireAuth redirect group so Bearer
		// token clients work and unauthenticated calls get 401 JSON, not 303 /login.
		if app.Accounting != nil {
			r.With(featureGate("accounting_sync")).Group(app.Accounting.Mount)
		}
		if app.SAP != nil {
			r.With(featureGate("accounting_sync")).Group(app.SAP.MountAPI)
		}
		if app.Settlements != nil {
			app.Settlements.MountAPI(r)
		}
		if app.Documents != nil {
			app.Documents.Mount(r)
		}
		if app.FilesAPI != nil {
			app.FilesAPI.Mount(r)
		}
		if app.Compliance != nil {
			app.Compliance.MountAPI(r)
		}

		// ── Dynamic Email Provider Pool (zero-cost relay optimization) ──
		// Brevo 9k + Resend 3k with quota-aware failover; admin can switch
		// primary or disable/enable providers at runtime without restart.
		if emailPool != nil {
			emailPoolHandler := handlers.NewEmailPoolHandler(app, emailPool)
			r.Get("/api/admin/email/providers", emailPoolHandler.ListProviders)
			r.Get("/api/admin/email/usage", emailPoolHandler.GetUsage)
			r.Get("/api/admin/email/providers/{name}", emailPoolHandler.GetProvider)
			// Mutations require admin/owner — reuse users:manage gate
			r.With(middleware.RequirePermission(authSvc, "users", "manage")).Put("/api/admin/email/providers/{name}", emailPoolHandler.UpdateProvider)
			r.With(middleware.RequirePermission(authSvc, "users", "manage")).Post("/api/admin/email/providers/{name}/switch-primary", emailPoolHandler.SwitchPrimary)
			r.With(middleware.RequirePermission(authSvc, "users", "manage")).Post("/api/admin/email/providers/{name}/reset-usage", emailPoolHandler.ResetUsage)
		}
	})

	// Deprecated v2 alias routes (rewrite to v1) plus /api/v2/health.
	// Aliased routes require the same API auth as v1; the public health check
	// is mounted separately so probes stay unauthenticated.
	apiversion.MountV2WithStacks(r,
		middleware.RequireAPIAuth(authStore, apiSecret, tenantResolver),
		// v1 applies this per-tenant noisy-neighbor cap; the alias must
		// inherit it or tenants bypass it by calling /api/v2 (audit M1).
		[]func(http.Handler) http.Handler{middleware.RateLimitTenantDistributed(appCache, 0)},
		http.HandlerFunc(healthChecker.HealthHandler),
		bookingAPIHandler, tripAPIHandler, invoiceAPIHandler, paymentAPIHandler)

	// ── AI Agent: multi-agent orchestrator + RL learning + approvals ────
	if cfg.Agent.Enabled {
		client := agent.NewClient(cfg.Agent.APIKey, cfg.Agent.BaseURL, cfg.Agent.Model)
		// P&L report narration reuses the same model client. A missing key
		// makes Complete fail, which the report service records as
		// ai_available=false instead of inventing text.
		pnlAIReports.SetCompleter(pnl.CompleterFunc(func(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
			msg, err := client.Complete(ctx, []agent.Message{
				{Role: "system", Content: systemPrompt},
				{Role: "user", Content: userPrompt},
			}, nil)
			if err != nil {
				return "", err
			}
			return msg.Content, nil
		}), client.Model())
		if cfg.Agent.APIKey == "" {
			// Keyless mode: routes fall back to keywords and chats return a
			// clear "not configured" answer — the assistant stays reachable.
			logger.Warn("AGENT_ENABLED=true but AGENT_API_KEY not set; running keyless (keyword routing only)")
		}

		var rlSvc *rl.Service
		var err error
		if cfg.Agent.RLEnabled {
			rlSvc, err = rl.New(cfg.Agent.RLDBPath)
			if err != nil {
				logger.Error("agent RL store init failed; if AGENT_REQUIRE_APPROVAL=true the approval gate will fail CLOSED (mutating tools disabled)", "error", err)
				rlSvc = nil
			} else {
				logger.Info("agent RL enabled", "db", cfg.Agent.RLDBPath)
			}
		}
		if cfg.Agent.RequireApproval && rlSvc == nil {
			logger.Error("AGENT_REQUIRE_APPROVAL=true but the approval gate could not be built (RL store unavailable); mutating tools are disabled — the agent is read-only")
		}

		toolEnv := &agent.ToolEnv{DB: services.DB(), Dispatch: dispatchapp.NewService(assignDriver, assignVehicle), EWayBill: services.EWayBill}
		if app.EPODExceptions != nil {
			toolEnv.EPOD = app.EPODExceptions.Service()
		}
		toolsByName := make(map[string]*agent.RegisteredTool)
		for _, t := range agent.RegisterTools(toolEnv) {
			toolsByName[t.Name] = t
		}

		if rlSvc != nil && cfg.Agent.RequireApproval {
			approvalSvc = agent.NewApprovalService(rlSvc, toolEnv).WithPermissionChecker(authSvc)
			for _, name := range agent.MutatingTools() {
				if t, ok := toolsByName[name]; ok {
					approvalSvc.Gate(name, t.Handler)
				}
			}
			app.AgentAdmin = handlers.NewAgentAdminHandlers(app, approvalSvc)
			logger.Info("agent approval gate enabled", "tools", len(agent.MutatingTools()))
		}

		// ePOD AI assist: summarize + queue proposals only. Without an API key
		// or the approval gate it stays nil and the endpoints fail closed; the
		// AI never gets a path to resolve an exception itself.
		if approvalSvc != nil && app.EPODExceptions != nil && cfg.Agent.APIKey != "" {
			app.EPODExceptions.SetAssist(epod.NewAssist(
				epod.SummarizerFunc(func(ctx context.Context, prompt string) (string, error) {
					msg, err := client.Complete(ctx, []agent.Message{{Role: "user", Content: prompt}}, nil)
					if err != nil {
						return "", err
					}
					return msg.Content, nil
				}),
				epod.ProposalGateFunc(func(ctx context.Context, p epod.Proposal) (string, error) {
					return approvalSvc.SubmitProposal(ctx, p.ToolName, p.Summary, p.ArgsJSON,
						p.PermissionScope, p.PermissionAction)
				}),
			))
		}

		orch := agent.NewOrchestrator(client, toolEnv, rlSvc, cfg.Agent.MaxTurns)
		for _, sub := range agent.BuildAgentSet(toolsByName, approvalSvc, agent.AgentSetOptions{
			RequireApproval: cfg.Agent.RequireApproval,
			RagService:      ragHandler.Service(),
		}) {
			orch.AddAgent(sub)
		}
		// Seed-dev fleet (product/backend/frontend/qa): guidance-only agents,
		// same router + RL + approval infra, zero new mutation surface.
		for _, sub := range agent.BuildDevAgentSet(agent.AgentSetOptions{
			RagService: ragHandler.Service(),
		}) {
			orch.AddAgent(sub)
		}
		agentAPI = agent.NewHandler(orch, toolEnv)
		// Enforce per-user RBAC on the assistant's read tools (same
		// permissions as the REST API that serves the same data).
		agentAPI.WithPermissionChecker(authSvc)
		logger.Info("AI agent enabled", "model", cfg.Agent.Model, "sub_agents", len(orch.AgentNames()), "approval_required", cfg.Agent.RequireApproval)

		mcpServer := mcp.NewServer(mcp.ServerConfig{
			ToolEnv:         toolEnv,
			ApprovalService: approvalSvc,
			PermChecker:     authSvc,
			RequireApproval: cfg.Agent.RequireApproval,
		})
		logger.Info("hosted MCP server enabled", "tools", len(mcpServer.Tools()), "approval_required", cfg.Agent.RequireApproval)

		// API routes (bearer/session) — approval queue + chat + MCP
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireAPIAuth(authStore, apiSecret, tenantResolver))
			r.Use(middleware.RateLimitDistributed(appCache, 30)) // LLM cost control + flood guard
			r.Use(agentRequestTimeout(5 * time.Minute))
			agentAPI.RegisterAPIRoute(r)
			mcpServer.RegisterRoutes(r)
			if approvalSvc != nil {
				agent.NewApprovalHandler(approvalSvc).RegisterRoutes(r)
			}
		})
	}

	// ── Control Tower AI-assisted decisioning ───────────────────────────
	// Deterministic ranking always runs. The LLM only narrates and proposes;
	// every proposal is queued through the approval gate above, never executed
	// directly. Unconfigured pieces stay nil, so the page degrades to the
	// deterministic recommendation list.
	recommendationSvc := controlTowerApp.NewRecommendationService(database, controlTowerSvc).
		WithDispatch(dispatchapp.NewService(assignDriver, assignVehicle)).
		WithAlerts(app.AlertsRepo)
	if approvalSvc != nil {
		recommendationSvc.WithApproval(approvalSvc)
	}
	if cfg.Agent.APIKey != "" {
		llmClient := agent.NewClient(cfg.Agent.APIKey, cfg.Agent.BaseURL, cfg.Agent.Model)
		recommendationSvc.WithNarrator(controlTowerApp.NarratorFunc(func(nCtx context.Context, prompt string) (string, error) {
			msg, cErr := llmClient.Complete(nCtx, []agent.Message{{Role: "user", Content: prompt}}, nil)
			if cErr != nil {
				return "", cErr
			}
			return msg.Content, nil
		}), llmClient.Model())
	}
	app.ControlTower.WithRecommendations(recommendationSvc)
	controlTowerAPIHandler.WithRecommendations(recommendationSvc)

	// Static files with Cache-Control headers
	fileServer := http.FileServer(http.Dir(cfg.StaticDir))
	r.Handle("/static/*", http.StripPrefix("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		// Immutable assets: versioned queries, fonts, images, icons, tracking-island bundles, and binary media.
		if r.URL.Query().Get("v") != "" ||
			strings.HasPrefix(p, "fonts/") ||
			strings.HasPrefix(p, "img/") ||
			strings.HasPrefix(p, "icons/") ||
			strings.HasPrefix(p, "tracking-island/") ||
			strings.HasSuffix(p, ".woff2") ||
			strings.HasSuffix(p, ".woff") ||
			strings.HasSuffix(p, ".ttf") ||
			strings.HasSuffix(p, ".png") ||
			strings.HasSuffix(p, ".jpg") ||
			strings.HasSuffix(p, ".jpeg") ||
			strings.HasSuffix(p, ".svg") ||
			strings.HasSuffix(p, ".ico") ||
			strings.HasSuffix(p, ".webp") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=86400, stale-while-revalidate=604800")
		}
		fileServer.ServeHTTP(w, r)
	})))

	// Uploaded files (pod photos, signatures, company logos, documents) are
	// served through the tenant-scoped files ACL below; POD keeps its own
	// signed public mount.

	// POD assets (proof-of-delivery photos and consignee signatures) are the
	// one upload class served to ANAUTHENTICATED callers: the public e-POD
	// certificate page (PublicEPODCertificate -> epod_receipt.html) renders
	// them to a consignee who only knows the trip link.
	//
	// Audit 2026-09-16: this route previously had no auth at all, so a leaked
	// or shared URL (/uploads/pod/<uuid>.jpg) stayed readable forever with no
	// audit trail. It is now gated on a short-lived HMAC signature that the
	// application issues per viewer. Unsigned requests get 404, not the file.
	podSigner, err := podsign.New([]byte(cfg.CookieSecret), podsign.DefaultTTL)
	if err != nil {
		return fmt.Errorf("POD signing secret too short; refusing to start without valid secret: %w", err)
	}
	// NOTE: no StripPrefix on this mount. The handler serves the file itself
	// via filepath.Join(uploadDir, "pod", filename) and the signer validates
	// the FULL request path (/uploads/pod/<filename>). Stripping /uploads/
	// here would make r.URL.Path "pod/<file>", which the signer correctly
	// rejects as a multi-element path — breaking every signed request.
	r.Handle("/uploads/pod/*", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		filename, sigErr := podSigner.Verify(r.URL.Path, r.URL.RawQuery)
		if sigErr != nil {
			// Fail closed: never reveal whether a file exists.
			w.Header().Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "private, no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// Only the verified filename is ever served — the signer rejects any
		// path containing a separator or traversal sequence, so this cannot
		// escape the pod directory.
		http.ServeFile(w, r, filepath.Join(cfg.UploadDir, "pod", filename))
	}))
	r.With(middleware.RequireAuth(authStore, tenantResolver)).
		Handle("/uploads/*", handlers.TenantUploadsHandler(database, cfg.UploadDir))

	// All application routes
	r.Group(func(r chi.Router) {

		// Public routes
		r.Get("/", app.Marketing)
		app.MountPWARoutes(r)

		faviconHandler := func(w http.ResponseWriter, r *http.Request) {
			staticDir := "internal/static"
			if cfg != nil && cfg.StaticDir != "" {
				staticDir = cfg.StaticDir
			}
			w.Header().Set("Content-Type", "image/svg+xml")
			w.Header().Set("Cache-Control", "public, max-age=86400")
			http.ServeFile(w, r, filepath.Join(staticDir, "img", "favicon.svg"))
		}
		r.Get("/favicon.ico", faviconHandler)
		r.Head("/favicon.ico", faviconHandler)

		robotsHandler := func(w http.ResponseWriter, r *http.Request) {
			serveRobots(w)
		}
		r.Get("/robots.txt", robotsHandler)
		r.Head("/robots.txt", robotsHandler)

		sitemapHandler := func(w http.ResponseWriter, r *http.Request) {
			serveSitemap(w)
		}
		r.Get("/sitemap.xml", sitemapHandler)
		r.Head("/sitemap.xml", sitemapHandler)

		llmsHandler := func(w http.ResponseWriter, r *http.Request) {
			serveLLMs(w)
		}
		r.Get("/llms.txt", llmsHandler)
		r.Head("/llms.txt", llmsHandler)
		r.With(middleware.NoStore).Get("/login", app.Auth.LoginPage)
		r.With(middleware.RateLimitDistributed(appCache, 10)).Post("/login", app.Auth.Login)
		r.With(middleware.NoStore).Get("/register", app.Auth.RegisterPage)
		r.With(middleware.RateLimitDistributed(appCache, 10)).Post("/register", app.Auth.Register)

		// Google OAuth — public by design (AGENTS.md rule 5 exception, same
		// class as telemetry device ingest). Unconfigured → redirect /login.
		r.With(middleware.RateLimitDistributed(appCache, 20)).Get("/auth/google", googleAuth.Begin)
		r.With(middleware.RateLimitDistributed(appCache, 20)).Get("/auth/google/callback", googleAuth.Callback)
		r.Get("/forgot-password", app.Auth.ForgotPasswordPage)
		r.With(middleware.RateLimitDistributed(appCache, 10)).Post("/forgot-password", app.Auth.SubmitForgotPassword)
		r.Get("/reset-password", app.Auth.ResetPasswordPage)
		r.With(middleware.RateLimitDistributed(appCache, 10)).Post("/reset-password", app.Auth.SubmitResetPassword)
		// Vendor invite redemption: the single-use token is the credential,
		// so this sits with the other public auth flows, not behind RBAC.
		r.Get("/vendor-invite", app.VendorPortal.InviteAcceptPage)
		r.With(middleware.RateLimitDistributed(appCache, 10)).Post("/vendor-invite", app.VendorPortal.AcceptInvite)
		r.With(middleware.RateLimitDistributed(appCache, 10)).Get("/verify-email", app.Auth.VerifyEmailPage)
		r.Post("/logout", app.Auth.Logout)

		// Public Contact & Status Tracking
		r.Route("/contact-us", app.Contact.Routes)
		r.Get("/contact", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/contact-us", http.StatusMovedPermanently)
		})

		// Legal & Policy Pages
		r.Get("/privacy", app.Privacy)
		r.Get("/terms", app.Terms)
		r.Get("/refunds", app.Refunds)
		r.Get("/consumer-compliance", app.ConsumerCompliance)
		r.Get("/faq", app.FAQ)
		r.Get("/pricing", app.Pricing)
		r.Get("/status", app.Status)
		r.Get("/api/v1/health/status", app.StatusJSON)
		r.Get("/api/v1/status", app.StatusJSON)

		// Public feature explainer pages (login-free)
		r.Get("/features/{slug}", app.FeaturePage)
		r.Get("/features", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/", http.StatusSeeOther)
		})

		// Public live trip share links (Spec 04 §4, Spec 20 §1) — login-free
		r.Group(func(r chi.Router) {
			r.Use(middleware.ContentSecurityPolicy(cfg.LiveMap.CSPEnabled))
			r.Get("/share", app.Share.HandleShareIndex)
			r.With(middleware.RateLimitDistributed(appCache, 20)).Get("/share/{token}", app.Share.ViewShare)
			r.With(middleware.RateLimitDistributed(appCache, 10)).Post("/share/{token}/verify", app.Share.VerifyPIN)
			r.With(middleware.RateLimitDistributed(appCache, 30)).Get("/share/{token}/data", app.Share.ShareData)
			r.With(middleware.RateLimitDistributed(appCache, 30)).Get("/share/{token}/timeline", app.Share.ShareTimeline)
			r.With(middleware.RateLimitDistributed(appCache, 30)).Get("/api/v1/share/{token}/timeline", app.Share.ShareTimeline)
		})

		// Public Digital e-POD Certificate Viewer (login-free) — rate-limited:
		// trip IDs are UUIDs but each hit joins trip_stops + PII, so cap guessing.
		r.Group(func(r chi.Router) {
			r.Use(middleware.ContentSecurityPolicy(cfg.LiveMap.CSPEnabled))
			r.Use(middleware.RateLimitDistributed(appCache, 30))
			r.Get("/epod/{tripId}", app.Trips.PublicEPODCertificate)
			r.Get("/epod/{tripId}/stops/{stopId}", app.Trips.PublicEPODCertificate)
		})

		// Public coaching landing (login-free, no app install). The URL token
		// is the only credential: hashed at rest, multi-use until expiry.
		r.Group(func(r chi.Router) {
			r.Use(middleware.ContentSecurityPolicy(cfg.LiveMap.CSPEnabled))
			r.Use(middleware.RateLimitDistributed(appCache, 30))
			coachingHandlers.PublicRoutes(r)
		})

		// Public Digital Freight Invoice Payment Portal (Spec 11 §5.1) — login-free.
		// GET is rate-limited too: the page renders customer PII and invoice
		// totals keyed by invoice ID, so cap bulk enumeration.
		r.Group(func(r chi.Router) {
			r.Use(middleware.ContentSecurityPolicy(cfg.LiveMap.CSPEnabled))
			r.With(middleware.RateLimitDistributed(appCache, 30)).Get("/pay/{invoiceId}", app.Payments.PublicPay)
			r.With(middleware.RateLimitDistributed(appCache, 20)).Post("/pay/{invoiceId}/razorpay/order", app.Payments.PublicRazorpayOrder)
			r.With(middleware.RateLimitDistributed(appCache, 20)).Post("/pay/{invoiceId}/razorpay/verify", app.Payments.PublicRazorpayVerify)
		})

		// Protected routes
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireAuth(authStore, tenantResolver))
			r.Use(middleware.RequireCompanyCompliance(services.Settings))

			// Trip share links (Spec 04 §4)
			r.With(middleware.ResourcePermission(authSvc, "shares", "create")).Post("/trips/{id}/share", app.Share.CreateShare)
			r.With(middleware.ResourcePermission(authSvc, "shares", "read")).Get("/shares", app.Share.ListShares)
			r.With(middleware.ResourcePermission(authSvc, "shares", "revoke")).Post("/shares/{id}/revoke", app.Share.RevokeShare)

			// User Setup & Onboarding
			r.Get("/user/onboard", app.Auth.UserOnboardingPage)
			r.Post("/user/onboard", app.Auth.SaveUserOnboard)
			r.Post("/user/send-verification", app.Auth.SendVerificationEmail)

			// Global cross-entity search (topbar)
			r.Get("/search", app.SearchPage)

			// Web UI language switch (English / हिन्दी) — cookie + redirect back
			r.Get("/lang", app.SetLang)

			// Dashboard
			r.Get("/dashboard", app.Dashboard.Index)
			r.Get("/dashboard/stream", app.Dashboard.Stream)
			r.Get("/dashboard/tables", app.Dashboard.Tables)
			r.Post("/dashboard/event", app.Dashboard.Event)
			r.Get("/files/{id}", app.DownloadFile)

			// Founder visibility layer web UI (Spec 16 §8) — gated to match
			// the JSON APIs (founder/ops_alerts/pnl/experiments read perms).
			if app.Founder != nil {
				r.With(featureGate("founder"), middleware.ResourcePermission(authSvc, "founder", "read")).Get("/founder/dashboard", app.Founder.DashboardPage)
				r.With(middleware.ResourcePermission(authSvc, "ops_alerts", "read")).Get("/ops-alerts", app.Founder.OpsAlertsPage)
				r.With(featureGate("pnl"), middleware.ResourcePermission(authSvc, "pnl", "read")).Get("/pnl/dashboard", app.Founder.PNLDashboardPage)
				r.With(featureGate("experiments"), middleware.ResourcePermission(authSvc, "experiments", "read")).Get("/experiments", app.Founder.ExperimentsPage)
				// Legacy /founder/audit -> /audit-logs (templates referenced old path, now 303)
				r.Get("/founder/audit", http.RedirectHandler("/audit-logs", http.StatusSeeOther).ServeHTTP)
			}

			// Live Fleet Map (Spec 12 §2.2, §4.3)
			// /map superseded by /tracking (FlyFleet live surveillance) — redirect stragglers.
			// (The legacy map.html/map.js//map/stream chain was removed; the
			// tracking island owns live map + stream now.)
			r.Get("/map", http.RedirectHandler("/tracking", http.StatusSeeOther).ServeHTTP)

			// Ops dashboard (errors & incidents, login audit) - Admin only
			r.With(middleware.RoleRequired(domain.DefaultRoleID(domain.RoleAdmin))).Get("/ops/dashboard", dashboardHandler.ServeHTTP)
			// Ops error triage page (Spec 16 §4) — gated by errors:read,
			// matching the sidebar link visibility (migration 00083 seeds it).
			r.With(middleware.ResourcePermission(authSvc, "errors", "read")).Get("/ops/errors", app.OpsErrors.Page)

			// Users (Admin only)
			r.Route("/users", app.Users.Routes)

			// Tenants — super-admin org provisioning UI (Spec 24)
			r.Route("/tenants", handlers.NewTenantsHandlers(app).Routes)

			// Drivers
			r.Route("/drivers", app.Drivers.Routes)

			// Vehicles
			r.Route("/vehicles", app.Vehicles.Routes)

			// Customers
			r.Route("/customers", app.Customers.Routes) // Routes
			// 3PL client hierarchy (client-of-customer) console.
			r.Route("/clients", handlers.NewClientHandlers(app).Routes)
			// Vendor / carrier collaboration portal (internal admin surface;
			// external vendor-user routes are mounted separately below).
			r.Route("/vendors", app.VendorPortal.Routes)
			r.Route("/vendor-portal", app.VendorPortal.PortalRoutes)
			// Reusable address directory (customer/depot pickup-drop contacts).
			r.Route("/address-book", app.AddressBook.Routes)
			// AI dispatch caller queue (voice calls, intents, attempts).
			r.Route("/call-jobs", app.CallJobs.Routes)
			// Cargo e-lock registry, tamper ledger and geofence unlock rules.
			r.Route("/cargo-locks", app.CargoLocks.Routes)
			// Approval-gated vehicle lockdown command lifecycle.
			r.Route("/lockdowns", app.Lockdowns.Routes)
			// Firmware release catalog, rollout campaigns and device jobs.
			r.Route("/fota", app.FOTA.Routes)
			// In-cab voice alert templates and the playback queue.
			r.Route("/voice-alerts", app.VoiceAlerts.Routes)
			// Latched low-fuel state and transition ledger.
			r.Route("/low-fuel", app.LowFuel.Routes)
			// Multilingual voice escalation ladder.
			r.Route("/voice-escalation", app.VoiceEscalation.Routes)
			// Push-to-talk message log and cab delivery.
			r.Route("/ptt", app.PTT.Routes)
			// 3D load building & unload sequencing.
			r.Route("/load-plans", app.LoadPlan.Routes)
			r.Route("/routes", app.Routes.Routes)

			// Dispatch planner (multi-route dispatch — Spec D2 §4)
			dispatchWeb := &dispatchweb.DispatchHandlers{
				App: app, Planner: dispatchapp.NewPlannerService(database, nil), Tuner: dispatchapp.NewTunerService(database),
			}
			r.Route("/dispatch", dispatchWeb.Routes)

			// Bookings
			r.Route("/bookings", app.Bookings.Routes)

			// Trips
			r.Route("/trips", app.Trips.Routes)

			// Invoices
			r.Route("/invoices", app.Invoices.Routes)

			// Payments
			r.Route("/payments", app.Payments.Routes)

			// Collections desk (dunning cases over overdue invoices)
			r.Route("/collections", app.Collections.Routes)

			// ePOD exception queue: POD integrity findings, accountability and
			// the SLA resolution loop (alert escalation reuses the alerts pipeline).
			r.Route("/epod-exceptions", app.EPODExceptions.Routes)

			// Settlement/bank reconciliation queue
			r.Route("/reconciliation", app.Reconciliation.Routes)

			// Reports
			r.Route("/reports", app.Reports.Routes)

			// Accounting books: balance sheet, trial balance, CoA, vouchers.
			r.Route("/accounting", booksHandlers.Routes)

			// Settings & Company Onboarding
			r.Route("/settings", app.SettingsH.Routes)
			r.Route("/company", app.SettingsH.Routes)

			// Audit Logs
			r.Route("/audit-logs", app.AuditLogs.Routes)

			// Headless modules web UI (P3 3.9)
			r.Route("/facilities", app.Facilities.Routes)
			// Branch approval workflows: inbox, instance timeline, definition editor.
			r.Route("/workflows", workflowHandlers.Routes)
			r.Route("/yard", app.Yard.Routes)
			r.Route("/sto", app.STO.Routes)
			r.Route("/loadboard", app.STO.LoadBoardRoutes)
			// Transport document chain: LR, hire slip, loading challan, arrival.
			r.Route("/documents", app.LRDocs.Routes)
			r.Route("/esg", app.ESG.Routes)
			r.Route("/fuel-cards", app.FuelCards.Routes)
			r.Route("/backhaul", app.Backhaul.Routes)
			r.Route("/control-tower", app.ControlTower.Routes)
			r.Route("/ev", app.EV.Routes)
			r.Route("/cold-chain", app.ColdChain.Routes)
			r.Route("/video", app.Video.Routes)
			r.Route("/gear", gearHandlers.Routes)
			r.Route("/coaching", coachingHandlers.Routes)
			// Weekly coaching reports (00198): runs, frozen driver reports,
			// manual generation and delivery retry.
			r.Route("/coaching-reports", app.CoachingReports.Routes)
			// Hours of service board: duty status, remaining clocks, violations.
			r.Route("/hos", app.HOS.Routes)
			r.Route("/tyres", app.Tyres.Routes)
			r.Route("/inventory", app.Inventory.Routes)
			r.Route("/freight-audit", app.FreightAudit.Routes)
			r.Route("/doc-verify", app.DocVerify.Routes)
			r.Route("/imports", app.MasterImport.Routes)
			// Multi-source order intake inbox (API/CSV/email staging).
			r.Route("/order-intake", app.OrderIntake.Routes)
			r.Route("/report-builder", app.ReportBuilder.Routes)
			r.Route("/rfq", app.RFQ.Routes)

			// Telemetry device registry / provisioning / quarantine admin
			if cfg.Telemetry.Enabled {
				r.With(featureGate("telemetry")).Route("/telemetry/devices", app.TelemetryDevices.Routes)
				r.Route("/telemetry/quarantine", app.TelemetryDevices.QuarantineRoutes)
			}

			// SIM-based tracking registry (00216): cell-tower fallback devices,
			// latest positions and staleness. Never drives geofences.
			r.With(featureGate("telemetry")).Route("/sim-tracking", simHandlers.Routes)

			// Geofence CRUD + drawing UI (Spec 02 §8)
			r.With(featureGate("geofences")).Route("/geofences", app.Geofences.Routes)

			// Kharcha Ledger (driver expense approvals)
			r.Route("/kharcha", app.Kharcha.Routes)

			// Fuel claim audit queue + review (Spec 03 §6.1)
			r.With(featureGate("fuel_audit")).Route("/fuel", app.FuelAudit.Routes)

			// Driver scorecard leaderboard + fraud resolve (Spec 03 §6.1)
			r.With(featureGate("scorecard")).Route("/scorecard", app.Scorecard.Routes)

			// Live fleet tracking map (Spec 04 §1.3) & Preventive Maintenance (Spec 04 §6, §12) with opt-in CSP (Spec 04 §2)
			r.Group(func(r chi.Router) {
				r.Use(middleware.ContentSecurityPolicy(cfg.LiveMap.CSPEnabled))
				r.With(featureGate("telemetry")).Route("/tracking", app.Tracking.Routes)
				r.Route("/maintenance", app.Maintenance.Routes)
				r.Route("/inspections", app.Inspections.Routes)
			})

			// Operational alerts (Spec 05 §3)
			r.With(middleware.ResourcePermission(authSvc, "alerts", "read")).Route("/alerts", app.Alerts.Routes)

			// Spec 22 S5 — bookings kanban (flag: BOOKINGS_BOARD_ENABLED).
			r.With(featureGate("bookings_board"),
				middleware.ResourcePermission(authSvc, "bookings", "read")).
				Get("/bookings/board", app.Bookings.Board)

			// Owner Command Center (Spec 22 Steps 1-2) — ranked inbox +
			// money strip; fleet/map/context panel lands in Step 3.
			r.With(featureGate("command_center"), middleware.ResourcePermission(authSvc, "alerts", "read")).Get("/console", consoleHandlers.Page)

			// Compliance management and exemptions (Spec 05 §5, §11)
			if app.Compliance != nil {
				r.With(middleware.ResourcePermission(authSvc, "compliance", "read")).Route("/compliance", app.Compliance.Routes)
			}

			// E-Way Bill & FASTag routes (Spec 07)
			if app.EWayBill != nil {
				r.With(featureGate("ewaybill")).Group(app.EWayBill.Mount)
			}
			if app.FASTag != nil {
				r.With(featureGate("fastag")).Group(app.FASTag.Mount)
			}
			if app.SAP != nil {
				r.With(featureGate("accounting_sync")).Group(app.SAP.MountWeb)
			}
			if app.Settlements != nil {
				app.Settlements.MountWeb(r)
			}
			// Driver payroll console (attendance, tripsheet, salary, budgets).
			if app.Payroll != nil {
				r.Route("/payroll", app.Payroll.Routes)
			}
			if app.Compliance != nil {
				app.Compliance.MountWeb(r)
			}

			// AI Operations Assistant
			r.With(featureGate("agent")).Route("/assistant", app.Assistant.Routes)
			if agentAPI != nil {
				r.Group(func(r chi.Router) {
					r.Use(middleware.RateLimitDistributed(appCache, 30)) // LLM cost control + flood guard
					r.Use(agentRequestTimeout(5 * time.Minute))
					agentAPI.RegisterRoutes(r)
				})
			}

			// Agent approval queue (admin page)
			if approvalSvc != nil {
				r.Route("/agent-actions", app.AgentAdmin.Routes)
			}

			// e-POD delivery from driver mobile
			r.Post("/trips/{id}/deliver-pod", app.Kharcha.DeliverWithPOD)

			// Shipper portal (Spec 21 §2.3) — customer-scoped bookings/invoices/tracking + feedback
			customerPortal := handlers.NewCustomerPortalHandlers(app)
			r.With(middleware.ResourcePermission(authSvc, "customer_portal", "read")).Get("/customer/bookings", customerPortal.ListMyBookings)
			r.With(middleware.ResourcePermission(authSvc, "customer_portal", "read")).Get("/customer/invoices", customerPortal.ListMyInvoices)
			r.With(middleware.ResourcePermission(authSvc, "customer_portal", "read")).Get("/customer/tracking/{trip_id}", customerPortal.Tracking)
			r.With(middleware.ResourcePermission(authSvc, "customer_portal", "write")).Post("/customer/feedback", customerPortal.Feedback)

			// Profile (auth)
			r.Get("/profile", app.Auth.ProfilePage)
			r.Post("/profile", app.Auth.UpdateProfile)
			// DPDP consent notice (HTML page half of the consent ledger).
			r.With(middleware.NoStore).Get("/consent", app.Auth.ConsentNoticePage)
			r.Post("/consent", app.Auth.ConsentGrantForm)
			r.Get("/change-password", app.Auth.ChangePasswordPage)
			// Rate-limited: prevents unlimited old-password guessing inside
			// an active session window.
			r.With(middleware.RateLimitDistributed(appCache, 10)).Post("/change-password", app.Auth.ChangePassword)
		})
	})

	// Start server with graceful shutdown (supports HOST env to bind to loopback behind reverse proxy)
	host := os.Getenv("HOST")
	addr := fmt.Sprintf("%s:%s", host, port)
	srv := &http.Server{
		Addr:              addr,
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20, // 1 MB
	}

	// Signal ctx created near startup (telemetry Starts already use it);
	// reuse here for background workers + shutdown wait.
	ctx = sigCtx

	// ── Background worker leadership ─────────────────────────────────────
	// Every cron/sweeper below runs on exactly one replica when
	// WORKER_LEADER_LOCK=true (default): a DB lease table elects a leader.
	// Single-instance deployments are unaffected — the claim is trivial.
	// sseHub.Run stays per-replica: SSE fan-out must live where the
	// connections are.
	var runLeadered func(name string, fn func(context.Context))
	if cfg.WorkerLeaderLock {
		leaderMgr := leader.NewManager(database, "", 0, logger)
		// Global scope: background workers run without a request tenant — mark
		// the intent explicitly so the repo seam resolves them to DefaultTenant
		// instead of panicking (fail-closed guard in sqlite.tenantIDFromCtx).
		runLeadered = func(name string, fn func(context.Context)) {
			go leaderMgr.RunAsLeader(shared.WithGlobalScope(ctx), name, fn)
		}
	} else {
		if cfg.Database.Driver == "sqlite" {
			logger.Info("WORKER_LEADER_LOCK off: single-node sqlite runs background workers in-process (no DB lease contention)")
		} else {
			logger.Warn("WORKER_LEADER_LOCK=false: background workers will duplicate across replicas")
		}
		runLeadered = func(name string, fn func(context.Context)) {
			go func() {
				// Mirror leader.RunAsLeader: a panicking worker must not kill the server.
				defer func() {
					if r := recover(); r != nil {
						logger.Error("background worker panicked", "worker", name, "panic", r, "stack", string(debug.Stack()))
					}
				}()
				fn(shared.WithGlobalScope(ctx))
			}()
		}
	}

	// SQLite WAL checkpoint hygiene: the WAL grew unbounded (>500MB observed)
	// without periodic truncation. Hourly TRUNCATE checkpoints cap it. Only
	// meaningful for the sqlite driver; skipped for network engines.
	// Uses resilience wrapper: TRUNCATE needs exclusive lock — low-load
	// collisions ("table is locked (6)") are retried, then PASSIVE fallback.
	if cfg.Database.Driver == "" || cfg.Database.Driver == "sqlite" {
		go func() {
			ticker := time.NewTicker(time.Hour)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					// Pattern for future services: wrap any fallible op with resilience.DoVoid
					// — it handles retry + panic recovery + context cancellation.
					err := resilience.DoVoid(ctx, resilience.Config{
						MaxAttempts:  3,
						InitialDelay: 100 * time.Millisecond,
						MaxDelay:     300 * time.Millisecond,
						Logger:       logger,
					}, func(ctx context.Context) error {
						_, err := database.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE);")
						return err
					})
					if err != nil {
						// TRUNCATE failed after retries — PASSIVE never blocks writers.
						if pErr := resilience.DoVoid(ctx, resilience.Config{
							MaxAttempts:  1,
							InitialDelay: 50 * time.Millisecond,
							Logger:       logger,
						}, func(ctx context.Context) error {
							_, e := database.ExecContext(ctx, "PRAGMA wal_checkpoint(PASSIVE);")
							return e
						}); pErr != nil {
							logger.Debug("WAL checkpoint PASSIVE skipped", "error", pErr, "truncate_err", err)
						} else if resilience.IsRetryable(err) {
							logger.Debug("WAL checkpoint TRUNCATE busy, PASSIVE ok", "error", err)
						} else {
							logger.Warn("WAL checkpoint failed", "error", err)
						}
					}
				}
			}
		}()
	}

	// ── Outbox relay & founder notifications ──────────────────────────
	// NOTE: eventBus is the SAME instance injected into services above.
	founderSvc := founder.NewFounderService(newFounderNotifier(logger), idGen, realClock)
	founderSvc.RegisterEventHandlers(eventBus)
	if founderConfigured() {
		runLeadered("founder_digest", func(ctx context.Context) {
			if !featureTick("founder") {
				return
			}
			runDailyDigest(ctx, founderSvc, logger)
		})
	}
	outboxRelay := outbox.NewRelay(database, eventBus, logger)
	runLeadered("outbox_relay", outboxRelay.Run)
	go sseHub.Run(ctx) // per-replica: SSE fan-out must live where connections are

	// ── Ledger posting outbox (00234) ────────────────────────────────────
	// A committed invoice/payment whose double-entry voucher failed is queued
	// here and retried every minute; dead letters raise an ops alert. Posting
	// is idempotent per source document (00228), so replay is safe.
	postingOutbox := accounting.NewService(database, logger)
	if services.OpsAlerts != nil {
		postingOutbox.SetPostingFailureHook(func(ctx context.Context, tenantID, sourceTable, sourceID string, postErr error) {
			if _, err := services.OpsAlerts.CreateAlert(ctx, service.OpsAlert{
				TenantID:    tenantID,
				AlertType:   service.OpsAlertSystemError,
				Severity:    service.OpsAlertSeverityHigh,
				Title:       "Ledger posting failed",
				Description: fmt.Sprintf("Posting %s/%s failed after max attempts: %v", sourceTable, sourceID, postErr),
				EntityType:  service.StrPtr("ledger_posting_outbox"),
				EntityID:    &sourceID,
			}); err != nil {
				logger.Error("failed to create ops alert for dead-lettered posting",
					"source_table", sourceTable, "source_id", sourceID, "error", err)
			}
		})
	}
	runLeadered("ledger_posting_outbox", postingOutbox.RunPostingWorker)

	// Comm outbox worker (Phase 2 — email & WhatsApp): delivers comm_outbox rows through
	// the SMTP adapter and WhatsApp provider. In development when unconfigured, logs captured
	// messages cleanly.
	if cfg.Comm.OutboxWorker {
		var activeSender notifications.EmailSender = emailSender
		if emailPool == nil && !emailSender.Configured() {
			activeSender = notifications.NewLogEmailSender(logger)
		}
		var activeWASender comm.WhatsAppSender = whatsappChannel
		commWorker := comm.NewWorker(database, activeSender, activeWASender, logger)
		if notifications.SMSConfigured(smsSender) {
			commWorker.SetSMSSender(smsSender)
		}
		runLeadered("comm_outbox", commWorker.Run)
	}

	if dwellWorker != nil {
		// Per-tenant self-gating inside Tick: one org disabling geofences
		// stops only its own sweep (the old featureTick("geofences") checked
		// the bootstrap org and gated everyone).
		dwellWorker.WithFeatureGate(func(tenantID string) bool {
			return app.Features.Enabled(context.Background(), tenantID, "geofences")
		})
		runLeadered("geofence_dwell", func(ctx context.Context) {
			dwellWorker.Run(ctx)
		})
	}

	if services.Scorecard != nil {
		// Per-driver self-gating inside RecomputeDriverScore: one org
		// disabling scorecard stops only its own recomputes.
		services.Scorecard.WithFeatureGate(func(tenantID string) bool {
			return app.Features.Enabled(context.Background(), tenantID, "scorecard")
		})
	}
	if fuelEngine != nil {
		// Incremental scorecard trigger (Spec 03 §4.3): after each engine
		// pass that wrote behaviour events, recompute the affected driver.
		if services.Scorecard != nil {
			fuelEngine.WithBehaviourHook(func(ctx context.Context, driverID string) {
				if _, err := services.Scorecard.RecomputeDriverScore(ctx, driverID); err != nil {
					logger.Error("scorecard incremental recompute failed", "driver_id", driverID, "error", err)
				}
			})
		}
		if services.OpsAlerts != nil {
			fuelEngine.WithSiphonHook(func(ctx context.Context, tenantID, vehicleID, tripID, driverID string, drop float64, stopMinutes int) {
				if tenantID == "" {
					logger.Error("fuel siphon alert skipped: unknown tenant", "vehicle_id", vehicleID)
					return
				}
				_, err := services.OpsAlerts.CreateAlert(ctx, service.OpsAlert{
					TenantID:    tenantID,
					AlertType:   service.OpsAlertFuelTheftConfirmed,
					Severity:    service.OpsAlertSeverityCritical,
					Title:       "Fuel siphoning confirmed",
					Description: fmt.Sprintf("Vehicle %s lost %.1fL during %d min stop", vehicleID, drop, stopMinutes),
					EntityType:  service.StrPtr("vehicle"),
					EntityID:    &vehicleID,
				})
				if err != nil {
					logger.Error("failed to create ops alert for fuel siphon", "vehicle_id", vehicleID, "error", err)
				}
			})
		}
		runLeadered("fuel_engine", func(ctx context.Context) {
			fuelEngine.Run(ctx)
		})
	}

	// Compliance radar sweep (Spec 22 §5.4): first pass immediately, then
	// hourly (cheap queries; pipeline dedup absorbs repeats).
	runLeadered(service.SweepName(), func(ctx context.Context) {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		if err := complianceRadar.Sweep(ctx); err != nil {
			logger.Warn("compliance radar initial sweep failed", "error", err)
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := complianceRadar.Sweep(ctx); err != nil {
					logger.Warn("compliance radar sweep failed", "error", err)
				}
			}
		}
	})

	if safetyEngine != nil {
		if services.Scorecard != nil {
			safetyEngine.WithBehaviourHook(func(ctx context.Context, driverID string) {
				if _, err := services.Scorecard.RecomputeDriverScore(ctx, driverID); err != nil {
					logger.Error("scorecard incremental recompute (safety) failed", "driver_id", driverID, "error", err)
				}
			})
		}
		runLeadered("safety_engine", func(ctx context.Context) {
			safetyEngine.Run(ctx)
		})
	}

	// HOS derivation: promote telemetry movement to driving, close stopped
	// intervals and refresh rule violations for every active tenant.
	if app.HOS != nil {
		runLeadered("hos_derive", app.HOS.Run)
	}

	// Nightly scorecard sweep (Spec 03 §4.3): recompute every driver with
	// behaviour events in the window so decayed scores stay fresh even when
	// no new engine events arrive.
	if services.Scorecard != nil {
		runLeadered("scorecard_sweep", func(ctx context.Context) {
			ticker := time.NewTicker(24 * time.Hour)
			defer ticker.Stop()
			if err := services.Scorecard.RecomputeAllDrivers(ctx); err != nil && !errors.Is(err, context.Canceled) {
				logger.Error("scorecard nightly sweep failed", "error", err)
			}
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if err := services.Scorecard.RecomputeAllDrivers(ctx); err != nil && !errors.Is(err, context.Canceled) {
						logger.Error("scorecard nightly sweep failed", "error", err)
					}
				}
			}
		})
	}

	// Weekly coaching reports (00198): the run is idempotent per tenant+week,
	// so the hourly tick only generates on the first tick of a new week.
	runLeadered("coaching_weekly_reports", coaching.NewWeeklyReportJob(database, logger).Run)

	// Post-coaching monitoring (00201): nightly backfill + outcome evaluation;
	// window creation is unique per assignment and evaluation skips finished ones.
	// The pre/post window is symmetric and operator-configurable (default 30d).
	runLeadered("coaching_monitor_eval",
		coaching.NewMonitorJob(database, logger).
			WithWindowDays(cfg.CoachingMonitorWindowDays).Run)

	// Auto-coaching trigger (00235): a mapped video-safety/behaviour event opens
	// the coaching module, throttled per driver+module, event type and week.
	runLeadered("coaching_auto_trigger",
		coaching.NewAutoCoachingJob(database, logger).
			WithPublicBaseURL(cfg.PublicBaseURL).Run)

	// Vendor document expiry sweep: PENDING/VERIFIED vendor documents whose
	// expiry date passed become EXPIRED, tenant by tenant, once a day.
	runLeadered("vendor_document_expiry", func(ctx context.Context) {
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		sweep := func() {
			n, err := vendorportal.New(database).SweepExpiredDocumentsAllTenants(ctx, time.Now())
			if err != nil && !errors.Is(err, context.Canceled) {
				logger.Error("vendor document expiry sweep failed", "error", err)
			} else if n > 0 {
				logger.Info("vendor documents marked expired", "count", n)
			}
		}
		sweep()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				sweep()
			}
		}
	})

	// Nightly PNL daily snapshot (Spec 16 §2): runs every 24 h, first fires
	// ~1 minute after startup then on a 24 h ticker. Snapshots yesterday for
	// all active tenants. Idempotent — safe to re-run.
	if database != nil {
		runLeadered("pnl_snapshot", func(ctx context.Context) {
			// Fire once shortly after boot (catches a missed cron on restarts).
			select {
			case <-ctx.Done():
				return
			case <-time.After(1 * time.Minute):
			}
			pnlQueries := pnl.NewSnapshotQueries(database)
			runPNLSnapshot := func() {
				yesterday := time.Now().AddDate(0, 0, -1)
				tenantIDs, err := service.GetActiveTenantIDs(ctx, database)
				if err != nil {
					logger.Error("PNL: failed to list tenants", "error", err)
					return
				}
				for _, tid := range tenantIDs {
					// Per-org gate (was: single featureTick on the bootstrap
					// org gated every org's snapshot).
					if !app.Features.Enabled(ctx, tid, "pnl") {
						continue
					}
					if _, err := pnlQueries.GenerateDailySnapshot(ctx, tid, yesterday); err != nil && !errors.Is(err, context.Canceled) {
						logger.Error("PNL daily snapshot failed", "tenant", tid, "date", yesterday.Format("2006-01-02"), "error", err)
					} else {
						logger.Info("PNL daily snapshot ok", "tenant", tid, "date", yesterday.Format("2006-01-02"))
					}
				}
			}
			runPNLSnapshot()
			ticker := time.NewTicker(24 * time.Hour)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					runPNLSnapshot()
				}
			}
		})
	}

	// DPDP breach overdue watch: hourly sweep raising a critical ops alert
	// per incident past the 72h filing deadline (single-writer via leader).
	if breachWatch := privacyApp.NewBreachWatchService(database, privacySvc, services.OpsAlerts, logger); breachWatch != nil {
		runLeadered(breachWatch.SweepName(), func(ctx context.Context) {
			sweepOnce := func() {
				if n, err := breachWatch.SweepOverdue(ctx); err != nil {
					logger.Error("breach overdue sweep failed", "error", err)
				} else if n > 0 {
					logger.Info("breach overdue sweep raised alerts", "raised", n)
				}
			}
			sweepOnce()
			ticker := time.NewTicker(time.Hour)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					sweepOnce()
				}
			}
		})
	}

	// Fuel claim audit pass (Spec 03 §3.2 step 2): runs on its own 5-minute
	// ticker rather than inside the engine tick so the audit service stays
	// independent of the anomaly engine (and avoids an internal/fuel →
	// internal/service import cycle).
	runLeadered("fuel_audit_pass", func(ctx context.Context) {
		auditOnce := func() {
			// Fast check: query only tenants with pending fuel claims using idx_driver_expenses_pending_fuel
			claimRows, cErr := database.QueryContext(ctx, `
				SELECT DISTINCT tenant_id FROM driver_expenses 
				WHERE category = 'fuel' AND COALESCE(audit_status,'pending') = 'pending' AND COALESCE(status,'pending') = 'pending'`)
			if cErr != nil {
				logger.Error("fuel audit: failed to list pending claim tenants", "error", cErr)
				return
			}
			defer func() { _ = claimRows.Close() }()

			var pendingTenants []string
			for claimRows.Next() {
				var tid string
				if err := claimRows.Scan(&tid); err == nil && tid != "" {
					pendingTenants = append(pendingTenants, tid)
				}
			}

			for _, tid := range pendingTenants {
				if !app.Features.Enabled(ctx, tid, "fuel_audit") {
					continue
				}
				if _, err := services.FuelAudit.AuditPendingClaims(shared.ContextWithTenantID(ctx, shared.TenantID(tid))); err != nil && !errors.Is(err, context.Canceled) {
					logger.Error("fuel audit pass failed", "tenant", tid, "error", err)
				}
			}
		}
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		auditOnce()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				auditOnce()
			}
		}
	})

	// Preventive maintenance worker (Spec 04 §6, §9)
	if cfg.LiveMap.PMEnabled {
		maintWorker := maintenance.NewWorker(database, eventBus, logger, cfg.LiveMap.PMCheckIntervalMin, cfg.LiveMap.PMCriticalDTCs)
		if app.Maintenance != nil {
			app.Maintenance.SetWorker(maintWorker)
		}
		runLeadered("preventive_maintenance", maintWorker.Run)

		// Heuristic predictive risk (00244): leader-elected sweep + the same
		// alert pipeline (dedupe/cooldown) and draft job cards for high bands.
		riskRecomputer := maintenance.NewRecomputer(database, alertEngine, logger, cfg.LiveMap.PMRiskIntervalMin)
		if app.Maintenance != nil {
			app.Maintenance.SetRiskRecomputer(riskRecomputer)
		}
		runLeadered("predictive_maintenance", riskRecomputer.Run)
	}

	// Operational alerts escalation and storm batch flusher (Spec 05 §4)
	runLeadered("alerts_escalator", alertEscalator.Run)
	runLeadered("alerts_flusher", alertFlusher.Run)

	// Branch workflow SLA sweep: overdue approval steps raise an alert through
	// the same pipeline (dedup keeps one open alert per instance).
	runLeadered("workflow_sla_sweep", func(ctx context.Context) {
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		sweep := func() {
			if err := workflowSvc.RunSLASweep(ctx); err != nil && !errors.Is(err, context.Canceled) {
				logger.Error("workflow SLA sweep failed", "error", err)
			}
		}
		sweep()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				sweep()
			}
		}
	})

	// Platform SLA monitor: when measured 30-day uptime drops below the
	// published 99.9% target, publish availability.sla_breach per active
	// tenant so the alert pipeline (rule_sla_breach, migration 00182) raises a
	// real, escalating operational alert instead of only a status-page number.
	// When uptime recovers above target it auto-resolves those open alerts.
	slaMonitor := availability.NewSLAMonitor(database, eventBus, alertRepo, 30*24*time.Hour, cfg.UptimeSampleInterval, cfg.UptimeSLACheckInterval, logger)
	runLeadered("availability_sla_monitor", slaMonitor.Run)

	// Business-data retention: enforces the published DPDP schedule that had
	// no automated disposal (video telematics 90d, audit/breach ledger 3y,
	// consents/DSAR 5y). Telemetry/sessions/outbox have their own purgers.
	if cfg.RetentionWorkerEnabled {
		retentionWorker := retention.NewWorker(database, logger, cfg.RetentionInterval)
		if services.Files != nil && services.Files.BlobStore() != nil {
			retentionWorker = retention.NewWorker(database, logger, cfg.RetentionInterval, services.Files.BlobStore())
		}
		retentionWorker.SetKYCAfter(cfg.KYCPostTenureRetention)
		runLeadered("business_retention", retentionWorker.Run)
	}

	// Spec 22 S1 — reopen snoozed inbox alerts whose snooze expired.
	if app.AlertsRepo != nil {
		inboxRepo := app.AlertsRepo
		runLeadered("alerts_snooze_sweep", func(c context.Context) {
			snoozeOnce := func() {
				// Fast check: query only tenants with expired snoozed alerts using idx_alerts_snooze_status
				snoozeRows, sErr := database.QueryContext(c, `
					SELECT DISTINCT tenant_id FROM alerts 
					WHERE ack_status = 'snoozed' AND snoozed_until IS NOT NULL AND snoozed_until <= ?`, time.Now().UTC())
				if sErr != nil {
					logger.Error("snooze sweep failed to query snoozed alerts", "error", sErr)
					return
				}
				defer func() { _ = snoozeRows.Close() }()

				var snoozedTenants []string
				for snoozeRows.Next() {
					var tid string
					if err := snoozeRows.Scan(&tid); err == nil && tid != "" {
						snoozedTenants = append(snoozedTenants, tid)
					}
				}

				for _, tid := range snoozedTenants {
					if !app.Features.Enabled(c, tid, "alert_inbox") {
						continue
					}
					n, err := inboxRepo.ReopenExpiredSnoozesForTenant(c, tid, time.Now().UTC())
					if err != nil {
						logger.Error("snooze sweep failed", "tenant", tid, "error", err)
					} else if n > 0 {
						logger.Info("snooze sweep reopened alerts", "tenant", tid, "count", n)
					}
				}
			}

			ticker := time.NewTicker(time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-c.Done():
					return
				case <-ticker.C:
					snoozeOnce()
				}
			}
		})
	}

	// E-Way Bill expiry monitor (Spec 07 §2.8)
	ewbMonitor := ewaybill.NewMonitor(ewbService, ewbCfg)
	runLeadered("ewaybill_monitor", ewbMonitor.Run)

	// ETA history cleanup + monthly aggregation crons (Spec 18 Wave A — 90-day retention)
	runLeadered("eta_cleanup", func(c context.Context) { etaService.RunCleanupCron(c, 24*time.Hour, logger) })
	runLeadered("eta_aggregation", func(c context.Context) { etaService.RunAggregationCron(c, 24*time.Hour, logger) })

	// Subscription dunning progression (C3): PAST_DUE → GRACE → READ_ONLY on
	// status age. Runs once at boot (catches downtime arrears) then daily.
	runLeadered("subscription_dunning", func(c context.Context) {
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			if pd, gr, err := subscriptionSvc.SweepDunning(c, time.Now().UTC()); err != nil {
				logger.Error("subscription dunning sweep failed", "error", err)
			} else if pd+gr > 0 {
				logger.Info("subscription dunning sweep progressed", "to_grace", pd, "to_read_only", gr)
			}
			select {
			case <-c.Done():
				return
			case <-ticker.C:
			}
		}
	})

	// Fleet report builder scheduled delivery engine (FleetX Parity P3.4)
	// Stuck-payout sweep: a lost provider webhook must not park money in
	// initiated/processing forever. Publishes settlement.payout_stuck alerts
	// (rule_payout_stuck, migration 00184) for payouts older than the threshold.
	payoutSweeper := settlementMonitor.NewSweeper(settlementRepo, eventBus, cfg.PayoutStuckAfter, cfg.PayoutSweepInterval, logger)
	runLeadered("payout_stuck_sweep", payoutSweeper.Run)

	reportScheduler := reportbuilder.NewScheduler(
		reportbuilder.NewServiceWithDelivery(reportbuilder.NewRepository(database), reportDelivery),
		logger,
	)
	runLeadered("report_scheduler", reportScheduler.Run)

	// TPMS offline/missing sweep: a sensor that stopped reporting, or a tyre
	// spec whose bound sensor never reported, raises through the same alert
	// pipeline. Rule cooldowns keep repeated sweeps from storming the inbox.
	tpmsStore := tyre.NewSQLRepository(database)
	tpmsSvc := tyre.NewTPMSService(tpmsStore).WithAlerter(func(ctx context.Context, a tyre.TPMSAlert) error {
		return alertEngine.Ingest(ctx, alertpipeline.IngestEvent{
			Source: "telemetry", AlertType: a.AlertType, Severity: a.Severity,
			Title: a.Title, Message: a.Message, EntityType: a.EntityType,
			EntityID: a.EntityID, TenantID: a.TenantID, Metadata: a.Metadata,
		})
	})
	runLeadered("tpms_offline_sweep", func(c context.Context) {
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		for {
			tenants, err := tpmsStore.ListSensorTenants(c)
			if err != nil {
				logger.Error("tpms tenant scan failed", "error", err)
			}
			for _, tenantID := range tenants {
				if _, err := tpmsSvc.CheckOffline(c, tenantID, time.Now().UTC()); err != nil {
					logger.Warn("tpms offline sweep failed", "tenant_id", tenantID, "error", err)
				}
			}
			select {
			case <-c.Done():
				return
			case <-ticker.C:
			}
		}
	})

	// AI dispatch caller: drain due call jobs (retry/backoff via
	// next_attempt_at). Only when a voice provider is actually configured;
	// the stub fails closed and must not burn attempts on queued jobs.
	if cfg.Notify.SMSTwilioAccountSID != "" && cfg.Notify.SMSTwilioAuthToken != "" && cfg.Notify.SMSTwilioFromNumber != "" {
		runLeadered("calljobs_dialer", func(c context.Context) {
			ticker := time.NewTicker(time.Minute)
			defer ticker.Stop()
			for {
				if _, err := app.CallJobs.Svc.RunDue(c, 50); err != nil {
					logger.Error("call jobs dialer failed", "error", err)
				}
				select {
				case <-c.Done():
					return
				case <-ticker.C:
				}
			}
		})
	}

	go func() {
		logger.Info("Server listening", "address", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("Server error", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	logger.Info("Shutting down server")
	// One shared deadline for TCP stop -> queue drain -> HTTP shutdown,
	// created BEFORE the TCP stop (ShutdownSequence order is unit-tested).
	if err := telemetry.ShutdownSequence(context.Background(), telemetry.ShutdownTimeout,
		tcpServer.Stop, asyncQueue.DrainContext, srv.Shutdown); err != nil {
		logger.Error("Graceful shutdown failed", "error", err)
	}
	return nil
}

// bootstrapAdmin creates the initial admin account from environment config.
// It runs only when BOOTSTRAP_ADMIN_EMAIL and BOOTSTRAP_ADMIN_PASSWORD are
// set, no admin account exists yet, and the password meets the policy.
// Admin provisioning otherwise happens through the authenticated user
// management interface.
func bootstrapAdmin(ctx context.Context, services *service.Services, authSvc auth.AuthorizationService, cfg *config.Config, logger *slog.Logger) {
	ba := cfg.BootstrapAdmin
	if ba.Email == "" || ba.Password == "" {
		logger.Info("bootstrap admin skipped: BOOTSTRAP_ADMIN_EMAIL / BOOTSTRAP_ADMIN_PASSWORD not set")
		return
	}

	// Bootstrap-only: pre-tenant seed check runs before any org exists.
	users, _, err := services.Users.ListUsers(shared.ContextWithTenantID(ctx, shared.DefaultTenant), "", "", 100, 0) //nolint:tenant-default
	if err != nil {
		logger.Error("bootstrap admin failed: cannot list users", "error", err)
		return
	}
	for _, u := range users {
		if u.RoleID == 1 {
			logger.Info("bootstrap admin skipped: an admin account already exists")
			return
		}
	}

	user, err := services.Users.CreateUserWithPassword(ctx, ba.Email, ba.Name, "", ba.Password, 1, domain.UserStatusActive, string(shared.DefaultTenant)) //nolint:tenant-default // bootstrap seed: first admin belongs to tenant 1 by definition
	if err != nil {
		logger.Error("bootstrap admin failed", "error", err)
		return
	}
	if err := authSvc.AddRoleForUser(user.ID.String(), "admin"); err != nil {
		logger.Warn("bootstrap admin created but RBAC role assignment failed", "error", err)
	}
	logger.Info("bootstrap admin created", "email", ba.Email)
}

// noopNotifier drops alerts; used when Telegram is not configured.
type noopNotifier struct{}

func (noopNotifier) SendAlert(founderAlerts.AlertEvent) error { return nil }

// founderConfigured reports whether Telegram founder alerting is configured.
func founderConfigured() bool {
	return os.Getenv("FOUNDER_TELEGRAM_BOT_TOKEN") != "" && os.Getenv("FOUNDER_TELEGRAM_CHAT_ID") != ""
}

// newFounderNotifier builds the Telegram notifier from env config,
// falling back to a noop notifier when Telegram is not configured.
func newFounderNotifier(logger *slog.Logger) founder.Notifier {
	token := os.Getenv("FOUNDER_TELEGRAM_BOT_TOKEN")
	chatID, err := strconv.ParseInt(os.Getenv("FOUNDER_TELEGRAM_CHAT_ID"), 10, 64)
	if token == "" || err != nil || chatID == 0 {
		if token != "" {
			logger.Warn("founder telegram notifier disabled: invalid FOUNDER_TELEGRAM_CHAT_ID")
		}
		return noopNotifier{}
	}
	bot, err := telebot.NewBot(telebot.Settings{Token: token})
	if err != nil {
		logger.Warn("founder telegram notifier unavailable", "error", err)
		return noopNotifier{}
	}
	logger.Info("founder telegram notifier enabled")
	return founderAlerts.NewTelegramBotNotifier(bot, chatID)
}

// runDailyDigest sends a daily founder report at FOUNDER_DIGEST_HOUR
// (default 9, UTC) until ctx is cancelled. Report metrics are zero-valued
// until a data source exists; the notification service is wired for
// future population.
func runDailyDigest(ctx context.Context, svc *founder.FounderService, logger *slog.Logger) {
	hour := 9
	if v := os.Getenv("FOUNDER_DIGEST_HOUR"); v != "" {
		if h, err := strconv.Atoi(v); err == nil && h >= 0 && h < 24 {
			hour = h
		}
	}
	logger.Info("daily founder digest scheduled", "hour", hour)
	for {
		next := time.Now().Truncate(24 * time.Hour).Add(time.Duration(hour) * time.Hour)
		if !next.After(time.Now()) {
			next = next.Add(24 * time.Hour)
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			if err := svc.SendDailyDigest(digest.DailyDigestReport{Date: time.Now()}); err != nil {
				logger.Error("daily founder digest failed", "error", err)
			}
		}
	}
}

// seedScorecardUpdatePermission creates the scorecard:update permission and
// grants it to the admin role when missing, then reloads the Casbin enforcer.
// Migration 00043 seeded only scorecard:read; the resolve route (Spec 03
// §6.1) needs the update permission, and editing that migration is forbidden
// by the Migration Ownership Index — so this runs at startup instead.
// Backstop only — migrations own permission truth (see 00150 + ownership index rule); do NOT add new startup seeders, add a migration.
func seedScorecardUpdatePermission(ctx context.Context, db *sql.DB, authSvc auth.AuthorizationService) error {
	if _, err := db.ExecContext(ctx,
		`INSERT INTO permissions (name, description)
		 VALUES ('scorecard:update', 'Resolve scorecard fraud-cap events') ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO role_permissions (role_id, permission_id)
		 SELECT r.id, p.id FROM roles r CROSS JOIN permissions p
		 WHERE r.name = 'admin' AND p.name = 'scorecard:update' ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	return authSvc.Reload()
}

// seedDashboardReadPermission ensures the dashboard:read permission exists
// (Spec 22 §2.2 money-strip gate). Step 2 adds no migration, so this runs
// idempotently at startup; admins are granted by default.
// Backstop only — migrations own permission truth (see 00150 + ownership index rule); do NOT add new startup seeders, add a migration.
func seedDashboardReadPermission(ctx context.Context, db *sql.DB, authSvc auth.AuthorizationService) error {
	if _, err := db.ExecContext(ctx,
		`INSERT INTO permissions (name, description)
		 VALUES ('dashboard:read', 'View console money strip and dashboard metrics') ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO role_permissions (role_id, permission_id)
		 SELECT r.id, p.id FROM roles r CROSS JOIN permissions p
		 WHERE r.name = 'admin' AND p.name = 'dashboard:read' ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	return authSvc.Reload()
}

// seedEwaybillWritePermission ensures the ewaybill:write permission exists
// (Spec 22 §2.3 console extend gate). Idempotent startup self-heal; admins
// are granted by default.
// Backstop only — migrations own permission truth (see 00150 + ownership index rule); do NOT add new startup seeders, add a migration.
func seedEwaybillWritePermission(ctx context.Context, db *sql.DB, authSvc auth.AuthorizationService) error {
	if _, err := db.ExecContext(ctx,
		`INSERT INTO permissions (name, description)
		 VALUES ('ewaybill:write', 'Extend and manage e-way bills from the console') ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO role_permissions (role_id, permission_id)
		 SELECT r.id, p.id FROM roles r CROSS JOIN permissions p
		 WHERE r.name = 'admin' AND p.name = 'ewaybill:write' ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	return authSvc.Reload()
}

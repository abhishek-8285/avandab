package config_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"transport-app/internal/config"
)

func TestLoad_DefaultsAndEnv(t *testing.T) {
	t.Run("production env", func(t *testing.T) {
		t.Setenv("APP_ENV", "production")
		t.Setenv("PORT", "9090")
		t.Setenv("MAX_UPLOAD_SIZE", "20")
		t.Setenv("SESSION_MAX_AGE", "48")

		cfg := config.Load()

		if !cfg.IsProduction() || cfg.IsDevelopment() {
			t.Fatalf("expected production environment")
		}

		if cfg.Port != "9090" {
			t.Fatalf("expected port 9090, got %s", cfg.Port)
		}
	})

	t.Run("development default", func(t *testing.T) {
		devCfg := config.Load()
		if !devCfg.IsDevelopment() || devCfg.IsProduction() {
			t.Fatalf("expected development environment default")
		}
	})
}

// TestLoad_SMSProviderConfig pins the SMS gateway adapter env names
// (Plan P2 item 2.5): provider selection plus MSG91 credentials must survive
// the config boundary.
func TestLoad_SMSProviderConfig(t *testing.T) {
	t.Setenv("SMS_PROVIDER", "msg91")
	t.Setenv("SMS_MSG91_AUTH_KEY", "test-authkey")
	t.Setenv("SMS_MSG91_SENDER_ID", "AVNDAB")
	t.Setenv("SMS_MSG91_ROUTE", "4")
	t.Setenv("SMS_MSG91_ENDPOINT", "https://gw.test/api/v5/sms/")

	cfg := config.Load()

	n := cfg.Notify
	if n.SMSProvider != "msg91" {
		t.Fatalf("expected SMSProvider msg91, got %q", n.SMSProvider)
	}
	if n.SMSMSG91AuthKey != "test-authkey" {
		t.Fatalf("expected SMSMSG91AuthKey test-authkey, got %q", n.SMSMSG91AuthKey)
	}
	if n.SMSMSG91SenderID != "AVNDAB" {
		t.Fatalf("expected SMSMSG91SenderID AVNDAB, got %q", n.SMSMSG91SenderID)
	}
	if n.SMSMSG91Route != "4" {
		t.Fatalf("expected SMSMSG91Route 4, got %q", n.SMSMSG91Route)
	}
	if n.SMSMSG91Endpoint != "https://gw.test/api/v5/sms/" {
		t.Fatalf("expected SMSMSG91Endpoint override, got %q", n.SMSMSG91Endpoint)
	}
}

func TestLoad_SMSGatewayConfig(t *testing.T) {
	t.Setenv("SMS_PROVIDER", "avandab")
	t.Setenv("SMS_GATEWAY_URL", "https://sms.avandab.com")
	t.Setenv("SMS_GATEWAY_API_KEY", "gw-key-123")
	t.Setenv("SMS_GATEWAY_SIM_SLOT", "1")

	cfg := config.Load()
	n := cfg.Notify

	if n.SMSProvider != "avandab" {
		t.Fatalf("expected SMSProvider avandab, got %q", n.SMSProvider)
	}
	if n.SMSGatewayURL != "https://sms.avandab.com" {
		t.Fatalf("expected SMSGatewayURL https://sms.avandab.com, got %q", n.SMSGatewayURL)
	}
	if n.SMSGatewayAPIKey != "gw-key-123" {
		t.Fatalf("expected SMSGatewayAPIKey gw-key-123, got %q", n.SMSGatewayAPIKey)
	}
	if n.SMSGatewaySimSlot != "1" {
		t.Fatalf("expected SMSGatewaySimSlot 1, got %q", n.SMSGatewaySimSlot)
	}
}

// TestLoad_SMSTwilioAndFast2SMSConfig verifies that Twilio and Fast2SMS credentials survive
// the config boundary (Plan P2 item 2.5).
func TestLoad_SMSTwilioAndFast2SMSConfig(t *testing.T) {
	t.Setenv("TWILIO_ACCOUNT_SID", "AC_test_123")
	t.Setenv("TWILIO_AUTH_TOKEN", "auth_secret_xyz")
	t.Setenv("TWILIO_FROM_NUMBER", "+15005550006")
	t.Setenv("TWILIO_ENDPOINT", "https://api.twilio.test/messages")
	t.Setenv("FAST2SMS_API_KEY", "fast_key_999")
	t.Setenv("FAST2SMS_SENDER_ID", "FSTSMS")
	t.Setenv("FAST2SMS_ROUTE", "dlt")
	t.Setenv("FAST2SMS_ENDPOINT", "https://fast2sms.test/bulkV2")

	cfg := config.Load()
	n := cfg.Notify

	if n.SMSTwilioAccountSID != "AC_test_123" {
		t.Fatalf("expected SMSTwilioAccountSID AC_test_123, got %q", n.SMSTwilioAccountSID)
	}
	if n.SMSTwilioAuthToken != "auth_secret_xyz" {
		t.Fatalf("expected SMSTwilioAuthToken auth_secret_xyz, got %q", n.SMSTwilioAuthToken)
	}
	if n.SMSTwilioFromNumber != "+15005550006" {
		t.Fatalf("expected SMSTwilioFromNumber +15005550006, got %q", n.SMSTwilioFromNumber)
	}
	if n.SMSTwilioEndpoint != "https://api.twilio.test/messages" {
		t.Fatalf("expected SMSTwilioEndpoint override, got %q", n.SMSTwilioEndpoint)
	}
	if n.SMSFast2SMSAPIKey != "fast_key_999" {
		t.Fatalf("expected SMSFast2SMSAPIKey fast_key_999, got %q", n.SMSFast2SMSAPIKey)
	}
	if n.SMSFast2SMSSenderID != "FSTSMS" {
		t.Fatalf("expected SMSFast2SMSSenderID FSTSMS, got %q", n.SMSFast2SMSSenderID)
	}
	if n.SMSFast2SMSRoute != "dlt" {
		t.Fatalf("expected SMSFast2SMSRoute dlt, got %q", n.SMSFast2SMSRoute)
	}
	if n.SMSFast2SMSEndpoint != "https://fast2sms.test/bulkV2" {
		t.Fatalf("expected SMSFast2SMSEndpoint override, got %q", n.SMSFast2SMSEndpoint)
	}
}

// TestLoad_VideoMediaServerConfig pins the live-stream media server env name
// (Plan P3 item 3.12): StartLivestream may build stream URLs only from this
// configured base; unset keeps streaming fail-closed and unconfigured.
func TestLoad_VideoMediaServerConfig(t *testing.T) {
	t.Setenv("VIDEO_MEDIA_SERVER_URL", "https://media.internal.example")

	cfg := config.Load()
	if cfg.Video.MediaServerURL != "https://media.internal.example" {
		t.Fatalf("expected Video.MediaServerURL from VIDEO_MEDIA_SERVER_URL, got %q", cfg.Video.MediaServerURL)
	}

	t.Setenv("VIDEO_MEDIA_SERVER_URL", "")
	cfg = config.Load()
	if cfg.Video.MediaServerURL != "" {
		t.Fatalf("expected empty Video.MediaServerURL when unset, got %q", cfg.Video.MediaServerURL)
	}
}

func TestValidate_DatabaseURL(t *testing.T) {
	valid := []string{
		"file:transport.db?mode=rwc&cache=shared&_foreign_keys=on&_journal_mode=WAL",
		"file:/abs/path/data.sqlite",
		"file:path.db",
		"transport.db",
		"./uploads/transport.sqlite3",
		"data/transport.db",
		"UPPER.DB",
	}
	for _, raw := range valid {
		cfg := &config.Config{DatabaseURL: raw}
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate(%q) = %v, want nil", raw, err)
		}
	}

	invalid := []string{
		"http://example.com/db.sqlite",
		"postgres://user:pass@host/db",
		"mysql://host/db",
		"notes.txt",
	}
	for _, raw := range invalid {
		cfg := &config.Config{DatabaseURL: raw}
		err := cfg.Validate()
		if err == nil {
			t.Errorf("Validate(%q) = nil, want error", raw)
			continue
		}
		if !strings.Contains(err.Error(), "DATABASE_URL") {
			t.Errorf("Validate(%q) error %q missing key name DATABASE_URL", raw, err)
		}
	}
}

func TestLoad_MaxUploadSizeMalformedKeepsDefault(t *testing.T) {
	t.Setenv("MAX_UPLOAD_SIZE", "not-a-number")

	cfg := config.Load()
	if cfg.MaxUploadSize != int64(10<<20) {
		t.Fatalf("expected default max upload size %d, got %d", int64(10<<20), cfg.MaxUploadSize)
	}
}

func TestValidate_DatabaseDriver(t *testing.T) {
	t.Run("postgres with DSN valid", func(t *testing.T) {
		cfg := &config.Config{
			DatabaseURL: "postgres://user:pass@host/db",
			Database: config.DatabaseConfig{
				Driver: "postgres",
				URL:    "postgres://user:pass@host/db",
			},
		}
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate(postgres DSN) = %v, want nil", err)
		}
	})

	t.Run("postgresql alias accepted", func(t *testing.T) {
		cfg := &config.Config{
			DatabaseURL: "postgres://host/db",
			Database:    config.DatabaseConfig{Driver: "postgresql", URL: "postgres://host/db"},
		}
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate(postgresql) = %v, want nil", err)
		}
	})

	t.Run("postgres without DSN invalid", func(t *testing.T) {
		cfg := &config.Config{Database: config.DatabaseConfig{Driver: "postgres"}}
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "DATABASE_URL") {
			t.Errorf("Validate = %v, want error mentioning DATABASE_URL", err)
		}
	})

	t.Run("unknown driver rejected", func(t *testing.T) {
		cfg := &config.Config{
			DatabaseURL: "file:x.db",
			Database:    config.DatabaseConfig{Driver: "oracle", URL: "file:x.db"},
		}
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "DATABASE_DRIVER") {
			t.Errorf("Validate = %v, want error mentioning DATABASE_DRIVER", err)
		}
	})
}

func TestValidate_CacheDriver(t *testing.T) {
	valid := []string{"none", "memory", "redis", ""}
	for _, driver := range valid {
		cfg := &config.Config{
			DatabaseURL: "transport.db",
			Cache:       config.CacheConfig{Driver: driver, RedisAddr: "localhost:6379"},
		}
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate(cache=%q) = %v, want nil", driver, err)
		}
	}

	cfg := &config.Config{
		DatabaseURL: "transport.db",
		Cache:       config.CacheConfig{Driver: "memcached"},
	}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "CACHE_DRIVER") {
		t.Errorf("Validate(cache=memcached) = %v, want error mentioning CACHE_DRIVER", err)
	}

	cfg = &config.Config{
		DatabaseURL: "transport.db",
		Cache:       config.CacheConfig{Driver: "redis", RedisAddr: ""},
	}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "REDIS_ADDR") {
		t.Errorf("Validate(redis without addr) = %v, want error mentioning REDIS_ADDR", err)
	}
}

func TestLoad_DatabaseAndCacheDefaults(t *testing.T) {
	cfg := config.Load()
	if cfg.Database.Driver != "sqlite" {
		t.Errorf("default DATABASE_DRIVER = %q, want sqlite", cfg.Database.Driver)
	}
	if cfg.DatabaseURL != cfg.Database.URL {
		t.Errorf("DatabaseURL %q must mirror Database.URL %q", cfg.DatabaseURL, cfg.Database.URL)
	}
	if cfg.Cache.Driver != "memory" {
		t.Errorf("default CACHE_DRIVER = %q, want memory", cfg.Cache.Driver)
	}
}

func TestUsingKnownDefaultSecret(t *testing.T) {
	strong := config.Config{CookieSecret: "test-strong-cookie-secret-32bytes!!", APITokenSecret: "test-strong-api-secret-distinct!!!"}
	if strong.UsingKnownDefaultSecret() {
		t.Error("strong distinct secrets must not count as known defaults")
	}
	for name, cfg := range map[string]config.Config{
		"codebase default":   {CookieSecret: "dev-secret-key-change-in-production-32b!", APITokenSecret: "x"},
		"legacy env default": {CookieSecret: "dev-secret-32bytes-for-cookie-signing!", APITokenSecret: "x"},
		"empty api secret":   {CookieSecret: "test-strong-cookie-secret-32bytes!!", APITokenSecret: ""},
	} {
		if !cfg.UsingKnownDefaultSecret() {
			t.Errorf("%s must count as known default secret", name)
		}
	}
}

// TestLoad_MultiTenantDefaultAndOptOut pins the fail-closed SaaS default:
// per-user tenant resolution is on unless a deployment explicitly opts out.
func TestLoad_MultiTenantDefaultAndOptOut(t *testing.T) {
	t.Run("default enabled", func(t *testing.T) {
		t.Setenv("MULTI_TENANT_ENABLED", "")
		cfg := config.Load()
		if !cfg.MultiTenant.Enabled {
			t.Fatal("MULTI_TENANT_ENABLED must default to true (fail-closed SaaS mode)")
		}
	})
	t.Run("explicit opt-out", func(t *testing.T) {
		t.Setenv("MULTI_TENANT_ENABLED", "false")
		cfg := config.Load()
		if cfg.MultiTenant.Enabled {
			t.Fatal("MULTI_TENANT_ENABLED=false must disable per-user resolution")
		}
	})
	t.Run("explicit enable", func(t *testing.T) {
		t.Setenv("MULTI_TENANT_ENABLED", "true")
		cfg := config.Load()
		if !cfg.MultiTenant.Enabled {
			t.Fatal("MULTI_TENANT_ENABLED=true must enable per-user resolution")
		}
	})
}

// TestLoad_WorkerLeaderLockDefaultsByDriver pins the single-node default:
// sqlite runs workers in-process (no DB lease contention) unless explicitly
// opted in; multi-replica engines keep the DB lease lock on.
func TestLoad_WorkerLeaderLockDefaultsByDriver(t *testing.T) {
	t.Run("sqlite defaults off", func(t *testing.T) {
		t.Setenv("DATABASE_DRIVER", "sqlite")
		t.Setenv("DATABASE_URL", "file:test.db")
		os.Unsetenv("WORKER_LEADER_LOCK")
		if config.Load().WorkerLeaderLock {
			t.Fatal("sqlite must default WORKER_LEADER_LOCK off (in-process workers)")
		}
	})
	t.Run("postgres defaults on", func(t *testing.T) {
		t.Setenv("DATABASE_DRIVER", "postgres")
		t.Setenv("DATABASE_URL", "postgres://u:p@127.0.0.1:5432/db?sslmode=disable")
		os.Unsetenv("WORKER_LEADER_LOCK")
		if !config.Load().WorkerLeaderLock {
			t.Fatal("postgres must default WORKER_LEADER_LOCK on")
		}
	})
	t.Run("explicit sqlite opt-in wins", func(t *testing.T) {
		t.Setenv("DATABASE_DRIVER", "sqlite")
		t.Setenv("DATABASE_URL", "file:test.db")
		t.Setenv("WORKER_LEADER_LOCK", "true")
		if !config.Load().WorkerLeaderLock {
			t.Fatal("explicit WORKER_LEADER_LOCK=true must win on sqlite")
		}
	})
}

// TestLoad_ReportWebhookSecret pins the report webhook signing secret env
// (REPORT_WEBHOOK_SECRET with REPORT_DELIVERY_WEBHOOK_SECRET fallback).
func TestLoad_ReportWebhookSecret(t *testing.T) {
	t.Setenv("REPORT_WEBHOOK_SECRET", "whsec-primary")
	t.Setenv("REPORT_DELIVERY_WEBHOOK_SECRET", "")
	if got := config.Load().Notify.ReportWebhookSecret; got != "whsec-primary" {
		t.Fatalf("ReportWebhookSecret = %q, want primary env value", got)
	}

	t.Setenv("REPORT_WEBHOOK_SECRET", "")
	t.Setenv("REPORT_DELIVERY_WEBHOOK_SECRET", "whsec-fallback")
	if got := config.Load().Notify.ReportWebhookSecret; got != "whsec-fallback" {
		t.Fatalf("ReportWebhookSecret = %q, want fallback env value", got)
	}
}

// TestLoad_PayoutSweepDefaults pins the stuck-payout sweep knobs.
func TestLoad_PayoutSweepDefaults(t *testing.T) {
	t.Setenv("PAYOUT_STUCK_AFTER", "")
	t.Setenv("PAYOUT_SWEEP_INTERVAL", "")
	cfg := config.Load()
	if cfg.PayoutStuckAfter != 24*time.Hour {
		t.Fatalf("PayoutStuckAfter default = %s, want 24h", cfg.PayoutStuckAfter)
	}
	if cfg.PayoutSweepInterval != time.Hour {
		t.Fatalf("PayoutSweepInterval default = %s, want 1h", cfg.PayoutSweepInterval)
	}

	t.Setenv("PAYOUT_STUCK_AFTER", "6h")
	t.Setenv("PAYOUT_SWEEP_INTERVAL", "15m")
	cfg = config.Load()
	if cfg.PayoutStuckAfter != 6*time.Hour || cfg.PayoutSweepInterval != 15*time.Minute {
		t.Fatalf("env overrides not applied: %s / %s", cfg.PayoutStuckAfter, cfg.PayoutSweepInterval)
	}
}

// TestLoad_KYCPostTenureRetention pins the published 3-year post-tenure default.
func TestLoad_KYCPostTenureRetention(t *testing.T) {
	t.Setenv("KYC_POST_TENURE_RETENTION", "")
	if got := config.Load().KYCPostTenureRetention; got != 3*365*24*time.Hour {
		t.Fatalf("KYCPostTenureRetention default = %s, want 3y", got)
	}
	t.Setenv("KYC_POST_TENURE_RETENTION", "720h")
	if got := config.Load().KYCPostTenureRetention; got != 30*24*time.Hour {
		t.Fatalf("KYCPostTenureRetention override = %s, want 720h (30d)", got)
	}
}

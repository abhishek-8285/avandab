package main

import (
	"strings"
	"testing"

	"transport-app/internal/config"
)

func TestStartupSecretsError_DevNeedsExplicitOptIn(t *testing.T) {
	cfg := &config.Config{
		AppEnv:         "development",
		CookieSecret:   "dev-secret-32bytes-for-cookie-signing!",
		APITokenSecret: "",
	}
	if err := startupSecretsError(cfg, false); err == nil {
		t.Fatal("expected dev default secrets to be refused without ALLOW_DEV_SECRETS=1")
	}
	if err := startupSecretsError(cfg, true); err != nil {
		t.Fatalf("expected explicit local opt-in to be allowed, got %v", err)
	}
	cfg.APITokenSecret = strings.Repeat("a", 40)
	cfg.CookieSecret = strings.Repeat("b", 40)
	if err := startupSecretsError(cfg, false); err != nil {
		t.Fatalf("expected strong secrets to pass, got %v", err)
	}
}

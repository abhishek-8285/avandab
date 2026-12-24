package handlers

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// TestSplitMount_NoAPIRoutesInWebGroup prevents regressions where JSON /api/*
// endpoints are mounted inside the web RequireAuth redirect group (causing
// 303 /login HTML redirects instead of 401 JSON and breaking Bearer tokens).
func TestSplitMount_NoAPIRoutesInWebGroup(t *testing.T) {
	walk := func(t *testing.T, name string, reg func(chi.Router), wantPrefix string, forbidPrefix string) {
		t.Helper()
		r := chi.NewRouter()
		reg(r)
		count := 0
		err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			count++
			if forbidPrefix != "" && strings.HasPrefix(route, forbidPrefix) {
				t.Errorf("%s registered forbidden route %s %s (prefix %q)", name, method, route, forbidPrefix)
			}
			if wantPrefix != "" && !strings.HasPrefix(route, wantPrefix) {
				t.Errorf("%s registered unexpected route %s %s (want prefix %q)", name, method, route, wantPrefix)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%s walk: %v", name, err)
		}
		if count == 0 {
			t.Fatalf("%s registered 0 routes", name)
		}
	}

	s := &SettlementHandlers{}
	walk(t, "SettlementHandlers.MountAPI", s.MountAPI, "/api/", "")
	walk(t, "SettlementHandlers.MountWeb", s.MountWeb, "", "/api/")

	sap := &SAPHandlers{}
	walk(t, "SAPHandlers.MountAPI", sap.MountAPI, "/api/", "")
	walk(t, "SAPHandlers.MountWeb", sap.MountWeb, "", "/api/")

	c := &ComplianceHandlers{App: &App{}}
	walk(t, "ComplianceHandlers.MountAPI", c.MountAPI, "/api/", "")
	walk(t, "ComplianceHandlers.MountWeb", c.MountWeb, "", "/api/")

	a := &AccountingHandlers{}
	walk(t, "AccountingHandlers.Mount", a.Mount, "/api/", "")

	d := &DocumentHandlers{}
	walk(t, "DocumentHandlers.Mount", d.Mount, "/api/", "")

	f := &FilesAPIHandlers{}
	walk(t, "FilesAPIHandlers.Mount", f.Mount, "/api/", "")
}

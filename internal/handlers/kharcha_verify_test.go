package handlers

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	_ "modernc.org/sqlite"

	"transport-app/internal/service"
)

func TestOCRExtractMissingExpenseReturns404(t *testing.T) {
	db, err := sql.Open("sqlite", "file:ocr-missing?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE driver_expenses (
		id TEXT PRIMARY KEY, tenant_id TEXT, driver_id TEXT, trip_id TEXT,
		category TEXT, amount REAL, latitude REAL, longitude REAL, receipt_url TEXT
	)`); err != nil {
		t.Fatal(err)
	}

	h := NewKharchaVerifyHandlers(nil, service.NewKharchaVerifyService(db, nil, nil))
	r := chi.NewRouter()
	r.Post("/api/expenses/{id}/ocr", h.OCRExtract)

	req := httptest.NewRequest(http.MethodPost, "/api/expenses/does-not-exist/ocr", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Fatalf("missing expense OCR status = %d, want 404; body=%s", w.Code, w.Body.String())
	}
}

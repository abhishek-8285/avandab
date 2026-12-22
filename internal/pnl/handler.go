package pnl

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/auth"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

func RegisterRoutes(r chi.Router, service *Service, authSrv auth.AuthorizationService) {
	r.With(middleware.RequirePermission(authSrv, "trips", "read")).Get("/api/v1/trips/{id}/pnl", func(w http.ResponseWriter, req *http.Request) {
		result, err := service.Calculate(req.Context(), chi.URLParam(req, "id"))
		if err != nil {
			http.Error(w, `{"error":"trip P&L unavailable"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	})
}

// RegisterRollupAIRoutes mounts the dimension rollups and AI report endpoints.
// Every route reuses the existing pnl:read / pnl:write permissions.
func RegisterRollupAIRoutes(r chi.Router, rollups *RollupService, ai *AIService, authSrv auth.AuthorizationService) {
	read := middleware.RequirePermission(authSrv, "pnl", "read")
	write := middleware.RequirePermission(authSrv, "pnl", "write")

	r.With(read).Get("/api/v1/pnl/rollups", func(w http.ResponseWriter, req *http.Request) {
		from, to, err := rangeFromQuery(req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		dim := Dimension(strings.ToLower(req.URL.Query().Get("dimension")))
		if dim == "" {
			dim = DimensionRoute
		}
		rows, err := rollups.Totals(req.Context(), tenantFrom(req.Context()), dim, from, to)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to read P&L rollups"})
			return
		}
		summary, _ := rollups.Summary(req.Context(), tenantFrom(req.Context()), from, to)
		writeJSON(w, http.StatusOK, map[string]any{
			"dimension": dim, "from": from.Format("2006-01-02"), "to": to.Format("2006-01-02"),
			"rows": rows, "summary": summary,
		})
	})

	r.With(write).Post("/api/v1/pnl/rollups/refresh", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			From string `json:"from"`
			To   string `json:"to"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		from, to, err := rangeFromValues(body.From, body.To)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		res, err := rollups.Refresh(req.Context(), tenantFrom(req.Context()), from, to)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to refresh P&L rollups"})
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	r.With(read).Get("/api/v1/pnl/ai-reports", func(w http.ResponseWriter, req *http.Request) {
		reports, err := ai.List(req.Context(), tenantFrom(req.Context()), req.URL.Query().Get("status"), 50, 0)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list AI reports"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"reports": reports})
	})

	r.With(write).Post("/api/v1/pnl/ai-reports", func(w http.ResponseWriter, req *http.Request) {
		var in GenerateReportInput
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		_, requester := sessionIdentity(req.Context())
		rep, err := ai.Generate(req.Context(), tenantFrom(req.Context()), in, requester)
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, ErrAIReportInvalid) {
				status = http.StatusBadRequest
			}
			writeJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, rep)
	})

	r.With(read).Get("/api/v1/pnl/ai-reports/{id}", func(w http.ResponseWriter, req *http.Request) {
		rep, err := ai.Get(req.Context(), tenantFrom(req.Context()), chi.URLParam(req, "id"))
		if err != nil {
			writeAIReportError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rep)
	})

	r.With(write).Post("/api/v1/pnl/ai-reports/{id}/approve", func(w http.ResponseWriter, req *http.Request) {
		_, admin := sessionIdentity(req.Context())
		rep, err := ai.Approve(req.Context(), tenantFrom(req.Context()), chi.URLParam(req, "id"), admin)
		if err != nil {
			writeAIReportError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rep)
	})

	r.With(write).Post("/api/v1/pnl/ai-reports/{id}/reject", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Reason string `json:"reason"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		_, admin := sessionIdentity(req.Context())
		rep, err := ai.Reject(req.Context(), tenantFrom(req.Context()), chi.URLParam(req, "id"), admin, body.Reason)
		if err != nil {
			writeAIReportError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rep)
	})
}

func writeAIReportError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrAIReportNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "report not found"})
	case errors.Is(err, ErrAIReportNotPending):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, ErrAIReportInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "AI report request failed"})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func tenantFrom(ctx context.Context) string {
	return string(shared.TenantIDFromContext(ctx))
}

func rangeFromQuery(r *http.Request) (time.Time, time.Time, error) {
	return rangeFromValues(r.URL.Query().Get("from"), r.URL.Query().Get("to"))
}

func rangeFromValues(fromStr, toStr string) (time.Time, time.Time, error) {
	now := time.Now()
	to := now
	from := now.AddDate(0, 0, -30)
	var err error
	if fromStr != "" {
		if from, err = time.Parse("2006-01-02", fromStr); err != nil {
			return time.Time{}, time.Time{}, errors.New("invalid from date, use YYYY-MM-DD")
		}
	}
	if toStr != "" {
		if to, err = time.Parse("2006-01-02", toStr); err != nil {
			return time.Time{}, time.Time{}, errors.New("invalid to date, use YYYY-MM-DD")
		}
	}
	if to.Before(from) {
		return time.Time{}, time.Time{}, errors.New("to must be >= from")
	}
	return from, to, nil
}

func sessionIdentity(ctx context.Context) (string, string) {
	if session, ok := ctx.Value(auth.ContextUser).(*auth.SessionData); ok && session != nil {
		name := session.Name
		if name == "" {
			name = session.UserID
		}
		return session.UserID, name
	}
	return "", ""
}

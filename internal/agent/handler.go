package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/auth"
)

// Handler exposes the agent over HTTP.
type Handler struct {
	orch        *Orchestrator
	env         *ToolEnv
	permChecker PermissionChecker
}

func NewHandler(orch *Orchestrator, env *ToolEnv) *Handler {
	return &Handler{orch: orch, env: env}
}

// WithPermissionChecker sets the RBAC checker enforced for permission-gated
// tools. Without it, gated tools fail closed (read-only assistant).
func (h *Handler) WithPermissionChecker(pc PermissionChecker) *Handler {
	h.permChecker = pc
	return h
}

// RegisterRoutes mounts the agent chat endpoint on a chi router.
// Callers choose the auth middleware: session (web) or bearer (API).
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Post("/assistant/chat", h.handleChat)
}

// RegisterAPIRoute mounts only the API endpoint (for bearer-token groups).
func (h *Handler) RegisterAPIRoute(r chi.Router) {
	r.Post("/api/agent/chat", h.handleChat)
}

type agentChatRequest struct {
	Messages []Message `json:"messages"`
}

func (h *Handler) handleChat(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	session, ok := r.Context().Value(auth.ContextUser).(*auth.SessionData)
	if !ok || session == nil {
		writeErr(w, http.StatusUnauthorized, "authentication required")
		return
	}
	// The agent's read tools expose customer contact details, revenue and
	// unpaid invoices, so chat is staff-only. Deny explicitly and fail closed
	// on unknown roles (driver accounts exist via the mobile API).
	switch session.Role {
	case "admin", "org_admin", "dispatcher", "accountant":
		// trusted staff roles
	default:
		writeErr(w, http.StatusForbidden, "insufficient permissions for the assistant")
		return
	}

	userID, operatorName := session.UserID, session.Name
	if operatorName == "" {
		operatorName = "API user " + userID
	}
	// Identity travels per-request via context, never via shared state.
	ctx := context.WithValue(r.Context(), userIDCtxKey, userID)
	ctx = context.WithValue(ctx, userNameCtxKey, operatorName)
	if h.permChecker != nil {
		ctx = WithPermissionChecker(ctx, h.permChecker)
	}

	var req agentChatRequest
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	defer func() { _ = r.Body.Close() }()

	if err := json.Unmarshal(body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if len(req.Messages) == 0 {
		writeErr(w, http.StatusBadRequest, "messages are required")
		return
	}
	// Never trust client-supplied roles or tool metadata: rebuild history
	// server-side as plain user/assistant text so injected system/tool turns
	// cannot reach the model.
	history, err := buildChatHistory(req.Messages)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	answer, episodeID, err := h.orch.Handle(ctx, history, userID, operatorName)
	if err != nil {
		// Never leak provider/DB internals to the client.
		slog.ErrorContext(ctx, "assistant: request failed",
			slog.String("episode_id", episodeID),
			slog.String("user_id", userID),
			slog.Any("error", err))
		if errors.Is(err, ErrLLMUnavailable) {
			writeErr(w, http.StatusServiceUnavailable, "assistant AI service is temporarily unavailable or not configured")
			return
		}
		writeErr(w, http.StatusInternalServerError, "assistant request failed, please try again")
		return
	}

	json.NewEncoder(w).Encode(map[string]any{
		"reply":      answer,
		"operator":   operatorName,
		"episode_id": episodeID,
	})
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// buildChatHistory validates client messages and keeps only plain-text
// user/assistant turns. The system prompt is added by the agent, never here.
func buildChatHistory(in []Message) ([]Message, error) {
	out := make([]Message, 0, len(in))
	for _, m := range in {
		if m.Role != "user" && m.Role != "assistant" {
			return nil, fmt.Errorf("invalid message role %q (only user and assistant allowed)", m.Role)
		}
		if len(m.ToolCalls) != 0 || m.ToolCallID != "" || m.Name != "" || m.FinishReason != "" {
			return nil, fmt.Errorf("message contains non-text fields")
		}
		out = append(out, Message{Role: m.Role, Content: m.Content})
	}
	return out, nil
}

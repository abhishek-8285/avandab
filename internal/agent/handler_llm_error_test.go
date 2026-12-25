package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"transport-app/internal/auth"
)

type errCompleter struct {
	err error
}

func (e errCompleter) Complete(context.Context, []Message, []Tool) (Message, error) {
	return Message{}, e.err
}

func TestHandleChat_LLMUnavailableReturns503WithoutLeaking(t *testing.T) {
	cases := []struct {
		name       string
		client     Completer
		wantStatus int
	}{
		{
			name:       "missing api key",
			client:     NewClient("", "http://127.0.0.1:1", "test-model"),
			wantStatus: http.StatusServiceUnavailable,
		},
		{
			name: "upstream 401 unauthorized",
			client: func() Completer {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"error":"secret-upstream-detail"}`))
				}))
				t.Cleanup(srv.Close)
				return NewClient("bad-key", srv.URL, "test-model")
			}(),
			wantStatus: http.StatusServiceUnavailable,
		},
		{
			name:       "unexpected internal error stays 500",
			client:     errCompleter{err: errors.New("boom internal")},
			wantStatus: http.StatusInternalServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orch := NewOrchestrator(tc.client, &ToolEnv{}, nil, 2)
			orch.AddAgent(&SubAgent{Name: "ops", Description: "ops", SystemPrompt: "ops"})
			h := NewHandler(orch, &ToolEnv{})

			body, _ := json.Marshal(agentChatRequest{Messages: []Message{{Role: "user", Content: "status"}}})
			req := httptest.NewRequest(http.MethodPost, "/assistant/chat", bytes.NewReader(body))
			ctx := context.WithValue(req.Context(), auth.ContextUser, &auth.SessionData{UserID: "u1", Role: "admin", Name: "Admin"})
			rec := httptest.NewRecorder()

			h.handleChat(rec, req.WithContext(ctx))

			if rec.Code != tc.wantStatus {
				t.Fatalf("got status %d, want %d (body: %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if bytes.Contains(rec.Body.Bytes(), []byte("secret-upstream-detail")) || bytes.Contains(rec.Body.Bytes(), []byte("bad-key")) {
				t.Fatalf("response leaked upstream secret: %s", rec.Body.String())
			}
		})
	}
}

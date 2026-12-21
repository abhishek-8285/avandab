package epod

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Summarizer is the optional LLM client. Implementations must be safe to call
// with a deadline; Assist never retries.
type Summarizer interface {
	Summarize(ctx context.Context, prompt string) (string, error)
}

// ProposalGate is the existing admin approval gate. SubmitProposal queues an
// action for a human decision and returns its id; it must never execute.
type ProposalGate interface {
	SubmitProposal(ctx context.Context, p Proposal) (string, error)
}

// Proposal is a queued, human-decided action. The AI only fills this in.
type Proposal struct {
	ExceptionID      string          `json:"exception_id"`
	ToolName         string          `json:"tool_name"`
	Action           string          `json:"action"`
	Reason           string          `json:"reason"`
	Summary          string          `json:"summary"`
	ArgsJSON         json.RawMessage `json:"args"`
	PermissionScope  string          `json:"permission_scope"`
	PermissionAction string          `json:"permission_action"`
}

// Assist is the optional AI layer. It can summarize an exception and submit a
// resolution proposal to the approval gate - it holds no Repository or
// Service reference, so it structurally cannot resolve anything itself.
// Unconfigured means unavailable, not a silent no-op: every entry point returns
// ErrAIUnavailable so callers fail closed.
type Assist struct {
	summarizer Summarizer
	gate       ProposalGate
}

func NewAssist(summarizer Summarizer, gate ProposalGate) *Assist {
	return &Assist{summarizer: summarizer, gate: gate}
}

func (a *Assist) configured() bool {
	return a != nil && a.summarizer != nil && a.gate != nil
}

// Summarize asks the LLM for a short, evidence-grounded explanation.
func (a *Assist) Summarize(ctx context.Context, ex Exception) (string, error) {
	if !a.configured() {
		return "", ErrAIUnavailable
	}
	prompt := fmt.Sprintf(`You are an ePOD exception assistant. Summarize the exception below in at most 3 sentences.
State what is wrong, who is accountable (%s) and what evidence supports it. Do not invent facts.
exception_type: %s
severity: %s
assigned_to: %s
status: %s
trip_id: %s
stop_id: %s
evidence_json: %s`, ex.AssignedTo, ex.Type, ex.Severity, ex.AssignedTo, ex.Status,
		ex.TripID, ex.StopID, ex.EvidenceJSON)
	summary, err := a.summarizer.Summarize(ctx, prompt)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(summary), nil
}

// Propose submits a resolution suggestion to the approval gate. It validates
// the action but never applies it: a human admin decides in the existing
// approval queue.
func (a *Assist) Propose(ctx context.Context, ex Exception, action, reason string) (string, error) {
	if !a.configured() {
		return "", ErrAIUnavailable
	}
	if _, ok := resolutionStatus[action]; !ok {
		return "", fmt.Errorf("%w: %q", ErrInvalidAction, action)
	}
	args, err := json.Marshal(map[string]string{
		"exception_id": ex.ID,
		"action":       action,
		"reason":       reason,
	})
	if err != nil {
		return "", err
	}
	return a.gate.SubmitProposal(ctx, Proposal{
		ExceptionID:      ex.ID,
		ToolName:         "resolve_epod_exception",
		Action:           action,
		Reason:           reason,
		Summary:          fmt.Sprintf("ePOD %s exception %s on stop %s: propose %s", ex.Severity, ex.Type, ex.StopID, action),
		ArgsJSON:         args,
		PermissionScope:  "trips",
		PermissionAction: "update",
	})
}

// SummarizerFunc adapts a function to Summarizer (wiring keeps epod free of
// the concrete agent client).
type SummarizerFunc func(ctx context.Context, prompt string) (string, error)

func (f SummarizerFunc) Summarize(ctx context.Context, prompt string) (string, error) {
	return f(ctx, prompt)
}

// ProposalGateFunc adapts a function to ProposalGate.
type ProposalGateFunc func(ctx context.Context, p Proposal) (string, error)

func (f ProposalGateFunc) SubmitProposal(ctx context.Context, p Proposal) (string, error) {
	return f(ctx, p)
}

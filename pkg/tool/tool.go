package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Shonei/agents/pkg/core"
)

// ErrAborted signals that a tool approval gate aborted the turn.
var ErrAborted = errors.New("tool execution aborted")

// ApprovalDecision represents the outcome of a tool approval prompt.
type ApprovalDecision int

const (
	ApprovalDeny ApprovalDecision = iota
	ApprovalAllow
	ApprovalAbort
)

// ApprovalRequest describes a pending side-effecting tool action.
type ApprovalRequest struct {
	SessionID  string          `json:"session_id"`
	ToolCallID string          `json:"tool_call_id"`
	ToolName   string          `json:"tool_name"`
	Input      json.RawMessage `json:"input,omitempty"`
	Summary    string          `json:"summary"`
	Details    map[string]any  `json:"details,omitempty"`
}

// ApprovalGate decides whether a side-effecting tool action may proceed.
// CLI implementations can prompt stdin; API implementations can await an HTTP
// callback; autonomous subagents can enforce policy automatically.
type ApprovalGate interface {
	Approve(ctx context.Context, req ApprovalRequest) (ApprovalDecision, error)
}

// ApprovalGateFunc adapts a function to ApprovalGate.
type ApprovalGateFunc func(ctx context.Context, req ApprovalRequest) (ApprovalDecision, error)

// Approve invokes f.
func (f ApprovalGateFunc) Approve(ctx context.Context, req ApprovalRequest) (ApprovalDecision, error) {
	return f(ctx, req)
}

// AutoApproveGate approves every request without blocking.
type AutoApproveGate struct{}

// Approve always returns ApprovalAllow.
func (AutoApproveGate) Approve(context.Context, ApprovalRequest) (ApprovalDecision, error) {
	return ApprovalAllow, nil
}

// DenyAllGate denies every request without blocking.
type DenyAllGate struct{}

// Approve always returns ApprovalDeny.
func (DenyAllGate) Approve(context.Context, ApprovalRequest) (ApprovalDecision, error) {
	return ApprovalDeny, nil
}

// Env carries execution context and scoped services into a Tool.Execute call.
type Env struct {
	SessionID string
	WorkDir   string
	Sink      core.EventSink
	Approval  ApprovalGate
	Values    map[string]any
}

// RequestApproval asks the configured ApprovalGate for permission.
// If no ApprovalGate is configured, it defaults to ApprovalAllow.
func (e Env) RequestApproval(ctx context.Context, req ApprovalRequest) (ApprovalDecision, error) {
	if e.Approval == nil {
		return ApprovalAllow, nil
	}

	if req.SessionID == "" {
		req.SessionID = e.SessionID
	}

	return e.Approval.Approve(ctx, req)
}

// Tool is the core interface for every local tool in v2.
type Tool interface {
	Definition() core.ToolDefinition
	Execute(ctx context.Context, env Env, input json.RawMessage) (core.ToolResult, error)
}

// FuncTool wraps a plain function as a Tool.
type FuncTool struct {
	def core.ToolDefinition
	fn  func(ctx context.Context, env Env, input json.RawMessage) (core.ToolResult, error)
}

// NewFuncTool creates a Tool from a definition and handler function.
func NewFuncTool(
	def core.ToolDefinition,
	fn func(ctx context.Context, env Env, input json.RawMessage) (core.ToolResult, error),
) *FuncTool {
	return &FuncTool{def: def, fn: fn}
}

// Definition returns the tool definition.
func (f *FuncTool) Definition() core.ToolDefinition {
	return f.def
}

// Execute calls the wrapped handler.
func (f *FuncTool) Execute(ctx context.Context, env Env, input json.RawMessage) (core.ToolResult, error) {
	return f.fn(ctx, env, input)
}

// NewTypedTool creates a Tool that automatically unmarshals input JSON into T.
func NewTypedTool[T any](
	name, description string,
	schema map[string]any,
	fn func(ctx context.Context, env Env, args T) (core.ToolResult, error),
) Tool {
	return NewFuncTool(
		core.ToolDefinition{
			Name:        name,
			Description: description,
			InputSchema: schema,
		},
		func(ctx context.Context, env Env, raw json.RawMessage) (core.ToolResult, error) {
			var args T
			if len(raw) > 0 {
				if err := json.Unmarshal(raw, &args); err != nil {
					return core.ToolResult{
						Content: fmt.Sprintf("invalid tool arguments: %v", err),
						IsError: true,
					}, nil
				}
			}

			return fn(ctx, env, args)
		},
	)
}

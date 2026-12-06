package runtime

import (
	"context"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/tool"
)

// ModelCallContext is passed to BeforeModel and AfterModel middleware hooks.
type ModelCallContext struct {
	SessionID string
	Step      int
	Request   *core.ModelRequest
	Response  *core.ModelResponse
	LastUsage core.Usage
	// SetHistory replaces the session's conversation history (used e.g. by compaction middleware).
	SetHistory func(msgs []core.Message)
}

// ToolCallContext is passed to BeforeTool and AfterTool middleware hooks.
type ToolCallContext struct {
	SessionID string
	Step      int
	Call      core.ToolUseBlock
	Outcome   *tool.CallOutcome
}

// Middleware plugs into the core agent loop around model and tool calls.
type Middleware interface {
	BeforeModel(ctx context.Context, mctx *ModelCallContext) error
	AfterModel(ctx context.Context, mctx *ModelCallContext) error
	BeforeTool(ctx context.Context, tctx *ToolCallContext) error
	AfterTool(ctx context.Context, tctx *ToolCallContext) error
}

// Hooks is a convenient Middleware implementation with optional function fields.
type Hooks struct {
	OnBeforeModel func(ctx context.Context, mctx *ModelCallContext) error
	OnAfterModel  func(ctx context.Context, mctx *ModelCallContext) error
	OnBeforeTool  func(ctx context.Context, tctx *ToolCallContext) error
	OnAfterTool   func(ctx context.Context, tctx *ToolCallContext) error
}

// BeforeModel invokes OnBeforeModel if set.
func (h Hooks) BeforeModel(ctx context.Context, mctx *ModelCallContext) error {
	if h.OnBeforeModel != nil {
		return h.OnBeforeModel(ctx, mctx)
	}

	return nil
}

// AfterModel invokes OnAfterModel if set.
func (h Hooks) AfterModel(ctx context.Context, mctx *ModelCallContext) error {
	if h.OnAfterModel != nil {
		return h.OnAfterModel(ctx, mctx)
	}

	return nil
}

// BeforeTool invokes OnBeforeTool if set.
func (h Hooks) BeforeTool(ctx context.Context, tctx *ToolCallContext) error {
	if h.OnBeforeTool != nil {
		return h.OnBeforeTool(ctx, tctx)
	}

	return nil
}

// AfterTool invokes OnAfterTool if set.
func (h Hooks) AfterTool(ctx context.Context, tctx *ToolCallContext) error {
	if h.OnAfterTool != nil {
		return h.OnAfterTool(ctx, tctx)
	}

	return nil
}

package subagent

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/tool"
)

const (
	ToolSpawnSubagent  = "spawn_subagent"
	ToolSendToSubagent = "send_to_subagent"
	ToolWaitSubagents  = "wait_subagents"
	ToolListSubagents  = "list_subagents"
	ToolStopSubagent   = "stop_subagent"
)

// RegisterOrchestratorTools registers the full subagent orchestration toolset
// on an orchestrator session's tool registry.
func RegisterOrchestratorTools(reg *tool.Registry, mgr *Manager) {
	if reg == nil || mgr == nil {
		return
	}

	reg.Register(newSpawnTool(mgr))
	reg.Register(newSendTool(mgr))
	reg.Register(newWaitTool(mgr))
	reg.Register(newListTool(mgr))
	reg.Register(newStopTool(mgr))
}

func newSpawnTool(mgr *Manager) tool.Tool {
	type args struct {
		Profile      string `json:"profile,omitempty"`
		Role         string `json:"role,omitempty"`
		Prompt       string `json:"prompt"`
		SystemPrompt string `json:"system_prompt,omitempty"`
		KeepAlive    *bool  `json:"keep_alive,omitempty"`
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"profile":       map[string]any{"type": "string", "description": "Optional registered subagent profile name."},
			"role":          map[string]any{"type": "string", "description": "Short role label for this worker (e.g. 'researcher', 'coder')."},
			"prompt":        map[string]any{"type": "string", "description": "Initial task instructions for the subagent."},
			"system_prompt": map[string]any{"type": "string", "description": "Optional system prompt override for this subagent."},
			"keep_alive":    map[string]any{"type": "boolean", "description": "Keep subagent alive for follow-up messages after its turn (default true)."},
		},
		"required": []string{"prompt"},
	}

	return tool.NewTypedTool[args](
		ToolSpawnSubagent,
		"Spawn an asynchronous subagent running in the background. Returns its ID and status immediately. Subagents automatically notify you when they complete or fail, so you can continue chatting with the user without blocking on wait_subagents unless you need results before proceeding.",
		schema,
		func(ctx context.Context, _ tool.Env, in args) (core.ToolResult, error) {
			handle, err := mgr.Spawn(ctx, SpawnSpec{
				Profile:      in.Profile,
				Role:         in.Role,
				Prompt:       in.Prompt,
				SystemPrompt: in.SystemPrompt,
				KeepAlive:    in.KeepAlive,
			})
			if err != nil {
				return core.ToolResult{Content: fmt.Sprintf("spawn failed: %v", err), IsError: true}, nil
			}

			return marshalResult(handle), nil
		},
	)
}

func newSendTool(mgr *Manager) tool.Tool {
	type args struct {
		ID        string `json:"id"`
		Message   string `json:"message"`
		Interrupt bool   `json:"interrupt,omitempty"`
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":        map[string]any{"type": "string", "description": "Target subagent ID."},
			"message":   map[string]any{"type": "string", "description": "Message or new context to deliver to the subagent."},
			"interrupt": map[string]any{"type": "boolean", "description": "If true and the subagent is running, immediately cancel its current step and redirect it."},
		},
		"required": []string{"id", "message"},
	}

	return tool.NewTypedTool[args](
		ToolSendToSubagent,
		"Send a follow-up message or steering instruction to a running or waiting subagent.",
		schema,
		func(_ context.Context, _ tool.Env, in args) (core.ToolResult, error) {
			if err := mgr.Send(in.ID, in.Message, in.Interrupt); err != nil {
				return core.ToolResult{Content: fmt.Sprintf("send failed: %v", err), IsError: true}, nil
			}

			return core.ToolResult{Content: fmt.Sprintf("message delivered to subagent %s", in.ID)}, nil
		},
	)
}

func newWaitTool(mgr *Manager) tool.Tool {
	type args struct {
		IDs  []string `json:"ids,omitempty"`
		Mode string   `json:"mode,omitempty"` // "any" (default) or "all"
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"ids": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Optional list of subagent IDs to wait on. Empty means all subagents.",
			},
			"mode": map[string]any{
				"type":        "string",
				"enum":        []string{"any", "all"},
				"description": "'any' waits for the next message from any matching subagent; 'all' waits until all matching subagents finish their current turn.",
			},
		},
	}

	return tool.NewTypedTool[args](
		ToolWaitSubagents,
		"Block until subagent(s) reply or finish. Only call this when you must have the results before responding; otherwise let subagents run in the background and auto-notify you on completion.",
		schema,
		func(ctx context.Context, _ tool.Env, in args) (core.ToolResult, error) {
			if in.Mode == "all" {
				handles, err := mgr.WaitAll(ctx, in.IDs...)
				if err != nil {
					return core.ToolResult{}, err
				}

				return marshalResult(handles), nil
			}

			msg, err := mgr.Wait(ctx, in.IDs...)
			if err != nil {
				return core.ToolResult{}, err
			}

			return marshalResult(msg), nil
		},
	)
}

func newListTool(mgr *Manager) tool.Tool {
	schema := map[string]any{
		"type":       "object",
		"properties": map[string]any{},
	}

	return tool.NewTypedTool[struct{}](
		ToolListSubagents,
		"List all spawned subagents and their live status.",
		schema,
		func(_ context.Context, _ tool.Env, _ struct{}) (core.ToolResult, error) {
			return marshalResult(mgr.List()), nil
		},
	)
}

func newStopTool(mgr *Manager) tool.Tool {
	type args struct {
		ID  string `json:"id,omitempty"`
		All bool   `json:"all,omitempty"`
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":  map[string]any{"type": "string", "description": "Subagent ID to stop."},
			"all": map[string]any{"type": "boolean", "description": "If true, stop all running subagents."},
		},
	}

	return tool.NewTypedTool[args](
		ToolStopSubagent,
		"Stop one subagent by ID or stop all subagents.",
		schema,
		func(_ context.Context, _ tool.Env, in args) (core.ToolResult, error) {
			if in.All {
				mgr.StopAll()

				return core.ToolResult{Content: "all subagents stopped"}, nil
			}
			if in.ID == "" {
				return core.ToolResult{Content: "either 'id' or 'all: true' is required", IsError: true}, nil
			}
			if err := mgr.Stop(in.ID); err != nil {
				return core.ToolResult{Content: fmt.Sprintf("stop failed: %v", err), IsError: true}, nil
			}

			return core.ToolResult{Content: fmt.Sprintf("subagent %s stopped", in.ID)}, nil
		},
	)
}

func marshalResult(v any) core.ToolResult {
	b, err := json.Marshal(v)
	if err != nil {
		return core.ToolResult{Content: fmt.Sprintf("marshal error: %v", err), IsError: true}
	}

	return core.ToolResult{Content: string(b)}
}

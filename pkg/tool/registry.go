package tool

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/Shonei/agents/pkg/core"
)

// Registry is a thread-safe collection of registered local tools.
type Registry struct {
	mu    sync.RWMutex
	tools map[string]Tool
}

// NewRegistry creates an empty Registry optionally seeded with tools.
func NewRegistry(tools ...Tool) *Registry {
	r := &Registry{
		tools: make(map[string]Tool, len(tools)),
	}

	for _, t := range tools {
		r.Register(t)
	}

	return r
}

// Register adds or replaces a tool by its Definition().Name.
func (r *Registry) Register(t Tool) {
	if t == nil {
		return
	}

	name := t.Definition().Name
	if name == "" {
		return
	}

	r.mu.Lock()
	r.tools[name] = t
	r.mu.Unlock()
}

// Unregister removes a tool by name.
func (r *Registry) Unregister(name string) {
	r.mu.Lock()
	delete(r.tools, name)
	r.mu.Unlock()
}

// Get looks up a tool by name.
func (r *Registry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	t, ok := r.tools[name]
	r.mu.RUnlock()

	return t, ok
}

// Definitions returns all registered tool definitions sorted deterministically by name.
func (r *Registry) Definitions() []core.ToolDefinition {
	r.mu.RLock()
	defs := make([]core.ToolDefinition, 0, len(r.tools))
	for _, t := range r.tools {
		defs = append(defs, t.Definition())
	}
	r.mu.RUnlock()

	sort.Slice(defs, func(i, j int) bool {
		return defs[i].Name < defs[j].Name
	})

	return defs
}

// Subset returns a new Registry containing only the named tools (ignoring missing names).
func (r *Registry) Subset(names ...string) *Registry {
	r.mu.RLock()
	defer r.mu.RUnlock()

	sub := NewRegistry()
	for _, name := range names {
		if t, ok := r.tools[name]; ok {
			sub.tools[name] = t
		}
	}

	return sub
}

// Clone returns a shallow copy of the Registry.
func (r *Registry) Clone() *Registry {
	r.mu.RLock()
	defer r.mu.RUnlock()

	cp := NewRegistry()
	for k, v := range r.tools {
		cp.tools[k] = v
	}

	return cp
}

// CallOutcome pairs a single ToolUseBlock with its executed ToolResult and error.
type CallOutcome struct {
	Call   core.ToolUseBlock
	Result core.ToolResult
	Err    error
}

// Executor runs batches of tool calls with bounded concurrency while preserving
// deterministic result ordering and clean cancellation semantics.
type Executor struct {
	Registry       *Registry
	MaxConcurrency int
}

// NewExecutor creates an Executor for the given Registry.
func NewExecutor(reg *Registry, maxConcurrency int) *Executor {
	if maxConcurrency <= 0 {
		maxConcurrency = 8
	}

	return &Executor{
		Registry:       reg,
		MaxConcurrency: maxConcurrency,
	}
}

// ExecuteOne runs a single tool call against the registry.
func (e *Executor) ExecuteOne(ctx context.Context, env Env, call core.ToolUseBlock) CallOutcome {
	if ctx.Err() != nil {
		return CallOutcome{
			Call: call,
			Result: core.ToolResult{
				Content: "tool execution interrupted",
				IsError: true,
			},
			Err: ctx.Err(),
		}
	}

	if e.Registry == nil {
		return CallOutcome{
			Call: call,
			Result: core.ToolResult{
				Content: fmt.Sprintf("tool %q not found: no registry configured", call.Name),
				IsError: true,
			},
		}
	}

	t, ok := e.Registry.Get(call.Name)
	if !ok {
		return CallOutcome{
			Call: call,
			Result: core.ToolResult{
				Content: fmt.Sprintf("unknown tool %q", call.Name),
				IsError: true,
			},
		}
	}

	res, err := t.Execute(ctx, env, call.Input)
	if err != nil {
		if errors.Is(err, ErrAborted) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			if res.Content == "" {
				res.Content = fmt.Sprintf("tool execution interrupted: %v", err)
			}
			res.IsError = true

			return CallOutcome{Call: call, Result: res, Err: err}
		}

		// Standard tool errors are returned to the LLM as error tool_results so it can recover.
		return CallOutcome{
			Call: call,
			Result: core.ToolResult{
				Content: fmt.Sprintf("tool error: %v", err),
				IsError: true,
			},
		}
	}

	return CallOutcome{Call: call, Result: res}
}

// ExecuteBatch runs all calls concurrently (up to MaxConcurrency) and returns
// outcomes in the exact same order as calls.
func (e *Executor) ExecuteBatch(ctx context.Context, env Env, calls []core.ToolUseBlock) []CallOutcome {
	outcomes := make([]CallOutcome, len(calls))
	if len(calls) == 0 {
		return outcomes
	}

	if len(calls) == 1 || e.MaxConcurrency == 1 {
		for i, c := range calls {
			outcomes[i] = e.ExecuteOne(ctx, env, c)
		}

		return outcomes
	}

	sem := make(chan struct{}, e.MaxConcurrency)
	var wg sync.WaitGroup

	for i, c := range calls {
		wg.Add(1)
		go func(idx int, call core.ToolUseBlock) {
			defer wg.Done()

			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outcomes[idx] = CallOutcome{
					Call: call,
					Result: core.ToolResult{
						Content: "tool execution interrupted",
						IsError: true,
					},
					Err: ctx.Err(),
				}

				return
			}

			outcomes[idx] = e.ExecuteOne(ctx, env, call)
		}(i, c)
	}

	wg.Wait()

	return outcomes
}

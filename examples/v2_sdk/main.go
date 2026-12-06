package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/middleware"
	"github.com/Shonei/agents/pkg/provider/gemini"
	"github.com/Shonei/agents/pkg/runtime"
	"github.com/Shonei/agents/pkg/skill"
	"github.com/Shonei/agents/pkg/subagent"
	"github.com/Shonei/agents/pkg/tool"
)

// Example wiring of the v2 SDK showing:
// - Pluggable event sink (usable by CLI or SSE/WS API)
// - Progressive-disclosure skills
// - Async subagent orchestrator with mailboxes
// - Compaction & token budget middleware
func main() {
	prov := gemini.New(
		gemini.WithAPIKey(os.Getenv(gemini.EnvAPIKey)),
		gemini.WithModel(gemini.ModelGemini4Neon),
	)

	// Fan-out events to both a console callback and an audit JSONL writer.
	sink := core.NewMultiSink(
		core.EventSinkFunc(func(_ context.Context, ev core.Event) {
			switch ev.Type {
			case core.EventTextDelta:
				fmt.Print(ev.Text)
			case core.EventSubagentSpawned:
				fmt.Printf("\n[subagent %s (%s) spawned]\n", ev.SubagentID, ev.SubagentRole)
			case core.EventSubagentMessage:
				fmt.Printf("\n[subagent %s]: %s\n", ev.SubagentID, ev.Text)
			}
		}),
		middleware.NewJSONLSink(os.Stderr),
	)

	// Load local + global skills.
	cwd, _ := os.Getwd()
	skills, err := skill.NewRegistry(skill.DefaultSources(cwd, "")...)
	if err != nil {
		log.Fatalf("load skills: %v", err)
	}

	// Set up subagent manager & orchestrator tools.
	mgr := subagent.NewManager(subagent.ManagerConfig{
		ParentSessionID: "orchestrator",
		DefaultProvider: prov,
		DefaultSkills:   skills,
		Sink:            sink,
	})
	defer mgr.StopAll()

	tools := tool.NewRegistry()
	subagent.RegisterOrchestratorTools(tools, mgr)

	sess, err := runtime.NewSession(runtime.Config{
		ID:           "orchestrator",
		Provider:     prov,
		SystemPrompt: "You are an orchestrator agent. Delegate parallel subtasks to subagents when helpful.",
		Tools:        tools,
		Skills:       skills,
		Sink:         sink,
		Middleware: []runtime.Middleware{
			middleware.NewCompaction(middleware.CompactionConfig{
				Summarizer:       prov,
				MaxContextTokens: 80000,
				Sink:             sink,
			}),
			middleware.NewTokenBudget(500000),
		},
	})
	if err != nil {
		log.Fatalf("new session: %v", err)
	}

	res, err := sess.RunTurn(context.Background(), core.NewTextMessage(core.RoleUser, "Hello!"))
	if err != nil {
		log.Fatalf("run turn: %v", err)
	}

	fmt.Printf("\n\nFinished in %d step(s), state=%s\n", res.Steps, res.State)
}

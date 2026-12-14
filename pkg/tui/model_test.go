package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/approval"
	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/provider"
	"github.com/Shonei/agents/pkg/runtime"
	"github.com/Shonei/agents/pkg/skill"
	"github.com/Shonei/agents/pkg/store"
	"github.com/Shonei/agents/pkg/subagent"
	"github.com/Shonei/agents/pkg/tool"
)

func TestTUIModeToggleAndApprovalOverlay(t *testing.T) {
	gate := approval.NewGate(approval.GateConfig{InitialMode: approval.ModeAsk})
	m := New(Options{
		AgentName: "default",
		ModelName: "test-model",
		WorkDir:   t.TempDir(),
		Meta:      store.SessionMeta{ID: "sess_test"},
		Gate:      gate,
		Store:     store.NewMemoryStore(),
	})

	// Resize so viewport is ready.
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	require.True(t, m.ready)

	// Shift+Tab cycles Ask -> Auto -> Allow-All.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	require.Equal(t, approval.ModeAuto, gate.Mode())

	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	require.Equal(t, approval.ModeAllowAll, gate.Mode())

	// Approval prompt overlay resolves via 'y' key.
	replyCh := make(chan tool.ApprovalDecision, 1)
	_, _ = m.Update(approvalPromptMsg{
		req: tool.ApprovalRequest{
			ToolName: "bash",
			Summary:  "Run rm -rf tmp",
			Details:  map[string]any{"safety_reason": "destructive command"},
		},
		replyCh: replyCh,
	})
	require.NotNil(t, m.pendingApproval)
	require.Contains(t, m.View(), "destructive command")

	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	require.Nil(t, m.pendingApproval)
	require.Equal(t, tool.ApprovalDeny, <-replyCh)
}

func TestTUIMarkdownRendering(t *testing.T) {
	m := New(Options{
		AgentName: "default",
		ModelName: "test-model",
		WorkDir:   t.TempDir(),
		Meta:      store.SessionMeta{ID: "sess_md"},
	})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})

	m.appendAssistantMarkdown("# Hello\n\nSome **bold** text and `inline code`.")
	m.refreshViewport()

	view := m.viewport.View()
	require.Contains(t, view, "Hello")
	require.Contains(t, view, "bold")
	require.NotContains(t, view, "**bold**")
}

func TestTUIAgentSwitchingAndAutocomplete(t *testing.T) {
	var switchedTo string
	m := New(Options{
		AgentName: "coder",
		ModelName: "gemini-4-argon",
		WorkDir:   t.TempDir(),
		Meta:      store.SessionMeta{ID: "sess_1"},
		Agents: []AgentOption{
			{Name: "coder", Model: "gemini-4-argon", Description: "Coding agent"},
			{Name: "pr-reviewer", Model: "gemini-4-argon", Description: "PR reviewer"},
		},
		SwitchAgent: func(name string) (*runtime.Session, *subagent.Manager, store.SessionMeta, string, error) {
			switchedTo = name

			return nil, nil, store.SessionMeta{ID: "sess_2", Agent: name}, "gemini-4-argon", nil
		},
	})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})

	// Tab autocomplete for `/ag` -> `/agent ` and `/agent pr` -> `/agent pr-reviewer`.
	require.Equal(t, "/agent ", m.autocompleteSlash("/ag"))
	require.Equal(t, "/agent pr-reviewer", m.autocompleteSlash("/agent pr"))

	// `/agent` with no args opens picker overlay.
	m.handleSlashCommand("/agent")
	require.True(t, m.pickingAgent)
	require.Contains(t, m.View(), "pr-reviewer")

	// Move down and press Enter to switch to pr-reviewer.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	require.False(t, m.pickingAgent)
	require.Equal(t, "pr-reviewer", switchedTo)
	require.Equal(t, "pr-reviewer", m.opts.AgentName)
}

func TestTUIContextIndicatorAndCommand(t *testing.T) {
	m := New(Options{
		AgentName:        "coder",
		ModelName:        "test-model",
		MaxContextTokens: 120000,
		WorkDir:          t.TempDir(),
		Meta:             store.SessionMeta{ID: "sess_ctx"},
		Agents: []AgentOption{
			{Name: "coder", Model: "test-model", MaxContextTokens: 120000},
			{Name: "lite", Model: "lite-model", MaxContextTokens: 64000},
		},
		SwitchAgent: func(name string) (*runtime.Session, *subagent.Manager, store.SessionMeta, string, error) {
			return nil, nil, store.SessionMeta{ID: "sess_lite", Agent: name}, "lite-model", nil
		},
	})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})

	// Initial status bar shows 0/120k.
	require.Contains(t, m.View(), "ctx: 0/120k (0%)")

	// Simulate two model completions and a compaction.
	m.handleSDKEvent(core.Event{
		Type: core.EventMessageCompleted,
		Usage: &core.Usage{
			InputTokens:  12000,
			OutputTokens: 1500,
		},
	})
	m.handleSDKEvent(core.Event{
		Type: core.EventCompacted,
	})
	m.handleSDKEvent(core.Event{
		Type: core.EventMessageCompleted,
		Usage: &core.Usage{
			InputTokens:  24300,
			OutputTokens: 900,
			CachedTokens: 4000,
		},
	})

	require.Contains(t, m.View(), "ctx: 24.3k/120k (20%)")

	// Tab autocomplete for `/con` -> `/context`.
	require.Equal(t, "/context", m.autocompleteSlash("/con"))

	// `/context` prints current window, session totals, and compaction count.
	m.handleSlashCommand("/context")
	vp := m.viewport.View()
	require.Contains(t, vp, "24.3k / 120k tokens (20%)")
	require.Contains(t, vp, "cached: 4k")
	require.Contains(t, vp, "in=36.3k, out=2.4k")
	require.Contains(t, vp, "2 model calls")
	require.Contains(t, vp, "Compactions this session: 1")

	// Switching agent resets context stats and updates MaxContextTokens.
	m.handleSlashCommand("/agent lite")
	require.Equal(t, 64000, m.opts.MaxContextTokens)
	require.Contains(t, m.View(), "ctx: 0/64k (0%)")
}

func TestFormatTokens(t *testing.T) {
	require.Equal(t, "0", formatTokens(0))
	require.Equal(t, "850", formatTokens(850))
	require.Equal(t, "1k", formatTokens(1000))
	require.Equal(t, "24.3k", formatTokens(24300))
	require.Equal(t, "120k", formatTokens(120000))
	require.Equal(t, "1.5M", formatTokens(1500000))
}

func TestTUIContextBreakdown(t *testing.T) {
	workDir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(workDir, "AGENTS.md"),
		[]byte("Always write tests."),
		0o600,
	))

	skillsReg, err := skill.NewRegistry(skill.MemorySource{
		Skills: []skill.MemorySkill{
			{
				Skill: &skill.Skill{
					Name:        "vrun",
					Description: "Versori Run helper.",
					Body:        "Use vrun deploy.",
				},
			},
		},
	})
	require.NoError(t, err)

	toolsReg := tool.NewRegistry(tool.NewFuncTool(
		core.ToolDefinition{
			Name:        "bash",
			Description: "Run shell commands.",
			InputSchema: map[string]any{"type": "object"},
		},
		func(_ context.Context, _ tool.Env, _ json.RawMessage) (core.ToolResult, error) {
			return core.ToolResult{}, nil
		},
	))

	sess, err := runtime.NewSession(runtime.Config{
		Provider:     &stubTUIProvider{},
		SystemPrompt: "You are a helpful coding assistant.",
		WorkDir:      workDir,
		Tools:        toolsReg,
		ServerTools:  []core.ServerTool{{Name: core.ServerToolGoogleSearch}},
		Skills:       skillsReg,
	})
	require.NoError(t, err)
	sess.SetHistory([]core.Message{
		core.NewTextMessage(core.RoleUser, "List files"),
		{
			Role: core.RoleAssistant,
			Blocks: []core.ContentBlock{
				{
					Type: core.ContentTypeToolUse,
					ToolUse: &core.ToolUseBlock{
						ID:    "call_1",
						Name:  "bash",
						Input: json.RawMessage(`{"command":"ls"}`),
					},
				},
			},
		},
		{
			Role: core.RoleUser,
			Blocks: []core.ContentBlock{
				{
					Type: core.ContentTypeToolResult,
					ToolResult: &core.ToolResultBlock{
						ToolUseID: "call_1",
						Name:      "bash",
						Content:   "main.go\nREADME.md",
					},
				},
			},
		},
	})

	m := New(Options{
		Session:          sess,
		AgentName:        "coder",
		ModelName:        "test-model",
		MaxContextTokens: 120000,
		WorkDir:          workDir,
		Meta:             store.SessionMeta{ID: "sess_breakdown"},
	})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})

	m.handleSlashCommand("/context")
	vp := m.viewport.View()
	require.Contains(t, vp, "Estimated breakdown")
	require.Contains(t, vp, "System prompt:")
	require.Contains(t, vp, "Project instructions:")
	require.Contains(t, vp, "AGENTS.md")
	require.Contains(t, vp, "Skills (1):")
	require.Contains(t, vp, "vrun")
	require.Contains(t, vp, "Tools (")
	require.Contains(t, vp, "bash")
	require.Contains(t, vp, "Server tools (1):")
	require.Contains(t, vp, core.ServerToolGoogleSearch)
	require.Contains(t, vp, "Messages (3):")
	require.Contains(t, vp, "Tool calls (1):")
	require.Contains(t, vp, "Tool results (1):")
}

type stubTUIProvider struct {
	fn func(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error)
}

func (s *stubTUIProvider) Name() string  { return "stub" }
func (s *stubTUIProvider) Model() string { return "stub-model" }
func (s *stubTUIProvider) Generate(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	return s.fn(ctx, req)
}

func (s *stubTUIProvider) Stream(ctx context.Context, req core.ModelRequest) (<-chan core.StreamEvent, error) {
	return provider.StreamFromGenerate(ctx, func(ctx context.Context) (*core.ModelResponse, error) {
		return s.fn(ctx, req)
	}), nil
}

func TestTUISubagentVisibilitySwitchingAndAutoWake(t *testing.T) {
	var wokePrompt string
	parentProv := &stubTUIProvider{
		fn: func(_ context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
			if len(req.Messages) > 0 {
				wokePrompt = req.Messages[len(req.Messages)-1].Text()
			}

			return &core.ModelResponse{
				Message: core.NewTextMessage(core.RoleAssistant, "got subagent result"),
			}, nil
		},
	}

	parentSess, err := runtime.NewSession(runtime.Config{Provider: parentProv})
	require.NoError(t, err)

	workerRelease := make(chan struct{})
	workerProv := &stubTUIProvider{
		fn: func(_ context.Context, _ core.ModelRequest) (*core.ModelResponse, error) {
			<-workerRelease

			return &core.ModelResponse{
				Message: core.NewTextMessage(core.RoleAssistant, "repo scan complete"),
			}, nil
		},
	}

	mgr := subagent.NewManager(subagent.ManagerConfig{
		ParentSessionID: parentSess.ID(),
		DefaultProvider: workerProv,
	})
	defer mgr.StopAll()

	m := New(Options{
		AgentName: "coder",
		ModelName: "stub-model",
		WorkDir:   t.TempDir(),
		Session:   parentSess,
		Subagents: mgr,
		Meta:      store.SessionMeta{ID: "sess_sub_tui"},
	})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})

	keepAlive := false
	h, err := mgr.Spawn(context.Background(), subagent.SpawnSpec{
		Role:      "repo-explorer",
		Prompt:    "explore repo",
		KeepAlive: &keepAlive,
	})
	require.NoError(t, err)

	// Simulate forwarded subagent events arriving in TUI.
	m.handleSDKEvent(core.Event{
		Type:          core.EventSubagentSpawned,
		SubagentID:    h.ID,
		SubagentRole:  "repo-explorer",
		SubagentState: string(subagent.StatusRunning),
		Text:          "explore repo",
	})
	m.handleSDKEvent(core.Event{
		Type:         core.EventSubagentEvent,
		SubagentID:   h.ID,
		SubagentRole: "repo-explorer",
		Inner: &core.Event{
			Type:      core.EventToolCallStarted,
			ToolName:  "list_dir",
			ToolInput: []byte(`{"path":"."}`),
		},
	})
	m.refreshViewport()

	// Main view shows subagent running badge, not the subagent's inner tool call.
	require.Contains(t, m.View(), "1/1 running")
	require.NotContains(t, m.viewport.View(), "list_dir")

	// Switch to subagent view via /subagents <id> -> sees subagent header and inner tool call.
	m.handleSlashCommand("/subagents " + h.ID)
	require.Equal(t, h.ID, m.activeSubagentID)
	require.Contains(t, m.View(), "SUBAGENT: "+h.ID)
	require.Contains(t, m.viewport.View(), "list_dir")

	// Pressing Esc returns to main view.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	require.Empty(t, m.activeSubagentID)

	// Let subagent complete and verify auto-wake triggers a parent turn.
	close(workerRelease)
	require.Eventually(t, func() bool {
		cur, ok := mgr.Get(h.ID)

		return ok && cur.Status == subagent.StatusCompleted
	}, 2*time.Second, 10*time.Millisecond)

	cmd := m.handleSDKEvent(core.Event{
		Type:          core.EventSubagentStateChanged,
		SubagentID:    h.ID,
		SubagentRole:  "repo-explorer",
		SubagentState: string(subagent.StatusCompleted),
		Text:          "repo scan complete",
	})
	require.NotNil(t, cmd, "expected auto-wake command on subagent completion")

	msg := cmd()
	fin, ok := msg.(turnFinishedMsg)
	require.True(t, ok)
	require.NoError(t, fin.err)
	require.Contains(t, wokePrompt, "repo scan complete")
	require.Contains(t, wokePrompt, h.ID)
}

func TestTUICtrlCSingleInterruptAndDoubleExit(t *testing.T) {
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)

	started := make(chan struct{})
	release := make(chan struct{})
	prov := &stubTUIProvider{
		fn: func(ctx context.Context, _ core.ModelRequest) (*core.ModelResponse, error) {
			close(started)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
				return &core.ModelResponse{Message: core.NewTextMessage(core.RoleAssistant, "done")}, nil
			}
		},
	}

	sess, err := runtime.NewSession(runtime.Config{
		ID:       "sess_ctrlc",
		Provider: prov,
	})
	require.NoError(t, err)
	defer close(release)

	m := New(Options{
		AgentName: "default",
		ModelName: "test-model",
		WorkDir:   t.TempDir(),
		Session:   sess,
		Meta:      store.SessionMeta{ID: "sess_ctrlc"},
	})
	m.nowFn = func() time.Time { return now }
	_, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})

	// Start a turn in the background so session state is StateRunning.
	turnDone := make(chan struct{})
	go func() {
		_, _ = sess.RunTurn(context.Background(), core.NewTextMessage(core.RoleUser, "long task"))
		close(turnDone)
	}()
	<-started

	// Type some text in the input box.
	m.input.SetValue("draft message")

	// First Ctrl+C clears input, interrupts running loop, and does NOT quit.
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	require.Empty(t, m.input.Value())
	require.Contains(t, m.View(), "Press Ctrl+C again to exit")
	require.NotNil(t, cmd)
	// Ensure cmd is the timer tick, not tea.Quit.
	require.IsType(t, ctrlCExpiredMsg{}, func() tea.Msg {
		// Do not wait for real time.Sleep; verify session actually interrupted.
		<-turnDone

		return ctrlCExpiredMsg{}
	}())
	require.NotEqual(t, runtime.StateRunning, sess.State())

	// Typing another key cancels the pending exit window.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	require.True(t, m.lastCtrlC.IsZero())
	require.Equal(t, "a", m.input.Value())

	// Ctrl+C again clears the new draft and starts a fresh exit window (still does not quit).
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	require.Empty(t, m.input.Value())

	// If more than ctrlCExitWindow elapses, the next Ctrl+C does NOT quit.
	now = now.Add(ctrlCExitWindow + 100*time.Millisecond)
	_, _ = m.Update(ctrlCExpiredMsg{})
	require.True(t, m.lastCtrlC.IsZero())

	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	require.False(t, m.lastCtrlC.IsZero())

	// Second Ctrl+C within the window returns tea.Quit.
	now = now.Add(500 * time.Millisecond)
	_, quitCmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	require.NotNil(t, quitCmd)
	require.IsType(t, tea.QuitMsg{}, quitCmd())
}

func TestTUIScrollingAndMouseIsolation(t *testing.T) {
	m := New(Options{
		AgentName: "default",
		ModelName: "test-model",
		WorkDir:   t.TempDir(),
		Meta:      store.SessionMeta{ID: "sess_scroll"},
	})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})

	for i := range 40 {
		m.appendLine(fmt.Sprintf("transcript line %02d", i))
	}
	m.refreshViewport()
	require.True(t, m.viewport.AtBottom())
	bottomOffset := m.viewport.YOffset
	require.Greater(t, bottomOffset, 0)

	// Mouse wheel up scrolls viewport and never types into input.
	_, _ = m.Update(tea.MouseMsg{
		Action: tea.MouseActionPress,
		Button: tea.MouseButtonWheelUp,
	})
	require.Empty(t, m.input.Value())
	require.Less(t, m.viewport.YOffset, bottomOffset)
	require.False(t, m.viewport.AtBottom())

	// Incoming transcript refresh while scrolled up preserves scroll position.
	scrolledOffset := m.viewport.YOffset
	m.appendLine("new incoming line")
	m.refreshViewport()
	require.Equal(t, scrolledOffset, m.viewport.YOffset)

	// Unparsed SGR mouse sequence runes are dropped and never reach input.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("[<64;12;8M")})
	require.Empty(t, m.input.Value())

	// Up/Down arrows scroll when input is single-line.
	beforeUp := m.viewport.YOffset
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyUp})
	require.Less(t, m.viewport.YOffset, beforeUp)

	// /mouse toggles mouse capture and returns Bubble Tea enable/disable commands.
	require.False(t, m.mouseEnabled)
	enableCmd := m.handleSlashCommand("/mouse")
	require.True(t, m.mouseEnabled)
	require.NotNil(t, enableCmd)

	disableCmd := m.handleSlashCommand("/mouse")
	require.False(t, m.mouseEnabled)
	require.NotNil(t, disableCmd)
}

func TestTUIConcurrentApprovalPromptQueue(t *testing.T) {
	m := New(Options{
		AgentName: "default",
		ModelName: "test-model",
		WorkDir:   t.TempDir(),
		Meta:      store.SessionMeta{ID: "sess_queue"},
		Store:     store.NewMemoryStore(),
	})
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})

	// Simulate 2 concurrent str_replace_editor approvals arriving before the user responds.
	ch1 := make(chan tool.ApprovalDecision, 1)
	ch2 := make(chan tool.ApprovalDecision, 1)
	_, _ = m.Update(approvalPromptMsg{
		ctx:     context.Background(),
		req:     tool.ApprovalRequest{ToolName: "str_replace_editor", Summary: "Edit fileA.yaml (1 replacement(s))"},
		replyCh: ch1,
	})
	_, _ = m.Update(approvalPromptMsg{
		ctx:     context.Background(),
		req:     tool.ApprovalRequest{ToolName: "str_replace_editor", Summary: "Edit fileB.yaml (1 replacement(s))"},
		replyCh: ch2,
	})

	require.NotNil(t, m.pendingApproval)
	require.Equal(t, "Edit fileA.yaml (1 replacement(s))", m.pendingApproval.req.Summary)
	require.Len(t, m.approvalQueue, 1)
	require.Contains(t, m.View(), "+1 more queued")

	// Allow first prompt -> second prompt is immediately promoted.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	require.Equal(t, tool.ApprovalAllow, <-ch1)
	require.NotNil(t, m.pendingApproval)
	require.Equal(t, "Edit fileB.yaml (1 replacement(s))", m.pendingApproval.req.Summary)
	require.Empty(t, m.approvalQueue)

	// Deny second prompt -> queue is drained.
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	require.Equal(t, tool.ApprovalDeny, <-ch2)
	require.Nil(t, m.pendingApproval)

	// Aborting drains any queued prompts with ApprovalAbort so no goroutine blocks.
	ch3 := make(chan tool.ApprovalDecision, 1)
	ch4 := make(chan tool.ApprovalDecision, 1)
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	ch5 := make(chan tool.ApprovalDecision, 1)

	_, _ = m.Update(approvalPromptMsg{
		ctx:     context.Background(),
		req:     tool.ApprovalRequest{ToolName: "str_replace_editor", Summary: "Edit fileC.yaml"},
		replyCh: ch3,
	})
	_, _ = m.Update(approvalPromptMsg{
		ctx:     canceledCtx,
		req:     tool.ApprovalRequest{ToolName: "str_replace_editor", Summary: "Already canceled"},
		replyCh: ch5,
	})
	_, _ = m.Update(approvalPromptMsg{
		ctx:     context.Background(),
		req:     tool.ApprovalRequest{ToolName: "str_replace_editor", Summary: "Edit fileD.yaml"},
		replyCh: ch4,
	})

	// Canceled prompt was dropped on arrival; only fileD is queued.
	require.Len(t, m.approvalQueue, 1)

	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	require.Equal(t, tool.ApprovalAbort, <-ch3)
	require.Equal(t, tool.ApprovalAbort, <-ch4)
	require.Nil(t, m.pendingApproval)
	require.Empty(t, m.approvalQueue)
}

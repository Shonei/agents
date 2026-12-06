package tui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/approval"
	"github.com/Shonei/agents/pkg/runtime"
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

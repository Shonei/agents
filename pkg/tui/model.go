package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Shonei/agents/pkg/approval"
	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/runtime"
	"github.com/Shonei/agents/pkg/store"
	"github.com/Shonei/agents/pkg/subagent"
	"github.com/Shonei/agents/pkg/tool"
)

// AgentOption describes a configured agent available for live switching via /agent.
type AgentOption struct {
	Name             string
	Provider         string
	Model            string
	Description      string
	MaxContextTokens int
}

// SwitchAgentFunc switches the active agent profile and returns the new session,
// subagent manager, metadata, and resolved model name.
type SwitchAgentFunc func(agentName string) (*runtime.Session, *subagent.Manager, store.SessionMeta, string, error)

// SessionFactory creates or loads a runtime.Session for the TUI (used by /new and /sessions).
type SessionFactory func(resumeID string) (*runtime.Session, *subagent.Manager, store.SessionMeta, error)

// Options configures the Bubble Tea TUI.
type Options struct {
	AgentName        string
	ModelName        string
	MaxContextTokens int
	WorkDir          string
	Session          *runtime.Session
	Meta             store.SessionMeta
	Subagents        *subagent.Manager
	Gate             *approval.Gate
	Store            store.Store
	Bridge           *Bridge
	HideThinking     bool
	Agents           []AgentOption
	SkillNames       []string
	NewSession       SessionFactory
	SwitchAgent      SwitchAgentFunc
	InitialMsg       string
}

type transcriptKind int

const (
	itemRaw transcriptKind = iota
	itemAssistantMarkdown
)

type transcriptItem struct {
	kind     transcriptKind
	text     string
	cached   string
	cachedAt int // width used for cached render
}

const ctrlCExitWindow = 1500 * time.Millisecond

type ctrlCExpiredMsg struct{}

// Model is the Bubble Tea model driving the interactive v2 TUI.
type Model struct {
	opts Options

	viewport viewport.Model
	input    textarea.Model
	spinner  spinner.Model

	width  int
	height int
	ready  bool

	mdRenderer     *markdownRenderer
	transcript     []transcriptItem
	streamText     strings.Builder
	streamThinking strings.Builder
	hideThinking   bool

	pendingApproval *approvalPromptMsg
	approvalQueue   []approvalPromptMsg

	pickingSession bool
	sessionList    []store.SessionMeta
	pickerIdx      int

	pickingAgent   bool
	agentPickerIdx int

	subagentViews     map[string]*subagentView
	subagentOrder     []string
	activeSubagentID  string
	pickingSubagent   bool
	subagentPickerIdx int

	turnInFlight   bool
	pendingWakeups []string

	lastUsage    core.Usage
	sessionUsage core.Usage
	modelCalls   int
	compactions  int

	mouseEnabled bool
	lastCtrlC    time.Time
	nowFn        func() time.Time
}

type slashCommand struct {
	name string
	desc string
}

var slashCommands = []slashCommand{
	{name: "/agent", desc: "Switch agent profile (/agent [name])"},
	{name: "/context", desc: "Show current context and token usage"},
	{name: "/sessions", desc: "Browse & resume sessions for this directory"},
	{name: "/new", desc: "Start a fresh session"},
	{name: "/mode", desc: "Set approval mode (/mode ask|auto|allow-all)"},
	{name: "/mouse", desc: "Toggle in-app mouse wheel capture (off = native text selection)"},
	{name: "/subagents", desc: "Switch to or inspect subagents (/subagents [id])"},
	{name: "/main", desc: "Return to main orchestrator session view"},
	{name: "/skills", desc: "List discovered skills"},
	{name: "/clear", desc: "Clear transcript viewport"},
	{name: "/help", desc: "Show shortcuts and commands"},
	{name: "/quit", desc: "Exit the TUI"},
}

// New creates a new TUI Model.
func New(opts Options) *Model {
	ta := textarea.New()
	ta.Placeholder = "Type a message... (Enter: send/steer | Ctrl+C: interrupt/clear, ×2 quit | Shift+Tab: mode)"
	ta.Prompt = "❯ "
	ta.CharLimit = 0
	ta.SetHeight(3)
	ta.ShowLineNumbers = false
	ta.Focus()

	sp := spinner.New()
	sp.Spinner = spinner.Dot

	m := &Model{
		opts:          opts,
		input:         ta,
		spinner:       sp,
		hideThinking:  opts.HideThinking,
		subagentViews: make(map[string]*subagentView),
		nowFn:         time.Now,
	}

	m.seedTranscriptFromHistory()

	return m
}

func (m *Model) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}

	return time.Now()
}

// Run starts the Bubble Tea program and blocks until the user exits.
func Run(opts Options) error {
	model := New(opts)
	p := tea.NewProgram(model, tea.WithAltScreen())
	if opts.Bridge != nil {
		opts.Bridge.Attach(p)
	}

	_, err := p.Run()

	return err
}

// Init initializes the spinner and optionally sends an initial prompt.
func (m *Model) Init() tea.Cmd {
	cmds := []tea.Cmd{textarea.Blink, m.spinner.Tick}
	if strings.TrimSpace(m.opts.InitialMsg) != "" {
		msg := strings.TrimSpace(m.opts.InitialMsg)
		m.opts.InitialMsg = ""
		cmds = append(cmds, m.startTurnCmd(msg))
	}

	return tea.Batch(cmds...)
}

// Update handles Bubble Tea messages (keys, window resize, SDK events, approvals).
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.resize()
		m.refreshViewport()

		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)

		return m, cmd

	case sdkEventMsg:
		cmd := m.handleSDKEvent(msg.ev)
		m.refreshViewport()

		return m, cmd

	case approvalPromptMsg:
		if msg.ctx != nil && msg.ctx.Err() != nil {
			return m, nil
		}
		if m.pendingApproval == nil {
			copyMsg := msg
			m.pendingApproval = &copyMsg
		} else {
			m.approvalQueue = append(m.approvalQueue, msg)
		}
		m.resize()
		m.refreshViewport()

		return m, nil

	case turnFinishedMsg:
		m.turnInFlight = false
		m.drainApprovals(tool.ApprovalAbort)
		m.flushStreams()
		if msg.err != nil {
			m.appendLine(toolErrStyle.Render("Error: " + msg.err.Error()))
		}
		m.persistSession()
		cmd := m.flushPendingWakeups()
		m.refreshViewport()

		return m, cmd

	case ctrlCExpiredMsg:
		if !m.lastCtrlC.IsZero() && m.now().Sub(m.lastCtrlC) >= ctrlCExitWindow {
			m.lastCtrlC = time.Time{}
		}

		return m, nil

	case tea.MouseMsg:
		// Route mouse events strictly to the viewport so wheel scrolling never reaches the input box.
		var vpCmd tea.Cmd
		m.viewport, vpCmd = m.viewport.Update(msg)

		return m, vpCmd

	case tea.KeyMsg:
		return m.handleKey(msg)
	}

	var vpCmd tea.Cmd
	m.viewport, vpCmd = m.viewport.Update(msg)
	cmds = append(cmds, vpCmd)

	var inCmd tea.Cmd
	m.input, inCmd = m.input.Update(msg)
	cmds = append(cmds, inCmd)

	return m, tea.Batch(cmds...)
}

func (m *Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// 1. Handle active approval prompt first.
	if m.pendingApproval != nil {
		switch strings.ToLower(msg.String()) {
		case "y", "enter":
			m.resolveApproval(tool.ApprovalAllow)

			return m, nil
		case "n":
			m.resolveApproval(tool.ApprovalDeny)

			return m, nil
		case "a", "esc", "ctrl+c":
			m.resolveApproval(tool.ApprovalAbort)

			return m, nil
		}

		return m, nil
	}

	// 2. Handle session picker overlay.
	if m.pickingSession {
		switch msg.String() {
		case "esc", "ctrl+o", "ctrl+c":
			m.pickingSession = false
			m.resize()

			return m, nil
		case "up", "k":
			if m.pickerIdx > 0 {
				m.pickerIdx--
			}

			return m, nil
		case "down", "j":
			if m.pickerIdx < len(m.sessionList)-1 {
				m.pickerIdx++
			}

			return m, nil
		case "enter":
			if len(m.sessionList) > 0 && m.pickerIdx < len(m.sessionList) {
				target := m.sessionList[m.pickerIdx]
				m.pickingSession = false
				m.switchSession(target.ID)
				m.resize()
				m.refreshViewport()
			}

			return m, nil
		}

		return m, nil
	}

	// 2b. Handle agent picker overlay.
	if m.pickingAgent {
		switch msg.String() {
		case "esc", "ctrl+c":
			m.pickingAgent = false
			m.resize()

			return m, nil
		case "up", "k":
			if m.agentPickerIdx > 0 {
				m.agentPickerIdx--
			}

			return m, nil
		case "down", "j":
			if m.agentPickerIdx < len(m.opts.Agents)-1 {
				m.agentPickerIdx++
			}

			return m, nil
		case "enter":
			if len(m.opts.Agents) > 0 && m.agentPickerIdx < len(m.opts.Agents) {
				target := m.opts.Agents[m.agentPickerIdx]
				m.pickingAgent = false
				m.switchToAgent(target.Name)
				m.resize()
				m.refreshViewport()
			}

			return m, nil
		}

		return m, nil
	}

	// 2c. Handle subagent picker overlay.
	if m.pickingSubagent {
		items := m.subagentPickerItems()
		switch msg.String() {
		case "esc", "ctrl+g", "ctrl+c":
			m.pickingSubagent = false
			m.resize()

			return m, nil
		case "up", "k":
			if m.subagentPickerIdx > 0 {
				m.subagentPickerIdx--
			}

			return m, nil
		case "down", "j":
			if m.subagentPickerIdx < len(items)-1 {
				m.subagentPickerIdx++
			}

			return m, nil
		case "enter":
			if len(items) > 0 && m.subagentPickerIdx < len(items) {
				target := items[m.subagentPickerIdx]
				m.pickingSubagent = false
				m.activeSubagentID = target.id
				if target.id != "" {
					m.ensureSubagentView(target.id, "")
				}
				m.resize()
				m.refreshViewport()
			}

			return m, nil
		}

		return m, nil
	}

	// Reset pending double-Ctrl+C exit window on any non-Ctrl+C key.
	if msg.String() != "ctrl+c" {
		m.lastCtrlC = time.Time{}
	}

	// Drop unparsed SGR mouse escape sequences so they never leak into the input box.
	if isLeakedMouseSequence(msg) {
		return m, nil
	}

	// 3. Global shortcuts.
	switch msg.String() {
	case "ctrl+c":
		return m.handleCtrlC()

	case "ctrl+q":
		m.shutdown()

		return m, tea.Quit

	case "shift+tab":
		if m.opts.Gate != nil {
			next := m.opts.Gate.CycleMode()
			m.appendLine(systemNoteStyle.Render(fmt.Sprintf("Approval mode switched to %s", strings.ToUpper(string(next)))))
			m.refreshViewport()
		}

		return m, nil

	case "ctrl+t":
		m.hideThinking = !m.hideThinking
		state := "shown"
		if m.hideThinking {
			state = "hidden"
		}
		m.appendLine(systemNoteStyle.Render("Thinking blocks " + state))
		m.refreshViewport()

		return m, nil

	case "ctrl+o":
		m.openSessionPicker()

		return m, nil

	case "ctrl+g":
		m.openSubagentPicker()

		return m, nil

	case "esc":
		if m.activeSubagentID != "" {
			m.activeSubagentID = ""
			m.refreshViewport()

			return m, nil
		}

		return m, nil

	case "pgup", "pgdown":
		var vpCmd tea.Cmd
		m.viewport, vpCmd = m.viewport.Update(msg)

		return m, vpCmd

	case "ctrl+u":
		m.viewport.HalfPageUp()

		return m, nil

	case "ctrl+d":
		m.viewport.HalfPageDown()

		return m, nil

	case "up":
		if m.input.LineCount() <= 1 {
			m.viewport.ScrollUp(3)

			return m, nil
		}

	case "down":
		if m.input.LineCount() <= 1 {
			m.viewport.ScrollDown(3)

			return m, nil
		}

	case "alt+enter":
		text := strings.TrimSpace(m.input.Value())
		if text == "" {
			return m, nil
		}
		m.input.Reset()
		if m.activeSubagentID != "" && !strings.HasPrefix(text, "/") {
			m.sendToActiveSubagent(text, true)

			return m, nil
		}
		if m.opts.Session != nil && m.opts.Session.TrySteer(core.NewTextMessage(core.RoleUser, text), true) {
			m.appendLine(userLabelStyle.Render("You (interrupt & steer): ") + text)
			m.refreshViewport()

			return m, nil
		}

		return m, m.submitText(text)

	case "tab":
		val := strings.TrimSpace(m.input.Value())
		if strings.HasPrefix(val, "/") {
			if completed := m.autocompleteSlash(val); completed != "" {
				m.input.SetValue(completed)
				m.input.CursorEnd()

				return m, nil
			}
		}

		return m, nil

	case "enter":
		text := strings.TrimSpace(m.input.Value())
		if text == "" {
			return m, nil
		}
		m.input.Reset()

		return m, m.submitText(text)
	}

	var inCmd tea.Cmd
	m.input, inCmd = m.input.Update(msg)

	return m, inCmd
}

func (m *Model) submitText(text string) tea.Cmd {
	if strings.HasPrefix(text, "/") {
		return m.handleSlashCommand(text)
	}

	if m.activeSubagentID != "" {
		m.sendToActiveSubagent(text, false)

		return nil
	}

	if m.opts.Session == nil {
		return nil
	}

	// If the session is currently running, Steer without cancelling in-flight work.
	if m.opts.Session.TrySteer(core.NewTextMessage(core.RoleUser, text), false) {
		m.appendLine(userLabelStyle.Render("You (steer): ") + text)
		m.refreshViewport()

		return nil
	}

	// If paused, resume with the user's extra context.
	if m.opts.Session.State() == runtime.StatePaused {
		m.appendLine(userLabelStyle.Render("You (resume): ") + text)
		m.refreshViewport()

		return m.resumeTurnCmd(text)
	}

	return m.startTurnCmd(text)
}

func (m *Model) startTurnCmd(text string) tea.Cmd {
	m.turnInFlight = true
	m.appendLine(userLabelStyle.Render("You: ") + text)
	if m.opts.Meta.Title == "" {
		title := text
		if len(title) > 60 {
			title = title[:60] + "..."
		}
		m.opts.Meta.Title = title
		if m.opts.Store != nil {
			_ = m.opts.Store.SaveMeta(context.Background(), m.opts.Meta)
		}
	}
	m.refreshViewport()
	m.viewport.GotoBottom()

	sess := m.opts.Session

	return func() tea.Msg {
		_, err := sess.RunTurn(context.Background(), core.NewTextMessage(core.RoleUser, text))

		return turnFinishedMsg{err: err}
	}
}

func (m *Model) resumeTurnCmd(text string) tea.Cmd {
	m.turnInFlight = true
	sess := m.opts.Session

	return func() tea.Msg {
		extra := core.NewTextMessage(core.RoleUser, text)
		_, err := sess.Resume(context.Background(), &extra)

		return turnFinishedMsg{err: err}
	}
}

func (m *Model) handleCtrlC() (tea.Model, tea.Cmd) {
	now := m.now()
	if !m.lastCtrlC.IsZero() && now.Sub(m.lastCtrlC) <= ctrlCExitWindow {
		m.shutdown()

		return m, tea.Quit
	}

	m.lastCtrlC = now
	if m.input.Value() != "" {
		m.input.Reset()
	}

	if m.opts.Session != nil && m.opts.Session.State() == runtime.StateRunning {
		m.opts.Session.Interrupt("interrupted by user (Ctrl+C)")
		m.appendLine(systemNoteStyle.Render("⏸ Interrupt requested — pausing loop. Press Ctrl+C again to exit, or type new context and press Enter to resume."))
		m.refreshViewport()
	}

	return m, tea.Tick(ctrlCExitWindow, func(time.Time) tea.Msg {
		return ctrlCExpiredMsg{}
	})
}

func isLeakedMouseSequence(msg tea.KeyMsg) bool {
	if msg.Type != tea.KeyRunes || len(msg.Runes) < 4 {
		return false
	}

	// Unparsed SGR mouse sequence fragments look like `[<64;10;20M` or `[<65;10;20m`.
	if msg.Runes[0] != '[' || msg.Runes[1] != '<' {
		return false
	}
	last := msg.Runes[len(msg.Runes)-1]

	return last == 'M' || last == 'm'
}

func (m *Model) handleSlashCommand(cmdLine string) tea.Cmd {
	parts := strings.Fields(cmdLine)
	cmd := strings.ToLower(parts[0])

	switch cmd {
	case "/quit", "/exit":
		m.shutdown()

		return tea.Quit

	case "/new":
		m.switchSession("")
		m.refreshViewport()

	case "/agent", "/agents":
		if len(parts) < 2 {
			m.openAgentPicker()
		} else {
			m.switchToAgent(parts[1])
			m.refreshViewport()
		}

	case "/skills":
		if len(m.opts.SkillNames) == 0 {
			m.appendLine(systemNoteStyle.Render("No skills discovered."))
		} else {
			m.appendLine(systemNoteStyle.Render("Discovered skills: " + strings.Join(m.opts.SkillNames, ", ")))
		}
		m.refreshViewport()

	case "/sessions":
		m.openSessionPicker()

	case "/clear":
		m.transcript = nil
		m.refreshViewport()

	case "/context", "/ctx":
		m.appendLine(systemNoteStyle.Render(m.formatContextReport()))
		m.refreshViewport()

	case "/subagents", "/sub":
		if len(parts) >= 2 {
			m.selectSubagent(parts[1])
		} else {
			m.openSubagentPicker()
		}

	case "/main":
		m.activeSubagentID = ""
		m.refreshViewport()

	case "/mode":
		if len(parts) < 2 {
			if m.opts.Gate != nil {
				m.appendLine(systemNoteStyle.Render("Current approval mode: " + string(m.opts.Gate.Mode())))
			}
		} else if m.opts.Gate != nil {
			mode := approval.ParseMode(parts[1])
			m.opts.Gate.SetMode(mode)
			m.appendLine(systemNoteStyle.Render("Approval mode set to: " + string(mode)))
		}
		m.refreshViewport()

	case "/mouse":
		m.mouseEnabled = !m.mouseEnabled
		if m.mouseEnabled {
			m.appendLine(systemNoteStyle.Render("Mouse wheel capture enabled (hold Shift/Option to select text; run /mouse to disable)."))
			m.refreshViewport()

			return tea.EnableMouseCellMotion
		}
		m.appendLine(systemNoteStyle.Render("Mouse wheel capture disabled (native text selection enabled; scroll with ↑/↓, PgUp/PgDn, Ctrl+U/Ctrl+D)."))
		m.refreshViewport()

		return tea.DisableMouse

	case "/help":
		help := strings.Join([]string{
			"Shortcuts:",
			"  Enter        Send message / Steer running agent / Resume paused agent",
			"  Alt+Enter    Interrupt running step & steer immediately",
			"  Ctrl+C       Interrupt running loop & clear input (press twice to quit)",
			"  Shift+Tab    Cycle approval mode (ASK -> AUTO -> ALLOW-ALL)",
			"  ↑/↓          Scroll transcript (when input is single-line)",
			"  PgUp/PgDn    Page scroll transcript (Ctrl+U / Ctrl+D for half-page)",
			"  Ctrl+O       Open session picker for current directory",
			"  Ctrl+G       Open subagent switcher (Esc returns to main)",
			"  Ctrl+T       Toggle thinking blocks",
			"Commands: /agent [name], /context, /new, /sessions, /subagents [id], /main, /skills, /mode <ask|auto|allow-all>, /mouse, /clear, /quit",
		}, "\n")
		m.appendLine(systemNoteStyle.Render(help))
		m.refreshViewport()

	default:
		m.appendLine(systemNoteStyle.Render("Unknown command: " + cmd + " (try /help)"))
		m.refreshViewport()
	}

	return nil
}

func (m *Model) handleSDKEvent(ev core.Event) tea.Cmd {
	switch ev.Type {
	case core.EventThinkingDelta:
		m.streamThinking.WriteString(ev.Text)
	case core.EventTextDelta:
		m.streamText.WriteString(ev.Text)
	case core.EventMessageCompleted:
		m.flushStreams()
		if ev.Usage != nil && (ev.Usage.InputTokens > 0 || ev.Usage.OutputTokens > 0) {
			m.lastUsage = *ev.Usage
			m.sessionUsage.InputTokens += ev.Usage.InputTokens
			m.sessionUsage.OutputTokens += ev.Usage.OutputTokens
			m.sessionUsage.CachedTokens += ev.Usage.CachedTokens
			m.modelCalls++
			m.appendLine(systemNoteStyle.Render(
				fmt.Sprintf("[tokens in=%d out=%d]", ev.Usage.InputTokens, ev.Usage.OutputTokens),
			))
		}
	case core.EventToolCallStarted:
		m.flushStreams()
		m.appendLine(toolStyle.Render(fmt.Sprintf("⚙ %s %s", ev.ToolName, compactJSON(string(ev.ToolInput)))))
	case core.EventToolApprovalRequested:
		m.appendLine(systemNoteStyle.Render("✓ " + ev.Text))
	case core.EventToolCallCompleted:
		if ev.ToolResult != nil {
			preview := truncate(strings.TrimSpace(ev.ToolResult.Content), 240)
			if ev.ToolResult.IsError {
				m.appendLine(toolErrStyle.Render(fmt.Sprintf("✗ %s: %s", ev.ToolName, preview)))
			} else {
				m.appendLine(systemNoteStyle.Render(fmt.Sprintf("↳ %s: %s", ev.ToolName, preview)))
			}
		}
	case core.EventSteeringInjected:
		m.appendLine(systemNoteStyle.Render("↪ Steering injected into loop"))
	case core.EventTurnPaused:
		m.flushStreams()
		m.appendLine(warningTextStyle.Render("⏸ Session paused. Provide extra context and press Enter to resume."))
	case core.EventSubagentSpawned:
		sv := m.ensureSubagentView(ev.SubagentID, ev.SubagentRole)
		sv.status = ev.SubagentState
		sv.prompt = ev.Text
		sv.lastActivity = "spawned"
		if strings.TrimSpace(ev.Text) != "" {
			sv.appendLine(userLabelStyle.Render("Prompt: ") + strings.TrimSpace(ev.Text))
		}
		m.appendLine(subagentStyle.Render(
			fmt.Sprintf("◈ Subagent spawned: %s (%s) — Ctrl+G or /subagents to inspect", ev.SubagentID, ev.SubagentRole),
		))
	case core.EventSubagentEvent:
		if ev.Inner != nil {
			m.handleSubagentInnerEvent(ev.SubagentID, ev.SubagentRole, *ev.Inner)
		}
	case core.EventSubagentStateChanged:
		return m.handleSubagentStateChanged(ev)
	case core.EventSubagentMessage:
		m.appendLine(subagentStyle.Render(fmt.Sprintf("◈ [%s] %s", ev.SubagentRole, truncate(ev.Text, 200))))
	case core.EventSubagentStopped:
		if sv, ok := m.subagentViews[ev.SubagentID]; ok {
			sv.status = string(subagent.StatusStopped)
			sv.lastActivity = "stopped"
			sv.flushStreams(m.hideThinking)
			sv.appendLine(subagentStyle.Render("◈ Subagent stopped"))
		}
		m.appendLine(subagentStyle.Render(fmt.Sprintf("◈ Subagent stopped: %s", ev.SubagentID)))
	case core.EventCompacted:
		m.compactions++
		m.appendLine(systemNoteStyle.Render("⚡ Context compacted"))
	case core.EventWarning:
		m.appendLine(warningTextStyle.Render("⚠ " + ev.Text))
	}

	return nil
}

func (m *Model) flushStreams() {
	if m.streamThinking.Len() > 0 {
		if !m.hideThinking {
			m.appendLine(thinkingStyle.Render("💭 " + strings.TrimSpace(m.streamThinking.String())))
		}
		m.streamThinking.Reset()
	}
	if m.streamText.Len() > 0 {
		m.appendAssistantMarkdown(strings.TrimSpace(m.streamText.String()))
		m.streamText.Reset()
	}
}

func (m *Model) resolveApproval(dec tool.ApprovalDecision) {
	if m.pendingApproval == nil {
		return
	}
	req := m.pendingApproval.req
	ch := m.pendingApproval.replyCh
	m.pendingApproval = nil

	label := "DENIED"
	switch dec {
	case tool.ApprovalAllow:
		label = "ALLOWED"
	case tool.ApprovalAbort:
		label = "ABORTED"
	}
	m.appendLine(systemNoteStyle.Render(fmt.Sprintf("[%s] %s", label, req.Summary)))

	select {
	case ch <- dec:
	default:
	}

	if dec == tool.ApprovalAbort {
		m.drainApprovals(tool.ApprovalAbort)
	} else {
		m.advanceApprovalQueue()
	}

	m.resize()
	m.refreshViewport()
}

func (m *Model) advanceApprovalQueue() {
	for len(m.approvalQueue) > 0 {
		next := m.approvalQueue[0]
		m.approvalQueue = m.approvalQueue[1:]
		if next.ctx != nil && next.ctx.Err() != nil {
			continue
		}
		m.pendingApproval = &next

		return
	}
}

func (m *Model) drainApprovals(dec tool.ApprovalDecision) {
	if m.pendingApproval != nil {
		select {
		case m.pendingApproval.replyCh <- dec:
		default:
		}
		m.pendingApproval = nil
	}
	for _, queued := range m.approvalQueue {
		select {
		case queued.replyCh <- dec:
		default:
		}
	}
	m.approvalQueue = nil
}

func (m *Model) openSessionPicker() {
	if m.opts.Store == nil {
		m.appendLine(systemNoteStyle.Render("No session store configured."))
		m.refreshViewport()

		return
	}

	sessions, err := m.opts.Store.ListSessions(context.Background())
	if err != nil {
		m.appendLine(toolErrStyle.Render("Failed to list sessions: " + err.Error()))
		m.refreshViewport()

		return
	}

	m.sessionList = sessions
	m.pickerIdx = 0
	m.pickingSession = true
	m.resize()
}

func (m *Model) openAgentPicker() {
	if len(m.opts.Agents) == 0 {
		m.appendLine(systemNoteStyle.Render("No agents configured."))
		m.refreshViewport()

		return
	}

	m.agentPickerIdx = 0
	for i, a := range m.opts.Agents {
		if a.Name == m.opts.AgentName {
			m.agentPickerIdx = i

			break
		}
	}
	m.pickingAgent = true
	m.resize()
}

func (m *Model) switchToAgent(agentName string) {
	if m.opts.SwitchAgent == nil {
		m.appendLine(systemNoteStyle.Render("Agent switching is not configured."))

		return
	}

	m.persistSession()
	m.drainApprovals(tool.ApprovalAbort)
	if m.opts.Subagents != nil {
		m.opts.Subagents.StopAll()
	}
	if m.opts.Session != nil {
		m.opts.Session.Stop()
	}

	sess, mgr, meta, modelName, err := m.opts.SwitchAgent(agentName)
	if err != nil {
		m.appendLine(toolErrStyle.Render("Failed to switch agent: " + err.Error()))

		return
	}

	m.opts.AgentName = agentName
	m.opts.ModelName = modelName
	for _, a := range m.opts.Agents {
		if a.Name == agentName {
			m.opts.MaxContextTokens = a.MaxContextTokens

			break
		}
	}
	m.opts.Session = sess
	m.opts.Subagents = mgr
	m.opts.Meta = meta
	m.transcript = nil
	m.streamText.Reset()
	m.streamThinking.Reset()
	m.resetContextStats()
	m.resetSubagentState()
	m.appendLine(systemNoteStyle.Render(fmt.Sprintf("Switched to agent %q (%s) — new session %s", agentName, modelName, meta.ID)))
}

func (m *Model) autocompleteSlash(val string) string {
	// Support `/agent <prefix>` completion too.
	if strings.HasPrefix(val, "/agent ") {
		prefix := strings.TrimSpace(strings.TrimPrefix(val, "/agent "))
		for _, a := range m.opts.Agents {
			if strings.HasPrefix(strings.ToLower(a.Name), strings.ToLower(prefix)) {
				return "/agent " + a.Name
			}
		}

		return ""
	}

	lower := strings.ToLower(val)
	for _, sc := range slashCommands {
		if strings.HasPrefix(sc.name, lower) {
			if sc.name == "/agent" || sc.name == "/mode" {
				return sc.name + " "
			}

			return sc.name
		}
	}

	return ""
}

func (m *Model) switchSession(resumeID string) {
	if m.opts.NewSession == nil {
		return
	}

	m.persistSession()
	m.drainApprovals(tool.ApprovalAbort)
	if m.opts.Subagents != nil {
		m.opts.Subagents.StopAll()
	}
	if m.opts.Session != nil {
		m.opts.Session.Stop()
	}

	sess, mgr, meta, err := m.opts.NewSession(resumeID)
	if err != nil {
		m.appendLine(toolErrStyle.Render("Failed to switch session: " + err.Error()))

		return
	}

	m.opts.Session = sess
	m.opts.Subagents = mgr
	m.opts.Meta = meta
	m.transcript = nil
	m.streamText.Reset()
	m.streamThinking.Reset()
	m.resetContextStats()
	m.resetSubagentState()
	m.seedTranscriptFromHistory()
	if resumeID == "" {
		m.appendLine(systemNoteStyle.Render("Started new session " + meta.ID))
	} else {
		m.appendLine(systemNoteStyle.Render("Resumed session " + meta.ID))
	}
}

func (m *Model) seedTranscriptFromHistory() {
	if m.opts.Session == nil {
		return
	}
	for _, msg := range m.opts.Session.History() {
		text := strings.TrimSpace(msg.Text())
		if text == "" {
			continue
		}
		if msg.Role == core.RoleUser {
			m.appendLine(userLabelStyle.Render("You: ") + text)
		} else {
			m.appendAssistantMarkdown(text)
		}
	}
}

func (m *Model) persistSession() {
	if m.opts.Store == nil || m.opts.Session == nil {
		return
	}
	ctx := context.Background()
	m.opts.Meta.State = m.opts.Session.State()
	_ = m.opts.Store.SaveMeta(ctx, m.opts.Meta)
	_ = m.opts.Store.SaveHistory(ctx, m.opts.Session.ID(), m.opts.Session.History())
}

func (m *Model) shutdown() {
	m.persistSession()
	m.drainApprovals(tool.ApprovalAbort)
	if m.opts.Subagents != nil {
		m.opts.Subagents.StopAll()
	}
	if m.opts.Session != nil {
		m.opts.Session.Stop()
	}
}

func (m *Model) appendLine(line string) {
	m.transcript = append(m.transcript, transcriptItem{
		kind: itemRaw,
		text: line,
	})
}

func (m *Model) appendAssistantMarkdown(md string) {
	m.transcript = append(m.transcript, transcriptItem{
		kind: itemAssistantMarkdown,
		text: md,
	})
}

func (m *Model) resize() {
	if m.width <= 0 || m.height <= 0 {
		return
	}

	overlayHeight := 0
	if m.pendingApproval != nil {
		overlayHeight = 6
	} else if m.pickingSession || m.pickingAgent || m.pickingSubagent {
		overlayHeight = 10
	}

	// Header (1) + Status (1) + Input (4) + Overlay
	vpHeight := m.height - 6 - overlayHeight
	if vpHeight < 4 {
		vpHeight = 4
	}

	if !m.ready {
		m.viewport = viewport.New(m.width, vpHeight)
		m.ready = true
	} else {
		m.viewport.Width = m.width
		m.viewport.Height = vpHeight
	}

	wrapWidth := max(20, m.width-4)
	if m.mdRenderer == nil || m.mdRenderer.width != wrapWidth {
		m.mdRenderer = newMarkdownRenderer(wrapWidth)
	}

	m.input.SetWidth(max(20, m.width-2))
}

func (m *Model) refreshViewport() {
	if !m.ready {
		return
	}

	transcript := m.transcript
	streamThinking := &m.streamThinking
	streamText := &m.streamText
	assistantLabel := "Assistant:"

	if m.activeSubagentID != "" {
		if sv, ok := m.subagentViews[m.activeSubagentID]; ok {
			transcript = sv.transcript
			streamThinking = &sv.streamThinking
			streamText = &sv.streamText
			assistantLabel = fmt.Sprintf("Subagent (%s):", sv.role)
		}
	}

	wrapWidth := max(20, m.width-4)
	lines := make([]string, 0, len(transcript)+2)

	for i := range transcript {
		it := &transcript[i]
		if it.kind == itemAssistantMarkdown {
			if it.cached == "" || it.cachedAt != wrapWidth {
				rendered := it.text
				if m.mdRenderer != nil {
					rendered = m.mdRenderer.Render(it.text)
				}
				it.cached = assistantLabelStyle.Render(assistantLabel) + "\n" + rendered
				it.cachedAt = wrapWidth
			}
			lines = append(lines, it.cached)

			continue
		}

		if m.width > 4 {
			lines = append(lines, lipgloss.NewStyle().Width(m.width-2).Render(it.text))
		} else {
			lines = append(lines, it.text)
		}
	}

	if !m.hideThinking && streamThinking.Len() > 0 {
		thinking := thinkingStyle.Render("💭 " + streamThinking.String())
		if m.width > 4 {
			thinking = lipgloss.NewStyle().Width(m.width - 2).Render(thinking)
		}
		lines = append(lines, thinking)
	}

	if streamText.Len() > 0 {
		rendered := streamText.String()
		if m.mdRenderer != nil {
			rendered = m.mdRenderer.Render(rendered)
		}
		lines = append(lines, assistantLabelStyle.Render(assistantLabel)+"\n"+rendered)
	}

	wasAtBottom := m.viewport.AtBottom() || m.viewport.TotalLineCount() == 0
	m.viewport.SetContent(strings.Join(lines, "\n\n"))
	if wasAtBottom {
		m.viewport.GotoBottom()
	}
}

// View renders the full TUI layout.
func (m *Model) View() string {
	if !m.ready {
		return "Initializing TUI..."
	}

	// Top header
	var headerText string
	if m.activeSubagentID != "" {
		role := "worker"
		st := "unknown"
		if sv, ok := m.subagentViews[m.activeSubagentID]; ok {
			role = sv.role
			st = sv.status
		}
		headerText = fmt.Sprintf(" ◈ SUBAGENT: %s (%s)  │  status: %s  │  Esc or /main to return",
			m.activeSubagentID, role, st)
	} else {
		dirName := filepath.Base(m.opts.WorkDir)
		subCount := len(m.subagentOrder)
		if subCount == 0 && m.opts.Subagents != nil {
			subCount = len(m.opts.Subagents.List())
		}
		headerText = fmt.Sprintf(" agents v2  │  %s (%s)  │  dir: %s  │  session: %s  │  subagents: %d",
			m.opts.AgentName, m.opts.ModelName, dirName, m.opts.Meta.ID, subCount)
	}
	header := headerStyle.Width(m.width).Render(headerText)

	// Optional overlay
	var overlay string
	if m.pendingApproval != nil {
		overlay = m.renderApprovalOverlay()
	} else if m.pickingSession {
		overlay = m.renderSessionPicker()
	} else if m.pickingAgent {
		overlay = m.renderAgentPicker()
	} else if m.pickingSubagent {
		overlay = m.renderSubagentPicker()
	} else if hint := m.renderSlashHint(); hint != "" {
		overlay = hint
	}

	// Status bar
	stateStr := "idle"
	if m.opts.Session != nil {
		stateStr = string(m.opts.Session.State())
	}
	if stateStr == string(runtime.StateRunning) {
		stateStr = m.spinner.View() + " running"
	}

	mode := approval.ModeAsk
	if m.opts.Gate != nil {
		mode = m.opts.Gate.Mode()
	}

	statusParts := []string{modeBadge(mode), stateStr, m.contextBadge()}
	if badge := m.subagentBadge(); badge != "" {
		statusParts = append(statusParts, badge)
	}
	if !m.lastCtrlC.IsZero() && m.now().Sub(m.lastCtrlC) < ctrlCExitWindow {
		statusParts = append(statusParts, warningTextStyle.Render("Press Ctrl+C again to exit"))
	} else if m.activeSubagentID != "" {
		statusParts = append(statusParts, "Enter: send to subagent  Alt+Enter: interrupt & steer  Esc: main  Ctrl+G: switch")
	} else {
		statusParts = append(statusParts, "Ctrl+C: interrupt/clear (×2 quit)  Shift+Tab: mode  Ctrl+O: sessions  Ctrl+G: subagents  /help")
	}
	status := statusBarStyle.Width(m.width).Render(strings.Join(statusParts, "  │  "))

	sections := []string{header, m.viewport.View()}
	if overlay != "" {
		sections = append(sections, overlay)
	}
	sections = append(sections, m.input.View(), status)

	return lipgloss.JoinVertical(lipgloss.Left, sections...)
}

func (m *Model) renderApprovalOverlay() string {
	req := m.pendingApproval.req
	var b strings.Builder
	if n := len(m.approvalQueue); n > 0 {
		fmt.Fprintf(&b, "Approval required (+%d more pending): %s\n", n, req.Summary)
	} else {
		fmt.Fprintf(&b, "Approval required: %s\n", req.Summary)
	}
	if reason, ok := req.Details["safety_reason"].(string); ok && reason != "" {
		b.WriteString(warningTextStyle.Render("Safety classifier: "+reason) + "\n")
	}
	b.WriteString("[y] Allow   [n] Deny   [a] Abort")

	return approvalBoxStyle.Width(max(20, m.width-2)).Render(b.String())
}

func (m *Model) renderSessionPicker() string {
	var b strings.Builder
	b.WriteString("Sessions for " + m.opts.WorkDir + " (↑/↓ select, Enter resume, Esc close):\n")
	if len(m.sessionList) == 0 {
		b.WriteString("  (no saved sessions in this directory)")
	} else {
		limit := min(len(m.sessionList), 7)
		for i := 0; i < limit; i++ {
			s := m.sessionList[i]
			title := s.Title
			if title == "" {
				title = "(untitled)"
			}
			line := fmt.Sprintf("  %s  %s  [%s]", s.ID, truncate(title, 48), s.UpdatedAt.Local().Format("2006-01-02 15:04"))
			if i == m.pickerIdx {
				line = selectedItemStyle.Render(line)
			}
			b.WriteString(line + "\n")
		}
	}

	return pickerBoxStyle.Width(max(20, m.width-2)).Render(strings.TrimRight(b.String(), "\n"))
}

func (m *Model) renderAgentPicker() string {
	var b strings.Builder
	b.WriteString("Switch agent (↑/↓ select, Enter switch, Esc close):\n")
	limit := min(len(m.opts.Agents), 7)
	for i := 0; i < limit; i++ {
		a := m.opts.Agents[i]
		active := "  "
		if a.Name == m.opts.AgentName {
			active = "* "
		}
		line := fmt.Sprintf("%s%-16s %-26s %s", active, a.Name, a.Model, truncate(a.Description, 40))
		if i == m.agentPickerIdx {
			line = selectedItemStyle.Render(line)
		}
		b.WriteString(line + "\n")
	}

	return pickerBoxStyle.Width(max(20, m.width-2)).Render(strings.TrimRight(b.String(), "\n"))
}

func (m *Model) renderSlashHint() string {
	val := strings.TrimSpace(m.input.Value())
	if !strings.HasPrefix(val, "/") {
		return ""
	}

	var matches []string
	if strings.HasPrefix(val, "/agent ") {
		prefix := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(val, "/agent ")))
		for _, a := range m.opts.Agents {
			if prefix == "" || strings.HasPrefix(strings.ToLower(a.Name), prefix) {
				matches = append(matches, fmt.Sprintf("/agent %s (%s)", a.Name, a.Model))
			}
		}
	} else {
		lower := strings.ToLower(val)
		for _, sc := range slashCommands {
			if strings.HasPrefix(sc.name, lower) {
				matches = append(matches, fmt.Sprintf("%s — %s", sc.name, sc.desc))
			}
		}
	}

	if len(matches) == 0 {
		return ""
	}
	if len(matches) > 5 {
		matches = matches[:5]
	}

	return systemNoteStyle.Render("Tab to complete:\n  " + strings.Join(matches, "\n  "))
}

func compactJSON(s string) string {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) > 120 {
		return trimmed[:120] + "..."
	}

	return trimmed
}

func truncate(s string, maxLen int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= maxLen {
		return s
	}

	return s[:maxLen] + "..."
}

func (m *Model) resetContextStats() {
	m.lastUsage = core.Usage{}
	m.sessionUsage = core.Usage{}
	m.modelCalls = 0
	m.compactions = 0
}

func (m *Model) contextBadge() string {
	in := m.lastUsage.InputTokens
	maxCtx := m.opts.MaxContextTokens
	if maxCtx > 0 {
		pct := (in * 100) / maxCtx

		return fmt.Sprintf("ctx: %s/%s (%d%%)", formatTokens(in), formatTokens(maxCtx), pct)
	}

	return fmt.Sprintf("ctx: %s", formatTokens(in))
}

func (m *Model) formatContextReport() string {
	in := m.lastUsage.InputTokens
	maxCtx := m.opts.MaxContextTokens

	var b strings.Builder
	b.WriteString("Context usage:\n")
	if maxCtx > 0 {
		pct := (in * 100) / maxCtx
		fmt.Fprintf(&b, "  Current window: %s / %s tokens (%d%%)", formatTokens(in), formatTokens(maxCtx), pct)
	} else {
		fmt.Fprintf(&b, "  Current window: %s tokens (no compaction limit configured)", formatTokens(in))
	}
	if m.lastUsage.CachedTokens > 0 {
		fmt.Fprintf(&b, " (cached: %s)", formatTokens(m.lastUsage.CachedTokens))
	}
	b.WriteString("\n")

	fmt.Fprintf(&b, "  Session totals: in=%s, out=%s", formatTokens(m.sessionUsage.InputTokens), formatTokens(m.sessionUsage.OutputTokens))
	if m.sessionUsage.CachedTokens > 0 {
		fmt.Fprintf(&b, ", cached=%s", formatTokens(m.sessionUsage.CachedTokens))
	}
	fmt.Fprintf(&b, " (%d model calls)\n", m.modelCalls)

	historyLen := 0
	if m.opts.Session != nil {
		historyLen = len(m.opts.Session.History())
	}
	fmt.Fprintf(&b, "  Messages in history: %d", historyLen)
	if m.modelCalls == 0 && historyLen > 0 {
		b.WriteString(" (token count updates after next model call)")
	}
	if m.compactions > 0 {
		fmt.Fprintf(&b, "\n  Compactions this session: %d", m.compactions)
	}

	if m.opts.Session != nil {
		writeContextBreakdown(&b, m.opts.Session.InspectContext())
	}

	return b.String()
}

func writeContextBreakdown(b *strings.Builder, bd runtime.ContextBreakdown) {
	total := bd.TotalEstimatedTokens
	fmt.Fprintf(b, "\n\nEstimated breakdown (~%s tokens):", formatTokens(total))

	fmt.Fprintf(b, "\n  System prompt:        ~%s%s", formatTokens(bd.SystemPromptTokens), formatPercent(bd.SystemPromptTokens, total))

	if bd.ProjectInstructionsTokens > 0 || len(bd.InstructionFiles) > 0 {
		names := make([]string, 0, len(bd.InstructionFiles))
		for _, f := range bd.InstructionFiles {
			if len(bd.InstructionFiles) > 1 {
				names = append(names, fmt.Sprintf("%s (~%s)", f.Name, formatTokens(f.Tokens)))
			} else {
				names = append(names, f.Name)
			}
		}
		fmt.Fprintf(b, "\n  Project instructions: ~%s%s", formatTokens(bd.ProjectInstructionsTokens), formatPercent(bd.ProjectInstructionsTokens, total))
		if len(names) > 0 {
			fmt.Fprintf(b, " [%s]", strings.Join(names, ", "))
		}
	}

	if bd.SkillsTokens > 0 || len(bd.SkillNames) > 0 {
		fmt.Fprintf(b, "\n  Skills (%d):           ~%s%s", len(bd.SkillNames), formatTokens(bd.SkillsTokens), formatPercent(bd.SkillsTokens, total))
		if len(bd.SkillNames) > 0 {
			fmt.Fprintf(b, " [%s]", strings.Join(bd.SkillNames, ", "))
		}
	}

	toolNames := make([]string, 0, len(bd.Tools))
	for _, t := range bd.Tools {
		toolNames = append(toolNames, t.Name)
	}
	fmt.Fprintf(b, "\n  Tools (%d):            ~%s%s", len(bd.Tools), formatTokens(bd.ToolsTokens), formatPercent(bd.ToolsTokens, total))
	if len(toolNames) > 0 {
		fmt.Fprintf(b, " [%s]", strings.Join(toolNames, ", "))
	}

	if len(bd.ServerTools) > 0 {
		fmt.Fprintf(b, "\n  Server tools (%d):     %s", len(bd.ServerTools), strings.Join(bd.ServerTools, ", "))
	}

	mb := bd.Messages
	fmt.Fprintf(b, "\n  Messages (%d):         ~%s%s", mb.MessageCount, formatTokens(mb.TotalTokens), formatPercent(mb.TotalTokens, total))
	if mb.UserTokens > 0 {
		fmt.Fprintf(b, "\n    User:               ~%s", formatTokens(mb.UserTokens))
	}
	if mb.AssistantTokens > 0 {
		fmt.Fprintf(b, "\n    Assistant:          ~%s", formatTokens(mb.AssistantTokens))
	}
	if mb.ToolCallCount > 0 {
		fmt.Fprintf(b, "\n    Tool calls (%d):     ~%s", mb.ToolCallCount, formatTokens(mb.ToolCallTokens))
	}
	if mb.ToolResultCount > 0 {
		fmt.Fprintf(b, "\n    Tool results (%d):   ~%s", mb.ToolResultCount, formatTokens(mb.ToolResultTokens))
	}
	if mb.MediaCount > 0 {
		fmt.Fprintf(b, "\n    Media (%d):          ~%s", mb.MediaCount, formatTokens(mb.MediaTokens))
	}
}

func formatPercent(part, total int) string {
	if total <= 0 || part <= 0 {
		return ""
	}

	return fmt.Sprintf(" (%d%%)", (part*100)/total)
}

func formatTokens(n int) string {
	switch {
	case n >= 1_000_000:
		s := fmt.Sprintf("%.2f", float64(n)/1_000_000.0)
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")

		return s + "M"
	case n >= 1_000:
		s := fmt.Sprintf("%.1f", float64(n)/1_000.0)
		s = strings.TrimSuffix(s, ".0")

		return s + "k"
	default:
		return fmt.Sprintf("%d", n)
	}
}

package tui

import (
	"context"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/runtime"
	"github.com/Shonei/agents/pkg/subagent"
)

type subagentView struct {
	id             string
	role           string
	status         string
	prompt         string
	transcript     []transcriptItem
	streamText     strings.Builder
	streamThinking strings.Builder
	lastActivity   string
	usage          core.Usage
}

type subagentPickerItem struct {
	id     string // "" means main orchestrator session
	label  string
	status string
	detail string
}

func (m *Model) resetSubagentState() {
	m.subagentViews = make(map[string]*subagentView)
	m.subagentOrder = nil
	m.activeSubagentID = ""
	m.pickingSubagent = false
	m.subagentPickerIdx = 0
	m.turnInFlight = false
	m.pendingWakeups = nil
}

func (m *Model) ensureSubagentView(id, role string) *subagentView {
	if m.subagentViews == nil {
		m.subagentViews = make(map[string]*subagentView)
	}
	if sv, ok := m.subagentViews[id]; ok {
		if sv.role == "" && role != "" {
			sv.role = role
		}

		return sv
	}

	sv := &subagentView{
		id:     id,
		role:   role,
		status: string(subagent.StatusRunning),
	}
	m.subagentViews[id] = sv
	m.subagentOrder = append(m.subagentOrder, id)

	return sv
}

func (sv *subagentView) appendLine(line string) {
	sv.transcript = append(sv.transcript, transcriptItem{
		kind: itemRaw,
		text: line,
	})
}

func (sv *subagentView) appendAssistantMarkdown(md string) {
	sv.transcript = append(sv.transcript, transcriptItem{
		kind: itemAssistantMarkdown,
		text: md,
	})
}

func (sv *subagentView) flushStreams(hideThinking bool) {
	if sv.streamThinking.Len() > 0 {
		if !hideThinking {
			sv.appendLine(thinkingStyle.Render("💭 " + strings.TrimSpace(sv.streamThinking.String())))
		}
		sv.streamThinking.Reset()
	}
	if sv.streamText.Len() > 0 {
		sv.appendAssistantMarkdown(strings.TrimSpace(sv.streamText.String()))
		sv.streamText.Reset()
	}
}

func (m *Model) handleSubagentInnerEvent(id, role string, ev core.Event) {
	sv := m.ensureSubagentView(id, role)

	switch ev.Type {
	case core.EventThinkingDelta:
		sv.streamThinking.WriteString(ev.Text)
		sv.lastActivity = "thinking..."
	case core.EventTextDelta:
		sv.streamText.WriteString(ev.Text)
		sv.lastActivity = "responding..."
	case core.EventMessageCompleted:
		sv.flushStreams(m.hideThinking)
		if ev.Usage != nil && (ev.Usage.InputTokens > 0 || ev.Usage.OutputTokens > 0) {
			sv.usage.InputTokens += ev.Usage.InputTokens
			sv.usage.OutputTokens += ev.Usage.OutputTokens
			sv.usage.CachedTokens += ev.Usage.CachedTokens
			sv.appendLine(systemNoteStyle.Render(
				fmt.Sprintf("[tokens in=%d out=%d]", ev.Usage.InputTokens, ev.Usage.OutputTokens),
			))
		}
	case core.EventToolCallStarted:
		sv.flushStreams(m.hideThinking)
		sv.lastActivity = "⚙ " + ev.ToolName
		sv.appendLine(toolStyle.Render(fmt.Sprintf("⚙ %s %s", ev.ToolName, compactJSON(string(ev.ToolInput)))))
	case core.EventToolApprovalRequested:
		sv.appendLine(systemNoteStyle.Render("✓ " + ev.Text))
	case core.EventToolCallCompleted:
		if ev.ToolResult != nil {
			preview := truncate(strings.TrimSpace(ev.ToolResult.Content), 240)
			if ev.ToolResult.IsError {
				sv.appendLine(toolErrStyle.Render(fmt.Sprintf("✗ %s: %s", ev.ToolName, preview)))
			} else {
				sv.appendLine(systemNoteStyle.Render(fmt.Sprintf("↳ %s: %s", ev.ToolName, preview)))
			}
		}
	case core.EventSteeringInjected:
		sv.appendLine(systemNoteStyle.Render("↪ Steering injected into loop"))
	case core.EventWarning:
		sv.appendLine(warningTextStyle.Render("⚠ " + ev.Text))
	case core.EventError:
		sv.flushStreams(m.hideThinking)
		sv.lastActivity = "error"
		sv.appendLine(toolErrStyle.Render("Error: " + ev.Text))
	}
}

func (m *Model) handleSubagentStateChanged(ev core.Event) tea.Cmd {
	sv := m.ensureSubagentView(ev.SubagentID, ev.SubagentRole)
	sv.status = ev.SubagentState

	switch subagent.Status(ev.SubagentState) {
	case subagent.StatusFailed:
		sv.flushStreams(m.hideThinking)
		sv.lastActivity = "failed"
		if ev.Text != "" {
			sv.appendLine(toolErrStyle.Render("Failed: " + ev.Text))
			m.appendLine(toolErrStyle.Render(
				fmt.Sprintf("◈ Subagent %s (%s) failed: %s", ev.SubagentID, ev.SubagentRole, truncate(ev.Text, 160)),
			))
		} else {
			m.appendLine(toolErrStyle.Render(
				fmt.Sprintf("◈ Subagent %s (%s) failed", ev.SubagentID, ev.SubagentRole),
			))
		}

		return m.maybeWakeOrchestrator(ev.SubagentID, ev.SubagentRole, ev.SubagentState, ev.Text)

	case subagent.StatusCompleted, subagent.StatusWaiting:
		sv.flushStreams(m.hideThinking)
		sv.lastActivity = ev.SubagentState

		return m.maybeWakeOrchestrator(ev.SubagentID, ev.SubagentRole, ev.SubagentState, ev.Text)

	case subagent.StatusRunning:
		sv.lastActivity = "running..."
	}

	return nil
}

// maybeWakeOrchestrator wakes the main orchestrator session when a background
// subagent completes or fails, unless an explicit wait_subagents call is
// already consuming the result.
func (m *Model) maybeWakeOrchestrator(id, role, state, fallbackText string) tea.Cmd {
	if m.opts.Session == nil || m.opts.Subagents == nil {
		return nil
	}

	msgs := m.opts.Subagents.DrainInboxFor(id)
	if len(msgs) == 0 {
		// Either a Wait/WaitAll caller is active or already consumed the result.
		return nil
	}

	var b strings.Builder
	for i, msg := range msgs {
		if i > 0 {
			b.WriteString("\n\n")
		}
		if msg.IsError || state == string(subagent.StatusFailed) {
			fmt.Fprintf(&b, "[Subagent %s (%s) failed]\n%s", id, role, strings.TrimSpace(msg.Content))
		} else {
			content := strings.TrimSpace(msg.Content)
			if content == "" {
				content = strings.TrimSpace(fallbackText)
			}
			fmt.Fprintf(&b, "[Subagent %s (%s) %s]\n%s", id, role, state, content)
		}
	}

	return m.deliverWakeup(b.String())
}

func (m *Model) deliverWakeup(wakeText string) tea.Cmd {
	if m.opts.Session == nil || strings.TrimSpace(wakeText) == "" {
		return nil
	}

	// If the orchestrator is currently running, inject as non-cancelling steering.
	if m.opts.Session.TrySteer(core.NewTextMessage(core.RoleUser, wakeText), false) {
		return nil
	}

	// If a turn is already being started, or we're paused/awaiting approval,
	// queue the wakeup until the session settles back to idle.
	if m.turnInFlight || m.pendingApproval != nil || m.opts.Session.State() != runtime.StateIdle {
		m.pendingWakeups = append(m.pendingWakeups, wakeText)

		return nil
	}

	return m.startSubagentWakeCmd(wakeText)
}

func (m *Model) flushPendingWakeups() tea.Cmd {
	if len(m.pendingWakeups) == 0 || m.opts.Session == nil || m.turnInFlight || m.pendingApproval != nil {
		return nil
	}
	if m.opts.Session.State() != runtime.StateIdle {
		return nil
	}

	combined := strings.Join(m.pendingWakeups, "\n\n")
	m.pendingWakeups = nil

	return m.startSubagentWakeCmd(combined)
}

func (m *Model) startSubagentWakeCmd(wakeText string) tea.Cmd {
	m.turnInFlight = true
	m.appendLine(subagentStyle.Render("◈ Waking orchestrator with subagent result"))
	sess := m.opts.Session

	return func() tea.Msg {
		_, err := sess.RunTurn(context.Background(), core.NewTextMessage(core.RoleUser, wakeText))

		return turnFinishedMsg{err: err}
	}
}

func (m *Model) subagentPickerItems() []subagentPickerItem {
	mainState := "idle"
	if m.opts.Session != nil {
		mainState = string(m.opts.Session.State())
	}

	items := []subagentPickerItem{{
		id:     "",
		label:  fmt.Sprintf("main (%s)", m.opts.AgentName),
		status: mainState,
		detail: m.opts.ModelName,
	}}

	seen := make(map[string]bool)
	for _, id := range m.subagentOrder {
		sv, ok := m.subagentViews[id]
		if !ok {
			continue
		}
		seen[id] = true
		items = append(items, subagentPickerItem{
			id:     sv.id,
			label:  fmt.Sprintf("%s (%s)", sv.id, sv.role),
			status: sv.status,
			detail: sv.lastActivity,
		})
	}

	// Include any subagents known to Manager that haven't emitted a view event yet.
	if m.opts.Subagents != nil {
		for _, h := range m.opts.Subagents.List() {
			if seen[h.ID] {
				continue
			}
			items = append(items, subagentPickerItem{
				id:     h.ID,
				label:  fmt.Sprintf("%s (%s)", h.ID, h.Role),
				status: string(h.Status),
				detail: "",
			})
		}
	}

	return items
}

func (m *Model) openSubagentPicker() {
	items := m.subagentPickerItems()
	if len(items) <= 1 {
		m.appendLine(systemNoteStyle.Render("No subagents spawned in this session."))
		m.refreshViewport()

		return
	}

	m.subagentPickerIdx = 0
	for i, it := range items {
		if it.id == m.activeSubagentID {
			m.subagentPickerIdx = i

			break
		}
	}
	m.pickingSubagent = true
	m.resize()
}

func (m *Model) selectSubagent(query string) {
	q := strings.TrimSpace(query)
	if q == "" || strings.EqualFold(q, "main") {
		m.activeSubagentID = ""
		m.refreshViewport()

		return
	}

	items := m.subagentPickerItems()
	for _, it := range items {
		if it.id == "" {
			continue
		}
		if it.id == q || strings.HasPrefix(it.id, q) {
			m.ensureSubagentView(it.id, "")
			m.activeSubagentID = it.id
			m.refreshViewport()

			return
		}
	}

	// Fallback: match by role if unique.
	var matchedID string
	for _, id := range m.subagentOrder {
		if sv := m.subagentViews[id]; sv != nil && strings.EqualFold(sv.role, q) {
			matchedID = id
		}
	}
	if matchedID != "" {
		m.activeSubagentID = matchedID
		m.refreshViewport()

		return
	}

	m.appendLine(systemNoteStyle.Render(fmt.Sprintf("Subagent %q not found. Use /subagents or Ctrl+G to list.", q)))
	m.refreshViewport()
}

func (m *Model) sendToActiveSubagent(text string, interrupt bool) {
	sv := m.subagentViews[m.activeSubagentID]
	if sv == nil {
		m.activeSubagentID = ""
		m.refreshViewport()

		return
	}

	if m.opts.Subagents == nil {
		sv.appendLine(toolErrStyle.Render("Subagent manager is not available."))
		m.refreshViewport()

		return
	}

	if err := m.opts.Subagents.Send(sv.id, text, interrupt); err != nil {
		sv.appendLine(toolErrStyle.Render("Send failed: " + err.Error()))
		m.refreshViewport()

		return
	}

	label := "You: "
	if interrupt {
		label = "You (interrupt & steer): "
	}
	sv.appendLine(userLabelStyle.Render(label) + text)
	m.refreshViewport()
}

func (m *Model) renderSubagentPicker() string {
	items := m.subagentPickerItems()
	var b strings.Builder
	b.WriteString("Switch session view (↑/↓ select, Enter switch, Esc close):\n")
	limit := min(len(items), 8)
	for i := 0; i < limit; i++ {
		it := items[i]
		active := "  "
		if it.id == m.activeSubagentID {
			active = "* "
		}
		line := fmt.Sprintf("%s%-34s [%-9s] %s", active, truncate(it.label, 34), it.status, truncate(it.detail, 36))
		if i == m.subagentPickerIdx {
			line = selectedItemStyle.Render(line)
		}
		b.WriteString(line + "\n")
	}

	return pickerBoxStyle.Width(max(20, m.width-2)).Render(strings.TrimRight(b.String(), "\n"))
}

func (m *Model) subagentBadge() string {
	total := len(m.subagentOrder)
	if total == 0 && m.opts.Subagents != nil {
		total = len(m.opts.Subagents.List())
	}
	if total == 0 {
		return ""
	}

	running := 0
	for _, id := range m.subagentOrder {
		if sv := m.subagentViews[id]; sv != nil && sv.status == string(subagent.StatusRunning) {
			running++
		}
	}
	if running > 0 {
		return subagentStyle.Render(fmt.Sprintf("◈ %d/%d running", running, total))
	}

	return subagentStyle.Render(fmt.Sprintf("◈ %d subagents", total))
}

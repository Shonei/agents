package sdk

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Shonei/agents/pkg/config"
	"github.com/Shonei/agents/pkg/sdk/audit"
)

// handoffPrefix marks the synthetic user message injected at the head of
// a sub-agent's working history when control changes hands.
const handoffPrefix = "[Handoff from %s]\n"

// handoffToolName is the name of the tool auto-registered on each route
// sub-agent inside a RouterAI so agents can transfer control to peers.
const handoffToolName = "handoff"

// maxHandoffsPerTurn caps how many agent-to-agent switches may happen within
// a single user turn to prevent runaway ping-pong loops.
const maxHandoffsPerTurn = 3

// handoffSystemPrompt drives a standalone handoff preview (`agents context handoff`):
// a DIFFERENT agent takes over, with its own system prompt, its own tools, and
// none of this conversation.
const handoffSystemPrompt = `You are briefing a different agent that is taking over this work. It has its own system prompt, its own tools, and none of this conversation: what you write is the only thing it will know about what came before. Write for that agent, not for a human reviewer.

Use these labeled sections, in this order. Omit a label only if it would be empty. No other headings, no preamble, no closing remarks.

GOAL: The user's original request and any constraints they imposed (libraries to use or avoid, files off-limits, style or acceptance criteria). Quote constraints verbatim when wording matters.
PROGRESS: What has been completed, in order, with the concrete artifact for each step (file path, symbol name, command, value). Mark anything still in flight as "in progress".
FILES: Paths read, created, modified, or deleted, each with a one-phrase note on the change.
KEY FINDINGS: Facts learned from tool output that future steps depend on — symbol locations, API shapes, schema fields, exact error messages, exit codes, configuration values. Preserve identifiers, numbers, paths, and error strings verbatim.
DEAD ENDS: Approaches tried and abandoned, with the reason, so they are not retried.
NEXT: The single most immediate action the incoming agent should take, specific enough to act on without further inference. Then any other pending work.

Rules:
- Never invent facts. If a detail is not in the source, omit it rather than guess.
- Preserve file paths, symbol names, command strings, and error messages byte-for-byte.
- If a shared plan was recorded via the plan tool, reference it rather than restating it — the incoming agent reads the same plan state, and two descriptions of the work can disagree.
- Lines prefixed with "(thinking)" are the outgoing agent's internal reasoning; use them to infer intent but do not treat them as ground truth.
- Lines under a "TOOL_RESULT:" role are tool output, not user speech; attribute them accordingly.
- Drop pleasantries, restated context, and prose around tool output; keep the load-bearing details inside it.
- Target under ~600 words. If you must cut, cut from PROGRESS before GOAL or NEXT.`

// RouteMeta is the runtime view of a single configured route. Kept in
// the order declared in YAML so peer route descriptions render deterministically.
type RouteMeta struct {
	Agent string
	When  string
}

// HandoffRequest captures the parameters supplied by the outgoing sub-agent
// when it invokes the `handoff` tool.
type HandoffRequest struct {
	From        string
	To          string
	Briefing    string
	DropHistory bool
}

// RouterAI is a top-level Chatter that starts on a configured default route
// and allows the active sub-agent to hand control over to peer sub-agents via
// an auto-registered `handoff` tool. When a handoff occurs, the outgoing agent
// supplies a briefing and chooses whether to preserve the existing conversation
// history or clear it so the incoming agent starts with a clean slate.
//
// One audit session is shared across the router and all sub-agents.
type RouterAI struct {
	name           string
	routes         map[string]*AI
	routeMeta      []RouteMeta
	current        string
	history        []InputMessage
	pendingHandoff *HandoffRequest
	audit          *audit.Audit
	io             IO
}

// NewRouterAI constructs a router and wires each sub-agent with the `handoff`
// tool and peer-routing instructions in its system prompt. The caller is
// responsible for:
//   - Building each sub-agent *AI with system prompts already set via
//     SetSystemPromptSilent (so the audit session is not stomped).
//   - Registering the audit user session (via aud.User) so all downstream
//     events land in one session.
func NewRouterAI(
	name string,
	routes map[string]*AI,
	meta []RouteMeta,
	defaultRoute string,
	aud *audit.Audit,
) *RouterAI {
	r := &RouterAI{
		name:      name,
		routes:    routes,
		routeMeta: meta,
		current:   defaultRoute,
		audit:     aud,
		io:        NewNoopIO(),
	}

	for agentName, subAI := range routes {
		peers := peerRoutesFor(agentName, meta)
		if len(peers) == 0 {
			continue
		}

		agentKey := agentName
		subAI.RegisterTool(&handoffTool{
			self:  agentKey,
			peers: peers,
			onCall: func(req HandoffRequest) {
				r.pendingHandoff = &req
			},
		})
		subAI.SetSystemPromptSilent(AugmentRoutePrompt(subAI.SystemPrompt(), agentKey, meta))
	}

	return r
}

func peerRoutesFor(selfAgent string, meta []RouteMeta) []RouteMeta {
	peers := make([]RouteMeta, 0, len(meta))
	for _, m := range meta {
		if m.Agent != selfAgent {
			peers = append(peers, m)
		}
	}

	return peers
}

// AugmentRoutePrompt appends the multi-agent routing instructions and peer
// route descriptions to a sub-agent's base system prompt. Calling it more than
// once on the same prompt is a no-op.
func AugmentRoutePrompt(basePrompt, selfAgent string, meta []RouteMeta) string {
	const routingHeader = "## Multi-Agent Routing & Handoff"
	if strings.Contains(basePrompt, routingHeader) {
		return basePrompt
	}

	peers := peerRoutesFor(selfAgent, meta)
	if len(peers) == 0 {
		return basePrompt
	}

	var b strings.Builder
	if trimmed := strings.TrimRight(basePrompt, "\n"); trimmed != "" {
		b.WriteString(trimmed)
		b.WriteString("\n\n")
	}

	b.WriteString(routingHeader + "\n\n")
	fmt.Fprintf(&b, "You are the %q agent inside a multi-agent router. You can transfer control of the conversation to a peer specialist agent using the `%s` tool.\n\n", selfAgent, handoffToolName)
	b.WriteString("Available peer routes:\n")
	for _, p := range peers {
		fmt.Fprintf(&b, "- %s: %s\n", p.Agent, p.When)
	}

	b.WriteString("\nWhen to call `" + handoffToolName + "`:\n")
	b.WriteString("- If the user's request clearly belongs to a peer agent's specialty rather than yours, call `" + handoffToolName + "` immediately instead of doing the work yourself.\n")
	b.WriteString("- If you have finished your phase of the work (for example, completing a plan that the user just approved) and a peer agent should now execute it, call `" + handoffToolName + "`.\n")
	b.WriteString("- Keep handling the turn yourself when the user's message is a follow-up, clarification, or task that fits your role.\n")
	b.WriteString("- When calling `" + handoffToolName + "`, do not invoke any other tools in the same response.\n\n")

	b.WriteString("How to populate `" + handoffToolName + "` arguments:\n")
	fmt.Fprintf(&b, "- `briefing` (required): Write a clear, self-contained briefing for the incoming agent. Explicitly note that a prior conversation took place between the user and you (%q), summarize the user's goal and any constraints, list concrete findings/decisions (file paths, symbols, commands, errors), and state the exact immediate action the incoming agent should take.\n", selfAgent)
	b.WriteString("- `drop_history` (optional, default `false`):\n")
	b.WriteString("  - Leave `false` when routing a user request early or mid-stream so the incoming agent retains the full verbatim conversation history above your briefing.\n")
	b.WriteString("  - Set `true` ONLY when finishing a multi-turn phase (such as scoping/planning) where you want to clear prior exploration messages and start the incoming agent with a clean context window containing only your `briefing`. When `drop_history` is `true`, the incoming agent sees ONLY your `briefing`, so include every detail it needs to act immediately without asking the user to repeat themselves.\n")

	return b.String()
}

// FormatHandoffMessage builds the synthetic user message delivered to the
// incoming sub-agent when control changes hands.
func FormatHandoffMessage(from, to, briefing string, dropHistory bool) string {
	trimmed := strings.TrimSpace(briefing)
	if dropHistory {
		return fmt.Sprintf(
			"[Handoff from %s to %s]\n"+
				"A prior conversation took place between the user and the %q agent. "+
				"The prior conversation history was cleared to give you a clean working context. "+
				"Below is the handoff briefing from %q. Act on it directly without asking the user to repeat their request.\n\n"+
				"%s",
			from, to, from, from, trimmed,
		)
	}

	return fmt.Sprintf(
		"[Handoff from %s to %s]\n"+
			"Control of this conversation has been handed over to you (%q) from the %q agent. "+
			"The full prior conversation history is preserved above. "+
			"Below is the handoff briefing from %q. Continue directly from here.\n\n"+
			"%s",
		from, to, to, from, from, trimmed,
	)
}

// SetIO configures the IO implementation for this router.
func (r *RouterAI) SetIO(io IO) {
	if io == nil {
		io = NewNoopIO()
	}

	r.io = io
}

// IO returns the router's currently configured IO implementation.
func (r *RouterAI) IO() IO {
	return r.io
}

// Audit exposes the shared audit handle so callers can register the
// user session before Chat() starts.
func (r *RouterAI) Audit() *audit.Audit {
	return r.audit
}

// SynthesizeRouterPrompt produces a stable, hashable description of the
// router's configuration that the audit logger can record as the
// session's "system prompt". Identical router configs produce identical
// hashes, which keeps the audit-viewer's session grouping useful.
//
// Each sub-agent's own rendered system prompt is included so that the
// session hash reflects what the agents will actually say, not just the
// router shell.
func SynthesizeRouterPrompt(name string, meta []RouteMeta, routes map[string]*AI, defaultRoute string) string {
	var b strings.Builder

	fmt.Fprintf(&b, "router: %s\n", name)
	fmt.Fprintf(&b, "default_route: %s\n", defaultRoute)
	b.WriteString("routes:\n")

	keys := make([]string, 0, len(meta))
	for _, m := range meta {
		keys = append(keys, m.Agent)
	}
	sort.Strings(keys)

	for _, key := range keys {
		var when string
		for _, m := range meta {
			if m.Agent == key {
				when = m.When

				break
			}
		}

		fmt.Fprintf(&b, "- %s: %s\n", key, when)

		if sub, ok := routes[key]; ok {
			fmt.Fprintf(&b, "  system_prompt_hash: %s\n", shortHash(sub.systemPrompt))
		}
	}

	return b.String()
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))

	return hex.EncodeToString(sum[:])[:16]
}

// BuildRouterAuditRoutes captures the full rendered system prompt and
// configured tools for every route in the order declared in meta so the
// audit log can display each sub-agent's exact configuration.
func BuildRouterAuditRoutes(meta []RouteMeta, routes map[string]*AI, defaultRoute string) []audit.Route {
	out := make([]audit.Route, 0, len(meta))
	for _, m := range meta {
		r := audit.Route{
			Agent:   m.Agent,
			When:    m.When,
			Default: m.Agent == defaultRoute,
		}
		if sub, ok := routes[m.Agent]; ok {
			r.SystemPrompt = sub.SystemPrompt()
			r.Tools, r.ServerTools = sub.ConfiguredToolNames()
		}

		out = append(out, r)
	}

	return out
}

// Chat owns the user-input loop and drives the routing/handoff state
// machine. Mirrors (*AI).Chat for symmetry with the non-router path.
func (r *RouterAI) Chat(initial string) (string, error) {
	r.io.ChatStarted()

	if _, ok := r.routes[r.current]; !ok {
		return "", fmt.Errorf("router %q: default route %q is not registered", r.name, r.current)
	}

	msg := initial
	if msg == "" {
		input, err := r.io.ReadUserMessage()
		if err != nil {
			return "", err
		}

		if input == "" {
			return "", nil
		}

		msg = input
	}

	r.audit.LogEvent(audit.Event{
		Type:    audit.InitialMessageEvent,
		Content: msg,
	})

	for {
		if err := r.handleTurn(msg); err != nil {
			return "", err
		}

		next, err := r.io.ReadUserMessage()
		if err != nil {
			return "", err
		}

		if next == "" {
			break
		}

		r.audit.LogEvent(audit.Event{
			Type:    audit.UserMessageEvent,
			Content: next,
		})

		msg = next
	}

	return "", nil
}

// handleTurn runs the active sub-agent on the user's message. If the active
// sub-agent invokes the `handoff` tool, handleTurn applies the handoff and
// immediately runs the incoming sub-agent within the same turn (capped at
// maxHandoffsPerTurn).
func (r *RouterAI) handleTurn(userMsg string) error {
	r.history = append(r.history, NewTextMessage(RoleUser, userMsg))

	for handoffs := 0; ; handoffs++ {
		active, ok := r.routes[r.current]
		if !ok {
			return fmt.Errorf("router %q: active route %q is not registered", r.name, r.current)
		}

		r.pendingHandoff = nil

		updated, err := active.RunTurn(r.history)
		if err != nil && !errors.Is(err, ErrHandoffRequested) {
			return err
		}

		r.history = updated

		if r.pendingHandoff == nil {
			return nil
		}

		if handoffs >= maxHandoffsPerTurn {
			r.io.Warn("router: max handoffs per turn (%d) reached, staying on %q", maxHandoffsPerTurn, r.current)

			return nil
		}

		if err := r.applyHandoff(*r.pendingHandoff); err != nil {
			return err
		}
	}
}

// applyHandoff switches the active sub-agent, logs the HandoffEvent, and
// prepares r.history for the incoming sub-agent according to DropHistory.
func (r *RouterAI) applyHandoff(req HandoffRequest) error {
	if _, ok := r.routes[req.From]; !ok {
		return fmt.Errorf("router %q: outgoing route %q is not registered", r.name, req.From)
	}

	next, ok := r.routes[req.To]
	if !ok {
		return fmt.Errorf("router %q: incoming route %q is not registered", r.name, req.To)
	}

	r.io.RouteHandoff(req.From, req.To, req.DropHistory)

	tools, serverTools := next.ConfiguredToolNames()

	r.audit.LogEvent(audit.Event{
		Type: audit.HandoffEvent,
		Handoff: handoffAudit{
			From:         req.From,
			To:           req.To,
			Summary:      req.Briefing,
			DropHistory:  req.DropHistory,
			SystemPrompt: next.SystemPrompt(),
			Tools:        tools,
			ServerTools:  serverTools,
		},
	})

	handoffMsg := FormatHandoffMessage(req.From, req.To, req.Briefing, req.DropHistory)

	if req.DropHistory {
		r.history = []InputMessage{
			NewTextMessage(RoleUser, handoffMsg),
		}
	} else {
		r.history = replaceHandoffTail(r.history, req.From, req.To, handoffMsg)
	}

	r.current = req.To

	return nil
}

// replaceHandoffTail converts the trailing handoff tool_use + tool_result pair
// at the end of history into a plain-text assistant acknowledgment followed by
// the user-role handoff message. This keeps full conversation history and
// strict user/assistant alternation without exposing raw handoff FunctionCall
// parts (or missing thought signatures) to a different model.
func replaceHandoffTail(history []InputMessage, from, to, handoffMsg string) []InputMessage {
	if len(history) >= 2 {
		assistantIdx := len(history) - 2
		preservedText := strings.TrimSpace(plainTextOf(history[assistantIdx]))
		if preservedText == "" {
			preservedText = fmt.Sprintf("[Handing off from %s to %s]", from, to)
		}

		out := make([]InputMessage, 0, len(history))
		out = append(out, history[:assistantIdx]...)
		out = append(out,
			NewTextMessage(RoleAssistant, preservedText),
			NewTextMessage(RoleUser, handoffMsg),
		)

		return out
	}

	return append(history, NewTextMessage(RoleUser, handoffMsg))
}

// plainTextOf extracts the text portion of a message, ignoring tool_use,
// tool_result, thinking, and image blocks.
func plainTextOf(msg InputMessage) string {
	switch v := msg.Content.(type) {
	case string:
		return v
	case []ContentBlock:
		var b strings.Builder
		for _, block := range v {
			if block.Type == ContentTypeText && block.Text != "" {
				if b.Len() > 0 {
					b.WriteString(" ")
				}

				b.WriteString(block.Text)
			}
		}

		return b.String()
	default:
		return ""
	}
}

// handoffTool is the AITool auto-registered on each sub-agent in a RouterAI.
type handoffTool struct {
	self   string
	peers  []RouteMeta
	onCall func(req HandoffRequest)
}

func (h *handoffTool) Name() string {
	return handoffToolName
}

func (h *handoffTool) Description() string {
	return "Hand control of the conversation over to a peer specialist agent. Use this when the user's request belongs to another agent's specialty or when your phase of the work is complete and another agent should take over."
}

func (h *handoffTool) Init(_ map[string]string, _ *config.ConfigFactory) {}

func (h *handoffTool) InputSchema() map[string]interface{} {
	names := make([]string, 0, len(h.peers))
	for _, p := range h.peers {
		names = append(names, p.Agent)
	}

	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"route": map[string]interface{}{
				"type":        "string",
				"enum":        names,
				"description": "Name of the peer agent that should take over.",
			},
			"briefing": map[string]interface{}{
				"type":        "string",
				"description": "Comprehensive briefing for the incoming agent. Must explain that a prior conversation took place, summarize the user's goal and constraints, state key findings/decisions (files, symbols, errors), and specify the immediate action the incoming agent should take.",
			},
			"drop_history": map[string]interface{}{
				"type":        "boolean",
				"description": "Set to true ONLY when finishing a multi-turn phase (such as planning) where your briefing completely replaces the prior conversation and you want the incoming agent to start with a clean context window. Leave false (default) when routing a request so the incoming agent retains the full verbatim conversation history.",
			},
		},
		"required": []string{"route", "briefing"},
	}
}

func (h *handoffTool) Call(input map[string]interface{}) (interface{}, error) {
	route, _ := input["route"].(string)
	route = strings.TrimSpace(route)

	if !h.isValidPeer(route) {
		names := make([]string, 0, len(h.peers))
		for _, p := range h.peers {
			names = append(names, p.Agent)
		}

		return nil, NewAIError(fmt.Sprintf("invalid target route %q (valid peer routes: %s)", route, strings.Join(names, ", ")))
	}

	briefing, _ := input["briefing"].(string)
	briefing = strings.TrimSpace(briefing)
	if briefing == "" {
		return nil, NewAIError("briefing is required and cannot be empty when handing off to another agent")
	}

	dropHistory, _ := input["drop_history"].(bool)

	if h.onCall != nil {
		h.onCall(HandoffRequest{
			From:        h.self,
			To:          route,
			Briefing:    briefing,
			DropHistory: dropHistory,
		})
	}

	return FormatHandoffMessage(h.self, route, briefing, dropHistory), ErrHandoffRequested
}

func (h *handoffTool) isValidPeer(name string) bool {
	for _, p := range h.peers {
		if p.Agent == name {
			return true
		}
	}

	return false
}

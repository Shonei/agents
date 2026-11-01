package sdk

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/config"
	"github.com/Shonei/agents/pkg/sdk/audit"
)

// fakeAgent is a minimal Agent that returns scripted responses in order.
// Each call to CreateMessage records the request and pops the next
// scripted response. Useful for asserting what each layer (classifier,
// sub-agent, summarizer) was asked to do.
type fakeAgent struct {
	name      string
	responses []*MessageResponse
	requests  []CreateMessageRequest

	// err, when set, is returned from every CreateMessage call.
	err error
	// maxContextTokens and maxContextTurns override the zero defaults for tests
	// that need compaction to engage.
	maxContextTokens int
	maxContextTurns  int
}

func (f *fakeAgent) Model() string         { return f.name }
func (f *fakeAgent) MaxTokens() int        { return 1024 }
func (f *fakeAgent) MaxContextTokens() int { return f.maxContextTokens }
func (f *fakeAgent) MaxContextTurns() int  { return f.maxContextTurns }

func (f *fakeAgent) CreateMessage(req CreateMessageRequest) (*MessageResponse, error) {
	f.requests = append(f.requests, req)

	if f.err != nil {
		return nil, f.err
	}

	if len(f.responses) == 0 {
		return &MessageResponse{Role: RoleAssistant}, nil
	}

	resp := f.responses[0]
	f.responses = f.responses[1:]

	return resp, nil
}

func newScriptedAI(name string, scripted ...*MessageResponse) (*AI, *fakeAgent) {
	fa := &fakeAgent{name: name, responses: scripted}
	ai := NewAI(fa, audit.NewAudit(audit.NewNoopLogger()))

	return ai, fa
}

func textResponse(text string) *MessageResponse {
	return &MessageResponse{
		Role:    RoleAssistant,
		Content: []ResponseContentBlock{{Type: ContentTypeText, Text: text}},
	}
}

func handoffResponse(route, briefing string, dropHistory bool) *MessageResponse {
	return &MessageResponse{
		Role: RoleAssistant,
		Content: []ResponseContentBlock{{
			Type: ContentTypeToolUse,
			ID:   "call_handoff_1",
			Name: handoffToolName,
			Input: map[string]interface{}{
				"route":        route,
				"briefing":     briefing,
				"drop_history": dropHistory,
			},
		}},
	}
}

func TestRouterStaysOnCurrentWhenNoHandoffCalled(t *testing.T) {
	plannerAI, plannerAgent := newScriptedAI("planner", textResponse("planner reply"))
	builderAI, builderAgent := newScriptedAI("builder")

	router := NewRouterAI(
		"dev",
		map[string]*AI{"planner": plannerAI, "builder": builderAI},
		[]RouteMeta{{Agent: "planner", When: "exploring"}, {Agent: "builder", When: "implementing"}},
		"planner",
		audit.NewAudit(audit.NewNoopLogger()),
	)

	err := router.handleTurn("how should we structure this?")
	assert.NoError(t, err)

	assert.Equal(t, "planner", router.current)
	assert.Len(t, plannerAgent.requests, 1, "active route handles the turn directly with no classifier overhead")
	assert.Len(t, builderAgent.requests, 0, "non-active route is untouched")
}

func TestRouterHandoffPreservesHistoryByDefault(t *testing.T) {
	assistantAI, assistantAgent := newScriptedAI("assistant",
		handoffResponse("builder", "User asked to fix a bug in router.go. Please inspect and fix it.", false),
	)
	builderAI, builderAgent := newScriptedAI("builder", textResponse("fixing router.go now"))

	router := NewRouterAI(
		"dev",
		map[string]*AI{"assistant": assistantAI, "builder": builderAI},
		[]RouteMeta{{Agent: "assistant", When: "general"}, {Agent: "builder", When: "implementing"}},
		"assistant",
		audit.NewAudit(audit.NewNoopLogger()),
	)

	assert.NoError(t, router.handleTurn("fix the bug in router.go"))
	assert.Equal(t, "builder", router.current)
	assert.Len(t, assistantAgent.requests, 1)
	assert.Len(t, builderAgent.requests, 1, "builder runs immediately in the same turn")

	builderReq := builderAgent.requests[0]
	// Preserved history: [0] original user msg, [1] assistant handoff note, [2] user handoff briefing.
	assert.Len(t, builderReq.Messages, 3)

	origMsg, ok := builderReq.Messages[0].Content.(string)
	assert.True(t, ok)
	assert.Equal(t, "fix the bug in router.go", origMsg)

	handoffMsg, ok := builderReq.Messages[2].Content.(string)
	assert.True(t, ok)
	assert.True(t, strings.HasPrefix(handoffMsg, "[Handoff from assistant to builder]"))
	assert.Contains(t, handoffMsg, "The full prior conversation history is preserved above")
	assert.Contains(t, handoffMsg, "User asked to fix a bug in router.go")
}

func TestRouterHandoffDropsHistoryWhenRequested(t *testing.T) {
	plannerAI, plannerAgent := newScriptedAI("planner",
		textResponse("Here is the proposed plan. Shall we proceed?"),
		handoffResponse(
			"builder",
			"Prior conversation with user scoped the auth refactor. User approved the plan. Modify pkg/auth.go first.",
			true,
		),
	)
	builderAI, builderAgent := newScriptedAI("builder", textResponse("building pkg/auth.go..."))

	router := NewRouterAI(
		"dev",
		map[string]*AI{"planner": plannerAI, "builder": builderAI},
		[]RouteMeta{{Agent: "planner", When: "exploring"}, {Agent: "builder", When: "implementing"}},
		"planner",
		audit.NewAudit(audit.NewNoopLogger()),
	)

	// Turn 1: user scopes with planner.
	assert.NoError(t, router.handleTurn("how should we structure auth?"))
	assert.Equal(t, "planner", router.current)
	assert.Len(t, plannerAgent.requests, 1)

	// Turn 2: user approves; planner calls handoff with drop_history=true and builder runs in the same turn.
	assert.NoError(t, router.handleTurn("looks good, let's build it"))
	assert.Equal(t, "builder", router.current)
	assert.Len(t, plannerAgent.requests, 2)
	assert.Len(t, builderAgent.requests, 1)

	builderReq := builderAgent.requests[0]
	assert.Len(t, builderReq.Messages, 1, "drop_history=true starts builder with only the handoff briefing message")

	first, ok := builderReq.Messages[0].Content.(string)
	assert.True(t, ok)
	assert.True(t, strings.HasPrefix(first, "[Handoff from planner to builder]"))
	assert.Contains(t, first, "A prior conversation took place between the user and the \"planner\" agent")
	assert.Contains(t, first, "The prior conversation history was cleared")
	assert.Contains(t, first, "Modify pkg/auth.go first.")
}

func TestRouterHandoffValidationErrorsAllowRecovery(t *testing.T) {
	// First call passes empty briefing -> soft error returned to planner -> planner retries with valid briefing.
	plannerAI, plannerAgent := newScriptedAI("planner",
		handoffResponse("builder", "   ", false),
		handoffResponse("builder", "Valid briefing after retry.", true),
	)
	builderAI, builderAgent := newScriptedAI("builder", textResponse("builder done"))

	router := NewRouterAI(
		"dev",
		map[string]*AI{"planner": plannerAI, "builder": builderAI},
		[]RouteMeta{{Agent: "planner", When: "exploring"}, {Agent: "builder", When: "implementing"}},
		"planner",
		audit.NewAudit(audit.NewNoopLogger()),
	)

	assert.NoError(t, router.handleTurn("build it"))
	assert.Equal(t, "builder", router.current)
	assert.Len(t, plannerAgent.requests, 2, "planner got a second call to recover from empty briefing")
	assert.Len(t, builderAgent.requests, 1)
}

func TestRouterCapsMaxHandoffsPerTurn(t *testing.T) {
	// planner and builder ping-pong indefinitely; router must stop at maxHandoffsPerTurn.
	plannerAI, _ := newScriptedAI("planner",
		handoffResponse("builder", "to builder 1", true),
		handoffResponse("builder", "to builder 2", true),
		handoffResponse("builder", "to builder 3", true),
	)
	builderAI, _ := newScriptedAI("builder",
		handoffResponse("planner", "back to planner 1", true),
		handoffResponse("planner", "back to planner 2", true),
	)

	router := NewRouterAI(
		"dev",
		map[string]*AI{"planner": plannerAI, "builder": builderAI},
		[]RouteMeta{{Agent: "planner", When: "exploring"}, {Agent: "builder", When: "implementing"}},
		"planner",
		audit.NewAudit(audit.NewNoopLogger()),
	)

	assert.NoError(t, router.handleTurn("ping pong"))
	// After 3 handoffs (planner->builder, builder->planner, planner->builder), the 4th handoff is ignored.
	assert.Equal(t, "builder", router.current)
}

func TestNewRouterAIRegistersHandoffToolAndAugmentsPrompt(t *testing.T) {
	plannerAI, _ := newScriptedAI("planner")
	plannerAI.SetSystemPromptSilent("You are the planner.")

	builderAI, _ := newScriptedAI("builder")
	builderAI.SetSystemPromptSilent("You are the builder.")

	meta := []RouteMeta{
		{Agent: "planner", When: "exploring"},
		{Agent: "builder", When: "implementing"},
	}

	_ = NewRouterAI(
		"dev",
		map[string]*AI{"planner": plannerAI, "builder": builderAI},
		meta,
		"planner",
		audit.NewAudit(audit.NewNoopLogger()),
	)

	assert.Contains(t, plannerAI.SystemPrompt(), "## Multi-Agent Routing & Handoff")
	assert.Contains(t, plannerAI.SystemPrompt(), "- builder: implementing")
	assert.NotContains(t, plannerAI.SystemPrompt(), "- planner: exploring", "self route should not be listed as a peer")

	tools, _ := plannerAI.ConfiguredToolNames()
	assert.Contains(t, tools, handoffToolName)
}

func TestSynthesizeRouterPromptIsDeterministic(t *testing.T) {
	plannerAI, _ := newScriptedAI("planner")
	plannerAI.SetSystemPromptSilent("plan stuff")

	builderAI, _ := newScriptedAI("builder")
	builderAI.SetSystemPromptSilent("build stuff")

	meta := []RouteMeta{
		{Agent: "planner", When: "exploring"},
		{Agent: "builder", When: "implementing"},
	}

	out1 := SynthesizeRouterPrompt("dev", meta, map[string]*AI{"planner": plannerAI, "builder": builderAI}, "planner")
	out2 := SynthesizeRouterPrompt("dev", meta, map[string]*AI{"builder": builderAI, "planner": plannerAI}, "planner")

	assert.Equal(t, out1, out2, "ordering of routes map should not affect hash")
	assert.Contains(t, out1, "router: dev")
	assert.Contains(t, out1, "default_route: planner")
}

type stubServerTool struct {
	name string
}

func (s *stubServerTool) Name() string { return s.name }
func (s *stubServerTool) Kind() string { return s.name }
func (s *stubServerTool) Init(map[string]string, *config.ConfigFactory) {
}

type capturingLogger struct {
	events []audit.Event
	users  []audit.User
}

func (c *capturingLogger) LogEvent(event audit.Event) {
	c.events = append(c.events, event)
}

func (c *capturingLogger) LogUser(user audit.User) {
	c.users = append(c.users, user)
}

func (c *capturingLogger) SessionID() string {
	return "session-1"
}

func TestBuildRouterAuditRoutesAndHandoffAudit(t *testing.T) {
	assistantAI, _ := newScriptedAI("assistant",
		handoffResponse("coder", "User wants to edit a file.", true),
	)
	assistantAI.RegisterServerTool(&stubServerTool{name: "google_search"})
	assistantAI.SetSystemPromptSilent("You are assistant.")

	coderAI, _ := newScriptedAI("coder", textResponse("editing file"))
	coderAI.RegisterTool(&stubTool{name: "bash"})
	coderAI.RegisterServerTool(&stubServerTool{name: "url_context"})
	coderAI.SetSystemPromptSilent("You are coder.")

	meta := []RouteMeta{
		{Agent: "assistant", When: "general questions"},
		{Agent: "coder", When: "writing code"},
	}
	routes := map[string]*AI{
		"assistant": assistantAI,
		"coder":     coderAI,
	}

	logger := &capturingLogger{}
	routerAudit := audit.NewAudit(logger)
	router := NewRouterAI("dev", routes, meta, "assistant", routerAudit)

	auditRoutes := BuildRouterAuditRoutes(meta, routes, "assistant")
	require.Len(t, auditRoutes, 2)

	assert.Equal(t, "assistant", auditRoutes[0].Agent)
	assert.Equal(t, "general questions", auditRoutes[0].When)
	assert.True(t, auditRoutes[0].Default)
	assert.Contains(t, auditRoutes[0].SystemPrompt, "You are assistant.")
	assert.Contains(t, auditRoutes[0].SystemPrompt, "## Multi-Agent Routing & Handoff")
	assert.Equal(t, []string{"handoff"}, auditRoutes[0].Tools)
	assert.Equal(t, []string{"google_search"}, auditRoutes[0].ServerTools)

	assert.Equal(t, "coder", auditRoutes[1].Agent)
	assert.Equal(t, "writing code", auditRoutes[1].When)
	assert.False(t, auditRoutes[1].Default)
	assert.Contains(t, auditRoutes[1].SystemPrompt, "You are coder.")
	assert.Contains(t, auditRoutes[1].SystemPrompt, "## Multi-Agent Routing & Handoff")
	assert.Equal(t, []string{"bash", "handoff"}, auditRoutes[1].Tools)
	assert.Equal(t, []string{"url_context"}, auditRoutes[1].ServerTools)

	require.NoError(t, router.handleTurn("edit main.go"))

	var handoffEvt *handoffAudit
	for _, evt := range logger.events {
		if evt.Type == audit.HandoffEvent {
			if h, ok := evt.Handoff.(handoffAudit); ok {
				handoffEvt = &h
			}
		}
	}
	require.NotNil(t, handoffEvt)
	assert.Equal(t, "assistant", handoffEvt.From)
	assert.Equal(t, "coder", handoffEvt.To)
	assert.True(t, handoffEvt.DropHistory)
	assert.Equal(t, "User wants to edit a file.", handoffEvt.Summary)
	assert.Equal(t, coderAI.SystemPrompt(), handoffEvt.SystemPrompt)
	assert.Equal(t, []string{"bash", "handoff"}, handoffEvt.Tools)
	assert.Equal(t, []string{"url_context"}, handoffEvt.ServerTools)
}

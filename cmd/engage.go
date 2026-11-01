package cmd

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/Shonei/agents/pkg/config"
	"github.com/Shonei/agents/pkg/provider"
	"github.com/Shonei/agents/pkg/sdk"
	"github.com/Shonei/agents/pkg/sdk/audit"
	"github.com/Shonei/agents/pkg/sdk/tools"
	"github.com/Shonei/agents/pkg/sdk/tools/browser"
	"github.com/Shonei/agents/pkg/utils"
)

type engage struct {
	configFactory *config.ConfigFactory
	prompt        string
	planState     *sdk.PlanState
	todoState     *sdk.TodoState
}

func NewEngage(c *config.ConfigFactory) *cobra.Command {
	a := &engage{
		configFactory: c,
	}

	cmd := &cobra.Command{
		Use:   "engage [agent_name]",
		Short: "Command to engage the agent and get the results",
		Run:   a.Run,
		Args:  cobra.ExactArgs(1),
	}

	flags := cmd.Flags()
	flags.StringVar(&a.prompt, "prompt", "", "The prompt to send to the agent")

	return cmd
}

func (a *engage) createLogger() audit.Logger {
	c := a.configFactory.Config.AuditConfig

	if !c.Enabled {
		return audit.NewNoopLogger()
	}

	switch c.AuditType {
	case audit.AuditTypeDatabase:
		store := a.configFactory.GetDB()

		return audit.NewDBLogger(store)
	case audit.AuditTypeFile:
		logger, err := audit.NewFileLogger(c.AuditPath)
		if err != nil {
			utils.NewExitError().WithMessage("failed to create file logger").WithReason(err).Done()
		}

		return logger
	default:
		utils.NewExitError().WithMessage("unsupported audit type: " + c.AuditType).Done()

		return audit.NewNoopLogger()
	}
}

func (a *engage) Run(cmd *cobra.Command, args []string) {
	cleanup := func() {
		tools.CloseAllShellSessions()
		browser.Close()
	}
	defer cleanup()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	go func() {
		if _, ok := <-sigCh; ok {
			cleanup()
			os.Exit(130)
		}
	}()

	a.configFactory.LoadConfig()

	a.planState = sdk.NewPlanState()
	a.todoState = sdk.NewTodoState()

	agentName := args[0]
	agent := a.configFactory.GetAgent(agentName)
	auditLogger := a.createLogger()

	var chatter sdk.Chatter
	if agent.IsRouter() {
		chatter = a.buildRouter(agentName, agent, auditLogger)
	} else {
		chatter = a.buildAgent(agent, auditLogger, false, 0, "")
	}

	response, err := chatter.Chat(a.prompt)
	if err != nil {
		cleanup()
		utils.NewExitError().WithMessage("failed to engage agent").WithReason(err).Done()
	}

	fmt.Println(response)
}

// buildAgent constructs a fully-wired *sdk.AI for a plain agent config.
// When silentPrompt is true the system prompt is set without registering
// a new audit user session — used for sub-agents owned by a router so
// the whole router conversation lives in a single audit session.
func (a *engage) buildAgent(agent config.Agent, auditLogger audit.Logger, silentPrompt bool, depth int, parentSessionID string) *sdk.AI {
	aiAudit := audit.NewAudit(auditLogger)
	aiSDK := sdk.NewAI(a.newModelAgent(agent), aiAudit)
	aiSDK.SetIO(sdk.NewStdIO(sdk.StdIOOptions{
		HideThinking:  a.configFactory.Config.HideThinking,
		HideGrounding: a.configFactory.Config.HideGrounding,
		Quiet:         depth > 0,
	}))

	type pendingSubAgent struct {
		tool *agentTool
		cfg  config.Agent
	}

	var pendingSubAgents []pendingSubAgent

	for _, toolName := range agent.Tools {
		if toolName.Config == nil {
			toolName.Config = make(map[string]string)
		}

		if tool := findAITool(toolName.Name); tool != nil {
			tool.Init(toolName.Config, a.configFactory)

			if awareTool, ok := tool.(sdk.AuditAwareTool); ok {
				awareTool.SetAudit(aiAudit)
			}
			if awareTool, ok := tool.(sdk.PlanAwareTool); ok {
				awareTool.SetPlanState(a.planState)
			}
			if awareTool, ok := tool.(sdk.TodoAwareTool); ok {
				awareTool.SetTodoState(a.todoState)
			}

			aiSDK.RegisterTool(tool)

			continue
		}

		if st := findServerTool(toolName.Name); st != nil {
			st.Init(toolName.Config, a.configFactory)
			aiSDK.RegisterServerTool(st)

			continue
		}

		// Check if the tool is another configured agent
		if subAgentConfig, ok := a.configFactory.Config.Agents[toolName.Name]; ok && subAgentConfig.Model != "" {
			if depth >= 3 {
				fmt.Printf("Warning: Skipping agent tool '%s' to prevent excessive recursion (depth >= 3)\n", toolName.Name)

				continue
			}

			at := &agentTool{
				name:        toolName.Name,
				description: subAgentConfig.Description,
			}

			if at.description == "" {
				at.description = fmt.Sprintf("An AI agent specialized in %s", toolName.Name)
			}

			aiSDK.RegisterTool(at)
			pendingSubAgents = append(pendingSubAgents, pendingSubAgent{
				tool: at,
				cfg:  subAgentConfig,
			})

			continue
		}

		utils.NewExitError().WithMessage(fmt.Sprintf("unsupported tool: %s", toolName.Name)).Done()
	}

	var rendered string
	if agent.SystemPrompts != "" {
		var err error
		rendered, err = sdk.RenderPrompt(agent.SystemPrompts, aiSDK.Tools())
		if err != nil {
			utils.NewExitError().WithMessage("failed to render prompt").WithReason(err).Done()
		}

		aiSDK.SetSystemPromptSilent(rendered)
	}

	if !silentPrompt {
		toolNames, serverToolNames := aiSDK.ConfiguredToolNames()
		aiAudit.User(rendered, parentSessionID, toolNames, serverToolNames)
	}

	for _, p := range pendingSubAgents {
		subLogger := a.createLogger()
		p.tool.agent = a.buildAgent(p.cfg, subLogger, false, depth+1, aiAudit.SessionID())
	}

	return aiSDK
}

// buildRouter constructs a *sdk.RouterAI for a router agent config.
// Sub-agents are built with silent prompts so all events land in the
// single audit session registered here at the router level.
func (a *engage) buildRouter(name string, agent config.Agent, auditLogger audit.Logger) *sdk.RouterAI {
	routes := make(map[string]*sdk.AI, len(agent.Routes))

	for _, route := range agent.Routes {
		sub := a.configFactory.GetAgent(route.Agent)
		routes[route.Agent] = a.buildAgent(sub, auditLogger, true, 0, "")
	}

	meta := make([]sdk.RouteMeta, 0, len(agent.Routes))
	for _, route := range agent.Routes {
		meta = append(meta, sdk.RouteMeta{Agent: route.Agent, When: route.When})
	}

	routerAudit := audit.NewAudit(auditLogger)

	router := sdk.NewRouterAI(
		name,
		routes,
		meta,
		agent.DefaultRoute,
		routerAudit,
	)

	var defaultTools, defaultServerTools []string
	if defaultSub, ok := routes[agent.DefaultRoute]; ok {
		defaultTools, defaultServerTools = defaultSub.ConfiguredToolNames()
	}

	auditRoutes := sdk.BuildRouterAuditRoutes(meta, routes, agent.DefaultRoute)
	routerAudit.UserWithRoutes(
		sdk.SynthesizeRouterPrompt(name, meta, routes, agent.DefaultRoute),
		"",
		defaultTools,
		defaultServerTools,
		auditRoutes,
	)

	router.SetIO(sdk.NewStdIO(sdk.StdIOOptions{
		HideThinking:  a.configFactory.Config.HideThinking,
		HideGrounding: a.configFactory.Config.HideGrounding,
	}))

	return router
}

// newModelAgent resolves the agent's model string to a provider-backed
// sdk.Agent. The dispatch itself lives in pkg/provider so every entry point
// resolves models identically.
func (a *engage) newModelAgent(agent config.Agent) sdk.Agent {
	modelAgent, err := provider.New(a.configFactory, agent)
	if err != nil {
		utils.NewExitError().WithMessage(err.Error()).Done()

		return nil
	}

	return modelAgent
}

func findAITool(name string) sdk.AITool {
	for _, tool := range tools.Tools() {
		if tool.Name() == name {
			return tool
		}
	}

	return nil
}

func findServerTool(name string) sdk.ServerSideTool {
	for _, st := range tools.ServerTools() {
		if st.Name() == name {
			return st
		}
	}

	return nil
}

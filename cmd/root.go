package cmd

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Shonei/agents/pkg/approval"
	"github.com/Shonei/agents/pkg/config"
	"github.com/Shonei/agents/pkg/skill"
	"github.com/Shonei/agents/pkg/store"
	"github.com/Shonei/agents/pkg/tui"
)

var (
	flagConfigPath string
	flagAgentName  string
	flagModel      string
	flagMode       string
	flagResume     string
)

var rootCmd = &cobra.Command{
	Use:   "agents [initial prompt]",
	Short: "Interactive AI agent TUI and SDK (v2)",
	Long:  "Agents v2 — interactive Bubble Tea TUI with interrupt/steer, smart auto-mode safety checks, per-directory sessions, skills, and async subagents.",
	Args:  cobra.ArbitraryArgs,
	RunE: func(_ *cobra.Command, args []string) error {
		return runTUI(strings.Join(args, " "))
	},
}

// Execute runs the root Cobra command.
func Execute() error {
	return rootCmd.Execute()
}

func init() {
	rootCmd.PersistentFlags().StringVarP(&flagConfigPath, "config", "c", "", "Path to config.yaml (defaults to ~/agents/config.yaml)")
	rootCmd.Flags().StringVarP(&flagAgentName, "agent", "a", "", "Agent profile name from config")
	rootCmd.Flags().StringVar(&flagModel, "model", "", "Override the agent's model")
	rootCmd.Flags().StringVarP(&flagMode, "mode", "m", "", "Approval mode: ask, auto, or allow-all")
	rootCmd.Flags().StringVarP(&flagResume, "resume", "r", "", "Resume a session ID in the current directory (or 'latest')")

	rootCmd.AddCommand(sessionsCmd)
	rootCmd.AddCommand(skillsCmd)
}

func runTUI(initialMsg string) error {
	workDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("determine working directory: %w", err)
	}

	cfg, err := config.Load(flagConfigPath, workDir)
	if err != nil {
		return err
	}

	agentName, agentCfg, err := cfg.Agent(flagAgentName)
	if err != nil {
		return err
	}
	if flagModel != "" {
		agentCfg.Model = flagModel
	}

	modeStr := cfg.ApprovalMode
	if flagMode != "" {
		modeStr = flagMode
	}
	mode := approval.ParseMode(modeStr)

	sessionStore, _, err := store.OpenForWorkDir(cfg.DataDir, workDir)
	if err != nil {
		return fmt.Errorf("open session store: %w", err)
	}

	bridge := tui.NewBridge()
	safetyProv, _ := cfg.BuildSafetyProvider()

	gate := approval.NewGate(approval.GateConfig{
		InitialMode: mode,
		WorkDir:     workDir,
		Classifier:  safetyProv,
		Prompt:      bridge,
		Sink:        bridge,
	})

	builder := &sessionBuilder{
		cfg:       cfg,
		agentName: agentName,
		agentCfg:  agentCfg,
		workDir:   workDir,
		store:     sessionStore,
		bridge:    bridge,
		gate:      gate,
	}
	defer builder.close()

	sess, mgr, meta, err := builder.build(flagResume)
	if err != nil {
		return err
	}

	agentOptions := make([]tui.AgentOption, 0, len(cfg.Agents))
	for name, ac := range cfg.Agents {
		agentOptions = append(agentOptions, tui.AgentOption{
			Name:             name,
			Provider:         ac.Provider,
			Model:            ac.Model,
			Description:      ac.Description,
			MaxContextTokens: ac.MaxContextTokens,
		})
	}
	sort.Slice(agentOptions, func(i, j int) bool {
		return agentOptions[i].Name < agentOptions[j].Name
	})

	var skillNames []string
	if sr, srErr := skill.NewRegistry(skill.DefaultSources(workDir, cfg.SkillsDir)...); srErr == nil {
		for _, s := range sr.List() {
			skillNames = append(skillNames, s.Name)
		}
	}

	return tui.Run(tui.Options{
		AgentName:        agentName,
		ModelName:        agentCfg.Model,
		MaxContextTokens: agentCfg.MaxContextTokens,
		WorkDir:          workDir,
		Session:          sess,
		Meta:             meta,
		Subagents:        mgr,
		Gate:             gate,
		Store:            sessionStore,
		Bridge:           bridge,
		HideThinking:     cfg.HideThinking,
		Agents:           agentOptions,
		SkillNames:       skillNames,
		NewSession:       builder.build,
		SwitchAgent:      builder.switchAgent,
		InitialMsg:       initialMsg,
	})
}

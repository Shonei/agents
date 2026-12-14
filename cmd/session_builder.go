package cmd

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Shonei/agents/pkg/approval"
	"github.com/Shonei/agents/pkg/config"
	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/middleware"
	"github.com/Shonei/agents/pkg/runtime"
	"github.com/Shonei/agents/pkg/skill"
	"github.com/Shonei/agents/pkg/store"
	"github.com/Shonei/agents/pkg/subagent"
	"github.com/Shonei/agents/pkg/tool"
	"github.com/Shonei/agents/pkg/tool/builtin"
	ghtool "github.com/Shonei/agents/pkg/tool/github"
	"github.com/Shonei/agents/pkg/tui"
)

type sessionBuilder struct {
	cfg       *config.Config
	agentName string
	agentCfg  config.AgentConfig
	workDir   string
	store     store.Store
	bridge    *tui.Bridge
	gate      *approval.Gate

	mu        sync.Mutex
	bashTools []*builtin.BashTool
}

func (b *sessionBuilder) close() {
	b.mu.Lock()
	defer b.mu.Unlock()

	for _, bt := range b.bashTools {
		_ = bt.Close()
	}
	b.bashTools = nil
}

func (b *sessionBuilder) switchAgent(name string) (*runtime.Session, *subagent.Manager, store.SessionMeta, string, error) {
	resolvedName, ac, err := b.cfg.Agent(name)
	if err != nil {
		return nil, nil, store.SessionMeta{}, "", err
	}

	b.agentName = resolvedName
	b.agentCfg = ac

	sess, mgr, meta, err := b.build("")
	if err != nil {
		return nil, nil, store.SessionMeta{}, "", err
	}

	return sess, mgr, meta, meta.Model, nil
}

func (b *sessionBuilder) build(resumeID string) (*runtime.Session, *subagent.Manager, store.SessionMeta, error) {
	prov, err := b.cfg.BuildProvider(b.agentCfg)
	if err != nil {
		return nil, nil, store.SessionMeta{}, err
	}

	skillsReg, err := skill.NewRegistry(skill.DefaultSources(b.workDir, b.cfg.SkillsDir)...)
	if err != nil {
		return nil, nil, store.SessionMeta{}, fmt.Errorf("load skills: %w", err)
	}
	if len(b.agentCfg.Skills) > 0 {
		skillsReg = skillsReg.Scope(true, b.agentCfg.Skills...)
	}

	sink := core.NewMultiSink(b.bridge, store.NewEventSink(b.store))

	// Resolve resume record if requested.
	var (
		sessionID string
		history   []core.Message
		meta      store.SessionMeta
	)

	if strings.TrimSpace(resumeID) != "" {
		targetID := strings.TrimSpace(resumeID)
		if targetID == "latest" {
			list, listErr := b.store.ListSessions(context.Background())
			if listErr != nil {
				return nil, nil, store.SessionMeta{}, listErr
			}
			if len(list) > 0 {
				targetID = list[0].ID
			} else {
				targetID = ""
			}
		}

		if targetID != "" {
			rec, loadErr := b.store.LoadSession(context.Background(), targetID)
			if loadErr != nil {
				return nil, nil, store.SessionMeta{}, loadErr
			}
			sessionID = rec.Meta.ID
			meta = rec.Meta
			history = rec.History
		}
	}

	offloadMW := b.newOutputOffloadMiddleware()

	// Build tools & optional subagent manager.
	toolReg, mgr := b.buildToolsAndSubagents(sessionID, prov, skillsReg, sink, offloadMW)

	var serverTools []core.ServerTool
	for _, st := range b.agentCfg.ServerTools {
		serverTools = append(serverTools, core.ServerTool{Name: st})
	}

	mws := []runtime.Middleware{offloadMW}
	if b.agentCfg.MaxContextTokens > 0 {
		mws = append(mws, middleware.NewCompaction(middleware.CompactionConfig{
			Summarizer:       prov,
			MaxContextTokens: b.agentCfg.MaxContextTokens,
			Sink:             sink,
		}))
	}

	var sess *runtime.Session
	mws = append(mws, store.NewPersistenceMiddleware(b.store, func() []core.Message {
		if sess == nil {
			return nil
		}

		return sess.History()
	}))

	sess, err = runtime.NewSession(runtime.Config{
		ID:           sessionID,
		Provider:     prov,
		SystemPrompt: b.agentCfg.SystemPrompt,
		Tools:        toolReg,
		ServerTools:  serverTools,
		Skills:       skillsReg,
		Sink:         sink,
		Approval:     b.gate,
		WorkDir:      b.workDir,
		MaxSteps:     b.agentCfg.MaxSteps,
		Middleware:   mws,
	})
	if err != nil {
		return nil, nil, store.SessionMeta{}, err
	}

	if len(history) > 0 {
		sess.SetHistory(history)
	}

	if meta.ID == "" {
		meta = store.SessionMeta{
			ID:           sess.ID(),
			WorkDir:      b.workDir,
			Agent:        b.agentName,
			Provider:     prov.Name(),
			Model:        prov.Model(),
			SystemPrompt: b.agentCfg.SystemPrompt,
			State:        sess.State(),
		}
		_ = b.store.SaveMeta(context.Background(), meta)
	}

	return sess, mgr, meta, nil
}

func (b *sessionBuilder) newOutputOffloadMiddleware() *middleware.OutputOffload {
	var outputDir func(string) string
	if fs, ok := b.store.(*store.FileStore); ok {
		outputDir = func(sessionID string) string {
			dir, err := fs.SessionDir(sessionID)
			if err != nil {
				return ""
			}

			return filepath.Join(dir, "outputs")
		}
	}

	return middleware.NewOutputOffload(middleware.OutputOffloadConfig{
		OutputDir:      outputDir,
		MaxInlineBytes: b.agentCfg.ToolOutputMaxBytes,
	})
}

func (b *sessionBuilder) buildToolsAndSubagents(
	parentSessionID string,
	defaultProv interface {
		Name() string
		Model() string
	},
	skillsReg *skill.Registry,
	sink core.EventSink,
	offloadMW runtime.Middleware,
) (*tool.Registry, *subagent.Manager) {
	_ = defaultProv
	reg := tool.NewRegistry()

	allCore := tool.NewRegistry()
	bt := builtin.RegisterCore(allCore, builtin.Config{
		RequireConfirmation: true,
		Shell:               b.agentCfg.Shell,
	})
	b.mu.Lock()
	b.bashTools = append(b.bashTools, bt)
	b.mu.Unlock()

	allGitHub := tool.NewRegistry()
	ghtool.Register(allGitHub, ghtool.DefaultConfig())

	enableSubagents := false
	requested := b.agentCfg.Tools
	if len(requested) == 0 {
		requested = []string{"core", "subagents"}
	}

	for _, name := range requested {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "core":
			for _, def := range allCore.Definitions() {
				if t, ok := allCore.Get(def.Name); ok {
					reg.Register(t)
				}
			}
		case "github":
			for _, def := range allGitHub.Definitions() {
				if t, ok := allGitHub.Get(def.Name); ok {
					reg.Register(t)
				}
			}
		case "subagents":
			enableSubagents = true
		default:
			if t, ok := allCore.Get(name); ok {
				reg.Register(t)
			} else if t, ok := allGitHub.Get(name); ok {
				reg.Register(t)
			}
		}
	}

	var mgr *subagent.Manager
	if enableSubagents || len(b.agentCfg.Subagents) > 0 {
		prov, _ := b.cfg.BuildProvider(b.agentCfg)
		var subMws []runtime.Middleware
		if offloadMW != nil {
			subMws = []runtime.Middleware{offloadMW}
		}
		mgr = subagent.NewManager(subagent.ManagerConfig{
			ParentSessionID:   parentSessionID,
			DefaultProvider:   prov,
			DefaultTools:      allCore,
			DefaultSkills:     skillsReg,
			DefaultApproval:   b.gate,
			DefaultWorkDir:    b.workDir,
			DefaultMiddleware: subMws,
			Sink:              sink,
		})

		for _, subName := range b.agentCfg.Subagents {
			subCfg, ok := b.cfg.Agents[subName]
			if !ok {
				continue
			}
			subProv, err := b.cfg.BuildProvider(subCfg)
			if err != nil {
				continue
			}
			subTools := allCore
			if len(subCfg.Tools) > 0 {
				subTools = allCore.Subset(subCfg.Tools...)
			}
			subSkills := skillsReg
			if len(subCfg.Skills) > 0 {
				subSkills = skillsReg.Scope(true, subCfg.Skills...)
			}
			mgr.RegisterProfile(subagent.Profile{
				Name:         subName,
				Description:  subCfg.Description,
				Provider:     subProv,
				SystemPrompt: subCfg.SystemPrompt,
				Tools:        subTools,
				Skills:       subSkills,
				Approval:     b.gate,
				WorkDir:      b.workDir,
				MaxSteps:     subCfg.MaxSteps,
				Middleware:   subMws,
			})
		}

		subagent.RegisterOrchestratorTools(reg, mgr)
	}

	return reg, mgr
}

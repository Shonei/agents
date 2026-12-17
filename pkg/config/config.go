package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/Shonei/agents/pkg/provider"
	"github.com/Shonei/agents/pkg/provider/gemini"
	"github.com/Shonei/agents/pkg/provider/openrouter"
	"github.com/Shonei/agents/pkg/store"
)

const (
	DefaultConfigFileName = "config.yaml"
	LocalConfigFileName   = ".agents.yaml"

	DefaultSafetyGeminiModel     = gemini.ModelGemini38Flash
	DefaultSafetyOpenRouterModel = "google/gemini-2.5-flash-lite"
)

// ProviderConfig holds credentials and endpoint overrides for an LLM provider.
type ProviderConfig struct {
	APIKey    string `yaml:"api_key,omitempty"`
	APIKeyEnv string `yaml:"api_key_env,omitempty"`
	BaseURL   string `yaml:"base_url,omitempty"`
	Backend   string `yaml:"backend,omitempty"`
	Project   string `yaml:"project,omitempty"`
	Location  string `yaml:"location,omitempty"`
}

// SafetyConfig configures the fast classifier model used by `auto` approval mode.
type SafetyConfig struct {
	Provider string `yaml:"provider,omitempty"`
	Model    string `yaml:"model,omitempty"`
}

// AgentConfig defines a runnable agent or subagent profile.
type AgentConfig struct {
	Description        string   `yaml:"description,omitempty"`
	Provider           string   `yaml:"provider,omitempty"`
	Model              string   `yaml:"model,omitempty"`
	Thinking           string   `yaml:"thinking,omitempty"`
	Temperature        *float64 `yaml:"temperature,omitempty"`
	MaxTokens          int      `yaml:"max_tokens,omitempty"`
	MaxSteps           int      `yaml:"max_steps,omitempty"`
	MaxContextTokens   int      `yaml:"max_context_tokens,omitempty"`
	ToolOutputMaxBytes int      `yaml:"tool_output_max_bytes,omitempty"`
	SystemPrompt       string   `yaml:"system_prompt,omitempty"`
	Tools              []string `yaml:"tools,omitempty"`
	ServerTools        []string `yaml:"server_tools,omitempty"`
	Skills             []string `yaml:"skills,omitempty"`
	Subagents          []string `yaml:"subagents,omitempty"`
	Shell              string   `yaml:"shell,omitempty"`
}

// Config is the root v2 YAML configuration.
type Config struct {
	DataDir          string                    `yaml:"data_dir,omitempty"`
	DefaultAgent     string                    `yaml:"default_agent,omitempty"`
	ApprovalMode     string                    `yaml:"approval_mode,omitempty"`
	HideThinking     bool                      `yaml:"hide_thinking,omitempty"`
	SkillsDir        string                    `yaml:"skills_dir,omitempty"`
	Providers        map[string]ProviderConfig `yaml:"providers,omitempty"`
	SafetyClassifier SafetyConfig              `yaml:"safety_classifier,omitempty"`
	Agents           map[string]AgentConfig    `yaml:"agents,omitempty"`
}

// DefaultConfigPath returns ~/agents/config.yaml.
func DefaultConfigPath() string {
	base := store.DefaultBaseDir()
	if base == "" {
		return DefaultConfigFileName
	}

	return filepath.Join(base, DefaultConfigFileName)
}

// Default returns a ready-to-use zero-config Config with sensible defaults.
func Default() *Config {
	defaultProv := detectDefaultProvider()
	defaultModel := gemini.DefaultModel
	safetyModel := DefaultSafetyGeminiModel
	if defaultProv == "openrouter" {
		defaultModel = openrouter.DefaultModel
		safetyModel = DefaultSafetyOpenRouterModel
	}

	baseDir := store.DefaultBaseDir()
	skillsDir := ""
	if baseDir != "" {
		skillsDir = filepath.Join(baseDir, "skills")
	}

	return &Config{
		DataDir:      baseDir,
		DefaultAgent: "default",
		ApprovalMode: "auto",
		SkillsDir:    skillsDir,
		Providers: map[string]ProviderConfig{
			"gemini":     {APIKeyEnv: gemini.EnvAPIKey},
			"vertex":     {Backend: gemini.BackendVertex, Location: gemini.DefaultVertexLocation},
			"openrouter": {APIKeyEnv: openrouter.EnvAPIKey},
		},
		SafetyClassifier: SafetyConfig{
			Provider: defaultProv,
			Model:    safetyModel,
		},
		Agents: map[string]AgentConfig{
			"default": {
				Description:      "General-purpose software engineering agent",
				Provider:         defaultProv,
				Model:            defaultModel,
				Thinking:         "medium",
				MaxSteps:         100,
				MaxContextTokens: 120000,
				SystemPrompt:     "You are a concise, capable software engineering assistant. Use tools to inspect files before editing, verify changes with tests, and delegate parallel subtasks to subagents when helpful.",
				Tools:            []string{"core", "subagents"},
			},
		},
	}
}

// Load reads global config (default ~/agents/config.yaml) and merges an optional
// project-local `.agents.yaml` in workDir. Missing config files are not errors.
func Load(configPath, workDir string) (*Config, error) {
	cfg := Default()

	globalPath := configPath
	if strings.TrimSpace(globalPath) == "" {
		globalPath = DefaultConfigPath()
	}
	globalPath = expandHome(globalPath)

	if err := mergeFile(cfg, globalPath, configPath != ""); err != nil {
		return nil, err
	}

	if strings.TrimSpace(workDir) != "" {
		localPath := filepath.Join(workDir, LocalConfigFileName)
		if err := mergeFile(cfg, localPath, false); err != nil {
			return nil, err
		}
	}

	if cfg.DataDir == "" {
		cfg.DataDir = store.DefaultBaseDir()
	}
	cfg.DataDir = expandHome(cfg.DataDir)
	if cfg.SkillsDir == "" && cfg.DataDir != "" {
		cfg.SkillsDir = filepath.Join(cfg.DataDir, "skills")
	}
	cfg.SkillsDir = expandHome(cfg.SkillsDir)

	return cfg, nil
}

func mergeFile(dst *Config, path string, required bool) error {
	data, err := os.ReadFile(path) // #nosec G304 - caller/config-specified path
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !required {
			return nil
		}

		return fmt.Errorf("read config %s: %w", path, err)
	}

	var overlay Config
	if err := yaml.Unmarshal(data, &overlay); err != nil {
		return fmt.Errorf("parse config %s: %w", path, err)
	}

	if overlay.DataDir != "" {
		dst.DataDir = overlay.DataDir
	}
	if overlay.DefaultAgent != "" {
		dst.DefaultAgent = overlay.DefaultAgent
	}
	if overlay.ApprovalMode != "" {
		dst.ApprovalMode = overlay.ApprovalMode
	}
	if overlay.HideThinking {
		dst.HideThinking = true
	}
	if overlay.SkillsDir != "" {
		dst.SkillsDir = overlay.SkillsDir
	}
	if overlay.SafetyClassifier.Provider != "" {
		dst.SafetyClassifier.Provider = overlay.SafetyClassifier.Provider
	}
	if overlay.SafetyClassifier.Model != "" {
		dst.SafetyClassifier.Model = overlay.SafetyClassifier.Model
	}

	if dst.Providers == nil {
		dst.Providers = make(map[string]ProviderConfig)
	}
	for name, pc := range overlay.Providers {
		dst.Providers[name] = pc
	}

	if dst.Agents == nil {
		dst.Agents = make(map[string]AgentConfig)
	}
	for name, ac := range overlay.Agents {
		dst.Agents[name] = ac
	}

	return nil
}

// Agent looks up a named agent (or DefaultAgent if name is empty).
func (c *Config) Agent(name string) (string, AgentConfig, error) {
	if strings.TrimSpace(name) == "" {
		name = c.DefaultAgent
	}
	if name == "" {
		name = "default"
	}

	ac, ok := c.Agents[name]
	if !ok {
		return "", AgentConfig{}, fmt.Errorf("agent %q not found in config", name)
	}

	return name, ac, nil
}

// BuildProvider constructs a v2 provider.Provider for the given AgentConfig.
func (c *Config) BuildProvider(ac AgentConfig) (provider.Provider, error) {
	provName := strings.ToLower(strings.TrimSpace(ac.Provider))
	if provName == "" {
		provName = detectDefaultProvider()
	}

	pc := c.Providers[provName]
	apiKey := resolveAPIKey(provName, pc)

	switch provName {
	case "gemini", "vertex":
		var opts []gemini.Option

		normalizedBackend := gemini.NormalizeBackend(pc.Backend)
		if pc.Backend != "" && normalizedBackend == "" {
			return nil, fmt.Errorf("unknown gemini backend %q (expected %q or %q)", pc.Backend, gemini.BackendGemini, gemini.BackendVertex)
		}

		isVertex := provName == "vertex" || normalizedBackend == gemini.BackendVertex
		if provName == "vertex" {
			opts = append(opts, gemini.WithBackend(gemini.BackendVertex))
		} else if normalizedBackend != "" {
			opts = append(opts, gemini.WithBackend(normalizedBackend))
		}

		if pc.Project != "" {
			opts = append(opts, gemini.WithProject(pc.Project))
		}
		if pc.Location != "" {
			opts = append(opts, gemini.WithLocation(pc.Location))
		}
		if !isVertex && apiKey != "" {
			opts = append(opts, gemini.WithAPIKey(apiKey))
		}
		if pc.BaseURL != "" {
			opts = append(opts, gemini.WithBaseURL(pc.BaseURL))
		}
		if ac.Model != "" {
			opts = append(opts, gemini.WithModel(ac.Model))
		}
		if ac.MaxTokens > 0 {
			opts = append(opts, gemini.WithMaxTokens(ac.MaxTokens))
		}
		if ac.Temperature != nil {
			opts = append(opts, gemini.WithTemperature(*ac.Temperature))
		}
		if ac.Thinking != "" && strings.ToLower(ac.Thinking) != "off" && strings.ToLower(ac.Thinking) != "none" {
			opts = append(opts, gemini.WithThinking(ac.Thinking))
		}

		return gemini.New(opts...), nil

	case "openrouter":
		var opts []openrouter.Option
		if apiKey != "" {
			opts = append(opts, openrouter.WithAPIKey(apiKey))
		}
		if pc.BaseURL != "" {
			opts = append(opts, openrouter.WithBaseURL(pc.BaseURL))
		}
		if ac.Model != "" {
			opts = append(opts, openrouter.WithModel(ac.Model))
		}
		if ac.MaxTokens > 0 {
			opts = append(opts, openrouter.WithMaxTokens(ac.MaxTokens))
		}
		if ac.Temperature != nil {
			opts = append(opts, openrouter.WithTemperature(*ac.Temperature))
		}
		if ac.Thinking != "" && strings.ToLower(ac.Thinking) != "off" && strings.ToLower(ac.Thinking) != "none" {
			opts = append(opts, openrouter.WithThinking(ac.Thinking))
		}

		return openrouter.New(opts...), nil

	default:
		return nil, fmt.Errorf("unsupported provider %q", provName)
	}
}

// BuildSafetyProvider constructs the fast classifier provider used in `auto` mode.
func (c *Config) BuildSafetyProvider() (provider.Provider, error) {
	provName := c.SafetyClassifier.Provider
	if provName == "" {
		provName = detectDefaultProvider()
	}

	model := c.SafetyClassifier.Model
	if model == "" {
		if provName == "openrouter" {
			model = DefaultSafetyOpenRouterModel
		} else {
			model = DefaultSafetyGeminiModel
		}
	}

	zero := 0.0

	// On Gemini/Vertex thinking models (e.g. gemini-3.8-flash), omitting ThinkingConfig
	// leaves default thinking enabled, and thinking tokens count toward MaxOutputTokens.
	// Use minimal thinking and generous token headroom so JSON verdicts are never starved.
	thinking := "off"
	if provName != "openrouter" {
		thinking = "minimal"
	}

	return c.BuildProvider(AgentConfig{
		Provider:    provName,
		Model:       model,
		MaxTokens:   2048,
		Temperature: &zero,
		Thinking:    thinking,
	})
}

func resolveAPIKey(provName string, pc ProviderConfig) string {
	if pc.APIKey != "" {
		return pc.APIKey
	}
	if pc.APIKeyEnv != "" {
		if v := os.Getenv(pc.APIKeyEnv); v != "" {
			return v
		}
	}
	switch provName {
	case "gemini":
		return os.Getenv(gemini.EnvAPIKey)
	case "openrouter":
		return os.Getenv(openrouter.EnvAPIKey)
	default:
		return ""
	}
}

func detectDefaultProvider() string {
	if os.Getenv(gemini.EnvAPIKey) != "" {
		return "gemini"
	}
	if os.Getenv(gemini.EnvProject) != "" || os.Getenv(gemini.EnvUseVertexAI) != "" {
		return "vertex"
	}
	if os.Getenv(openrouter.EnvAPIKey) != "" {
		return "openrouter"
	}

	return "gemini"
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, p[2:])
		}
	}

	return p
}

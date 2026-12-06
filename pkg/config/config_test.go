package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadWithLocalOverlay(t *testing.T) {
	tmp := t.TempDir()
	globalPath := filepath.Join(tmp, "config.yaml")
	workDir := filepath.Join(tmp, "repo")
	require.NoError(t, os.MkdirAll(workDir, 0o750))

	globalYAML := `
default_agent: coder
approval_mode: ask
agents:
  coder:
    provider: gemini
    model: gemini-test
    tools: [core]
`
	require.NoError(t, os.WriteFile(globalPath, []byte(globalYAML), 0o600))

	localYAML := `
approval_mode: auto
agents:
  reviewer:
    provider: openrouter
    model: moonshotai/kimi-k2.5
    tools: [core, github]
`
	require.NoError(t, os.WriteFile(filepath.Join(workDir, LocalConfigFileName), []byte(localYAML), 0o600))

	cfg, err := Load(globalPath, workDir)
	require.NoError(t, err)
	require.Equal(t, "coder", cfg.DefaultAgent)
	require.Equal(t, "auto", cfg.ApprovalMode)

	_, coder, err := cfg.Agent("coder")
	require.NoError(t, err)
	require.Equal(t, "gemini-test", coder.Model)

	_, reviewer, err := cfg.Agent("reviewer")
	require.NoError(t, err)
	require.Equal(t, "openrouter", reviewer.Provider)
}

func TestBuildProviderVertexAndGemini(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("GOOGLE_CLOUD_LOCATION", "")
	t.Setenv("GOOGLE_GENAI_USE_VERTEXAI", "")

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.yaml")

	yamlCfg := `
providers:
  gemini:
    backend: vertex
    project: my-proj-1
    location: us-central1
  vertex:
    project: my-proj-2
agents:
  via-gemini:
    provider: gemini
    model: gemini-2.5-pro
  via-vertex:
    provider: vertex
    model: gemini-2.5-flash
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(yamlCfg), 0o600))

	cfg, err := Load(cfgPath, "")
	require.NoError(t, err)

	_, ac1, err := cfg.Agent("via-gemini")
	require.NoError(t, err)
	p1, err := cfg.BuildProvider(ac1)
	require.NoError(t, err)
	require.Equal(t, "vertex", p1.Name())
	require.Equal(t, "gemini-2.5-pro", p1.Model())

	_, ac2, err := cfg.Agent("via-vertex")
	require.NoError(t, err)
	p2, err := cfg.BuildProvider(ac2)
	require.NoError(t, err)
	require.Equal(t, "vertex", p2.Name())
	require.Equal(t, "gemini-2.5-flash", p2.Model())

	// Invalid backend returns an error rather than silently falling back.
	cfg.Providers["gemini"] = ProviderConfig{Backend: "vertx"}
	_, err = cfg.BuildProvider(ac1)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unknown gemini backend")
}

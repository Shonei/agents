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

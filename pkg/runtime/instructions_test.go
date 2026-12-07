package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/core"
)

func TestLoadProjectInstructionsSingleDir(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("# Rules\nAlways write tests.\n"), 0o600))

	files, err := LoadProjectInstructions(dir)
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.Equal(t, "AGENTS.md", files[0].RelPath)
	require.Equal(t, "# Rules\nAlways write tests.", files[0].Content)

	formatted := FormatInstructions(files)
	require.Contains(t, formatted, "<project_instructions>")
	require.Contains(t, formatted, "## Instructions from AGENTS.md")
	require.Contains(t, formatted, "Always write tests.")
	require.Contains(t, formatted, "</project_instructions>")
}

func TestLoadProjectInstructionsGitHierarchy(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".git"), 0o750))
	subDir := filepath.Join(root, "services", "api")
	require.NoError(t, os.MkdirAll(subDir, 0o750))

	require.NoError(t, os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("Root rules"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(subDir, "AGENTS.md"), []byte("API rules"), 0o600))

	files, err := LoadProjectInstructions(subDir)
	require.NoError(t, err)
	require.Len(t, files, 2)
	require.Equal(t, "AGENTS.md", files[0].RelPath)
	require.Equal(t, "Root rules", files[0].Content)
	require.Equal(t, "services/api/AGENTS.md", files[1].RelPath)
	require.Equal(t, "API rules", files[1].Content)

	formatted := FormatInstructions(files)
	rootIdx := strings.Index(formatted, "Root rules")
	apiIdx := strings.Index(formatted, "API rules")
	require.Greater(t, rootIdx, -1)
	require.Greater(t, apiIdx, rootIdx, "root instructions should precede subdirectory instructions")
}

func TestLoadProjectInstructionsLowercaseAndMissing(t *testing.T) {
	emptyDir := t.TempDir()
	files, err := LoadProjectInstructions(emptyDir)
	require.NoError(t, err)
	require.Empty(t, files)
	require.Empty(t, FormatInstructions(files))

	lowerDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(lowerDir, "agents.md"), []byte("Lowercase rules"), 0o600))

	files, err = LoadProjectInstructions(lowerDir)
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.Equal(t, "Lowercase rules", files[0].Content)
}

func TestSessionInjectsProjectInstructions(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("Use gofumpt always."), 0o600))

	var capturedSystem string
	prov := &mockProvider{
		handler: func(_ context.Context, _ int, req core.ModelRequest) (*core.ModelResponse, error) {
			capturedSystem = req.System

			return &core.ModelResponse{
				Message: core.NewTextMessage(core.RoleAssistant, "ok"),
			}, nil
		},
	}

	sess, err := NewSession(Config{
		Provider:     prov,
		SystemPrompt: "Base prompt.",
		WorkDir:      dir,
	})
	require.NoError(t, err)

	_, err = sess.RunTurn(context.Background(), core.NewTextMessage(core.RoleUser, "hi"))
	require.NoError(t, err)
	require.Contains(t, capturedSystem, "Base prompt.")
	require.Contains(t, capturedSystem, "<project_instructions>")
	require.Contains(t, capturedSystem, "Use gofumpt always.")

	// Verify DisableProjectInstructions opts out.
	capturedSystem = ""
	sessDisabled, err := NewSession(Config{
		Provider:                   prov,
		SystemPrompt:               "Base prompt.",
		WorkDir:                    dir,
		DisableProjectInstructions: true,
	})
	require.NoError(t, err)

	_, err = sessDisabled.RunTurn(context.Background(), core.NewTextMessage(core.RoleUser, "hi"))
	require.NoError(t, err)
	require.Equal(t, "Base prompt.", capturedSystem)
}

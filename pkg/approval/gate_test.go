package approval

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/provider"
	"github.com/Shonei/agents/pkg/tool"
)

type stubClassifier struct {
	reply string
	err   error
}

func (s stubClassifier) Name() string  { return "stub" }
func (s stubClassifier) Model() string { return "fast-1" }

func (s stubClassifier) Generate(_ context.Context, _ core.ModelRequest) (*core.ModelResponse, error) {
	if s.err != nil {
		return nil, s.err
	}

	return &core.ModelResponse{Message: core.NewTextMessage(core.RoleAssistant, s.reply)}, nil
}

func (s stubClassifier) Stream(ctx context.Context, req core.ModelRequest) (<-chan core.StreamEvent, error) {
	return provider.StreamFromGenerate(ctx, func(c context.Context) (*core.ModelResponse, error) {
		return s.Generate(c, req)
	}), nil
}

func TestAutoModeBashSafetyClassifier(t *testing.T) {
	workDir := t.TempDir()

	var prompted bool
	var capturedReason string
	promptGate := tool.ApprovalGateFunc(func(_ context.Context, req tool.ApprovalRequest) (tool.ApprovalDecision, error) {
		prompted = true
		capturedReason, _ = req.Details["safety_reason"].(string)

		return tool.ApprovalDeny, nil
	})

	// Safe bash command -> auto-approved without prompting.
	safeGate := NewGate(GateConfig{
		InitialMode: ModeAuto,
		WorkDir:     workDir,
		Classifier:  stubClassifier{reply: `{"safe": true, "reason": "read-only test run"}`},
		Prompt:      promptGate,
	})

	dec, err := safeGate.Approve(context.Background(), tool.ApprovalRequest{
		ToolName: "bash",
		Details:  map[string]any{"command": "go test ./..."},
	})
	require.NoError(t, err)
	require.Equal(t, tool.ApprovalAllow, dec)
	require.False(t, prompted)

	// Unsafe bash command -> escalates to prompt with reason.
	unsafeGate := NewGate(GateConfig{
		InitialMode: ModeAuto,
		WorkDir:     workDir,
		Classifier:  stubClassifier{reply: `{"safe": false, "reason": "destructive rm -rf command"}`},
		Prompt:      promptGate,
	})

	dec, err = unsafeGate.Approve(context.Background(), tool.ApprovalRequest{
		ToolName: "bash",
		Details:  map[string]any{"command": "rm -rf /"},
	})
	require.NoError(t, err)
	require.Equal(t, tool.ApprovalDeny, dec)
	require.True(t, prompted)
	require.Equal(t, "destructive rm -rf command", capturedReason)

	// Switching to allow-all skips classifier and prompt completely.
	prompted = false
	unsafeGate.SetMode(ModeAllowAll)
	dec, err = unsafeGate.Approve(context.Background(), tool.ApprovalRequest{
		ToolName: "bash",
		Details:  map[string]any{"command": "rm -rf /"},
	})
	require.NoError(t, err)
	require.Equal(t, tool.ApprovalAllow, dec)
	require.False(t, prompted)
}

func TestAutoModeWorkDirRelativeAndSymlink(t *testing.T) {
	workDir := t.TempDir()
	outsideDir := t.TempDir()

	// Create a symlink inside workDir pointing outside workDir.
	escapeLink := filepath.Join(workDir, "escape")
	require.NoError(t, os.Symlink(outsideDir, escapeLink))

	var prompted bool
	gate := NewGate(GateConfig{
		InitialMode: ModeAuto,
		WorkDir:     workDir,
		Prompt: tool.ApprovalGateFunc(func(_ context.Context, _ tool.ApprovalRequest) (tool.ApprovalDecision, error) {
			prompted = true

			return tool.ApprovalDeny, nil
		}),
	})

	// Relative path inside workDir (even though process CWD != workDir) -> auto-approved.
	dec, err := gate.Approve(context.Background(), tool.ApprovalRequest{
		ToolName: "write_to_file",
		Details:  map[string]any{"path": "sub/new_file.go"},
	})
	require.NoError(t, err)
	require.Equal(t, tool.ApprovalAllow, dec)
	require.False(t, prompted)

	// Path through symlink escaping workDir -> must escalate to prompt.
	dec, err = gate.Approve(context.Background(), tool.ApprovalRequest{
		ToolName: "write_to_file",
		Details:  map[string]any{"path": filepath.Join(escapeLink, "secret.txt")},
	})
	require.NoError(t, err)
	require.Equal(t, tool.ApprovalDeny, dec)
	require.True(t, prompted)

	// Symlinked workDir itself (like /var -> /private/var on macOS) must still auto-approve inside files.
	symWorkDir := filepath.Join(t.TempDir(), "linked-workspace")
	require.NoError(t, os.Symlink(workDir, symWorkDir))

	prompted = false
	symGate := NewGate(GateConfig{
		InitialMode: ModeAuto,
		WorkDir:     symWorkDir,
		Prompt: tool.ApprovalGateFunc(func(_ context.Context, _ tool.ApprovalRequest) (tool.ApprovalDecision, error) {
			prompted = true

			return tool.ApprovalDeny, nil
		}),
	})
	dec, err = symGate.Approve(context.Background(), tool.ApprovalRequest{
		ToolName: "write_to_file",
		Details:  map[string]any{"path": "sub/new_file.go"},
	})
	require.NoError(t, err)
	require.Equal(t, tool.ApprovalAllow, dec)
	require.False(t, prompted)
}

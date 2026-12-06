package approval

import (
	"context"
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

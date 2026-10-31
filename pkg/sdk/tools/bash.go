package tools

import (
	"fmt"

	"github.com/Shonei/agents/pkg/config"
	"github.com/Shonei/agents/pkg/sdk"
)

// BashTool is given an input command and executes it in a persistent shell session.
type BashTool struct {
	requireConfirmation bool
	shell               string
	session             *shellSession
	io                  sdk.IO
}

func (b *BashTool) Name() string {
	return "bash"
}

func (b *BashTool) Description() string {
	return "Given an input command, executes it in a persistent shell session and returns the output and the exit code wrapped in XML tags. Working directory changes (cd), exported environment variables, shell functions, and background jobs persist across calls and are automatically terminated when the session exits. By default, the user is prompted to confirm the execution and can choose to skip it (unless configured with require_confirmation: \"false\")."
}

func (b *BashTool) Init(config map[string]string, _ *config.ConfigFactory) {
	if b.io == nil {
		b.io = sdk.NewNoopIO()
	}

	b.requireConfirmation = true
	if val, ok := config["require_confirmation"]; ok && val == "false" {
		b.requireConfirmation = false
	}

	if val, ok := config["shell"]; ok {
		b.shell = val
	}

	if b.session != nil {
		_ = b.session.close()
	}

	b.session = newShellSession(b.shell)
}

func (b *BashTool) SetIO(io sdk.IO) {
	b.io = io
}

func (b *BashTool) InputSchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"command": map[string]interface{}{
				"type":        "string",
				"description": "The bash command you want to execute.",
				"example":     "ls -la",
			},
		},
		"required": []interface{}{"command"},
	}
}

func (b *BashTool) Call(input map[string]interface{}) (interface{}, error) {
	command, ok := input["command"].(string)
	if !ok {
		return "", sdk.NewAIError("command must be a string")
	}

	answer, err := b.io.ConfirmTool(sdk.ToolConfirmation{
		ToolName:      b.Name(),
		Prompt:        "You are about to execute the following command:",
		AutoPrompt:    "Executing command (auto-confirmed):",
		Details:       []sdk.ToolConfirmationDetail{{Value: command}},
		AutoConfirmed: !b.requireConfirmation,
	})
	if err != nil {
		return "", fmt.Errorf("failed to read user confirmation: %w", err)
	}

	switch answer {
	case sdk.ToolExecutionYes:
		// continue
	case sdk.ToolExecutionSkip:
		return "<exitcode>1</exitcode><output>Skipped by user</output>", nil
	case sdk.ToolExecutionAbort:
		return "", sdk.ErrToolAborted
	case sdk.ToolExecutionUnknown:
		return "", fmt.Errorf("%w: unknown user choice", sdk.ErrToolAborted)
	}

	if b.session == nil {
		b.session = newShellSession(b.shell)
	}

	exitCode, output, err := b.session.run(command)
	if err != nil {
		return "", fmt.Errorf("failed to execute command: %w", err)
	}

	return fmt.Sprintf("<exitcode>%d</exitcode><output>%s</output>", exitCode, output), nil
}

// Close terminates the underlying persistent shell session and its process group.
func (b *BashTool) Close() error {
	if b.session == nil {
		return nil
	}

	return b.session.close()
}

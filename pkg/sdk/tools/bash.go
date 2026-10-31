package tools

import (
	"fmt"
	"os/exec"

	"github.com/Shonei/agents/pkg/config"
	"github.com/Shonei/agents/pkg/sdk"
)

// BashTool is given an input command and executes it
type BashTool struct {
	requireConfirmation bool
	io                  sdk.IO
}

func (b *BashTool) Name() string {
	return "bash"
}

func (b *BashTool) Description() string {
	return "Given an input command, executes it and returns the output and the exit code wrapped in XML tags. By default, the user is prompted to confirm the execution and can choose to skip it (unless configured with require_confirmation: \"false\")."
}

func (b *BashTool) Init(config map[string]string, _ *config.ConfigFactory) {
	if b.io == nil {
		b.io = sdk.NewNoopIO()
	}

	b.requireConfirmation = true
	if val, ok := config["require_confirmation"]; ok && val == "false" {
		b.requireConfirmation = false
	}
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

	// Execute the command
	cmd := exec.Command("bash", "-c", command) // #nosec G204
	output, err := cmd.CombinedOutput()
	if err != nil {
		// check if it's an exit code error and return a valid AI response
		if exitErr, ok := err.(*exec.ExitError); ok {
			return fmt.Sprintf("<exitcode>%d</exitcode><output>%s</output>", exitErr.ExitCode(), string(output)), nil
		}

		return "", fmt.Errorf("failed to execute command: %w", err)
	}

	return fmt.Sprintf("<exitcode>0</exitcode><output>%s</output>", string(output)), nil
}

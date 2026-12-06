package tools

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Shonei/agents/pkg/config"
	"github.com/Shonei/agents/pkg/sdk"
)

const defaultBashMaxOutputBytes = 30000

// BashTool is given an input command and executes it in a persistent shell session.
type BashTool struct {
	requireConfirmation bool
	maxOutputBytes      int
	shell               string
	session             *shellSession
	io                  sdk.IO
}

func (b *BashTool) Name() string {
	return "bash"
}

func (b *BashTool) Description() string {
	return "Given an input command, executes it in a persistent shell session and returns the exit code, current working directory (`<cwd>`), and output wrapped in XML tags.\n" +
		"\n" +
		"Usage:\n" +
		"- Every invocation starts in the workspace root directory (matching `view_file`, `str_replace_editor`, `write_to_file`, and `list_dir`). Working directory changes (`cd` or `cwd`) apply only to that single call and reset to the workspace root on the next call.\n" +
		"- You can optionally pass `cwd` (relative to the workspace root or an absolute path) to execute the command in a target directory without writing `cd ... &&`.\n" +
		"- Every response includes `<cwd>...</cwd>` with the shell's working directory when the command completed.\n" +
		"- Exported environment variables, shell functions, and background jobs persist across calls and are automatically terminated when the session exits.\n" +
		"- Output exceeding the maximum size limit (default 30 KB) is automatically truncated in the middle, keeping only the beginning and the end.\n" +
		"- To avoid truncation and get the exact output you need, pipe commands through `head`, `tail`, `sed -n 'N,Mp'`, or `grep`/`rg`, or pass flags that write build artifacts to disk (e.g. `--outdir` / `-o`) instead of stdout.\n" +
		"- By default, the user is prompted to confirm the execution and can choose to skip it (unless configured with require_confirmation: \"false\"). A skipped command returns exit code 1 with the output \"Skipped by user\"."
}

func (b *BashTool) Init(config map[string]string, _ *config.ConfigFactory) {
	if b.io == nil {
		b.io = sdk.NewNoopIO()
	}

	b.requireConfirmation = true
	if val, ok := config["require_confirmation"]; ok && val == "false" {
		b.requireConfirmation = false
	}

	b.maxOutputBytes = defaultBashMaxOutputBytes
	if val, ok := config["max_output_bytes"]; ok {
		if parsed, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && parsed > 0 {
			b.maxOutputBytes = parsed
		}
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
				"description": "The bash command you want to execute. Large outputs (>30 KB) are truncated in the middle; pipe through `head`, `tail`, or `grep` when you need a specific slice of output.",
				"example":     "ls -la",
			},
			"cwd": map[string]interface{}{
				"type":        "string",
				"description": "Optional working directory to switch to for this command (relative to the workspace root or an absolute path). Resets to the workspace root on the next call.",
				"example":     "audit-viewer",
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

	var cwdInput string
	if rawCwd, exists := input["cwd"]; exists && rawCwd != nil {
		cwdStr, ok := rawCwd.(string)
		if !ok {
			return "", sdk.NewAIError("cwd must be a string")
		}

		cwdInput = strings.TrimSpace(cwdStr)
	}

	details := []sdk.ToolConfirmationDetail{{Value: command}}
	if cwdInput != "" {
		details = append(details, sdk.ToolConfirmationDetail{Key: "cwd", Value: cwdInput})
	}

	answer, err := b.io.ConfirmTool(sdk.ToolConfirmation{
		ToolName:      b.Name(),
		Prompt:        "You are about to execute the following command:",
		AutoPrompt:    "Executing command (auto-confirmed):",
		Details:       details,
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

	exitCode, cwd, output, err := b.session.run(command, cwdInput)
	if err != nil {
		return "", fmt.Errorf("failed to execute command: %w", err)
	}

	maxBytes := b.maxOutputBytes
	if maxBytes <= 0 {
		maxBytes = defaultBashMaxOutputBytes
	}

	output = truncateBashOutput(output, maxBytes)

	return fmt.Sprintf("<exitcode>%d</exitcode><cwd>%s</cwd><output>%s</output>", exitCode, cwd, output), nil
}

func truncateBashOutput(output string, maxBytes int) string {
	if maxBytes <= 0 || len(output) <= maxBytes {
		return output
	}

	headEnd := maxBytes / 2
	for headEnd > 0 && !utf8.RuneStart(output[headEnd]) {
		headEnd--
	}

	tailStart := len(output) - (maxBytes - maxBytes/2)
	for tailStart < len(output) && !utf8.RuneStart(output[tailStart]) {
		tailStart++
	}

	if headEnd >= tailStart {
		return output
	}

	head := output[:headEnd]
	tail := output[tailStart:]
	omitted := output[headEnd:tailStart]
	omittedBytes := len(omitted)
	omittedLines := strings.Count(omitted, "\n")

	prefix := "\n"
	if head == "" || strings.HasSuffix(head, "\n") {
		prefix = ""
	}

	suffix := "\n"
	if tail == "" || strings.HasPrefix(tail, "\n") {
		suffix = ""
	}

	notice := fmt.Sprintf(
		"%s... [output truncated: %d bytes (%d lines) omitted out of %d total bytes; narrow the command, pipe through head/tail/grep, or redirect output to a file] ...%s",
		prefix,
		omittedBytes,
		omittedLines,
		len(output),
		suffix,
	)

	return head + notice + tail
}

// Close terminates the underlying persistent shell session and its process group.
func (b *BashTool) Close() error {
	if b.session == nil {
		return nil
	}

	return b.session.close()
}

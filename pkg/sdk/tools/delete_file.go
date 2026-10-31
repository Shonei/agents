package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Shonei/agents/pkg/config"
	"github.com/Shonei/agents/pkg/sdk"
)

type DeleteFileTool struct {
	requireConfirmation bool
	allowedRoot         string
	io                  sdk.IO
}

func (d *DeleteFileTool) Name() string {
	return "delete_file"
}

func (d *DeleteFileTool) Description() string {
	return "Deletes a single file from the local filesystem. It refuses to delete directories and refuses paths outside the configured allowed_root (defaults to the current working directory). By default the user is prompted to confirm; set require_confirmation: \"false\" in the tool config to auto-approve deletes."
}

func (d *DeleteFileTool) Init(config map[string]string, _ *config.ConfigFactory) {
	if d.io == nil {
		d.io = sdk.NewNoopIO()
	}

	d.requireConfirmation = true
	if val, ok := config["require_confirmation"]; ok && val == "false" {
		d.requireConfirmation = false
	}
	if val, ok := config["allowed_root"]; ok && val != "" {
		d.allowedRoot = val
	}
}

func (d *DeleteFileTool) SetIO(io sdk.IO) {
	d.io = io
}

func (d *DeleteFileTool) InputSchema() map[string]interface{} {
	return map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"path": map[string]interface{}{
				"type":        "string",
				"description": "The file to delete, relative to the repository root or absolute.",
				"example":     "./systems/example/obsolete.md",
			},
			"ignore_missing": map[string]interface{}{
				"type":        "boolean",
				"description": "If true, missing files are treated as a successful no-op. Defaults to false.",
				"example":     false,
			},
		},
		"required": []interface{}{"path"},
	}
}

type DeleteFileToolInput struct {
	FilePath      string `json:"path"`
	IgnoreMissing bool   `json:"ignore_missing"`
}

func (d *DeleteFileTool) Call(input map[string]interface{}) (interface{}, error) {
	var toolInput DeleteFileToolInput
	if err := mapstruct(input, &toolInput); err != nil {
		return "", err
	}
	if toolInput.FilePath == "" {
		return "", sdk.NewAIError("path is required when deleting a file")
	}

	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to get current directory: %w", err)
	}
	if !filepath.IsAbs(toolInput.FilePath) {
		toolInput.FilePath = filepath.Join(cwd, toolInput.FilePath)
	}
	toolInput.FilePath = filepath.Clean(toolInput.FilePath)

	allowedRoot := d.allowedRoot
	if allowedRoot == "" {
		allowedRoot = cwd
	}
	if !filepath.IsAbs(allowedRoot) {
		allowedRoot = filepath.Join(cwd, allowedRoot)
	}
	allowedRoot = filepath.Clean(allowedRoot)

	info, err := os.Lstat(toolInput.FilePath)
	if err != nil {
		if os.IsNotExist(err) && toolInput.IgnoreMissing {
			if err := ensureDeletePathWithinRoot(toolInput.FilePath, allowedRoot); err != nil {
				return "", err
			}

			return fmt.Sprintf("<exitcode>0</exitcode><output>File already absent: %s</output>", toolInput.FilePath), nil
		}

		return "", fmt.Errorf("failed to inspect file before delete: %w", err)
	}
	if info.IsDir() {
		return "", sdk.NewAIError("delete_file refuses to delete directories")
	}
	if err := ensureDeletePathWithinRoot(toolInput.FilePath, allowedRoot); err != nil {
		return "", err
	}

	answer, err := d.io.ConfirmTool(sdk.ToolConfirmation{
		ToolName:      d.Name(),
		Prompt:        "You are about to delete the following file:",
		AutoPrompt:    "Deleting file (auto-confirmed):",
		Details:       []sdk.ToolConfirmationDetail{{Value: toolInput.FilePath}},
		AutoConfirmed: !d.requireConfirmation,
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

	if err := os.Remove(toolInput.FilePath); err != nil {
		return "", fmt.Errorf("failed to delete file: %w", err)
	}

	return fmt.Sprintf("<exitcode>0</exitcode><output>File deleted: %s</output>", toolInput.FilePath), nil
}

func ensureDeletePathWithinRoot(path, root string) error {
	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("failed to resolve delete allowed_root: %w", err)
	}
	parentReal, err := resolveExistingParent(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("failed to resolve file parent before delete: %w", err)
	}
	if !isPathWithinRoot(path, root) || !isPathWithinRoot(parentReal, rootReal) {
		return sdk.NewAIError(fmt.Sprintf("delete_file refuses to delete outside allowed_root %s", root))
	}

	return nil
}

func resolveExistingParent(parent string) (string, error) {
	cur := parent
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			rel, relErr := filepath.Rel(cur, parent)
			if relErr != nil {
				return "", relErr
			}

			return filepath.Clean(filepath.Join(resolved, rel)), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		next := filepath.Dir(cur)
		if next == cur {
			return "", err
		}
		cur = next
	}
}

func isPathWithinRoot(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}

	return rel == "." || (rel != ".." && !filepath.IsAbs(rel) && !startsWithParentTraversal(rel))
}

func startsWithParentTraversal(path string) bool {
	return path == ".." || strings.HasPrefix(path, ".."+string(filepath.Separator))
}

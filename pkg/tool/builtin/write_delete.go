package builtin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/tool"
)

// NewWriteFileTool creates the `write_to_file` tool for creating or overwriting files.
func NewWriteFileTool(requireConfirmation bool) tool.Tool {
	type args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path":    map[string]any{"type": "string", "description": "Path of the file to create or overwrite."},
			"content": map[string]any{"type": "string", "description": "Full text content to write."},
		},
		"required": []string{"path", "content"},
	}

	return tool.NewTypedTool[args](
		"write_to_file",
		"Write full content to a file, creating parent directories if needed.",
		schema,
		func(ctx context.Context, env tool.Env, in args) (core.ToolResult, error) {
			if strings.TrimSpace(in.Path) == "" {
				return core.ToolResult{Content: "path is required", IsError: true}, nil
			}

			target := resolvePath(env, in.Path)
			unlock := lockPath(target)
			defer unlock()

			if denied, err := checkApproval(ctx, env, requireConfirmation, tool.ApprovalRequest{
				ToolName: "write_to_file",
				Summary:  fmt.Sprintf("Write %d bytes to %s", len(in.Content), in.Path),
				Details:  map[string]any{"path": target, "bytes": len(in.Content)},
			}); err != nil {
				return core.ToolResult{}, err
			} else if denied != nil {
				return *denied, nil
			}

			if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
				return core.ToolResult{Content: fmt.Sprintf("failed to create parent dirs: %v", err), IsError: true}, nil
			}

			if err := writeFileAtomic(target, []byte(in.Content), 0o600); err != nil {
				return core.ToolResult{Content: fmt.Sprintf("failed to write %s: %v", in.Path, err), IsError: true}, nil
			}

			return core.ToolResult{Content: fmt.Sprintf("wrote %d bytes to %s", len(in.Content), in.Path)}, nil
		},
	)
}

// NewDeleteFileTool creates the `delete_file` tool for removing files or directories.
func NewDeleteFileTool(requireConfirmation bool) tool.Tool {
	type args struct {
		Path      string `json:"path"`
		Recursive bool   `json:"recursive,omitempty"`
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path":      map[string]any{"type": "string", "description": "Path to delete."},
			"recursive": map[string]any{"type": "boolean", "description": "Delete directories recursively."},
		},
		"required": []string{"path"},
	}

	return tool.NewTypedTool[args](
		"delete_file",
		"Delete a file (or directory when recursive is true).",
		schema,
		func(ctx context.Context, env tool.Env, in args) (core.ToolResult, error) {
			if strings.TrimSpace(in.Path) == "" {
				return core.ToolResult{Content: "path is required", IsError: true}, nil
			}

			target := resolvePath(env, in.Path)
			unlock := lockPath(target)
			defer unlock()

			info, err := os.Stat(target)
			if err != nil {
				return core.ToolResult{Content: fmt.Sprintf("failed to stat %s: %v", in.Path, err), IsError: true}, nil
			}

			if info.IsDir() && !in.Recursive {
				return core.ToolResult{Content: fmt.Sprintf("%s is a directory; set recursive: true to remove it", in.Path), IsError: true}, nil
			}

			if denied, err := checkApproval(ctx, env, requireConfirmation, tool.ApprovalRequest{
				ToolName: "delete_file",
				Summary:  fmt.Sprintf("Delete %s", in.Path),
				Details:  map[string]any{"path": target, "recursive": in.Recursive},
			}); err != nil {
				return core.ToolResult{}, err
			} else if denied != nil {
				return *denied, nil
			}

			if in.Recursive {
				err = os.RemoveAll(target)
			} else {
				err = os.Remove(target)
			}
			if err != nil {
				return core.ToolResult{Content: fmt.Sprintf("failed to delete %s: %v", in.Path, err), IsError: true}, nil
			}

			return core.ToolResult{Content: fmt.Sprintf("deleted %s", in.Path)}, nil
		},
	)
}

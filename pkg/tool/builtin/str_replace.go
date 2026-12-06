package builtin

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/tool"
)

// NewStrReplaceTool creates the `str_replace_editor` tool for surgical file edits.
func NewStrReplaceTool(requireConfirmation bool) tool.Tool {
	type args struct {
		Path       string `json:"path"`
		OldStr     string `json:"old_str"`
		NewStr     string `json:"new_str"`
		ReplaceAll bool   `json:"replace_all,omitempty"`
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path":        map[string]any{"type": "string", "description": "Path to the file to edit."},
			"old_str":     map[string]any{"type": "string", "description": "Exact existing text to replace."},
			"new_str":     map[string]any{"type": "string", "description": "Replacement text."},
			"replace_all": map[string]any{"type": "boolean", "description": "Replace every occurrence instead of requiring a unique match."},
		},
		"required": []string{"path", "old_str", "new_str"},
	}

	return tool.NewTypedTool[args](
		"str_replace_editor",
		"Perform a surgical string replacement in an existing file. By default old_str must match uniquely.",
		schema,
		func(ctx context.Context, env tool.Env, in args) (core.ToolResult, error) {
			if strings.TrimSpace(in.Path) == "" {
				return core.ToolResult{Content: "path is required", IsError: true}, nil
			}
			if in.OldStr == "" {
				return core.ToolResult{Content: "old_str must not be empty", IsError: true}, nil
			}

			target := resolvePath(env, in.Path)
			info, err := os.Stat(target)
			if err != nil {
				return core.ToolResult{Content: fmt.Sprintf("failed to stat %s: %v", in.Path, err), IsError: true}, nil
			}

			data, err := os.ReadFile(target) // #nosec G304 - agent tool edits caller-requested file path
			if err != nil {
				return core.ToolResult{Content: fmt.Sprintf("failed to read %s: %v", in.Path, err), IsError: true}, nil
			}

			content := string(data)
			count := strings.Count(content, in.OldStr)
			if count == 0 {
				return core.ToolResult{Content: "old_str not found in file", IsError: true}, nil
			}
			if count > 1 && !in.ReplaceAll {
				return core.ToolResult{
					Content: fmt.Sprintf("old_str matched %d times; provide more surrounding context or set replace_all: true", count),
					IsError: true,
				}, nil
			}

			if denied, err := checkApproval(ctx, env, requireConfirmation, tool.ApprovalRequest{
				ToolName: "str_replace_editor",
				Summary:  fmt.Sprintf("Edit %s (%d replacement(s))", in.Path, count),
				Details:  map[string]any{"path": target, "occurrences": count},
			}); err != nil {
				return core.ToolResult{}, err
			} else if denied != nil {
				return *denied, nil
			}

			var updated string
			if in.ReplaceAll {
				updated = strings.ReplaceAll(content, in.OldStr, in.NewStr)
			} else {
				updated = strings.Replace(content, in.OldStr, in.NewStr, 1)
			}

			if err := os.WriteFile(target, []byte(updated), info.Mode().Perm()); err != nil { // #nosec G703 - agent tool writes caller-requested file path
				return core.ToolResult{Content: fmt.Sprintf("failed to write %s: %v", in.Path, err), IsError: true}, nil
			}

			return core.ToolResult{
				Content: fmt.Sprintf("updated %s (%d replacement(s))", in.Path, count),
			}, nil
		},
	)
}

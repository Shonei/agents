package builtin

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/tool"
)

const defaultMaxViewLines = 500

// NewViewFileTool creates the `view_file` tool for reading file contents with line numbers.
func NewViewFileTool() tool.Tool {
	type args struct {
		Path      string `json:"path"`
		StartLine int    `json:"start_line,omitempty"`
		EndLine   int    `json:"end_line,omitempty"`
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path":       map[string]any{"type": "string", "description": "Path to the file to read."},
			"start_line": map[string]any{"type": "integer", "description": "Optional 1-based start line (inclusive)."},
			"end_line":   map[string]any{"type": "integer", "description": "Optional 1-based end line (inclusive)."},
		},
		"required": []string{"path"},
	}

	return tool.NewTypedTool[args](
		"view_file",
		"Read the contents of a file with 1-based line numbers. Supports optional start_line and end_line ranges.",
		schema,
		func(_ context.Context, env tool.Env, in args) (core.ToolResult, error) {
			if strings.TrimSpace(in.Path) == "" {
				return core.ToolResult{Content: "path is required", IsError: true}, nil
			}

			target := resolvePath(env, in.Path)
			data, err := os.ReadFile(target) // #nosec G304 - agent tool reads caller-requested file path
			if err != nil {
				return core.ToolResult{Content: fmt.Sprintf("failed to read %s: %v", in.Path, err), IsError: true}, nil
			}

			lines := strings.Split(string(data), "\n")
			total := len(lines)

			start := in.StartLine
			if start <= 0 {
				start = 1
			}
			if start > total {
				return core.ToolResult{
					Content: fmt.Sprintf("start_line %d exceeds file length (%d lines)", start, total),
					IsError: true,
				}, nil
			}

			end := in.EndLine
			if end <= 0 || end > total {
				end = total
			}
			if end < start {
				return core.ToolResult{
					Content: fmt.Sprintf("end_line (%d) must be >= start_line (%d)", end, start),
					IsError: true,
				}, nil
			}

			truncated := false
			if end-start+1 > defaultMaxViewLines {
				end = start + defaultMaxViewLines - 1
				truncated = true
			}

			var b strings.Builder
			fmt.Fprintf(&b, "Showing lines %d-%d of %d (%s)\n", start, end, total, in.Path)
			for i := start; i <= end; i++ {
				fmt.Fprintf(&b, "%d: %s\n", i, lines[i-1])
			}
			if truncated {
				fmt.Fprintf(&b, "... (truncated at %d lines; pass start_line/end_line to read more)\n", defaultMaxViewLines)
			}

			return core.ToolResult{Content: b.String()}, nil
		},
	)
}

package builtin

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/tool"
)

// NewListDirTool creates the `list_dir` tool for inspecting directory contents.
func NewListDirTool() tool.Tool {
	type args struct {
		Path          string `json:"path,omitempty"`
		MaxDepth      int    `json:"max_depth,omitempty"`
		IncludeHidden bool   `json:"include_hidden,omitempty"`
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path":           map[string]any{"type": "string", "description": "Directory path to list (defaults to working directory)."},
			"max_depth":      map[string]any{"type": "integer", "description": "Maximum traversal depth (default 2, max 5)."},
			"include_hidden": map[string]any{"type": "boolean", "description": "Include dot-files and dot-directories."},
		},
	}

	return tool.NewTypedTool[args](
		"list_dir",
		"List files and subdirectories inside a directory.",
		schema,
		func(_ context.Context, env tool.Env, in args) (core.ToolResult, error) {
			root := resolvePath(env, in.Path)
			maxDepth := in.MaxDepth
			if maxDepth <= 0 {
				maxDepth = 2
			}
			if maxDepth > 5 {
				maxDepth = 5
			}

			info, err := os.Stat(root)
			if err != nil {
				return core.ToolResult{Content: fmt.Sprintf("failed to stat %s: %v", root, err), IsError: true}, nil
			}
			if !info.IsDir() {
				return core.ToolResult{Content: fmt.Sprintf("%s is not a directory", root), IsError: true}, nil
			}

			var items []string
			err = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return nil
				}
				if p == root {
					return nil
				}

				rel, relErr := filepath.Rel(root, p)
				if relErr != nil {
					return nil
				}

				name := d.Name()
				if !in.IncludeHidden && strings.HasPrefix(name, ".") {
					if d.IsDir() {
						return filepath.SkipDir
					}

					return nil
				}

				if d.IsDir() && (name == "node_modules" || name == ".git") {
					return filepath.SkipDir
				}

				depth := strings.Count(filepath.ToSlash(rel), "/") + 1
				if depth > maxDepth {
					if d.IsDir() {
						return filepath.SkipDir
					}

					return nil
				}

				entry := filepath.ToSlash(rel)
				if d.IsDir() {
					entry += "/"
				}
				items = append(items, entry)

				if len(items) >= 500 {
					return fs.SkipAll
				}

				return nil
			})
			if err != nil {
				return core.ToolResult{Content: fmt.Sprintf("list_dir failed: %v", err), IsError: true}, nil
			}

			sort.Strings(items)
			if len(items) == 0 {
				return core.ToolResult{Content: "(empty directory)"}, nil
			}

			return core.ToolResult{Content: strings.Join(items, "\n")}, nil
		},
	)
}

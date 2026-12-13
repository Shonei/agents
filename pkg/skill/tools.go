package skill

import (
	"context"
	"fmt"
	"strings"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/tool"
)

const (
	// ToolLoadSkill is the built-in tool name for loading a skill's instructions.
	ToolLoadSkill = "load_skill"
	// ToolReadSkillFile is the built-in tool name for reading a bundled skill file.
	ToolReadSkillFile = "read_skill_file"
)

// RegisterTools registers `load_skill` and `read_skill_file` on the given tool registry.
func RegisterTools(reg *tool.Registry, skills *Registry) {
	if reg == nil || skills == nil {
		return
	}

	reg.Register(NewLoadSkillTool(skills))
	reg.Register(NewReadSkillFileTool(skills))
}

// NewLoadSkillTool creates the `load_skill` tool backed by the given skill registry.
func NewLoadSkillTool(skills *Registry) tool.Tool {
	type args struct {
		Name string `json:"name"`
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{
				"type":        "string",
				"description": "Exact name of the skill to load from the <skills> catalog.",
			},
		},
		"required": []string{"name"},
	}

	return tool.NewTypedTool[args](
		ToolLoadSkill,
		"Load the full instructions and bundled file list for a specialized skill.",
		schema,
		func(_ context.Context, _ tool.Env, in args) (core.ToolResult, error) {
			s, ok := skills.Get(strings.TrimSpace(in.Name))
			if !ok {
				return core.ToolResult{
					Content: fmt.Sprintf("skill %q not found", in.Name),
					IsError: true,
				}, nil
			}

			var b strings.Builder
			fmt.Fprintf(&b, "# Skill: %s\n", s.Name)
			if s.Scope != "" {
				fmt.Fprintf(&b, "Scope: %s\n", s.Scope)
			}
			if s.Version != "" {
				fmt.Fprintf(&b, "Version: %s\n", s.Version)
			}
			if s.Dir != "" {
				fmt.Fprintf(&b, "Directory: %s\n", s.Dir)
			}
			b.WriteString("\n")
			b.WriteString(s.Body)

			if len(s.Files) > 0 {
				b.WriteString("\n\n## Bundled Files\n")
				if s.Dir != "" {
					b.WriteString("Use `read_skill_file` to inspect these files, or access them relative to `Directory` above:\n")
				} else {
					b.WriteString("Use `read_skill_file` to inspect any of these files:\n")
				}
				for _, f := range s.Files {
					fmt.Fprintf(&b, "- %s\n", f)
				}
			}

			return core.ToolResult{Content: b.String()}, nil
		},
	)
}

// NewReadSkillFileTool creates the `read_skill_file` tool backed by the given skill registry.
func NewReadSkillFileTool(skills *Registry) tool.Tool {
	type args struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}

	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{
				"type":        "string",
				"description": "Exact name of the skill owning the file.",
			},
			"path": map[string]any{
				"type":        "string",
				"description": "Relative path of the bundled file inside the skill directory.",
			},
		},
		"required": []string{"name", "path"},
	}

	return tool.NewTypedTool[args](
		ToolReadSkillFile,
		"Read a bundled reference or script file belonging to a skill.",
		schema,
		func(_ context.Context, _ tool.Env, in args) (core.ToolResult, error) {
			s, ok := skills.Get(strings.TrimSpace(in.Name))
			if !ok {
				return core.ToolResult{
					Content: fmt.Sprintf("skill %q not found", in.Name),
					IsError: true,
				}, nil
			}

			data, err := s.ReadFile(in.Path)
			if err != nil {
				return core.ToolResult{
					Content: fmt.Sprintf("failed to read skill file %q: %v", in.Path, err),
					IsError: true,
				}, nil
			}

			return core.ToolResult{Content: string(data)}, nil
		},
	)
}

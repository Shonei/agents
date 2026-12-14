package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/skill"
	"github.com/Shonei/agents/pkg/tool"
)

func TestSessionInspectContext(t *testing.T) {
	workDir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(workDir, "AGENTS.md"),
		[]byte("# Repo rules\nAlways run tests before finishing.\n"),
		0o600,
	))

	skillsReg, err := skill.NewRegistry(skill.MemorySource{
		Skills: []skill.MemorySkill{
			{
				Skill: &skill.Skill{
					Name:        "deploy-helper",
					Description: "Helps deploy services safely.",
					Body:        "Step 1: verify build.",
				},
			},
		},
	})
	require.NoError(t, err)

	toolsReg := tool.NewRegistry(tool.NewFuncTool(
		core.ToolDefinition{
			Name:        "echo",
			Description: "Echoes text back.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"text": map[string]any{"type": "string"},
				},
			},
		},
		func(_ context.Context, _ tool.Env, _ json.RawMessage) (core.ToolResult, error) {
			return core.ToolResult{}, nil
		},
	))

	sess, err := NewSession(Config{
		Provider:     &mockProvider{},
		SystemPrompt: "You are a helpful coding assistant.",
		WorkDir:      workDir,
		Tools:        toolsReg,
		ServerTools:  []core.ServerTool{{Name: core.ServerToolGoogleSearch}},
		Skills:       skillsReg,
	})
	require.NoError(t, err)

	sess.SetHistory([]core.Message{
		core.NewTextMessage(core.RoleUser, "Hello world"),
		{
			Role: core.RoleAssistant,
			Blocks: []core.ContentBlock{
				{Type: core.ContentTypeThinking, Text: "internal thought not resent to model"},
				{Type: core.ContentTypeText, Text: "Let me run echo."},
				{
					Type: core.ContentTypeToolUse,
					ToolUse: &core.ToolUseBlock{
						ID:    "call_1",
						Name:  "echo",
						Input: json.RawMessage(`{"text":"hi"}`),
					},
				},
			},
		},
		{
			Role: core.RoleUser,
			Blocks: []core.ContentBlock{
				{
					Type: core.ContentTypeToolResult,
					ToolResult: &core.ToolResultBlock{
						ToolUseID: "call_1",
						Name:      "echo",
						Content:   "hi back from tool",
						Attachments: []core.MediaAttachment{
							{MimeType: "image/png", Data: "AAAA"},
						},
					},
				},
			},
		},
	})

	bd := sess.InspectContext()

	require.Greater(t, bd.SystemPromptTokens, 0)
	require.Greater(t, bd.ProjectInstructionsTokens, 0)
	require.Len(t, bd.InstructionFiles, 1)
	require.Equal(t, "AGENTS.md", bd.InstructionFiles[0].Name)
	require.Greater(t, bd.InstructionFiles[0].Tokens, 0)

	require.Greater(t, bd.SkillsTokens, 0)
	require.Equal(t, []string{"deploy-helper"}, bd.SkillNames)

	// Tools include "echo" plus auto-registered load_skill and read_skill_file.
	require.Greater(t, bd.ToolsTokens, 0)
	toolNames := make([]string, 0, len(bd.Tools))
	for _, ti := range bd.Tools {
		toolNames = append(toolNames, ti.Name)
		require.Greater(t, ti.Tokens, 0)
	}
	require.Contains(t, toolNames, "echo")
	require.Contains(t, toolNames, "load_skill")

	require.Equal(t, []string{core.ServerToolGoogleSearch}, bd.ServerTools)

	require.Equal(t, 3, bd.Messages.MessageCount)
	require.Greater(t, bd.Messages.UserTokens, 0)
	require.Greater(t, bd.Messages.AssistantTokens, 0)
	require.Equal(t, 1, bd.Messages.ToolCallCount)
	require.Greater(t, bd.Messages.ToolCallTokens, 0)
	require.Equal(t, 1, bd.Messages.ToolResultCount)
	require.Greater(t, bd.Messages.ToolResultTokens, 0)
	require.Equal(t, 1, bd.Messages.MediaCount)
	require.Equal(t, defaultMediaTokens, bd.Messages.MediaTokens)

	expectedTotal := bd.SystemPromptTokens +
		bd.ProjectInstructionsTokens +
		bd.SkillsTokens +
		bd.ToolsTokens +
		bd.Messages.TotalTokens
	require.Equal(t, expectedTotal, bd.TotalEstimatedTokens)
}

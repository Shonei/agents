package skill

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/tool"
)

func TestSkillRegistryPrecedenceAndTools(t *testing.T) {
	mem := MemorySource{
		Skills: []MemorySkill{
			{
				Skill: &Skill{
					Name:        "deploy",
					Description: "Local override deploy skill",
					Tags:        []string{"ops"},
					Body:        "Step 1: run deploy.sh",
				},
				Files: map[string][]byte{
					"scripts/deploy.sh": []byte("#!/bin/sh\necho ok\n"),
				},
			},
			{
				Skill: &Skill{
					Name:        "style",
					Description: "Always-on coding standards",
					AlwaysOn:    true,
					Body:        "Always run gofumpt.",
				},
			},
		},
	}

	fsys := fstest.MapFS{
		"deploy/SKILL.md": &fstest.MapFile{
			Data: []byte("---\nname: deploy\ndescription: Embedded deploy\n---\nOld instructions\n"),
		},
		"review/SKILL.md": &fstest.MapFile{
			Data: []byte("---\nname: review\ndescription: Code review guide\n---\nCheck tests first.\n"),
		},
		"review/checklist.md": &fstest.MapFile{
			Data: []byte("- Verify edge cases\n"),
		},
	}

	reg, err := NewRegistry(mem, FSSource{FS: fsys})
	require.NoError(t, err)

	// Precedence: memory source wins over FSSource for "deploy".
	deploy, ok := reg.Get("deploy")
	require.True(t, ok)
	require.Equal(t, "Local override deploy skill", deploy.Description)

	// Catalog includes always_on body and compact on-demand list.
	catalog := reg.FormatPromptSection()
	require.Contains(t, catalog, "<always_on_skills>")
	require.Contains(t, catalog, "Always run gofumpt.")
	require.Contains(t, catalog, "<skills>")
	require.Contains(t, catalog, "- deploy: Local override deploy skill [tags: ops]")
	require.Contains(t, catalog, "- review: Code review guide")
	require.NotContains(t, catalog, "Check tests first.")

	// Test load_skill and read_skill_file tools.
	treg := tool.NewRegistry()
	RegisterTools(treg, reg)

	loadTool, ok := treg.Get(ToolLoadSkill)
	require.True(t, ok)
	res, err := loadTool.Execute(context.Background(), tool.Env{}, json.RawMessage(`{"name":"review"}`))
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Content, "Scope: embedded")
	require.NotContains(t, res.Content, "Directory:")
	require.Contains(t, res.Content, "Check tests first.")
	require.Contains(t, res.Content, "checklist.md")

	readTool, ok := treg.Get(ToolReadSkillFile)
	require.True(t, ok)
	res, err = readTool.Execute(context.Background(), tool.Env{}, json.RawMessage(`{"name":"review","path":"checklist.md"}`))
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Content, "Verify edge cases")

	// Path traversal must be rejected.
	res, err = readTool.Execute(context.Background(), tool.Env{}, json.RawMessage(`{"name":"review","path":"../deploy/SKILL.md"}`))
	require.NoError(t, err)
	require.True(t, res.IsError)
}

func TestDirSourceExposesDirectoryInLoadSkill(t *testing.T) {
	skillsRoot := t.TempDir()
	skillDir := filepath.Join(skillsRoot, "release")
	scriptsDir := filepath.Join(skillDir, "scripts")
	require.NoError(t, os.MkdirAll(scriptsDir, 0o755))

	skillMD := "---\nname: release\ndescription: Release workflow\nversion: \"1.2.0\"\n---\nRun scripts/tag.sh.\n"
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, SkillFileName), []byte(skillMD), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(scriptsDir, "tag.sh"), []byte("#!/bin/sh\necho tag\n"), 0o600))

	reg, err := NewRegistry(DirSource{Dir: skillsRoot, Scope: ScopeGlobal})
	require.NoError(t, err)

	s, ok := reg.Get("release")
	require.True(t, ok)
	expectedDir, err := filepath.Abs(skillDir)
	require.NoError(t, err)
	require.Equal(t, expectedDir, s.Dir)

	treg := tool.NewRegistry()
	RegisterTools(treg, reg)

	loadTool, ok := treg.Get(ToolLoadSkill)
	require.True(t, ok)

	res, err := loadTool.Execute(context.Background(), tool.Env{}, json.RawMessage(`{"name":"release"}`))
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Contains(t, res.Content, "Scope: global")
	require.Contains(t, res.Content, "Version: 1.2.0")
	require.Contains(t, res.Content, "Directory: "+expectedDir)
	require.Contains(t, res.Content, "scripts/tag.sh")
	require.Contains(t, res.Content, "relative to `Directory`")
}

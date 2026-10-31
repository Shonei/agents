package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSkillFile(t *testing.T, dir, content string) string {
	t.Helper()

	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("failed to mkdir %s: %v", dir, err)
	}

	p := filepath.Join(dir, SkillFile)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write %s: %v", p, err)
	}

	return p
}

func TestParseSkillFile(t *testing.T) {
	tempDir := t.TempDir()

	validPath := writeSkillFile(t, filepath.Join(tempDir, "valid"), "---\nname: my-skill\ndescription: A helpful skill\n---\n# Instructions\nDo things.")
	skill, err := ParseSkillFile(validPath)
	if err != nil {
		t.Fatalf("expected valid skill to parse, got error: %v", err)
	}

	if skill.Name != "my-skill" {
		t.Errorf("expected name 'my-skill', got %q", skill.Name)
	}

	if skill.Description != "A helpful skill" {
		t.Errorf("expected description 'A helpful skill', got %q", skill.Description)
	}

	if skill.Path != validPath {
		t.Errorf("expected path %q, got %q", validPath, skill.Path)
	}

	cases := []struct {
		name    string
		content string
		wantErr string
	}{
		{
			name:    "no frontmatter",
			content: "# Just Markdown\n",
			wantErr: "must begin with YAML frontmatter",
		},
		{
			name:    "unclosed frontmatter",
			content: "---\nname: foo\ndescription: bar\n",
			wantErr: "missing closing YAML frontmatter",
		},
		{
			name:    "missing name",
			content: "---\ndescription: bar\n---\n",
			wantErr: "'name' is required",
		},
		{
			name:    "missing description",
			content: "---\nname: foo\n---\n",
			wantErr: "'description' is required",
		},
		{
			name:    "path traversal in name",
			content: "---\nname: ../evil\ndescription: bad\n---\n",
			wantErr: "must not contain path separators",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := writeSkillFile(t, filepath.Join(tempDir, tc.name), tc.content)
			_, parseErr := ParseSkillFile(p)
			if parseErr == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}

			if !strings.Contains(parseErr.Error(), tc.wantErr) {
				t.Errorf("expected error containing %q, got %v", tc.wantErr, parseErr)
			}
		})
	}
}

func TestDiscover_PrecedenceAndOrder(t *testing.T) {
	cwd := t.TempDir()
	globalDir := t.TempDir()

	// 1. Skill 'alpha' in .skills and global -> .skills wins
	writeSkillFile(t, filepath.Join(cwd, ".skills", "alpha"), "---\nname: alpha\ndescription: alpha from .skills\n---\n")
	writeSkillFile(t, filepath.Join(globalDir, "alpha"), "---\nname: alpha\ndescription: alpha from global\n---\n")

	// 2. Skill 'beta' in skills and global -> skills wins
	writeSkillFile(t, filepath.Join(cwd, "skills", "beta"), "---\nname: beta\ndescription: beta from skills\n---\n")
	writeSkillFile(t, filepath.Join(globalDir, "beta"), "---\nname: beta\ndescription: beta from global\n---\n")

	// 3. Skill 'gamma' only in global -> global included
	writeSkillFile(t, filepath.Join(globalDir, "gamma"), "---\nname: gamma\ndescription: gamma from global\n---\n")

	// 4. Nested example inside 'alpha' with a SKILL.md should be ignored because WalkDir stops at alpha/SKILL.md
	writeSkillFile(t, filepath.Join(cwd, ".skills", "alpha", "examples", "nested"), "---\nname: nested-example\ndescription: should not be discovered\n---\n")

	discovered, err := Discover(cwd, globalDir)
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}

	if len(discovered) != 3 {
		t.Fatalf("expected 3 skills, got %d: %+v", len(discovered), discovered)
	}

	if discovered[0].Name != "alpha" || discovered[0].Description != "alpha from .skills" || discovered[0].Scope != ScopeLocal {
		t.Errorf("unexpected alpha skill: %+v", discovered[0])
	}

	if discovered[1].Name != "beta" || discovered[1].Description != "beta from skills" || discovered[1].Scope != ScopeLocal {
		t.Errorf("unexpected beta skill: %+v", discovered[1])
	}

	if discovered[2].Name != "gamma" || discovered[2].Description != "gamma from global" || discovered[2].Scope != ScopeGlobal {
		t.Errorf("unexpected gamma skill: %+v", discovered[2])
	}
}

func TestInstall(t *testing.T) {
	srcParent := t.TempDir()
	globalDir := filepath.Join(t.TempDir(), "agents", "skills")

	srcSkillDir := filepath.Join(srcParent, "deploy-helper")
	writeSkillFile(t, srcSkillDir, "---\nname: deploy-helper\ndescription: Helps with deployments\n---\n# Deploy\nRun scripts/deploy.sh")

	scriptDir := filepath.Join(srcSkillDir, "scripts")
	if err := os.MkdirAll(scriptDir, 0o750); err != nil {
		t.Fatalf("failed to mkdir scripts: %v", err)
	}

	scriptPath := filepath.Join(scriptDir, "deploy.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil { // #nosec G306 - testing executable script permission preservation
		t.Fatalf("failed to write script: %v", err)
	}

	// First install succeeds
	installed, err := Install(srcSkillDir, globalDir, false)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	if installed.Name != "deploy-helper" || installed.Scope != ScopeGlobal {
		t.Errorf("unexpected installed metadata: %+v", installed)
	}

	installedScript := filepath.Join(globalDir, "deploy-helper", "scripts", "deploy.sh")
	info, err := os.Stat(installedScript)
	if err != nil {
		t.Fatalf("expected script to be copied: %v", err)
	}

	if info.Mode().Perm()&0o100 == 0 {
		t.Errorf("expected script executable bit to be preserved, mode: %v", info.Mode())
	}

	// Second install without force fails
	if _, err := Install(srcSkillDir, globalDir, false); err == nil {
		t.Fatal("expected error when installing existing skill without --force, got nil")
	}

	// Modify source and install with force=true
	writeSkillFile(t, srcSkillDir, "---\nname: deploy-helper\ndescription: Updated description\n---\n")
	updated, err := Install(srcSkillDir, globalDir, true)
	if err != nil {
		t.Fatalf("Install with force=true failed: %v", err)
	}

	if updated.Description != "Updated description" {
		t.Errorf("expected updated description, got %q", updated.Description)
	}
}

func TestFormatCatalog(t *testing.T) {
	if got := FormatCatalog(nil); got != "" {
		t.Errorf("expected empty string for nil skills, got %q", got)
	}

	catalog := FormatCatalog([]Skill{
		{
			Name:        "test-skill",
			Path:        "/abs/path/SKILL.md",
			Description: "Use when testing",
		},
	})

	if !strings.Contains(catalog, "<skills>") || !strings.Contains(catalog, "- test-skill (/abs/path/SKILL.md): Use when testing") {
		t.Errorf("unexpected catalog output:\n%s", catalog)
	}
}

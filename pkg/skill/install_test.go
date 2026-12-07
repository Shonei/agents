package skill

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInstallFromDirAndReload(t *testing.T) {
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "src-skill")
	destRoot := filepath.Join(tmp, "global-skills")

	require.NoError(t, os.MkdirAll(filepath.Join(srcDir, "scripts"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(srcDir, ".git"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, SkillFileName), []byte(
		"---\nname: my-skill\ndescription: Does useful things\nversion: 1.0.0\n---\nFollow these instructions.\n",
	), 0o600))
	scriptPath := filepath.Join(srcDir, "scripts", "run.sh")
	require.NoError(t, os.WriteFile(scriptPath, []byte("#!/bin/sh\necho hi\n"), 0o600))
	require.NoError(t, os.Chmod(scriptPath, 0o700)) // #nosec G302 - test executable script permission preservation
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600))

	// Symlink inside skill dir should be skipped safely.
	require.NoError(t, os.Symlink(filepath.Join(srcDir, SkillFileName), filepath.Join(srcDir, "link.md")))

	res, err := InstallFromDir(srcDir, destRoot, InstallOptions{})
	require.NoError(t, err)
	require.Equal(t, "my-skill", res.Skill.Name)
	require.Equal(t, filepath.Join(destRoot, "my-skill"), res.DestDir)
	require.False(t, res.Overwritten)
	require.Equal(t, []string{"scripts/run.sh"}, res.Files)

	// Verify .git and symlink were not copied.
	_, err = os.Stat(filepath.Join(res.DestDir, ".git"))
	require.True(t, os.IsNotExist(err))
	_, err = os.Lstat(filepath.Join(res.DestDir, "link.md"))
	require.True(t, os.IsNotExist(err))

	// Verify installed skill is discoverable via DirSource and bundled file is readable.
	reg, err := NewRegistry(DirSource{Dir: destRoot, Scope: ScopeGlobal})
	require.NoError(t, err)

	loaded, ok := reg.Get("my-skill")
	require.True(t, ok)
	require.Equal(t, "Does useful things", loaded.Description)
	require.Equal(t, []string{"scripts/run.sh"}, loaded.Files)

	scriptData, err := loaded.ReadFile("scripts/run.sh")
	require.NoError(t, err)
	require.Equal(t, "#!/bin/sh\necho hi\n", string(scriptData))
}

func TestInstallFromSkillFilePath(t *testing.T) {
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "direct-skill")
	destRoot := filepath.Join(tmp, "global-skills")

	require.NoError(t, os.MkdirAll(srcDir, 0o750))
	skillFile := filepath.Join(srcDir, SkillFileName)
	require.NoError(t, os.WriteFile(skillFile, []byte(
		"---\nname: direct-skill\ndescription: Installed via SKILL.md path\n---\nBody.\n",
	), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "notes.txt"), []byte("hello"), 0o600))

	res, err := InstallFromDir(skillFile, destRoot, InstallOptions{})
	require.NoError(t, err)
	require.Equal(t, "direct-skill", res.Skill.Name)
	require.Equal(t, []string{"notes.txt"}, res.Files)
}

func TestInstallDuplicateAndForceOverwrite(t *testing.T) {
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "src")
	destRoot := filepath.Join(tmp, "global-skills")

	require.NoError(t, os.MkdirAll(srcDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, SkillFileName), []byte(
		"---\nname: deploy\ndescription: V1\n---\nV1 body.\n",
	), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "old.txt"), []byte("old"), 0o600))

	_, err := InstallFromDir(srcDir, destRoot, InstallOptions{})
	require.NoError(t, err)

	// Without Force, reinstalling must fail.
	_, err = InstallFromDir(srcDir, destRoot, InstallOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "already installed")

	// Update source: remove old.txt, add new.txt, update description.
	require.NoError(t, os.Remove(filepath.Join(srcDir, "old.txt")))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, SkillFileName), []byte(
		"---\nname: deploy\ndescription: V2\n---\nV2 body.\n",
	), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "new.txt"), []byte("new"), 0o600))

	res, err := InstallFromDir(srcDir, destRoot, InstallOptions{Force: true})
	require.NoError(t, err)
	require.True(t, res.Overwritten)
	require.Equal(t, "V2", res.Skill.Description)
	require.Equal(t, []string{"new.txt"}, res.Files)

	_, err = os.Stat(filepath.Join(res.DestDir, "old.txt"))
	require.True(t, os.IsNotExist(err))
}

func TestInstallValidationErrors(t *testing.T) {
	tmp := t.TempDir()
	destRoot := filepath.Join(tmp, "global-skills")

	// Empty path.
	_, err := InstallFromDir("", destRoot, InstallOptions{})
	require.Error(t, err)

	// Missing SKILL.md.
	emptyDir := filepath.Join(tmp, "empty")
	require.NoError(t, os.MkdirAll(emptyDir, 0o750))
	_, err = InstallFromDir(emptyDir, destRoot, InstallOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), SkillFileName)

	// Invalid frontmatter.
	badDir := filepath.Join(tmp, "bad")
	require.NoError(t, os.MkdirAll(badDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(badDir, SkillFileName), []byte("no frontmatter"), 0o600))
	_, err = InstallFromDir(badDir, destRoot, InstallOptions{})
	require.Error(t, err)

	// Arbitrary non-SKILL.md file.
	otherFile := filepath.Join(tmp, "README.md")
	require.NoError(t, os.WriteFile(otherFile, []byte("hi"), 0o600))
	_, err = InstallFromDir(otherFile, destRoot, InstallOptions{})
	require.Error(t, err)

	// Self-copy protection.
	selfDir := filepath.Join(destRoot, "self-skill")
	require.NoError(t, os.MkdirAll(selfDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(selfDir, SkillFileName), []byte(
		"---\nname: self-skill\ndescription: Self\n---\nBody.\n",
	), 0o600))
	_, err = InstallFromDir(selfDir, destRoot, InstallOptions{Force: true})
	require.Error(t, err)
	require.Contains(t, err.Error(), "same directory")
}

package skill

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// InstallOptions controls how a skill is installed into a target directory.
type InstallOptions struct {
	// Force overwrites an existing installed skill with the same name.
	Force bool
}

// InstallResult describes the outcome of a skill installation.
type InstallResult struct {
	Skill       *Skill
	DestDir     string
	Files       []string
	Overwritten bool
}

// InstallFromDir validates a local skill directory (or a direct path to a
// SKILL.md file) and copies it into <destRoot>/<skill-name>.
// If destRoot is empty, it defaults to ~/agents/skills.
func InstallFromDir(srcPath, destRoot string, opts InstallOptions) (*InstallResult, error) {
	srcPath = strings.TrimSpace(srcPath)
	if srcPath == "" {
		return nil, errors.New("skill source path is required")
	}

	srcDir, err := resolveSkillSourceDir(expandHome(srcPath))
	if err != nil {
		return nil, err
	}

	parsed, err := validateSkillDir(srcDir)
	if err != nil {
		return nil, err
	}

	destRoot = strings.TrimSpace(destRoot)
	if destRoot == "" {
		home, homeErr := os.UserHomeDir()
		if homeErr != nil || home == "" {
			return nil, errors.New("cannot determine global skills directory")
		}
		destRoot = filepath.Join(home, "agents", "skills")
	}

	absDestRoot, err := filepath.Abs(expandHome(destRoot))
	if err != nil {
		return nil, fmt.Errorf("resolve destination directory: %w", err)
	}

	destDir := filepath.Join(absDestRoot, parsed.Name)
	relCheck, err := filepath.Rel(absDestRoot, destDir)
	if err != nil || relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("invalid destination path for skill %q", parsed.Name)
	}

	if err := checkNonOverlappingPaths(srcDir, destDir); err != nil {
		return nil, err
	}

	var overwritten bool
	if _, statErr := os.Lstat(destDir); statErr == nil {
		if !opts.Force {
			return nil, fmt.Errorf("skill %q is already installed at %s (use --force to overwrite)", parsed.Name, destDir)
		}
		overwritten = true
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("check destination %s: %w", destDir, statErr)
	}

	if err := os.MkdirAll(absDestRoot, 0o750); err != nil {
		return nil, fmt.Errorf("create skills directory %s: %w", absDestRoot, err)
	}

	stageDir, err := os.MkdirTemp(absDestRoot, ".install-*")
	if err != nil {
		return nil, fmt.Errorf("create staging directory: %w", err)
	}

	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageDir)
		}
	}()

	if err := copySkillDir(srcDir, stageDir); err != nil {
		return nil, err
	}

	if err := swapDirectory(stageDir, destDir, overwritten); err != nil {
		return nil, err
	}
	cleanupStage = false

	parsed.Files = listFSFiles(os.DirFS(destDir), ".")

	return &InstallResult{
		Skill:       parsed,
		DestDir:     destDir,
		Files:       parsed.Files,
		Overwritten: overwritten,
	}, nil
}

func resolveSkillSourceDir(srcPath string) (string, error) {
	absSrc, err := filepath.Abs(srcPath)
	if err != nil {
		return "", fmt.Errorf("resolve source path %q: %w", srcPath, err)
	}

	info, err := os.Stat(absSrc)
	if err != nil {
		return "", fmt.Errorf("inspect source path %q: %w", srcPath, err)
	}

	if info.IsDir() {
		return absSrc, nil
	}

	if info.Name() == SkillFileName {
		return filepath.Dir(absSrc), nil
	}

	return "", fmt.Errorf("source path %q must be a skill directory or a %s file", srcPath, SkillFileName)
}

func validateSkillDir(srcDir string) (*Skill, error) {
	root, err := os.OpenRoot(srcDir)
	if err != nil {
		return nil, fmt.Errorf("open skill directory %s: %w", srcDir, err)
	}
	defer func() { _ = root.Close() }()

	raw, err := root.ReadFile(SkillFileName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("directory %s does not contain %s", srcDir, SkillFileName)
		}

		return nil, fmt.Errorf("read %s in %s: %w", SkillFileName, srcDir, err)
	}

	parsed, err := Parse(raw, ScopeGlobal)
	if err != nil {
		return nil, fmt.Errorf("invalid %s in %s: %w", SkillFileName, srcDir, err)
	}

	return parsed, nil
}

func checkNonOverlappingPaths(srcDir, destDir string) error {
	normSrc := canonicalPath(srcDir)
	normDest := canonicalPath(destDir)

	if normSrc == normDest {
		return fmt.Errorf("source and destination are the same directory: %s", destDir)
	}

	rel, err := filepath.Rel(normSrc, normDest)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("destination %s cannot be inside source directory %s", destDir, srcDir)
	}

	return nil
}

func canonicalPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}

	parent := filepath.Dir(p)
	if parent != p {
		if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
			return filepath.Clean(filepath.Join(resolvedParent, filepath.Base(p)))
		}
	}

	return filepath.Clean(p)
}

func copySkillDir(srcDir, dstDir string) error {
	srcRoot, err := os.OpenRoot(srcDir)
	if err != nil {
		return fmt.Errorf("open source skill directory: %w", err)
	}
	defer func() { _ = srcRoot.Close() }()

	dstRoot, err := os.OpenRoot(dstDir)
	if err != nil {
		return fmt.Errorf("open staging skill directory: %w", err)
	}
	defer func() { _ = dstRoot.Close() }()

	return filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}

		// Skip symlinks for safety (consistent with DirSource).
		if d.Type()&fs.ModeSymlink != 0 {
			if d.IsDir() {
				return fs.SkipDir
			}

			return nil
		}

		if d.IsDir() {
			if d.Name() == ".git" {
				return fs.SkipDir
			}

			if err := dstRoot.Mkdir(rel, 0o750); err != nil && !errors.Is(err, os.ErrExist) {
				return fmt.Errorf("create directory %s: %w", rel, err)
			}

			return nil
		}

		if !d.Type().IsRegular() {
			return nil
		}

		return copyRootFile(srcRoot, dstRoot, rel, d)
	})
}

func copyRootFile(srcRoot, dstRoot *os.Root, rel string, d fs.DirEntry) error {
	srcFile, err := srcRoot.Open(rel)
	if err != nil {
		return fmt.Errorf("open source file %s: %w", rel, err)
	}
	defer func() { _ = srcFile.Close() }()

	mode := os.FileMode(0o600)
	if info, statErr := d.Info(); statErr == nil && info.Mode()&0o111 != 0 {
		mode = 0o700
	}

	dstFile, err := dstRoot.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return fmt.Errorf("create destination file %s: %w", rel, err)
	}

	if _, err := io.Copy(dstFile, srcFile); err != nil {
		_ = dstFile.Close()

		return fmt.Errorf("copy file %s: %w", rel, err)
	}

	if err := dstFile.Close(); err != nil {
		return fmt.Errorf("close destination file %s: %w", rel, err)
	}

	return nil
}

func swapDirectory(stageDir, destDir string, overwrite bool) error {
	if !overwrite {
		if err := os.Rename(stageDir, destDir); err != nil {
			return fmt.Errorf("install skill to %s: %w", destDir, err)
		}

		return nil
	}

	backupDir, err := os.MkdirTemp(filepath.Dir(destDir), ".backup-*")
	if err != nil {
		return fmt.Errorf("prepare backup directory: %w", err)
	}
	if err := os.Remove(backupDir); err != nil {
		return fmt.Errorf("prepare backup path: %w", err)
	}

	if err := os.Rename(destDir, backupDir); err != nil {
		return fmt.Errorf("backup existing skill at %s: %w", destDir, err)
	}

	if err := os.Rename(stageDir, destDir); err != nil {
		_ = os.Rename(backupDir, destDir)

		return fmt.Errorf("install skill to %s: %w", destDir, err)
	}

	_ = os.RemoveAll(backupDir)

	return nil
}

package skills

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/Shonei/agents/pkg/utils"
)

const (
	ScopeLocal  = "local"
	ScopeGlobal = "global"
	SkillFile   = "SKILL.md"
)

// Frontmatter represents the YAML metadata header of a SKILL.md file.
type Frontmatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

// Skill represents a discovered or installed AI skill package.
type Skill struct {
	Name        string `json:"name" yaml:"name"`
	Scope       string `json:"scope" yaml:"scope"`
	Path        string `json:"path" yaml:"path"`
	Dir         string `json:"dir" yaml:"dir"`
	Description string `json:"description" yaml:"description"`
}

// DefaultGlobalDir returns the default global skills directory (~/agents/skills).
func DefaultGlobalDir() string {
	homeDir, err := os.UserHomeDir()
	if err != nil || homeDir == "" {
		return ""
	}

	return filepath.Join(homeDir, "agents", "skills")
}

// ExpandPath expands a leading "~/" to the current user's home directory.
func ExpandPath(path string) string {
	if strings.HasPrefix(path, "~/") {
		if homeDir, err := os.UserHomeDir(); err == nil && homeDir != "" {
			return filepath.Join(homeDir, path[2:])
		}
	}

	return path
}

// ParseSkillFile reads a SKILL.md file and parses and validates its YAML frontmatter.
func ParseSkillFile(skillFilePath string) (Skill, error) {
	absPath, err := filepath.Abs(skillFilePath)
	if err != nil {
		return Skill{}, fmt.Errorf("failed to resolve path %s: %w", skillFilePath, err)
	}

	data, err := os.ReadFile(absPath) // #nosec G304 - reading skill definition file from caller-provided path
	if err != nil {
		return Skill{}, fmt.Errorf("failed to read %s: %w", skillFilePath, err)
	}

	fmRaw, err := extractFrontmatter(string(data))
	if err != nil {
		return Skill{}, fmt.Errorf("invalid frontmatter in %s: %w", skillFilePath, err)
	}

	var fm Frontmatter
	if err := yaml.Unmarshal([]byte(fmRaw), &fm); err != nil {
		return Skill{}, fmt.Errorf("failed to parse YAML frontmatter in %s: %w", skillFilePath, err)
	}

	fm.Name = strings.TrimSpace(fm.Name)
	fm.Description = strings.TrimSpace(fm.Description)

	if err := validateSkillName(fm.Name); err != nil {
		return Skill{}, fmt.Errorf("invalid skill in %s: %w", skillFilePath, err)
	}

	if fm.Description == "" {
		return Skill{}, fmt.Errorf("invalid skill in %s: frontmatter 'description' is required", skillFilePath)
	}

	return Skill{
		Name:        fm.Name,
		Description: fm.Description,
		Path:        absPath,
		Dir:         filepath.Dir(absPath),
	}, nil
}

func extractFrontmatter(content string) (string, error) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return "", errors.New("file must begin with YAML frontmatter delimiter '---'")
	}

	rest := normalized[len("---\n"):]
	lines := strings.Split(rest, "\n")

	var fmLines []string
	foundClosing := false

	for _, line := range lines {
		if strings.TrimSpace(line) == "---" {
			foundClosing = true

			break
		}

		fmLines = append(fmLines, line)
	}

	if !foundClosing {
		return "", errors.New("missing closing YAML frontmatter delimiter '---'")
	}

	return strings.Join(fmLines, "\n"), nil
}

func validateSkillName(name string) error {
	if name == "" {
		return errors.New("frontmatter 'name' is required")
	}

	if name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("skill name %q must not contain path separators or relative segments", name)
	}

	return nil
}

// Discover scans local (.skills, skills) and global (~/agents/skills) directories
// and returns deduplicated skills in deterministic alphabetical order.
// Precedence on duplicate skill names: <cwd>/.skills > <cwd>/skills > globalDir.
func Discover(cwd, globalDir string) ([]Skill, error) {
	type source struct {
		dir   string
		scope string
	}

	var sources []source
	if cwd != "" {
		sources = append(sources,
			source{dir: filepath.Join(cwd, ".skills"), scope: ScopeLocal},
			source{dir: filepath.Join(cwd, "skills"), scope: ScopeLocal},
		)
	}

	if globalDir != "" {
		sources = append(sources, source{dir: ExpandPath(globalDir), scope: ScopeGlobal})
	}

	seen := make(map[string]bool)
	var discovered []Skill

	for _, src := range sources {
		entries, err := os.ReadDir(src.dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}

			return nil, fmt.Errorf("failed to read skills directory %s: %w", src.dir, err)
		}

		for _, entry := range entries {
			if !entry.IsDir() || entry.Type()&fs.ModeSymlink != 0 {
				continue
			}

			if utils.ShouldSkipDir(entry.Name()) {
				continue
			}

			skillFile := filepath.Join(src.dir, entry.Name(), SkillFile)
			if st, statErr := os.Stat(skillFile); statErr == nil && !st.IsDir() {
				if skill, parseErr := ParseSkillFile(skillFile); parseErr == nil && !seen[skill.Name] {
					seen[skill.Name] = true
					skill.Scope = src.scope
					discovered = append(discovered, skill)
				}
			}
		}
	}

	sort.Slice(discovered, func(i, j int) bool {
		return discovered[i].Name < discovered[j].Name
	})

	return discovered, nil
}

// Install validates a skill directory at srcDir and copies it into globalDir/<skill.Name>.
// If force is false and the destination already exists, Install returns an error.
func Install(srcDir, globalDir string, force bool) (*Skill, error) {
	if strings.TrimSpace(srcDir) == "" {
		return nil, errors.New("source path is required")
	}

	if strings.TrimSpace(globalDir) == "" {
		return nil, errors.New("global skills directory is not configured")
	}

	srcAbs, err := filepath.Abs(ExpandPath(srcDir))
	if err != nil {
		return nil, fmt.Errorf("failed to resolve source path: %w", err)
	}

	info, err := os.Stat(srcAbs)
	if err != nil {
		return nil, fmt.Errorf("failed to stat source path %s: %w", srcDir, err)
	}

	if !info.IsDir() {
		return nil, fmt.Errorf("source path %s is not a directory", srcDir)
	}

	skill, err := ParseSkillFile(filepath.Join(srcAbs, SkillFile))
	if err != nil {
		return nil, err
	}

	globalAbs, err := filepath.Abs(ExpandPath(globalDir))
	if err != nil {
		return nil, fmt.Errorf("failed to resolve global skills directory: %w", err)
	}

	destDir := filepath.Join(globalAbs, skill.Name)
	if srcAbs == destDir {
		return nil, fmt.Errorf("source directory %s is already the installed destination", srcAbs)
	}

	if _, statErr := os.Stat(destDir); statErr == nil {
		if !force {
			return nil, fmt.Errorf("skill %q is already installed at %s (use --force to overwrite)", skill.Name, destDir)
		}

		if removeErr := os.RemoveAll(destDir); removeErr != nil {
			return nil, fmt.Errorf("failed to remove existing skill at %s: %w", destDir, removeErr)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("failed to check destination %s: %w", destDir, statErr)
	}

	if err := copySkillDir(srcAbs, destDir); err != nil {
		return nil, err
	}

	installed := Skill{
		Name:        skill.Name,
		Description: skill.Description,
		Path:        filepath.Join(destDir, SkillFile),
		Dir:         destDir,
		Scope:       ScopeGlobal,
	}

	return &installed, nil
}

func copySkillDir(srcDir, destDir string) error {
	srcRoot, err := os.OpenRoot(srcDir)
	if err != nil {
		return fmt.Errorf("failed to open source directory %s: %w", srcDir, err)
	}
	defer srcRoot.Close()

	if err := os.MkdirAll(destDir, 0o750); err != nil {
		return fmt.Errorf("failed to create destination directory %s: %w", destDir, err)
	}

	destRoot, err := os.OpenRoot(destDir)
	if err != nil {
		return fmt.Errorf("failed to open destination directory %s: %w", destDir, err)
	}
	defer destRoot.Close()

	return filepath.WalkDir(srcDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if path == srcDir {
			return nil
		}

		if entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}

		if entry.IsDir() && entry.Name() == ".git" {
			return filepath.SkipDir
		}

		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}

		if entry.IsDir() {
			return destRoot.MkdirAll(rel, 0o750)
		}

		data, err := srcRoot.ReadFile(rel)
		if err != nil {
			return fmt.Errorf("failed to read %s: %w", path, err)
		}

		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("failed to stat %s: %w", path, err)
		}

		mode := (info.Mode().Perm() & 0o755) | 0o600

		if err := destRoot.WriteFile(rel, data, mode); err != nil {
			return fmt.Errorf("failed to write %s: %w", rel, err)
		}

		return nil
	})
}

// FormatCatalog formats a slice of discovered skills into a <skills> prompt block.
// Returns an empty string when no skills are available.
func FormatCatalog(skills []Skill) string {
	if len(skills) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("<skills>\n")
	b.WriteString("You can use specialized 'skills' to help you with complex tasks. Each skill has a name, a path to its SKILL.md file, and a description listed below.\n\n")
	b.WriteString("If a skill seems relevant to your current task, you MUST read its SKILL.md instructions using `view_file` at the exact path provided below before proceeding. You may skip this step only if you are delegating the skill-related task to a sub-agent that will read and follow the instructions itself.\n\n")
	b.WriteString("Available skills:\n")

	for _, s := range skills {
		fmt.Fprintf(&b, "- %s (%s): %s\n", s.Name, s.Path, s.Description)
	}

	b.WriteString("</skills>")

	return b.String()
}

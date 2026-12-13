package skill

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// DirSource discovers skills from a filesystem directory containing
// `<skill-dir>/SKILL.md` entries.
type DirSource struct {
	Dir   string
	Scope string
}

// Load scans Dir and parses all valid skill subdirectories.
// Missing directories are treated as empty rather than an error.
func (d DirSource) Load() ([]*Skill, error) {
	if strings.TrimSpace(d.Dir) == "" {
		return nil, nil
	}

	dir := expandHome(d.Dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}

		return nil, fmt.Errorf("read skills dir %s: %w", dir, err)
	}

	scope := d.Scope
	if scope == "" {
		scope = ScopeLocal
	}

	var skills []*Skill
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&fs.ModeSymlink != 0 {
			continue
		}
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}

		skillDir := filepath.Join(dir, entry.Name())
		root, err := os.OpenRoot(skillDir)
		if err != nil {
			continue
		}

		raw, readErr := root.ReadFile(SkillFileName)
		_ = root.Close()
		if readErr != nil {
			continue
		}

		s, parseErr := Parse(raw, scope)
		if parseErr != nil {
			continue
		}

		capturedDir := skillDir
		if absDir, absErr := filepath.Abs(capturedDir); absErr == nil {
			capturedDir = absDir
		}
		s.Dir = capturedDir
		s.Files = listFSFiles(os.DirFS(capturedDir), ".")
		s.readFile = func(relPath string) ([]byte, error) {
			r, openErr := os.OpenRoot(capturedDir)
			if openErr != nil {
				return nil, openErr
			}
			defer func() { _ = r.Close() }()

			return r.ReadFile(filepath.FromSlash(relPath))
		}

		skills = append(skills, s)
	}

	return skills, nil
}

// FSSource discovers skills from any Go fs.FS (e.g. embed.FS).
type FSSource struct {
	FS    fs.FS
	Root  string
	Scope string
}

// Load walks top-level subdirectories under Root inside FS.
func (f FSSource) Load() ([]*Skill, error) {
	if f.FS == nil {
		return nil, nil
	}

	root := f.Root
	if root == "" {
		root = "."
	}

	entries, err := fs.ReadDir(f.FS, root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}

		return nil, fmt.Errorf("read skills fs %s: %w", root, err)
	}

	scope := f.Scope
	if scope == "" {
		scope = ScopeEmbedded
	}

	var skills []*Skill
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		skillDir := entry.Name()
		if root != "." {
			skillDir = path.Join(root, entry.Name())
		}

		raw, readErr := fs.ReadFile(f.FS, path.Join(skillDir, SkillFileName))
		if readErr != nil {
			continue
		}

		s, parseErr := Parse(raw, scope)
		if parseErr != nil {
			continue
		}

		capturedDir := skillDir
		s.Files = listFSFiles(f.FS, capturedDir)
		s.readFile = func(relPath string) ([]byte, error) {
			return fs.ReadFile(f.FS, path.Join(capturedDir, relPath))
		}

		skills = append(skills, s)
	}

	return skills, nil
}

// MemorySkill defines an in-memory skill with optional bundled files.
type MemorySkill struct {
	Skill *Skill
	Files map[string][]byte
}

// MemorySource provides programmatic skills without touching disk.
type MemorySource struct {
	Skills []MemorySkill
}

// Load returns the configured in-memory skills.
func (m MemorySource) Load() ([]*Skill, error) {
	out := make([]*Skill, 0, len(m.Skills))
	for _, ms := range m.Skills {
		if ms.Skill == nil {
			continue
		}

		cp := *ms.Skill
		if cp.Scope == "" {
			cp.Scope = ScopeMemory
		}

		filesCopy := make(map[string][]byte, len(ms.Files))
		fileNames := make([]string, 0, len(ms.Files))
		for k, v := range ms.Files {
			cleaned, err := sanitizeRelPath(k)
			if err != nil {
				continue
			}
			filesCopy[cleaned] = append([]byte(nil), v...)
			fileNames = append(fileNames, cleaned)
		}
		sort.Strings(fileNames)
		cp.Files = fileNames
		cp.readFile = func(relPath string) ([]byte, error) {
			data, ok := filesCopy[relPath]
			if !ok {
				return nil, fmt.Errorf("file %q not found in skill %q", relPath, cp.Name)
			}

			return data, nil
		}

		out = append(out, &cp)
	}

	return out, nil
}

// DefaultSources returns the standard local + global directory sources in
// precedence order: <cwd>/.skills > <cwd>/skills > ~/agents/skills.
func DefaultSources(cwd, globalDir string) []Source {
	var sources []Source
	if cwd != "" {
		sources = append(sources,
			DirSource{Dir: filepath.Join(cwd, ".skills"), Scope: ScopeLocal},
			DirSource{Dir: filepath.Join(cwd, "skills"), Scope: ScopeLocal},
		)
	}

	if globalDir == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			globalDir = filepath.Join(home, "agents", "skills")
		}
	}

	if globalDir != "" {
		sources = append(sources, DirSource{Dir: globalDir, Scope: ScopeGlobal})
	}

	return sources
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, p[2:])
		}
	}

	return p
}

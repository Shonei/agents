package skill

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// SkillFileName is the canonical filename for a skill definition.
	SkillFileName = "SKILL.md"

	ScopeLocal    = "local"
	ScopeGlobal   = "global"
	ScopeEmbedded = "embedded"
	ScopeMemory   = "memory"
)

// Frontmatter represents the YAML metadata header of a SKILL.md file.
type Frontmatter struct {
	Name         string   `yaml:"name"`
	Description  string   `yaml:"description"`
	Version      string   `yaml:"version,omitempty"`
	Tags         []string `yaml:"tags,omitempty"`
	AlwaysOn     bool     `yaml:"always_on,omitempty"`
	AllowedTools []string `yaml:"allowed_tools,omitempty"`
}

// Skill represents a parsed, ready-to-load skill package.
type Skill struct {
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	Version      string   `json:"version,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	AlwaysOn     bool     `json:"always_on,omitempty"`
	AllowedTools []string `json:"allowed_tools,omitempty"`
	Scope        string   `json:"scope"`
	// Dir is the absolute filesystem directory containing this skill (empty for non-disk sources).
	Dir  string `json:"dir,omitempty"`
	Body string `json:"-"`

	// Files lists relative paths of bundled resources (excluding SKILL.md).
	Files []string `json:"files,omitempty"`

	// readFile resolves a relative path inside this skill package.
	readFile func(relPath string) ([]byte, error)
}

// ReadFile reads a bundled resource file from inside the skill package.
// Path traversal outside the skill directory is rejected.
func (s *Skill) ReadFile(relPath string) ([]byte, error) {
	cleaned, err := sanitizeRelPath(relPath)
	if err != nil {
		return nil, err
	}

	if s.readFile == nil {
		return nil, fmt.Errorf("skill %q does not support bundled file reads", s.Name)
	}

	return s.readFile(cleaned)
}

// Parse parses raw SKILL.md markdown content (YAML frontmatter + markdown body).
func Parse(raw []byte, scope string) (*Skill, error) {
	fmRaw, body, err := splitFrontmatter(string(raw))
	if err != nil {
		return nil, err
	}

	var fm Frontmatter
	if err := yaml.Unmarshal([]byte(fmRaw), &fm); err != nil {
		return nil, fmt.Errorf("parse skill frontmatter yaml: %w", err)
	}

	fm.Name = strings.TrimSpace(fm.Name)
	fm.Description = strings.TrimSpace(fm.Description)

	if err := validateName(fm.Name); err != nil {
		return nil, err
	}

	if fm.Description == "" {
		return nil, errors.New("skill frontmatter 'description' is required")
	}

	return &Skill{
		Name:         fm.Name,
		Description:  fm.Description,
		Version:      strings.TrimSpace(fm.Version),
		Tags:         fm.Tags,
		AlwaysOn:     fm.AlwaysOn,
		AllowedTools: fm.AllowedTools,
		Scope:        scope,
		Body:         strings.TrimSpace(body),
	}, nil
}

func splitFrontmatter(content string) (string, string, error) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return "", "", errors.New("SKILL.md must begin with YAML frontmatter delimiter '---'")
	}

	rest := normalized[len("---\n"):]
	lines := strings.Split(rest, "\n")

	for i, line := range lines {
		if strings.TrimSpace(line) == "---" {
			fm := strings.Join(lines[:i], "\n")
			body := strings.Join(lines[i+1:], "\n")

			return fm, body, nil
		}
	}

	return "", "", errors.New("SKILL.md is missing closing frontmatter delimiter '---'")
}

func validateName(name string) error {
	if name == "" {
		return errors.New("skill frontmatter 'name' is required")
	}

	if name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("skill name %q must not contain path separators", name)
	}

	return nil
}

func sanitizeRelPath(rel string) (string, error) {
	if strings.TrimSpace(rel) == "" {
		return "", errors.New("file path is required")
	}

	normalized := strings.ReplaceAll(rel, "\\", "/")
	if strings.HasPrefix(normalized, "/") {
		return "", fmt.Errorf("path %q must be relative", rel)
	}

	cleaned := path.Clean(normalized)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("path %q escapes skill directory", rel)
	}

	return cleaned, nil
}

// Source discovers skills from a backing store (local dir, global dir, fs.FS, memory).
type Source interface {
	Load() ([]*Skill, error)
}

// Registry aggregates skills from ordered Sources (earlier sources take precedence).
type Registry struct {
	skills map[string]*Skill
	order  []string
}

// NewRegistry loads skills from the provided sources in precedence order.
func NewRegistry(sources ...Source) (*Registry, error) {
	reg := &Registry{
		skills: make(map[string]*Skill),
	}

	for _, src := range sources {
		if src == nil {
			continue
		}

		loaded, err := src.Load()
		if err != nil {
			return nil, err
		}

		for _, s := range loaded {
			if s == nil {
				continue
			}
			if _, exists := reg.skills[s.Name]; !exists {
				reg.skills[s.Name] = s
			}
		}
	}

	reg.rebuildOrder()

	return reg, nil
}

// Add registers or overrides a skill directly in the registry.
func (r *Registry) Add(s *Skill) {
	if s == nil || s.Name == "" {
		return
	}

	r.skills[s.Name] = s
	r.rebuildOrder()
}

// Get returns a skill by name.
func (r *Registry) Get(name string) (*Skill, bool) {
	s, ok := r.skills[name]

	return s, ok
}

// List returns all registered skills sorted deterministically by name.
func (r *Registry) List() []*Skill {
	out := make([]*Skill, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.skills[name])
	}

	return out
}

// Scope returns a new Registry containing only the specified skill names
// (plus any AlwaysOn skills if includeAlwaysOn is true).
func (r *Registry) Scope(includeAlwaysOn bool, names ...string) *Registry {
	allowed := make(map[string]bool, len(names))
	for _, n := range names {
		allowed[n] = true
	}

	scoped := &Registry{skills: make(map[string]*Skill)}
	for _, s := range r.List() {
		if allowed[s.Name] || (includeAlwaysOn && s.AlwaysOn) {
			scoped.skills[s.Name] = s
		}
	}
	scoped.rebuildOrder()

	return scoped
}

// FormatPromptSection renders the progressive-disclosure <skills> catalog plus
// any AlwaysOn skill bodies for injection into a system prompt.
func (r *Registry) FormatPromptSection() string {
	all := r.List()
	if len(all) == 0 {
		return ""
	}

	var alwaysOn []*Skill
	var onDemand []*Skill
	for _, s := range all {
		if s.AlwaysOn {
			alwaysOn = append(alwaysOn, s)
		} else {
			onDemand = append(onDemand, s)
		}
	}

	var b strings.Builder

	if len(alwaysOn) > 0 {
		b.WriteString("<always_on_skills>\n")
		for _, s := range alwaysOn {
			fmt.Fprintf(&b, "## Skill: %s\n%s\n\n", s.Name, s.Body)
		}
		b.WriteString("</always_on_skills>")
	}

	if len(onDemand) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("<skills>\n")
		b.WriteString("Specialized skills are available on demand. If a skill matches your current task, call `load_skill` with its exact name before proceeding.\n\n")
		b.WriteString("Available skills:\n")
		for _, s := range onDemand {
			tagSuffix := ""
			if len(s.Tags) > 0 {
				tagSuffix = fmt.Sprintf(" [tags: %s]", strings.Join(s.Tags, ", "))
			}
			fmt.Fprintf(&b, "- %s: %s%s\n", s.Name, s.Description, tagSuffix)
		}
		b.WriteString("</skills>")
	}

	return b.String()
}

func (r *Registry) rebuildOrder() {
	r.order = make([]string, 0, len(r.skills))
	for name := range r.skills {
		r.order = append(r.order, name)
	}
	sort.Strings(r.order)
}

func listFSFiles(fsys fs.FS, root string) []string {
	var files []string
	_ = fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return fs.SkipDir
			}

			return nil
		}

		rel := p
		if root != "." {
			rel = strings.TrimPrefix(p, root+"/")
		}
		if rel == SkillFileName {
			return nil
		}
		files = append(files, rel)

		return nil
	})
	sort.Strings(files)

	return files
}

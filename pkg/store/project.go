package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const projectFileName = "project.json"

// ProjectMeta describes a working directory that has stored sessions.
type ProjectMeta struct {
	Slug      string    `json:"slug"`
	WorkDir   string    `json:"work_dir"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ProjectSlug returns a collision-free, human-readable directory name for workDir:
// `<sanitized-basename>-<8-char-sha256>`.
func ProjectSlug(workDir string) string {
	abs, err := filepath.Abs(workDir)
	if err != nil {
		abs = filepath.Clean(workDir)
	}
	if realPath, err := filepath.EvalSymlinks(abs); err == nil {
		abs = realPath
	}

	base := filepath.Base(abs)
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "root"
	}

	var clean strings.Builder
	for _, r := range strings.ToLower(base) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			clean.WriteRune(r)
		} else {
			clean.WriteByte('-')
		}
	}
	slugBase := strings.Trim(clean.String(), "-")
	if slugBase == "" {
		slugBase = "project"
	}
	if len(slugBase) > 32 {
		slugBase = slugBase[:32]
	}

	sum := sha256.Sum256([]byte(abs))
	shortHash := hex.EncodeToString(sum[:4])

	return fmt.Sprintf("%s-%s", slugBase, shortHash)
}

// OpenForWorkDir opens a FileStore scoped to workDir under
// `<baseDir>/projects/<slug>/sessions`. If baseDir is empty, DefaultBaseDir() is used.
func OpenForWorkDir(baseDir, workDir string) (*FileStore, ProjectMeta, error) {
	if strings.TrimSpace(baseDir) == "" {
		baseDir = DefaultBaseDir()
	}
	if baseDir == "" {
		return nil, ProjectMeta{}, errors.New("base data directory is required")
	}

	absWorkDir, err := filepath.Abs(workDir)
	if err != nil {
		return nil, ProjectMeta{}, fmt.Errorf("resolve work dir: %w", err)
	}
	if realDir, err := filepath.EvalSymlinks(absWorkDir); err == nil {
		absWorkDir = realDir
	}

	slug := ProjectSlug(absWorkDir)
	projectDir := filepath.Join(expandHome(baseDir), "projects", slug)
	sessionsDir := filepath.Join(projectDir, "sessions")

	if err := os.MkdirAll(sessionsDir, 0o750); err != nil {
		return nil, ProjectMeta{}, fmt.Errorf("create project sessions dir: %w", err)
	}

	pmeta := ProjectMeta{
		Slug:      slug,
		WorkDir:   absWorkDir,
		UpdatedAt: time.Now().UTC(),
	}
	if err := writeJSONAtomic(filepath.Join(projectDir, projectFileName), pmeta); err != nil {
		return nil, ProjectMeta{}, fmt.Errorf("write %s: %w", projectFileName, err)
	}

	fs, err := NewFileStore(sessionsDir)
	if err != nil {
		return nil, ProjectMeta{}, err
	}

	return fs, pmeta, nil
}

// ListAllProjects lists every project directory under `<baseDir>/projects/`.
func ListAllProjects(baseDir string) ([]ProjectMeta, error) {
	if strings.TrimSpace(baseDir) == "" {
		baseDir = DefaultBaseDir()
	}
	projectsDir := filepath.Join(expandHome(baseDir), "projects")

	entries, err := os.ReadDir(projectsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}

		return nil, fmt.Errorf("read projects dir: %w", err)
	}

	out := make([]ProjectMeta, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		metaPath := filepath.Join(projectsDir, entry.Name(), projectFileName)
		data, readErr := os.ReadFile(metaPath) // #nosec G304 - single directory entry under projectsDir
		if readErr != nil {
			continue
		}
		var pm ProjectMeta
		if json.Unmarshal(data, &pm) != nil {
			continue
		}
		if pm.Slug == "" {
			pm.Slug = entry.Name()
		}
		out = append(out, pm)
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}

		return out[i].Slug < out[j].Slug
	})

	return out, nil
}

// OpenProjectBySlug opens an existing project's FileStore by its slug.
func OpenProjectBySlug(baseDir, slug string) (*FileStore, error) {
	if err := validateSessionID(slug); err != nil {
		return nil, fmt.Errorf("invalid project slug: %w", err)
	}
	if strings.TrimSpace(baseDir) == "" {
		baseDir = DefaultBaseDir()
	}

	return NewFileStore(filepath.Join(expandHome(baseDir), "projects", slug, "sessions"))
}

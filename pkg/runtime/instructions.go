package runtime

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const instructionsFileName = "AGENTS.md"

// InstructionFile represents a discovered project instruction file (e.g. AGENTS.md).
type InstructionFile struct {
	Path    string
	RelPath string
	Content string
}

// LoadProjectInstructions discovers AGENTS.md files (case-insensitive) for workDir.
// If workDir is inside a git repository, directories are walked from the git
// repository root down to workDir (root-most first, most-specific last).
// Otherwise, only workDir itself is checked.
func LoadProjectInstructions(workDir string) ([]InstructionFile, error) {
	if strings.TrimSpace(workDir) == "" {
		return nil, nil
	}

	absWorkDir, err := filepath.Abs(workDir)
	if err != nil {
		return nil, fmt.Errorf("resolve workdir %q: %w", workDir, err)
	}

	info, err := os.Stat(absWorkDir)
	if err != nil || !info.IsDir() {
		return nil, nil
	}

	gitRoot := findGitRoot(absWorkDir)
	dirs := instructionSearchDirs(absWorkDir, gitRoot)

	var files []InstructionFile
	for _, dir := range dirs {
		name, ok := findInstructionsFile(dir)
		if !ok {
			continue
		}

		root, openErr := os.OpenRoot(dir)
		if openErr != nil {
			continue
		}

		raw, readErr := root.ReadFile(name)
		_ = root.Close()
		if readErr != nil {
			continue
		}

		content := strings.TrimSpace(string(raw))
		if content == "" {
			continue
		}

		fullPath := filepath.Join(dir, name)
		relPath := name
		if gitRoot != "" {
			if rel, relErr := filepath.Rel(gitRoot, fullPath); relErr == nil {
				relPath = filepath.ToSlash(rel)
			}
		}

		files = append(files, InstructionFile{
			Path:    fullPath,
			RelPath: relPath,
			Content: content,
		})
	}

	return files, nil
}

// FormatInstructions renders discovered project instruction files into a
// <project_instructions> block suitable for system prompt injection.
func FormatInstructions(files []InstructionFile) string {
	if len(files) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("<project_instructions>\n")
	for i, f := range files {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "## Instructions from %s\n%s", f.RelPath, f.Content)
	}
	b.WriteString("\n</project_instructions>")

	return b.String()
}

func findGitRoot(startDir string) string {
	dir := filepath.Clean(startDir)
	for {
		gitPath := filepath.Join(dir, ".git")
		if _, err := os.Stat(gitPath); err == nil {
			return dir
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func instructionSearchDirs(absWorkDir, gitRoot string) []string {
	if gitRoot == "" {
		return []string{absWorkDir}
	}

	var chain []string
	dir := filepath.Clean(absWorkDir)
	cleanRoot := filepath.Clean(gitRoot)
	for {
		chain = append(chain, dir)
		if dir == cleanRoot {
			break
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}

	// Reverse so gitRoot is first and absWorkDir is last.
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}

	return chain
}

func findInstructionsFile(dir string) (string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}

	var fallback string
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&fs.ModeSymlink != 0 {
			continue
		}

		name := entry.Name()
		if name == instructionsFileName {
			return name, true
		}
		if fallback == "" && strings.EqualFold(name, instructionsFileName) {
			fallback = name
		}
	}

	if fallback != "" {
		return fallback, true
	}

	return "", false
}

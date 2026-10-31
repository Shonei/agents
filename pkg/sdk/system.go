package sdk

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"text/template"
	"time"
	"unicode"

	"github.com/Shonei/agents/pkg/skills"
	"github.com/Shonei/agents/pkg/utils"
)

// SystemPromptBuilder is a type passed to a go template that includes helper functions for building system prompts
// it includes tools like time and cwd
type SystemPromptBuilder struct{}

func (s *SystemPromptBuilder) Cwd() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}

	return cwd
}

func (s *SystemPromptBuilder) Now() string {
	return time.Now().Format(time.RFC3339)
}

func (s *SystemPromptBuilder) OSInfo() string {
	info := fmt.Sprintf("OS: %s, Architecture: %s", runtime.GOOS, runtime.GOARCH)

	return info
}

func (s *SystemPromptBuilder) Shell() string {
	return os.Getenv("SHELL")
}

func (s *SystemPromptBuilder) DirList(depth int) string {
	dirs, err := listDir(".", depth)
	if err != nil {
		return ""
	}

	sb := strings.Builder{}
	sb.WriteString("<currentDir>" + s.Cwd() + "</currentDir>\n")
	sb.WriteString("<dirList>\n")
	for _, dir := range dirs {
		fmt.Fprintf(&sb, "- %s\n", dir)
	}
	sb.WriteString("</dirList>")

	return sb.String()
}

func (s *SystemPromptBuilder) RepoContext() string {
	files := []string{
		"AGENTS.md",
		".cursorrules",
		"CURSOR.md",
		"COPILOT.md",
		".github/copilot-instructions.md",
	}

	for _, file := range files {
		content, err := os.ReadFile(file)
		if err == nil {
			return fmt.Sprintf("<repository_instructions source=\"%s\">\n%s\n</repository_instructions>", file, string(content))
		}
	}

	return ""
}

func (s *SystemPromptBuilder) Skills() string {
	discovered, err := skills.Discover(s.Cwd(), skills.DefaultGlobalDir())
	if err != nil {
		return ""
	}

	return skills.FormatCatalog(discovered)
}

// GetAvailableFunctions returns an array of methods attached to this struct
// This is only used for the human documentation when building prompts
// and using reflections is fun :shrug:
func (s *SystemPromptBuilder) GetAvailableFunctions() []string {
	t := reflect.TypeOf(s)
	methods := t.NumMethod()

	availableMethods := []string{}

	for i := 0; i < methods; i++ {
		method := t.Method(i)
		if method.Name == "GetAvailableFunctions" {
			continue // skip method used for docs
		}

		funcSignature := strings.Builder{}
		funcSignature.WriteString(method.Name)
		funcSignature.WriteString("(")

		funcType := method.Func.Type()
		for j := 1; j < funcType.NumIn(); j++ {
			if j > 1 {
				funcSignature.WriteString(", ")
			}
			funcSignature.WriteString(funcType.In(j).String())
		}

		funcSignature.WriteString(") ")

		for j := 0; j < funcType.NumOut(); j++ {
			if j > 0 {
				funcSignature.WriteString(", ")
			}
			funcSignature.WriteString(funcType.Out(j).String())
		}

		availableMethods = append(availableMethods, funcSignature.String())
	}

	return availableMethods
}

func RenderPrompt(prompt string, tools []AITool) (string, error) {
	// Base builder
	builder := &SystemPromptBuilder{}

	// Collect template contributors
	var contributors []TemplateContributor
	for _, t := range tools {
		if tc, ok := t.(TemplateContributor); ok {
			contributors = append(contributors, tc)
		}
	}

	// Build existing names map to prevent shadowing SystemPromptBuilder methods/fields
	builderType := reflect.TypeOf(&SystemPromptBuilder{})
	existingNames := make(map[string]bool)
	for i := 0; i < builderType.NumMethod(); i++ {
		existingNames[builderType.Method(i).Name] = true
	}
	baseType := builderType.Elem()
	for i := 0; i < baseType.NumField(); i++ {
		existingNames[baseType.Field(i).Name] = true
	}

	// Register built-in helpers and contributor data as template functions.
	// We use Funcs rather than a data map because Go templates only allow
	// argument-taking calls for Funcs-registered functions or methods on the
	// data value. Storing a function in a map/struct field (e.g. .DirList) does
	// not support arguments, so {{ DirList 1 }} would fail. Any future helper
	// that accepts arguments must be added here as a function.
	data := template.FuncMap{
		"Cwd":         builder.Cwd,
		"Now":         builder.Now,
		"OSInfo":      builder.OSInfo,
		"Shell":       builder.Shell,
		"RepoContext": builder.RepoContext,
		"Skills":      builder.Skills,
		"DirList":     builder.DirList,
	}

	seenKeys := make(map[string]bool)

	for _, tc := range contributors {
		rawKey := tc.TemplateKey()
		key := Capitalize(rawKey)
		if key == "" {
			return "", fmt.Errorf("contributor template key cannot be empty")
		}

		if existingNames[key] {
			return "", fmt.Errorf("template key %q conflicts with existing SystemPromptBuilder methods or fields", key)
		}

		if seenKeys[key] {
			return "", fmt.Errorf("duplicate template key %q among registered tools", key)
		}
		seenKeys[key] = true
		data[key] = tc.TemplateData
	}

	pt, err := template.New("system_prompt").Funcs(data).Parse(prompt)
	if err != nil {
		return "", fmt.Errorf("failed to parse prompt: %w", err)
	}

	var b strings.Builder
	if err := pt.Execute(&b, builder); err != nil {
		return "", fmt.Errorf("failed to render prompt: %w", err)
	}

	return b.String(), nil
}

func Capitalize(s string) string {
	if len(s) == 0 {
		return ""
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])

	return string(r)
}

func listDir(dir string, depth int) ([]string, error) {
	if depth < 0 {
		return nil, fmt.Errorf("invalid depth: %d", depth)
	}

	if depth == 0 {
		return nil, nil
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("failed to read directory %s: %w", dir, err)
	}

	result := make([]string, 0, len(entries))
	for _, entry := range entries {
		relPath := entry.Name()
		if dir != "." {
			relPath = filepath.Join(dir, entry.Name())
		}

		if entry.IsDir() {
			if utils.ShouldSkipDir(entry.Name()) {
				continue
			}

			result = append(result, relPath+"/")

			if depth > 1 {
				subEntries, err := listDir(relPath, depth-1)
				if err != nil {
					return nil, err
				}
				result = append(result, subEntries...)
			}

			continue
		}

		result = append(result, relPath)
	}

	return result, nil
}

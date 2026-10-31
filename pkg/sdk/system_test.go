package sdk

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Shonei/agents/pkg/config"
)

func Test_SystemPromptBuilder(t *testing.T) {
	builder := SystemPromptBuilder{}

	functions := builder.GetAvailableFunctions()
	expect := []string{
		"Cwd() string",
		"DirList(int) string",
		"Now() string",
		"RepoContext() string",
	}

	for _, f := range expect {
		if !slices.Contains(functions, f) {
			t.Errorf("expected function %s not found", f)
		}
	}
}

func Test_RenderPrompt_Cwd(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get cwd: %v", err)
	}

	// Both {{ Cwd }} (function call) and {{ .Cwd }} (method call on dot) should
	// work regardless of whether TemplateContributor tools are present.
	for _, tmpl := range []string{"{{ Cwd }}", "{{ .Cwd }}"} {
		rendered, err := RenderPrompt(tmpl, nil)
		if err != nil {
			t.Fatalf("RenderPrompt(%q, nil) returned error: %v", tmpl, err)
		}

		if rendered != cwd {
			t.Errorf("expected Cwd to be %q, got %q", cwd, rendered)
		}

		contrib := &mockContributor{key: "plan", data: "active"}
		renderedWithTools, err := RenderPrompt(tmpl, []AITool{contrib})
		if err != nil {
			t.Fatalf("RenderPrompt(%q, tools) returned error: %v", tmpl, err)
		}

		if renderedWithTools != cwd {
			t.Errorf("expected Cwd to be %q with tools, got %q", cwd, renderedWithTools)
		}
	}
}

func Test_DirList(t *testing.T) {
	tempDir := t.TempDir()

	originalWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get cwd: %v", err)
	}
	defer func() { _ = os.Chdir(originalWd) }()

	if err := os.Chdir(tempDir); err != nil {
		t.Fatalf("failed to chdir: %v", err)
	}

	if err := os.WriteFile("root.txt", []byte("hi"), 0o600); err != nil {
		t.Fatalf("failed to write root.txt: %v", err)
	}
	if err := os.MkdirAll("sub/nested", 0o750); err != nil {
		t.Fatalf("failed to mkdir sub/nested: %v", err)
	}
	if err := os.WriteFile("sub/child.txt", []byte("child"), 0o600); err != nil {
		t.Fatalf("failed to write sub/child.txt: %v", err)
	}
	if err := os.MkdirAll(".git/objects", 0o750); err != nil {
		t.Fatalf("failed to mkdir .git: %v", err)
	}

	builder := SystemPromptBuilder{}
	d1 := builder.DirList(1)
	if !strings.Contains(d1, "- root.txt\n") || !strings.Contains(d1, "- sub/\n") {
		t.Errorf("DirList(1) missing expected top-level entries: %s", d1)
	}
	if strings.Contains(d1, "child.txt") {
		t.Errorf("DirList(1) should not include depth-2 entries: %s", d1)
	}
	if strings.Contains(d1, ".git") {
		t.Errorf("DirList(1) should skip .git: %s", d1)
	}

	d2 := builder.DirList(2)
	if !strings.Contains(d2, "- sub/child.txt\n") || !strings.Contains(d2, "- sub/nested/\n") {
		t.Errorf("DirList(2) missing expected depth-2 entries: %s", d2)
	}
}

func Test_RepoContext(t *testing.T) {
	// Create a temporary directory to run the test in
	tempDir, err := os.MkdirTemp("", "repocontext_test")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Change to the temp directory
	originalWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get current working directory: %v", err)
	}
	defer func() { _ = os.Chdir(originalWd) }()

	if err := os.Chdir(tempDir); err != nil {
		t.Fatalf("failed to change to temp dir: %v", err)
	}

	builder := SystemPromptBuilder{}

	// Test 1: No files exist
	if got := builder.RepoContext(); got != "" {
		t.Errorf("expected empty string when no files exist, got %q", got)
	}

	// Test 2: Create a lower priority file
	err = os.WriteFile(".cursorrules", []byte("cursor rules content"), 0o600)
	if err != nil {
		t.Fatalf("failed to write .cursorrules: %v", err)
	}

	expectedCursor := "<repository_instructions source=\".cursorrules\">\ncursor rules content\n</repository_instructions>"
	if got := builder.RepoContext(); got != expectedCursor {
		t.Errorf("expected %q, got %q", expectedCursor, got)
	}

	// Test 3: Create a higher priority file
	err = os.WriteFile("AGENTS.md", []byte("agents md content"), 0o600)
	if err != nil {
		t.Fatalf("failed to write AGENTS.md: %v", err)
	}

	expectedAgents := "<repository_instructions source=\"AGENTS.md\">\nagents md content\n</repository_instructions>"
	if got := builder.RepoContext(); got != expectedAgents {
		t.Errorf("expected %q, got %q", expectedAgents, got)
	}
}

type mockContributor struct {
	key  string
	data any
}

func (m *mockContributor) Name() string                                                       { return "mock" }
func (m *mockContributor) Description() string                                                { return "mock" }
func (m *mockContributor) Init(config map[string]string, configFactory *config.ConfigFactory) {}
func (m *mockContributor) InputSchema() map[string]interface{}                                { return nil }
func (m *mockContributor) Call(input map[string]interface{}) (interface{}, error)             { return nil, nil }
func (m *mockContributor) TemplateKey() string                                                { return m.key }
func (m *mockContributor) TemplateData() any                                                  { return m.data }

func TestRenderPrompt_ValidationAndCapitalization(t *testing.T) {
	// 1. Capitalization test (lowercase "my_var" becomes "My_var")
	contrib1 := &mockContributor{
		key:  "my_var",
		data: "capitalized_success",
	}
	rendered, err := RenderPrompt("{{ My_var }}", []AITool{contrib1})
	if err != nil {
		t.Fatalf("expected no error for capitalized key rendering, got: %v", err)
	}
	if rendered != "capitalized_success" {
		t.Errorf("expected 'capitalized_success', got %q", rendered)
	}

	// 2. Conflict with existing method test ("cwd" becomes "Cwd", conflicts with Cwd() method)
	contrib2 := &mockContributor{
		key:  "cwd",
		data: "conflict",
	}
	_, err = RenderPrompt("{{ Cwd }}", []AITool{contrib2})
	if err == nil {
		t.Error("expected error due to conflict with existing Cwd method, got nil")
	} else if !strings.Contains(err.Error(), "conflicts with existing SystemPromptBuilder") {
		t.Errorf("expected conflict error message, got: %v", err)
	}

	// 3. Duplicate key test (both lowercase and uppercase versions capitalized to "Custom")
	contrib3a := &mockContributor{
		key:  "custom",
		data: "val1",
	}
	contrib3b := &mockContributor{
		key:  "Custom",
		data: "val2",
	}
	_, err = RenderPrompt("{{ Custom }}", []AITool{contrib3a, contrib3b})
	if err == nil {
		t.Error("expected error due to duplicate template keys, got nil")
	} else if !strings.Contains(err.Error(), "duplicate template key") {
		t.Errorf("expected duplicate error message, got: %v", err)
	}
}

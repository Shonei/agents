package core

// ToolDefinition describes a local tool exposed to an LLM.
type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema"`
}

// ServerTool represents a provider-executed capability (not executed locally).
type ServerTool struct {
	Name string `json:"name"`
}

// Canonical server-side tool names.
const (
	ServerToolGoogleSearch = "google_search"
	ServerToolURLContext   = "url_context"
	ServerToolWebSearch    = "web_search"
	ServerToolWebFetch     = "web_fetch"
)

// ToolChoice controls how the model selects tools.
type ToolChoice struct {
	Type string `json:"type"` // "auto", "any", "tool", "none"
	Name string `json:"name,omitempty"`
}

// ToolResult is returned by a local Tool implementation.
type ToolResult struct {
	Content  string         `json:"content"`
	IsError  bool           `json:"is_error,omitempty"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

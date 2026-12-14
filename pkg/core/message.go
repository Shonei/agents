package core

import (
	"encoding/json"
	"strings"
)

// Role identifies the author of a conversation message.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// ContentType identifies the kind of data carried by a ContentBlock.
type ContentType string

const (
	ContentTypeText       ContentType = "text"
	ContentTypeImage      ContentType = "image"
	ContentTypeFile       ContentType = "file"
	ContentTypeToolUse    ContentType = "tool_use"
	ContentTypeToolResult ContentType = "tool_result"
	ContentTypeThinking   ContentType = "thinking"
	ContentTypeGrounding  ContentType = "grounding"
)

// Blob holds base64-encoded binary data (e.g. an image or PDF) with its MIME type.
type Blob struct {
	MimeType string `json:"mime_type"`
	Data     string `json:"data"`
}

// MediaAttachment carries a binary media payload (e.g. image, PDF, audio, video)
// returned by a tool call.
type MediaAttachment struct {
	MimeType  string `json:"mime_type"`
	Data      string `json:"data,omitempty"`
	FilePath  string `json:"file_path,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// ToolUseBlock represents a model's request to invoke a local tool.
type ToolUseBlock struct {
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	Input            json.RawMessage `json:"input"`
	ThoughtSignature string          `json:"thought_signature,omitempty"`
}

// ToolResultBlock represents the output of executing a tool call.
type ToolResultBlock struct {
	ToolUseID   string            `json:"tool_use_id"`
	Name        string            `json:"name,omitempty"`
	Content     string            `json:"content"`
	IsError     bool              `json:"is_error,omitempty"`
	Attachments []MediaAttachment `json:"attachments,omitempty"`
}

// GroundingMetadata carries provider-reported side-channel data about
// server-side tool executions (e.g. Google Search, URL Context, Web Search).
type GroundingMetadata struct {
	Tools            []string          `json:"tools,omitempty"`
	WebSearchQueries []string          `json:"web_search_queries,omitempty"`
	Sources          []GroundingSource `json:"sources,omitempty"`
	RetrievedURLs    []RetrievedURL    `json:"retrieved_urls,omitempty"`
}

// GroundingSource describes a web result referenced by a provider.
type GroundingSource struct {
	Title   string `json:"title,omitempty"`
	URI     string `json:"uri,omitempty"`
	Snippet string `json:"snippet,omitempty"`
}

// RetrievedURL describes a URL fetched by a provider server-side tool.
type RetrievedURL struct {
	URL    string `json:"url"`
	Status string `json:"status,omitempty"`
}

// ContentBlock is a single structured piece of content inside a Message.
type ContentBlock struct {
	Type       ContentType        `json:"type"`
	Text       string             `json:"text,omitempty"`
	Blob       *Blob              `json:"blob,omitempty"`
	FilePath   string             `json:"file_path,omitempty"`
	ToolUse    *ToolUseBlock      `json:"tool_use,omitempty"`
	ToolResult *ToolResultBlock   `json:"tool_result,omitempty"`
	Grounding  *GroundingMetadata `json:"grounding,omitempty"`
}

// Message represents a single turn entry in a conversation history.
type Message struct {
	Role     Role           `json:"role"`
	Blocks   []ContentBlock `json:"blocks"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// NewTextMessage creates a Message containing a single text block.
func NewTextMessage(role Role, text string) Message {
	return Message{
		Role: role,
		Blocks: []ContentBlock{
			{Type: ContentTypeText, Text: text},
		},
	}
}

// NewToolResultBlock creates a ContentBlock carrying a tool execution result.
func NewToolResultBlock(toolUseID, name, content string, isError bool) ContentBlock {
	return NewToolResultBlockWithAttachments(toolUseID, name, content, isError, nil)
}

// NewToolResultBlockWithAttachments creates a ContentBlock carrying a tool execution result
// and optional multimodal media attachments.
func NewToolResultBlockWithAttachments(
	toolUseID, name, content string,
	isError bool,
	attachments []MediaAttachment,
) ContentBlock {
	var atts []MediaAttachment
	if len(attachments) > 0 {
		atts = append([]MediaAttachment(nil), attachments...)
	}

	return ContentBlock{
		Type: ContentTypeToolResult,
		ToolResult: &ToolResultBlock{
			ToolUseID:   toolUseID,
			Name:        name,
			Content:     content,
			IsError:     isError,
			Attachments: atts,
		},
	}
}

// Text concatenates all text blocks in the message.
func (m Message) Text() string {
	var b strings.Builder
	for _, blk := range m.Blocks {
		if blk.Type == ContentTypeText {
			b.WriteString(blk.Text)
		}
	}

	return b.String()
}

// Thinking concatenates all thinking blocks in the message.
func (m Message) Thinking() string {
	var b strings.Builder
	for _, blk := range m.Blocks {
		if blk.Type == ContentTypeThinking {
			b.WriteString(blk.Text)
		}
	}

	return b.String()
}

// ToolUses returns all tool_use blocks in the message.
func (m Message) ToolUses() []ToolUseBlock {
	var uses []ToolUseBlock
	for _, blk := range m.Blocks {
		if blk.Type == ContentTypeToolUse && blk.ToolUse != nil {
			uses = append(uses, *blk.ToolUse)
		}
	}

	return uses
}

// Usage reports token consumption for a model call.
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	CachedTokens int `json:"cached_tokens,omitempty"`
}

// ModelRequest is the provider-agnostic request sent to an LLM provider.
type ModelRequest struct {
	System      string           `json:"system,omitempty"`
	Messages    []Message        `json:"messages"`
	Tools       []ToolDefinition `json:"tools,omitempty"`
	ServerTools []ServerTool     `json:"server_tools,omitempty"`
	ToolChoice  *ToolChoice      `json:"tool_choice,omitempty"`
	Model       string           `json:"model,omitempty"`
	MaxTokens   int              `json:"max_tokens,omitempty"`
	Temperature *float64         `json:"temperature,omitempty"`
}

// ModelResponse is the provider-agnostic result of an LLM call.
type ModelResponse struct {
	ID         string  `json:"id,omitempty"`
	Model      string  `json:"model,omitempty"`
	Message    Message `json:"message"`
	Usage      Usage   `json:"usage"`
	StopReason string  `json:"stop_reason,omitempty"`
}

// StreamEventType identifies the kind of chunk emitted by a streaming provider.
type StreamEventType string

const (
	StreamEventTextDelta     StreamEventType = "text_delta"
	StreamEventThinkingDelta StreamEventType = "thinking_delta"
	StreamEventComplete      StreamEventType = "complete"
	StreamEventError         StreamEventType = "error"
)

// StreamEvent is a single incremental chunk produced by Provider.Stream.
type StreamEvent struct {
	Type     StreamEventType `json:"type"`
	Delta    string          `json:"delta,omitempty"`
	Response *ModelResponse  `json:"response,omitempty"`
	Err      error           `json:"-"`
}

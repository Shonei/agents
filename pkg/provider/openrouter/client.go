package openrouter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/provider"
)

const (
	DefaultBaseURL   = "https://openrouter.ai/api/v1"
	DefaultModel     = "moonshotai/kimi-k2.5"
	DefaultMaxTokens = 8192
	EnvAPIKey        = "OPENROUTER_API_KEY" //nolint:gosec
)

// Client is a context-aware, streaming-capable OpenRouter provider.
type Client struct {
	baseURL         string
	apiKey          string
	model           string
	maxTokens       int
	temperature     *float64
	thinkingEnabled bool
	thinkingEffort  string
	cachingEnabled  bool
	httpClient      *http.Client
	maxRetries      int
}

// Option configures an OpenRouter Client.
type Option func(*Client)

// WithBaseURL overrides the OpenRouter API base URL.
func WithBaseURL(baseURL string) Option {
	return func(c *Client) {
		c.baseURL = strings.TrimRight(baseURL, "/")
	}
}

// WithAPIKey sets the OpenRouter API key.
func WithAPIKey(apiKey string) Option {
	return func(c *Client) {
		c.apiKey = apiKey
	}
}

// WithModel sets the default model.
func WithModel(model string) Option {
	return func(c *Client) {
		c.model = model
	}
}

// WithMaxTokens sets the default max output tokens.
func WithMaxTokens(maxTokens int) Option {
	return func(c *Client) {
		c.maxTokens = maxTokens
	}
}

// WithTemperature sets the sampling temperature.
func WithTemperature(temp float64) Option {
	return func(c *Client) {
		c.temperature = &temp
	}
}

// WithThinking enables reasoning at the specified effort ("low", "medium", "high").
func WithThinking(effort string) Option {
	return func(c *Client) {
		c.thinkingEnabled = true
		eff := strings.ToLower(strings.TrimSpace(effort))
		if eff == "" {
			eff = "medium"
		}
		c.thinkingEffort = eff
	}
}

// WithCaching toggles prompt-cache breakpoints.
func WithCaching(enabled bool) Option {
	return func(c *Client) {
		c.cachingEnabled = enabled
	}
}

// WithHTTPClient sets a custom *http.Client.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// New creates a new OpenRouter provider client.
func New(opts ...Option) *Client {
	c := &Client{
		baseURL:        DefaultBaseURL,
		apiKey:         os.Getenv(EnvAPIKey),
		model:          DefaultModel,
		maxTokens:      DefaultMaxTokens,
		cachingEnabled: true,
		httpClient:     &http.Client{Timeout: 5 * time.Minute},
		maxRetries:     3,
	}

	for _, opt := range opts {
		opt(c)
	}

	return c
}

var _ provider.Provider = (*Client)(nil)

// Name returns "openrouter".
func (c *Client) Name() string {
	return "openrouter"
}

// Model returns the configured default model.
func (c *Client) Model() string {
	return c.model
}

// Generate sends a non-streaming chat completion request.
func (c *Client) Generate(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	if c.apiKey == "" {
		return nil, fmt.Errorf("openrouter api key is required (set %s or use WithAPIKey)", EnvAPIKey)
	}

	wireReq := c.convertRequest(req, false)
	bodyBytes, err := json.Marshal(wireReq)
	if err != nil {
		return nil, fmt.Errorf("marshal openrouter request: %w", err)
	}

	endpoint := c.baseURL + "/chat/completions"
	respBytes, err := c.doWithRetry(ctx, endpoint, bodyBytes)
	if err != nil {
		return nil, err
	}

	var wireResp chatCompletionResponse
	if err := json.Unmarshal(respBytes, &wireResp); err != nil {
		return nil, fmt.Errorf("decode openrouter response: %w", err)
	}

	return c.convertResponse(wireResp)
}

// Stream sends a streaming chat completion request using OpenAI/OpenRouter SSE.
func (c *Client) Stream(ctx context.Context, req core.ModelRequest) (<-chan core.StreamEvent, error) {
	if c.apiKey == "" {
		return nil, fmt.Errorf("openrouter api key is required (set %s or use WithAPIKey)", EnvAPIKey)
	}

	wireReq := c.convertRequest(req, true)
	bodyBytes, err := json.Marshal(wireReq)
	if err != nil {
		return nil, fmt.Errorf("marshal openrouter request: %w", err)
	}

	endpoint := c.baseURL + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("build openrouter stream request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	httpReq.Header.Set("X-Title", "agents")

	resp, err := c.httpClient.Do(httpReq) // #nosec G704 - baseURL is explicitly configured by caller
	if err != nil {
		return nil, fmt.Errorf("openrouter stream request failed: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		_ = resp.Body.Close()

		return nil, fmt.Errorf("openrouter stream HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	ch := make(chan core.StreamEvent, 32)
	go c.consumeSSE(ctx, resp.Body, ch)

	return ch, nil
}

func (c *Client) consumeSSE(ctx context.Context, body io.ReadCloser, ch chan<- core.StreamEvent) {
	defer close(ch)
	defer func() { _ = body.Close() }()

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	type toolAccum struct {
		id   string
		name string
		args strings.Builder
	}

	var (
		respID      string
		model       = c.model
		stopReason  string
		textBuf     strings.Builder
		reasonBuf   strings.Builder
		usage       core.Usage
		annotations []annotation
		toolMap     = make(map[int]*toolAccum)
	)

	for scanner.Scan() {
		if ctx.Err() != nil {
			sendEvent(ctx, ch, core.StreamEvent{Type: core.StreamEventError, Err: ctx.Err()})

			return
		}

		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}

		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}

		var chunk streamChunk
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			sendEvent(ctx, ch, core.StreamEvent{
				Type: core.StreamEventError,
				Err:  fmt.Errorf("decode openrouter sse chunk: %w", err),
			})

			return
		}

		if chunk.ID != "" {
			respID = chunk.ID
		}
		if chunk.Model != "" {
			model = chunk.Model
		}
		if chunk.Usage != nil {
			usage = core.Usage{
				InputTokens:  chunk.Usage.PromptTokens,
				OutputTokens: chunk.Usage.CompletionTokens,
			}
		}

		if len(chunk.Choices) == 0 {
			continue
		}

		choice := chunk.Choices[0]
		if choice.FinishReason != "" {
			stopReason = choice.FinishReason
		}

		delta := choice.Delta
		if delta.Reasoning != "" {
			reasonBuf.WriteString(delta.Reasoning)
			sendEvent(ctx, ch, core.StreamEvent{
				Type:  core.StreamEventThinkingDelta,
				Delta: delta.Reasoning,
			})
		}

		if delta.Content != "" {
			textBuf.WriteString(delta.Content)
			sendEvent(ctx, ch, core.StreamEvent{
				Type:  core.StreamEventTextDelta,
				Delta: delta.Content,
			})
		}

		if len(delta.Annotations) > 0 {
			annotations = append(annotations, delta.Annotations...)
		}

		for _, tc := range delta.ToolCalls {
			acc, ok := toolMap[tc.Index]
			if !ok {
				acc = &toolAccum{}
				toolMap[tc.Index] = acc
			}
			if tc.ID != "" {
				acc.id = tc.ID
			}
			if tc.Function.Name != "" {
				acc.name += tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				acc.args.WriteString(tc.Function.Arguments)
			}
		}
	}

	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil {
			sendEvent(ctx, ch, core.StreamEvent{Type: core.StreamEventError, Err: ctx.Err()})

			return
		}
		sendEvent(ctx, ch, core.StreamEvent{Type: core.StreamEventError, Err: fmt.Errorf("read openrouter stream: %w", err)})

		return
	}

	var blocks []core.ContentBlock
	if reasonBuf.Len() > 0 {
		blocks = append(blocks, core.ContentBlock{
			Type: core.ContentTypeThinking,
			Text: reasonBuf.String(),
		})
	}
	if textBuf.Len() > 0 {
		blocks = append(blocks, core.ContentBlock{
			Type: core.ContentTypeText,
			Text: textBuf.String(),
		})
	}

	indices := make([]int, 0, len(toolMap))
	for idx := range toolMap {
		indices = append(indices, idx)
	}
	sort.Ints(indices)

	for _, idx := range indices {
		acc := toolMap[idx]
		rawArgs := strings.TrimSpace(acc.args.String())
		if rawArgs == "" {
			rawArgs = "{}"
		}
		blocks = append(blocks, core.ContentBlock{
			Type: core.ContentTypeToolUse,
			ToolUse: &core.ToolUseBlock{
				ID:    acc.id,
				Name:  acc.name,
				Input: json.RawMessage(rawArgs),
			},
		})
	}

	if grounding := convertAnnotations(annotations); grounding != nil {
		blocks = append(blocks, core.ContentBlock{
			Type:      core.ContentTypeGrounding,
			Grounding: grounding,
		})
	}

	sendEvent(ctx, ch, core.StreamEvent{
		Type: core.StreamEventComplete,
		Response: &core.ModelResponse{
			ID:         respID,
			Model:      model,
			Message:    core.Message{Role: core.RoleAssistant, Blocks: blocks},
			Usage:      usage,
			StopReason: stopReason,
		},
	})
}

func (c *Client) doWithRetry(ctx context.Context, endpoint string, body []byte) ([]byte, error) {
	var lastErr error

	for attempt := 0; attempt <= c.maxRetries; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(1<<uint(attempt-1)) * 500 * time.Millisecond
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()

				return nil, ctx.Err()
			case <-timer.C:
			}
		}

		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("build openrouter request: %w", err)
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
		httpReq.Header.Set("X-Title", "agents")

		resp, err := c.httpClient.Do(httpReq) // #nosec G704 - baseURL is explicitly configured by caller
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = err

			continue
		}

		respBytes, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		if readErr != nil {
			lastErr = readErr

			continue
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return respBytes, nil
		}

		lastErr = fmt.Errorf("openrouter HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
		if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500 {
			return nil, lastErr
		}
	}

	return nil, lastErr
}

func (c *Client) convertRequest(req core.ModelRequest, stream bool) *chatCompletionRequest {
	model := req.Model
	if model == "" {
		model = c.model
	}

	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = c.maxTokens
	}

	out := &chatCompletionRequest{
		Model:    model,
		Messages: make([]wireMessage, 0, len(req.Messages)+1),
		Stream:   stream,
	}

	if maxTokens > 0 {
		out.MaxTokens = &maxTokens
	}

	if req.Temperature != nil {
		out.Temperature = req.Temperature
	} else if c.temperature != nil {
		out.Temperature = c.temperature
	}

	if c.thinkingEnabled {
		out.Reasoning = &reasoningConfig{
			Enabled: true,
			Effort:  c.thinkingEffort,
		}
	}

	if req.System != "" {
		sys := wireMessage{Role: "system", Content: req.System}
		if c.cachingEnabled {
			sys.Content = []contentPart{{
				Type:         "text",
				Text:         req.System,
				CacheControl: &cacheControl{Type: "ephemeral"},
			}}
		}
		out.Messages = append(out.Messages, sys)
	}

	for _, msg := range req.Messages {
		role := "user"
		if msg.Role == core.RoleAssistant {
			role = "assistant"
		}
		out.Messages = append(out.Messages, convertMessageBlocks(role, msg.Blocks)...)
	}

	for _, t := range req.Tools {
		out.Tools = append(out.Tools, wireTool{
			Type: "function",
			Function: &toolFunction{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.InputSchema,
			},
		})
	}

	for _, st := range req.ServerTools {
		switch st.Name {
		case core.ServerToolWebSearch:
			out.Tools = append(out.Tools, wireTool{Type: "openrouter:web_search"})
		case core.ServerToolWebFetch:
			out.Tools = append(out.Tools, wireTool{Type: "openrouter:web_fetch"})
		}
	}

	if req.ToolChoice != nil && len(req.Tools) > 0 {
		switch req.ToolChoice.Type {
		case "auto":
			out.ToolChoice = "auto"
		case "any":
			out.ToolChoice = "required"
		case "none":
			out.ToolChoice = "none"
		case "tool":
			out.ToolChoice = map[string]any{
				"type":     "function",
				"function": map[string]string{"name": req.ToolChoice.Name},
			}
		}
	}

	return out
}

func convertMessageBlocks(role string, blocks []core.ContentBlock) []wireMessage {
	var (
		out             []wireMessage
		parts           []contentPart
		toolCalls       []wireToolCall
		toolAttachments []core.MediaAttachment
	)

	flush := func() {
		if len(parts) == 0 && len(toolCalls) == 0 {
			return
		}
		m := wireMessage{Role: role}
		if len(parts) == 1 && parts[0].Type == "text" && parts[0].CacheControl == nil {
			m.Content = parts[0].Text
		} else if len(parts) > 0 {
			m.Content = parts
		}
		if len(toolCalls) > 0 {
			m.ToolCalls = toolCalls
		}
		out = append(out, m)
		parts = nil
		toolCalls = nil
	}

	flushToolAttachments := func() {
		if len(toolAttachments) == 0 {
			return
		}
		attParts := make([]contentPart, 0, len(toolAttachments)+1)
		attParts = append(attParts, contentPart{
			Type: "text",
			Text: "Attached media returned by the preceding tool call(s):",
		})
		for _, att := range toolAttachments {
			if p, ok := mediaAttachmentToContentPart(att); ok {
				attParts = append(attParts, p)
			}
		}
		if len(attParts) > 1 {
			out = append(out, wireMessage{
				Role:    "user",
				Content: attParts,
			})
		}
		toolAttachments = nil
	}

	for _, blk := range blocks {
		if blk.Type != core.ContentTypeToolResult {
			flushToolAttachments()
		}

		switch blk.Type {
		case core.ContentTypeText:
			parts = append(parts, contentPart{Type: "text", Text: blk.Text})
		case core.ContentTypeImage, core.ContentTypeFile:
			if blk.Blob != nil {
				att := core.MediaAttachment{
					MimeType: blk.Blob.MimeType,
					Data:     blk.Blob.Data,
					FilePath: blk.FilePath,
				}
				if p, ok := mediaAttachmentToContentPart(att); ok {
					parts = append(parts, p)
				}
			}
		case core.ContentTypeToolUse:
			if blk.ToolUse == nil {
				continue
			}
			args := string(blk.ToolUse.Input)
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			toolCalls = append(toolCalls, wireToolCall{
				ID:   blk.ToolUse.ID,
				Type: "function",
				Function: wireFunctionCall{
					Name:      blk.ToolUse.Name,
					Arguments: args,
				},
			})
		case core.ContentTypeToolResult:
			if blk.ToolResult == nil {
				continue
			}
			flush()
			out = append(out, wireMessage{
				Role:       "tool",
				ToolCallID: blk.ToolResult.ToolUseID,
				Content:    blk.ToolResult.Content,
			})
			if len(blk.ToolResult.Attachments) > 0 {
				toolAttachments = append(toolAttachments, blk.ToolResult.Attachments...)
			}
		}
	}

	flush()
	flushToolAttachments()

	return out
}

func mediaAttachmentToContentPart(att core.MediaAttachment) (contentPart, bool) {
	if att.Data == "" || att.MimeType == "" {
		return contentPart{}, false
	}

	mime := strings.ToLower(strings.TrimSpace(att.MimeType))
	switch {
	case strings.HasPrefix(mime, "image/"):
		return contentPart{
			Type: "image_url",
			ImageURL: &imageURL{
				URL: fmt.Sprintf("data:%s;base64,%s", mime, att.Data),
			},
		}, true
	case mime == "audio/wav" || mime == "audio/x-wav":
		return contentPart{
			Type:       "input_audio",
			InputAudio: &inputAudio{Data: att.Data, Format: "wav"},
		}, true
	case mime == "audio/mpeg" || mime == "audio/mp3":
		return contentPart{
			Type:       "input_audio",
			InputAudio: &inputAudio{Data: att.Data, Format: "mp3"},
		}, true
	default:
		name := filepath.Base(att.FilePath)
		if name == "" || name == "." || name == "/" {
			name = "attachment"
		}

		return contentPart{
			Type: "file",
			File: &fileData{
				Filename: name,
				FileData: fmt.Sprintf("data:%s;base64,%s", mime, att.Data),
			},
		}, true
	}
}

func (c *Client) convertResponse(resp chatCompletionResponse) (*core.ModelResponse, error) {
	if len(resp.Choices) == 0 {
		return nil, errors.New("openrouter returned no choices")
	}

	choice := resp.Choices[0]
	msg := choice.Message
	var blocks []core.ContentBlock

	if msg.Reasoning != "" {
		blocks = append(blocks, core.ContentBlock{
			Type: core.ContentTypeThinking,
			Text: msg.Reasoning,
		})
	}

	if msg.Content != "" {
		blocks = append(blocks, core.ContentBlock{
			Type: core.ContentTypeText,
			Text: msg.Content,
		})
	}

	for _, tc := range msg.ToolCalls {
		rawArgs := strings.TrimSpace(tc.Function.Arguments)
		if rawArgs == "" {
			rawArgs = "{}"
		}
		blocks = append(blocks, core.ContentBlock{
			Type: core.ContentTypeToolUse,
			ToolUse: &core.ToolUseBlock{
				ID:    tc.ID,
				Name:  tc.Function.Name,
				Input: json.RawMessage(rawArgs),
			},
		})
	}

	if grounding := convertAnnotations(msg.Annotations); grounding != nil {
		blocks = append(blocks, core.ContentBlock{
			Type:      core.ContentTypeGrounding,
			Grounding: grounding,
		})
	}

	var usage core.Usage
	if resp.Usage != nil {
		usage = core.Usage{
			InputTokens:  resp.Usage.PromptTokens,
			OutputTokens: resp.Usage.CompletionTokens,
		}
	}

	model := resp.Model
	if model == "" {
		model = c.model
	}

	return &core.ModelResponse{
		ID:         resp.ID,
		Model:      model,
		Message:    core.Message{Role: core.RoleAssistant, Blocks: blocks},
		Usage:      usage,
		StopReason: choice.FinishReason,
	}, nil
}

func convertAnnotations(annotations []annotation) *core.GroundingMetadata {
	out := &core.GroundingMetadata{}
	for _, ann := range annotations {
		if ann.URLCitation == nil || ann.URLCitation.URL == "" {
			continue
		}
		out.Sources = append(out.Sources, core.GroundingSource{
			Title:   ann.URLCitation.Title,
			URI:     ann.URLCitation.URL,
			Snippet: ann.URLCitation.Content,
		})
	}

	if len(out.Sources) == 0 {
		return nil
	}

	out.Tools = []string{core.ServerToolWebSearch}

	return out
}

func sendEvent(ctx context.Context, ch chan<- core.StreamEvent, ev core.StreamEvent) {
	select {
	case ch <- ev:
	case <-ctx.Done():
	}
}

// --- Wire types ---

type chatCompletionRequest struct {
	Model       string           `json:"model"`
	Messages    []wireMessage    `json:"messages"`
	Tools       []wireTool       `json:"tools,omitempty"`
	ToolChoice  any              `json:"tool_choice,omitempty"`
	MaxTokens   *int             `json:"max_tokens,omitempty"`
	Temperature *float64         `json:"temperature,omitempty"`
	Reasoning   *reasoningConfig `json:"reasoning,omitempty"`
	Stream      bool             `json:"stream,omitempty"`
}

type reasoningConfig struct {
	Enabled bool   `json:"enabled"`
	Effort  string `json:"effort,omitempty"`
}

type wireMessage struct {
	Role       string         `json:"role"`
	Content    any            `json:"content,omitempty"`
	ToolCalls  []wireToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
}

type contentPart struct {
	Type         string        `json:"type"`
	Text         string        `json:"text,omitempty"`
	ImageURL     *imageURL     `json:"image_url,omitempty"`
	File         *fileData     `json:"file,omitempty"`
	InputAudio   *inputAudio   `json:"input_audio,omitempty"`
	CacheControl *cacheControl `json:"cache_control,omitempty"`
}

type cacheControl struct {
	Type string `json:"type"`
}

type imageURL struct {
	URL string `json:"url"`
}

type fileData struct {
	Filename string `json:"filename,omitempty"`
	FileData string `json:"file_data"`
}

type inputAudio struct {
	Data   string `json:"data"`
	Format string `json:"format"`
}

type wireTool struct {
	Type     string        `json:"type"`
	Function *toolFunction `json:"function,omitempty"`
}

type toolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

type wireToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function wireFunctionCall `json:"function"`
}

type wireFunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type chatCompletionResponse struct {
	ID      string       `json:"id"`
	Model   string       `json:"model"`
	Choices []wireChoice `json:"choices"`
	Usage   *wireUsage   `json:"usage,omitempty"`
}

type wireChoice struct {
	Message      respMessage `json:"message"`
	FinishReason string      `json:"finish_reason,omitempty"`
}

type respMessage struct {
	Role        string         `json:"role"`
	Content     string         `json:"content"`
	Reasoning   string         `json:"reasoning,omitempty"`
	ToolCalls   []wireToolCall `json:"tool_calls,omitempty"`
	Annotations []annotation   `json:"annotations,omitempty"`
}

type annotation struct {
	Type        string       `json:"type"`
	URLCitation *urlCitation `json:"url_citation,omitempty"`
}

type urlCitation struct {
	URL     string `json:"url"`
	Title   string `json:"title,omitempty"`
	Content string `json:"content,omitempty"`
}

type wireUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

type streamChunk struct {
	ID      string         `json:"id"`
	Model   string         `json:"model"`
	Choices []streamChoice `json:"choices"`
	Usage   *wireUsage     `json:"usage,omitempty"`
}

type streamChoice struct {
	Delta        streamDelta `json:"delta"`
	FinishReason string      `json:"finish_reason,omitempty"`
}

type streamDelta struct {
	Content     string            `json:"content,omitempty"`
	Reasoning   string            `json:"reasoning,omitempty"`
	ToolCalls   []streamToolDelta `json:"tool_calls,omitempty"`
	Annotations []annotation      `json:"annotations,omitempty"`
}

type streamToolDelta struct {
	Index    int              `json:"index"`
	ID       string           `json:"id,omitempty"`
	Type     string           `json:"type,omitempty"`
	Function wireFunctionCall `json:"function"`
}

package gemini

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
	"strings"
	"time"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/provider"
)

const (
	DefaultBaseURL   = "https://generativelanguage.googleapis.com"
	DefaultMaxTokens = 8192
	EnvAPIKey        = "GEMINI_API_KEY" //nolint:gosec

	ModelGemini4Neon   = "gemini-4-neon"
	ModelGemini4Argon  = "gemini-4-argon"
	ModelGemini38Flash = "gemini-3.8-flash"

	DefaultModel = ModelGemini4Neon

	ThinkingLevelMinimal = "MINIMAL"
	ThinkingLevelLow     = "LOW"
	ThinkingLevelMedium  = "MEDIUM"
	ThinkingLevelHigh    = "HIGH"
)

// Client is a context-aware, streaming-capable Gemini API provider.
type Client struct {
	baseURL         string
	apiKey          string
	model           string
	maxTokens       int
	temperature     *float64
	thinkingEnabled bool
	thinkingLevel   string
	httpClient      *http.Client
	maxRetries      int
}

// Option configures a Gemini Client.
type Option func(*Client)

// WithBaseURL overrides the Gemini API base URL (useful for proxies/tests).
func WithBaseURL(baseURL string) Option {
	return func(c *Client) {
		c.baseURL = strings.TrimRight(baseURL, "/")
	}
}

// WithAPIKey sets the Gemini API key explicitly.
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

// WithThinking enables thinking with the given effort level (default MEDIUM).
func WithThinking(level string) Option {
	return func(c *Client) {
		c.thinkingEnabled = true
		lvl := strings.ToUpper(strings.TrimSpace(level))
		if lvl == "" {
			lvl = ThinkingLevelMedium
		}
		c.thinkingLevel = lvl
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

// New creates a new Gemini provider client.
func New(opts ...Option) *Client {
	c := &Client{
		baseURL:    DefaultBaseURL,
		apiKey:     os.Getenv(EnvAPIKey),
		model:      DefaultModel,
		maxTokens:  DefaultMaxTokens,
		httpClient: &http.Client{Timeout: 5 * time.Minute},
		maxRetries: 3,
	}

	for _, opt := range opts {
		opt(c)
	}

	return c
}

var _ provider.Provider = (*Client)(nil)

// Name returns "gemini".
func (c *Client) Name() string {
	return "gemini"
}

// Model returns the configured default model.
func (c *Client) Model() string {
	return c.model
}

// Generate sends a non-streaming generateContent request.
func (c *Client) Generate(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	if c.apiKey == "" {
		return nil, fmt.Errorf("gemini api key is required (set %s or use WithAPIKey)", EnvAPIKey)
	}

	model := c.resolveModel(req)
	wireReq := c.convertRequest(req)

	bodyBytes, err := json.Marshal(wireReq)
	if err != nil {
		return nil, fmt.Errorf("marshal gemini request: %w", err)
	}

	endpoint := fmt.Sprintf("%s/v1beta/models/%s:generateContent", c.baseURL, model)
	respBytes, err := c.doWithRetry(ctx, endpoint, bodyBytes)
	if err != nil {
		return nil, err
	}

	var wireResp generateContentResponse
	if err := json.Unmarshal(respBytes, &wireResp); err != nil {
		return nil, fmt.Errorf("decode gemini response: %w", err)
	}

	return c.convertResponse(model, wireResp)
}

// Stream sends a streaming SSE request to :streamGenerateContent?alt=sse.
func (c *Client) Stream(ctx context.Context, req core.ModelRequest) (<-chan core.StreamEvent, error) {
	if c.apiKey == "" {
		return nil, fmt.Errorf("gemini api key is required (set %s or use WithAPIKey)", EnvAPIKey)
	}

	model := c.resolveModel(req)
	wireReq := c.convertRequest(req)

	bodyBytes, err := json.Marshal(wireReq)
	if err != nil {
		return nil, fmt.Errorf("marshal gemini request: %w", err)
	}

	endpoint := fmt.Sprintf("%s/v1beta/models/%s:streamGenerateContent?alt=sse", c.baseURL, model)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("build gemini stream request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-goog-api-key", c.apiKey)

	resp, err := c.httpClient.Do(httpReq) // #nosec G704 - baseURL is explicitly configured by caller
	if err != nil {
		return nil, fmt.Errorf("gemini stream request failed: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		_ = resp.Body.Close()

		return nil, fmt.Errorf("gemini stream HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	ch := make(chan core.StreamEvent, 32)
	go c.consumeSSE(ctx, resp.Body, model, ch)

	return ch, nil
}

func (c *Client) consumeSSE(ctx context.Context, body io.ReadCloser, model string, ch chan<- core.StreamEvent) {
	defer close(ch)
	defer func() { _ = body.Close() }()

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var (
		blocks       []core.ContentBlock
		textBuf      strings.Builder
		thinkingBuf  strings.Builder
		usage        core.Usage
		stopReason   string
		funcCallIdx  int
		lastMetadata *groundingMetadata
	)

	flushText := func() {
		if textBuf.Len() > 0 {
			blocks = append(blocks, core.ContentBlock{
				Type: core.ContentTypeText,
				Text: textBuf.String(),
			})
			textBuf.Reset()
		}
	}

	flushThinking := func() {
		if thinkingBuf.Len() > 0 {
			blocks = append(blocks, core.ContentBlock{
				Type: core.ContentTypeThinking,
				Text: thinkingBuf.String(),
			})
			thinkingBuf.Reset()
		}
	}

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

		var chunk generateContentResponse
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			sendEvent(ctx, ch, core.StreamEvent{
				Type: core.StreamEventError,
				Err:  fmt.Errorf("decode gemini sse chunk: %w", err),
			})

			return
		}

		if chunk.UsageMetadata != nil {
			usage = core.Usage{
				InputTokens:  chunk.UsageMetadata.PromptTokenCount,
				OutputTokens: chunk.UsageMetadata.CandidatesTokenCount,
				CachedTokens: chunk.UsageMetadata.CachedContentTokenCount,
			}
		}

		if len(chunk.Candidates) == 0 {
			continue
		}

		cand := chunk.Candidates[0]
		if cand.FinishReason != "" {
			stopReason = cand.FinishReason
		}
		if cand.GroundingMetadata != nil {
			lastMetadata = cand.GroundingMetadata
		}

		for _, part := range cand.Content.Parts {
			switch {
			case part.Thought:
				thinkingBuf.WriteString(part.Text)
				sendEvent(ctx, ch, core.StreamEvent{
					Type:  core.StreamEventThinkingDelta,
					Delta: part.Text,
				})
			case part.Text != "":
				flushThinking()
				textBuf.WriteString(part.Text)
				sendEvent(ctx, ch, core.StreamEvent{
					Type:  core.StreamEventTextDelta,
					Delta: part.Text,
				})
			case part.FunctionCall != nil:
				flushThinking()
				flushText()
				funcCallIdx++
				argsBytes, _ := json.Marshal(part.FunctionCall.Args)
				if len(argsBytes) == 0 || string(argsBytes) == "null" {
					argsBytes = []byte("{}")
				}
				blocks = append(blocks, core.ContentBlock{
					Type: core.ContentTypeToolUse,
					ToolUse: &core.ToolUseBlock{
						ID:               fmt.Sprintf("call_%s_%d", part.FunctionCall.Name, funcCallIdx),
						Name:             part.FunctionCall.Name,
						Input:            argsBytes,
						ThoughtSignature: part.ThoughtSignature,
					},
				})
			case part.InlineData != nil:
				flushThinking()
				flushText()
				blocks = append(blocks, core.ContentBlock{
					Type: core.ContentTypeImage,
					Blob: &core.Blob{
						MimeType: part.InlineData.MimeType,
						Data:     part.InlineData.Data,
					},
				})
			}
		}
	}

	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil {
			sendEvent(ctx, ch, core.StreamEvent{Type: core.StreamEventError, Err: ctx.Err()})

			return
		}
		sendEvent(ctx, ch, core.StreamEvent{Type: core.StreamEventError, Err: fmt.Errorf("read gemini stream: %w", err)})

		return
	}

	flushThinking()
	flushText()

	if grounding := convertGrounding(lastMetadata); grounding != nil {
		blocks = append(blocks, core.ContentBlock{
			Type:      core.ContentTypeGrounding,
			Grounding: grounding,
		})
	}

	sendEvent(ctx, ch, core.StreamEvent{
		Type: core.StreamEventComplete,
		Response: &core.ModelResponse{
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
			return nil, fmt.Errorf("build gemini request: %w", err)
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("x-goog-api-key", c.apiKey)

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

		lastErr = fmt.Errorf("gemini HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
		if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500 {
			return nil, lastErr
		}
	}

	return nil, lastErr
}

func (c *Client) resolveModel(req core.ModelRequest) string {
	if req.Model != "" {
		return req.Model
	}

	return c.model
}

func (c *Client) convertRequest(req core.ModelRequest) *generateContentRequest {
	maxTokens := c.maxTokens
	if req.MaxTokens > 0 {
		maxTokens = req.MaxTokens
	}
	if maxTokens <= 0 {
		maxTokens = DefaultMaxTokens
	}

	genCfg := &generationConfig{
		MaxOutputTokens: maxTokens,
	}

	if req.Temperature != nil {
		genCfg.Temperature = req.Temperature
	} else if c.temperature != nil {
		genCfg.Temperature = c.temperature
	}

	if c.thinkingEnabled {
		genCfg.ThinkingConfig = &thinkingConfig{
			IncludeThoughts: true,
			ThinkingLevel:   c.thinkingLevel,
		}
	}

	out := &generateContentRequest{
		Contents:         make([]content, 0, len(req.Messages)),
		GenerationConfig: genCfg,
	}

	if req.System != "" {
		out.SystemInstruction = &content{
			Parts: []part{{Text: req.System}},
		}
	}

	for _, msg := range req.Messages {
		role := "user"
		if msg.Role == core.RoleAssistant {
			role = "model"
		}

		parts := make([]part, 0, len(msg.Blocks))
		for _, blk := range msg.Blocks {
			switch blk.Type {
			case core.ContentTypeText:
				parts = append(parts, part{Text: blk.Text})
			case core.ContentTypeImage:
				if blk.Blob != nil {
					parts = append(parts, part{
						InlineData: &inlineBlob{
							MimeType: blk.Blob.MimeType,
							Data:     blk.Blob.Data,
						},
					})
				}
			case core.ContentTypeToolUse:
				if blk.ToolUse == nil {
					continue
				}
				var args map[string]any
				if len(blk.ToolUse.Input) > 0 {
					_ = json.Unmarshal(blk.ToolUse.Input, &args)
				}
				parts = append(parts, part{
					FunctionCall: &functionCall{
						Name: blk.ToolUse.Name,
						Args: args,
					},
					ThoughtSignature: blk.ToolUse.ThoughtSignature,
				})
			case core.ContentTypeToolResult:
				if blk.ToolResult == nil {
					continue
				}
				var responseMap map[string]any
				if err := json.Unmarshal([]byte(blk.ToolResult.Content), &responseMap); err != nil {
					responseMap = map[string]any{"result": blk.ToolResult.Content}
				}
				if blk.ToolResult.IsError {
					responseMap["is_error"] = true
				}

				name := blk.ToolResult.Name
				if name == "" {
					name = blk.ToolResult.ToolUseID
				}
				parts = append(parts, part{
					FunctionResponse: &functionResponse{
						Name:     name,
						Response: responseMap,
					},
				})
			}
		}

		if len(parts) > 0 {
			out.Contents = append(out.Contents, content{Role: role, Parts: parts})
		}
	}

	if len(req.Tools) > 0 {
		decls := make([]functionDeclaration, 0, len(req.Tools))
		for _, t := range req.Tools {
			decls = append(decls, functionDeclaration{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.InputSchema,
			})
		}
		out.Tools = append(out.Tools, wireTool{FunctionDeclarations: decls})
	}

	hasServerTools := false
	for _, st := range req.ServerTools {
		switch st.Name {
		case core.ServerToolGoogleSearch:
			out.Tools = append(out.Tools, wireTool{GoogleSearch: &struct{}{}})
			hasServerTools = true
		case core.ServerToolURLContext:
			out.Tools = append(out.Tools, wireTool{URLContext: &struct{}{}})
			hasServerTools = true
		}
	}

	if hasServerTools {
		include := true
		out.ToolConfig = &toolConfig{IncludeServerSideToolInvocations: &include}
	}

	if req.ToolChoice != nil && len(req.Tools) > 0 {
		if out.ToolConfig == nil {
			out.ToolConfig = &toolConfig{}
		}
		cfg := &functionCallingConfig{}
		switch req.ToolChoice.Type {
		case "auto":
			cfg.Mode = "AUTO"
		case "any":
			cfg.Mode = "ANY"
		case "none":
			cfg.Mode = "NONE"
		case "tool":
			cfg.Mode = "ANY"
			cfg.AllowedFunctionNames = []string{req.ToolChoice.Name}
		}
		out.ToolConfig.FunctionCallingConfig = cfg
	}

	return out
}

func (c *Client) convertResponse(model string, resp generateContentResponse) (*core.ModelResponse, error) {
	if len(resp.Candidates) == 0 {
		return nil, errors.New("gemini returned no candidates")
	}

	cand := resp.Candidates[0]
	blocks := make([]core.ContentBlock, 0, len(cand.Content.Parts))
	funcIdx := 0

	for _, p := range cand.Content.Parts {
		switch {
		case p.Thought:
			blocks = append(blocks, core.ContentBlock{
				Type: core.ContentTypeThinking,
				Text: p.Text,
			})
		case p.Text != "":
			blocks = append(blocks, core.ContentBlock{
				Type: core.ContentTypeText,
				Text: p.Text,
			})
		case p.FunctionCall != nil:
			funcIdx++
			argsBytes, _ := json.Marshal(p.FunctionCall.Args)
			if len(argsBytes) == 0 || string(argsBytes) == "null" {
				argsBytes = []byte("{}")
			}
			blocks = append(blocks, core.ContentBlock{
				Type: core.ContentTypeToolUse,
				ToolUse: &core.ToolUseBlock{
					ID:               fmt.Sprintf("call_%s_%d", p.FunctionCall.Name, funcIdx),
					Name:             p.FunctionCall.Name,
					Input:            argsBytes,
					ThoughtSignature: p.ThoughtSignature,
				},
			})
		case p.InlineData != nil:
			blocks = append(blocks, core.ContentBlock{
				Type: core.ContentTypeImage,
				Blob: &core.Blob{
					MimeType: p.InlineData.MimeType,
					Data:     p.InlineData.Data,
				},
			})
		}
	}

	if grounding := convertGrounding(cand.GroundingMetadata); grounding != nil {
		blocks = append(blocks, core.ContentBlock{
			Type:      core.ContentTypeGrounding,
			Grounding: grounding,
		})
	}

	var usage core.Usage
	if resp.UsageMetadata != nil {
		usage = core.Usage{
			InputTokens:  resp.UsageMetadata.PromptTokenCount,
			OutputTokens: resp.UsageMetadata.CandidatesTokenCount,
			CachedTokens: resp.UsageMetadata.CachedContentTokenCount,
		}
	}

	return &core.ModelResponse{
		Model:      model,
		Message:    core.Message{Role: core.RoleAssistant, Blocks: blocks},
		Usage:      usage,
		StopReason: cand.FinishReason,
	}, nil
}

func convertGrounding(gm *groundingMetadata) *core.GroundingMetadata {
	if gm == nil {
		return nil
	}

	out := &core.GroundingMetadata{
		WebSearchQueries: gm.WebSearchQueries,
	}

	for _, chunk := range gm.GroundingChunks {
		if chunk.Web != nil && chunk.Web.URI != "" {
			out.Sources = append(out.Sources, core.GroundingSource{
				Title: chunk.Web.Title,
				URI:   chunk.Web.URI,
			})
		}
	}

	if len(out.WebSearchQueries) == 0 && len(out.Sources) == 0 {
		return nil
	}

	out.Tools = []string{core.ServerToolGoogleSearch}

	return out
}

func sendEvent(ctx context.Context, ch chan<- core.StreamEvent, ev core.StreamEvent) {
	select {
	case ch <- ev:
	case <-ctx.Done():
	}
}

// --- Wire types ---

type generateContentRequest struct {
	Contents          []content         `json:"contents"`
	SystemInstruction *content          `json:"systemInstruction,omitempty"`
	Tools             []wireTool        `json:"tools,omitempty"`
	ToolConfig        *toolConfig       `json:"toolConfig,omitempty"`
	GenerationConfig  *generationConfig `json:"generationConfig,omitempty"`
}

type content struct {
	Role  string `json:"role,omitempty"`
	Parts []part `json:"parts"`
}

type part struct {
	Text             string            `json:"text,omitempty"`
	Thought          bool              `json:"thought,omitempty"`
	ThoughtSignature string            `json:"thoughtSignature,omitempty"`
	InlineData       *inlineBlob       `json:"inlineData,omitempty"`
	FunctionCall     *functionCall     `json:"functionCall,omitempty"`
	FunctionResponse *functionResponse `json:"functionResponse,omitempty"`
}

type inlineBlob struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type functionCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args,omitempty"`
}

type functionResponse struct {
	Name     string         `json:"name"`
	Response map[string]any `json:"response"`
}

type wireTool struct {
	FunctionDeclarations []functionDeclaration `json:"functionDeclarations,omitempty"`
	GoogleSearch         *struct{}             `json:"googleSearch,omitempty"`
	URLContext           *struct{}             `json:"urlContext,omitempty"`
}

type functionDeclaration struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

type toolConfig struct {
	FunctionCallingConfig            *functionCallingConfig `json:"functionCallingConfig,omitempty"`
	IncludeServerSideToolInvocations *bool                  `json:"includeServerSideToolInvocations,omitempty"`
}

type functionCallingConfig struct {
	Mode                 string   `json:"mode,omitempty"`
	AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
}

type generationConfig struct {
	MaxOutputTokens int             `json:"maxOutputTokens,omitempty"`
	Temperature     *float64        `json:"temperature,omitempty"`
	ThinkingConfig  *thinkingConfig `json:"thinkingConfig,omitempty"`
}

type thinkingConfig struct {
	IncludeThoughts bool   `json:"includeThoughts"`
	ThinkingLevel   string `json:"thinkingLevel,omitempty"`
}

type generateContentResponse struct {
	Candidates    []candidate    `json:"candidates"`
	UsageMetadata *usageMetadata `json:"usageMetadata,omitempty"`
}

type candidate struct {
	Content           content            `json:"content"`
	FinishReason      string             `json:"finishReason,omitempty"`
	GroundingMetadata *groundingMetadata `json:"groundingMetadata,omitempty"`
}

type groundingMetadata struct {
	WebSearchQueries []string         `json:"webSearchQueries,omitempty"`
	GroundingChunks  []groundingChunk `json:"groundingChunks,omitempty"`
}

type groundingChunk struct {
	Web *struct {
		URI   string `json:"uri"`
		Title string `json:"title"`
	} `json:"web,omitempty"`
}

type usageMetadata struct {
	PromptTokenCount        int `json:"promptTokenCount"`
	CandidatesTokenCount    int `json:"candidatesTokenCount"`
	CachedContentTokenCount int `json:"cachedContentTokenCount"`
}

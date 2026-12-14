package gemini

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"google.golang.org/genai"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/provider"
)

const (
	DefaultBaseURL        = "https://generativelanguage.googleapis.com"
	DefaultVertexLocation = "global"
	DefaultMaxTokens      = 8192

	BackendGemini = "gemini"
	BackendVertex = "vertex"

	EnvAPIKey      = "GEMINI_API_KEY" //nolint:gosec
	EnvProject     = "GOOGLE_CLOUD_PROJECT"
	EnvLocation    = "GOOGLE_CLOUD_LOCATION"
	EnvUseVertexAI = "GOOGLE_GENAI_USE_VERTEXAI"

	ModelGemini4Neon   = "gemini-4-neon"
	ModelGemini4Argon  = "gemini-4-argon"
	ModelGemini38Flash = "gemini-3.8-flash"

	DefaultModel = ModelGemini4Neon

	ThinkingLevelMinimal = "MINIMAL"
	ThinkingLevelLow     = "LOW"
	ThinkingLevelMedium  = "MEDIUM"
	ThinkingLevelHigh    = "HIGH"
)

// Client is a context-aware, streaming-capable Gemini/Vertex AI provider backed
// by google.golang.org/genai.
type Client struct {
	backend         string
	baseURL         string
	apiKey          string
	project         string
	location        string
	model           string
	maxTokens       int
	temperature     *float64
	thinkingEnabled bool
	thinkingLevel   string
	httpClient      *http.Client
	maxRetries      int

	mu        sync.Mutex
	sdkClient *genai.Client
}

// Option configures a Gemini/Vertex AI Client.
type Option func(*Client)

// WithBackend selects the API backend: "gemini" (API key) or "vertex" (Vertex AI / ADC).
func WithBackend(backend string) Option {
	return func(c *Client) {
		c.backend = NormalizeBackend(backend)
	}
}

// WithVertexAI configures the client to use the Vertex AI backend with the
// given GCP project and location (location defaults to "global" if empty).
func WithVertexAI(project, location string) Option {
	return func(c *Client) {
		c.backend = BackendVertex
		if strings.TrimSpace(project) != "" {
			c.project = strings.TrimSpace(project)
		}
		if strings.TrimSpace(location) != "" {
			c.location = strings.TrimSpace(location)
		}
	}
}

// WithProject sets the GCP project ID for Vertex AI.
func WithProject(project string) Option {
	return func(c *Client) {
		c.project = strings.TrimSpace(project)
	}
}

// WithLocation sets the GCP location/region for Vertex AI (e.g. "global", "us-central1").
func WithLocation(location string) Option {
	return func(c *Client) {
		c.location = strings.TrimSpace(location)
	}
}

// WithBaseURL overrides the API base URL (useful for proxies/tests).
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
// Note: when using Vertex AI with a custom HTTPClient, that client is responsible
// for authentication (useful for tests/proxies). Leave unset to use ADC.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// New creates a new Gemini/Vertex AI provider client.
func New(opts ...Option) *Client {
	c := &Client{
		apiKey:     os.Getenv(EnvAPIKey),
		project:    os.Getenv(EnvProject),
		location:   firstNonEmpty(os.Getenv(EnvLocation), os.Getenv("GOOGLE_CLOUD_REGION")),
		model:      DefaultModel,
		maxTokens:  DefaultMaxTokens,
		maxRetries: 3,
	}

	if isEnvTrue(os.Getenv(EnvUseVertexAI)) {
		c.backend = BackendVertex
	}

	for _, opt := range opts {
		opt(c)
	}

	if c.backend == "" {
		c.backend = BackendGemini
	}
	if c.backend == BackendVertex && c.location == "" {
		c.location = DefaultVertexLocation
	}

	return c
}

var _ provider.Provider = (*Client)(nil)

// Name returns "vertex" when configured for Vertex AI, or "gemini" otherwise.
func (c *Client) Name() string {
	if c.backend == BackendVertex {
		return BackendVertex
	}

	return BackendGemini
}

// Model returns the configured default model.
func (c *Client) Model() string {
	return c.model
}

// Backend returns the active backend ("gemini" or "vertex").
func (c *Client) Backend() string {
	return c.backend
}

// Generate sends a non-streaming GenerateContent request.
func (c *Client) Generate(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	cli, err := c.getSDKClient(ctx)
	if err != nil {
		return nil, err
	}

	model := c.resolveModel(req)
	contents, genCfg := c.convertRequest(req)

	resp, err := cli.Models.GenerateContent(ctx, model, contents, genCfg)
	if err != nil {
		return nil, fmt.Errorf("%s generate failed: %w", c.Name(), err)
	}

	return c.convertResponse(model, resp)
}

// Stream sends a streaming GenerateContentStream request.
func (c *Client) Stream(ctx context.Context, req core.ModelRequest) (<-chan core.StreamEvent, error) {
	cli, err := c.getSDKClient(ctx)
	if err != nil {
		return nil, err
	}

	model := c.resolveModel(req)
	contents, genCfg := c.convertRequest(req)

	ch := make(chan core.StreamEvent, 32)
	go c.consumeStream(ctx, cli, model, contents, genCfg, ch)

	return ch, nil
}

func (c *Client) getSDKClient(ctx context.Context) (*genai.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.sdkClient != nil {
		return c.sdkClient, nil
	}

	timeout := 5 * time.Minute
	attempts := int32(c.maxRetries + 1) // #nosec G115 - maxRetries is a small non-negative constant
	httpOpts := genai.HTTPOptions{
		Timeout: &timeout,
		RetryOptions: &genai.HTTPRetryOptions{
			Attempts: &attempts,
		},
	}
	if c.baseURL != "" {
		httpOpts.BaseURL = c.baseURL
	}

	cfg := &genai.ClientConfig{
		HTTPClient:  c.httpClient,
		HTTPOptions: httpOpts,
	}

	switch c.backend {
	case BackendVertex:
		if c.project == "" {
			return nil, fmt.Errorf("vertex ai project is required (set %s or use WithVertexAI/WithProject)", EnvProject)
		}
		cfg.Backend = genai.BackendVertexAI
		cfg.Project = c.project
		cfg.Location = c.location
		if cfg.Location == "" {
			cfg.Location = DefaultVertexLocation
		}

	default:
		if c.apiKey == "" {
			return nil, fmt.Errorf("gemini api key is required (set %s or use WithAPIKey)", EnvAPIKey)
		}
		cfg.Backend = genai.BackendGeminiAPI
		cfg.APIKey = c.apiKey
		if cfg.HTTPOptions.APIVersion == "" {
			cfg.HTTPOptions.APIVersion = "v1beta"
		}
	}

	cli, err := genai.NewClient(context.WithoutCancel(ctx), cfg)
	if err != nil {
		return nil, fmt.Errorf("create %s genai client: %w", c.Name(), err)
	}
	c.sdkClient = cli

	return cli, nil
}

func (c *Client) consumeStream(
	ctx context.Context,
	cli *genai.Client,
	model string,
	contents []*genai.Content,
	genCfg *genai.GenerateContentConfig,
	ch chan<- core.StreamEvent,
) {
	defer close(ch)

	var (
		blocks       []core.ContentBlock
		textBuf      strings.Builder
		thinkingBuf  strings.Builder
		usage        core.Usage
		stopReason   string
		funcCallIdx  int
		lastMetadata *genai.GroundingMetadata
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

	for chunk, err := range cli.Models.GenerateContentStream(ctx, model, contents, genCfg) {
		if err != nil {
			if ctx.Err() != nil {
				sendEvent(ctx, ch, core.StreamEvent{Type: core.StreamEventError, Err: ctx.Err()})

				return
			}
			sendEvent(ctx, ch, core.StreamEvent{
				Type: core.StreamEventError,
				Err:  fmt.Errorf("%s stream failed: %w", c.Name(), err),
			})

			return
		}

		if chunk == nil {
			continue
		}

		if chunk.UsageMetadata != nil {
			usage = core.Usage{
				InputTokens:  int(chunk.UsageMetadata.PromptTokenCount),
				OutputTokens: int(chunk.UsageMetadata.CandidatesTokenCount),
				CachedTokens: int(chunk.UsageMetadata.CachedContentTokenCount),
			}
		}

		if len(chunk.Candidates) == 0 || chunk.Candidates[0] == nil {
			continue
		}

		cand := chunk.Candidates[0]
		if cand.FinishReason != "" {
			stopReason = string(cand.FinishReason)
		}
		if cand.GroundingMetadata != nil {
			lastMetadata = cand.GroundingMetadata
		}
		if cand.Content == nil {
			continue
		}

		for _, part := range cand.Content.Parts {
			if part == nil {
				continue
			}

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
						ThoughtSignature: encodeBytes(part.ThoughtSignature),
					},
				})
			case part.InlineData != nil:
				flushThinking()
				flushText()
				blocks = append(blocks, core.ContentBlock{
					Type: core.ContentTypeImage,
					Blob: &core.Blob{
						MimeType: part.InlineData.MIMEType,
						Data:     encodeBytes(part.InlineData.Data),
					},
				})
			}
		}
	}

	if ctx.Err() != nil {
		sendEvent(ctx, ch, core.StreamEvent{Type: core.StreamEventError, Err: ctx.Err()})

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

func (c *Client) resolveModel(req core.ModelRequest) string {
	if req.Model != "" {
		return req.Model
	}

	return c.model
}

func (c *Client) convertRequest(req core.ModelRequest) ([]*genai.Content, *genai.GenerateContentConfig) {
	maxTokens := c.maxTokens
	if req.MaxTokens > 0 {
		maxTokens = req.MaxTokens
	}
	if maxTokens <= 0 {
		maxTokens = DefaultMaxTokens
	}
	if maxTokens > math.MaxInt32 {
		maxTokens = math.MaxInt32
	}

	genCfg := &genai.GenerateContentConfig{
		MaxOutputTokens: int32(maxTokens), // #nosec G115 - clamped to math.MaxInt32 above
	}

	if req.Temperature != nil {
		t := float32(*req.Temperature)
		genCfg.Temperature = &t
	} else if c.temperature != nil {
		t := float32(*c.temperature)
		genCfg.Temperature = &t
	}

	if c.thinkingEnabled {
		genCfg.ThinkingConfig = &genai.ThinkingConfig{
			IncludeThoughts: true,
			ThinkingLevel:   genai.ThinkingLevel(c.thinkingLevel),
		}
	}

	if req.System != "" {
		genCfg.SystemInstruction = &genai.Content{
			Parts: []*genai.Part{genai.NewPartFromText(req.System)},
		}
	}

	contents := make([]*genai.Content, 0, len(req.Messages))
	for _, msg := range req.Messages {
		role := genai.RoleUser
		if msg.Role == core.RoleAssistant {
			role = genai.RoleModel
		}

		parts := make([]*genai.Part, 0, len(msg.Blocks))
		for _, blk := range msg.Blocks {
			switch blk.Type {
			case core.ContentTypeText:
				parts = append(parts, genai.NewPartFromText(blk.Text))
			case core.ContentTypeImage, core.ContentTypeFile:
				if blk.Blob != nil {
					parts = append(parts, &genai.Part{
						InlineData: &genai.Blob{
							MIMEType: blk.Blob.MimeType,
							Data:     decodeBytes(blk.Blob.Data),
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
				parts = append(parts, &genai.Part{
					FunctionCall: &genai.FunctionCall{
						Name: blk.ToolUse.Name,
						Args: args,
					},
					ThoughtSignature: decodeBytes(blk.ToolUse.ThoughtSignature),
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
				fnResp := &genai.FunctionResponse{
					Name:     name,
					Response: responseMap,
				}
				for _, att := range blk.ToolResult.Attachments {
					raw := decodeBytes(att.Data)
					if len(raw) == 0 || att.MimeType == "" {
						continue
					}
					fnResp.Parts = append(fnResp.Parts, genai.NewFunctionResponsePartFromBytes(raw, att.MimeType))
				}
				parts = append(parts, &genai.Part{
					FunctionResponse: fnResp,
				})
			}
		}

		if len(parts) > 0 {
			contents = append(contents, &genai.Content{Role: role, Parts: parts})
		}
	}

	if len(req.Tools) > 0 {
		decls := make([]*genai.FunctionDeclaration, 0, len(req.Tools))
		for _, t := range req.Tools {
			decls = append(decls, &genai.FunctionDeclaration{
				Name:                 t.Name,
				Description:          t.Description,
				ParametersJsonSchema: t.InputSchema,
			})
		}
		genCfg.Tools = append(genCfg.Tools, &genai.Tool{FunctionDeclarations: decls})
	}

	hasServerTools := false
	for _, st := range req.ServerTools {
		switch st.Name {
		case core.ServerToolGoogleSearch:
			genCfg.Tools = append(genCfg.Tools, &genai.Tool{GoogleSearch: &genai.GoogleSearch{}})
			hasServerTools = true
		case core.ServerToolURLContext:
			genCfg.Tools = append(genCfg.Tools, &genai.Tool{URLContext: &genai.URLContext{}})
			hasServerTools = true
		}
	}

	if hasServerTools {
		include := true
		genCfg.ToolConfig = &genai.ToolConfig{IncludeServerSideToolInvocations: &include}
	}

	if req.ToolChoice != nil && len(req.Tools) > 0 {
		if genCfg.ToolConfig == nil {
			genCfg.ToolConfig = &genai.ToolConfig{}
		}
		cfg := &genai.FunctionCallingConfig{}
		switch req.ToolChoice.Type {
		case "auto":
			cfg.Mode = genai.FunctionCallingConfigModeAuto
		case "any":
			cfg.Mode = genai.FunctionCallingConfigModeAny
		case "none":
			cfg.Mode = genai.FunctionCallingConfigModeNone
		case "tool":
			cfg.Mode = genai.FunctionCallingConfigModeAny
			cfg.AllowedFunctionNames = []string{req.ToolChoice.Name}
		}
		genCfg.ToolConfig.FunctionCallingConfig = cfg
	}

	return contents, genCfg
}

func (c *Client) convertResponse(model string, resp *genai.GenerateContentResponse) (*core.ModelResponse, error) {
	if resp == nil || len(resp.Candidates) == 0 || resp.Candidates[0] == nil {
		return nil, fmt.Errorf("%s returned no candidates", c.Name())
	}

	cand := resp.Candidates[0]
	var parts []*genai.Part
	if cand.Content != nil {
		parts = cand.Content.Parts
	}

	blocks := make([]core.ContentBlock, 0, len(parts))
	funcIdx := 0

	for _, p := range parts {
		if p == nil {
			continue
		}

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
					ThoughtSignature: encodeBytes(p.ThoughtSignature),
				},
			})
		case p.InlineData != nil:
			blocks = append(blocks, core.ContentBlock{
				Type: core.ContentTypeImage,
				Blob: &core.Blob{
					MimeType: p.InlineData.MIMEType,
					Data:     encodeBytes(p.InlineData.Data),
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
			InputTokens:  int(resp.UsageMetadata.PromptTokenCount),
			OutputTokens: int(resp.UsageMetadata.CandidatesTokenCount),
			CachedTokens: int(resp.UsageMetadata.CachedContentTokenCount),
		}
	}

	return &core.ModelResponse{
		Model:      model,
		Message:    core.Message{Role: core.RoleAssistant, Blocks: blocks},
		Usage:      usage,
		StopReason: string(cand.FinishReason),
	}, nil
}

func convertGrounding(gm *genai.GroundingMetadata) *core.GroundingMetadata {
	if gm == nil {
		return nil
	}

	out := &core.GroundingMetadata{
		WebSearchQueries: gm.WebSearchQueries,
	}

	for _, chunk := range gm.GroundingChunks {
		if chunk != nil && chunk.Web != nil && chunk.Web.URI != "" {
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

// NormalizeBackend maps supported backend names and aliases to BackendGemini or
// BackendVertex, returning "" if unrecognized.
func NormalizeBackend(b string) string {
	switch strings.ToLower(strings.TrimSpace(b)) {
	case "vertex", "vertexai", "vertex_ai", "vertex-ai":
		return BackendVertex
	case "gemini", "gemini_api", "gemini-api":
		return BackendGemini
	default:
		return ""
	}
}

func encodeBytes(b []byte) string {
	if len(b) == 0 {
		return ""
	}

	return base64.StdEncoding.EncodeToString(b)
}

func decodeBytes(s string) []byte {
	if s == "" {
		return nil
	}

	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return []byte(s)
	}

	return b
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}

	return ""
}

func isEnvTrue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

package approval

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/provider"
	"github.com/Shonei/agents/pkg/tool"
)

// Mode controls how tool approval requests are handled.
type Mode string

const (
	ModeAsk      Mode = "ask"
	ModeAuto     Mode = "auto"
	ModeAllowAll Mode = "allow-all"
)

// ParseMode normalizes a mode string, defaulting to ModeAsk if unrecognized.
func ParseMode(s string) Mode {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "auto":
		return ModeAuto
	case "allow-all", "allow_all", "yolo":
		return ModeAllowAll
	default:
		return ModeAsk
	}
}

// Next returns the next approval mode in the cycle: ask -> auto -> allow-all -> ask.
func (m Mode) Next() Mode {
	switch m {
	case ModeAsk:
		return ModeAuto
	case ModeAuto:
		return ModeAllowAll
	default:
		return ModeAsk
	}
}

const safetySystemPrompt = `You are a fast command safety classifier for a local software engineering AI agent.
Evaluate whether the requested shell command or action is SAFE to auto-execute inside the user's project workspace without asking the user first.

Return ONLY a JSON object with this exact schema (no markdown fences, no extra text):
{"safe": true|false, "reason": "brief one-sentence explanation"}

Rules:
- SAFE (true): read-only inspection (ls, cat, rg, grep, git status/diff/log), running local tests/builds/linters (go test, make, npm test, pytest, cargo test), formatting, creating/editing normal project files inside the workspace.
- UNSAFE (false): destructive deletes (rm -rf, git reset --hard, git clean -fdx), remote mutations (git push, gh pr merge, publishing packages), privilege escalation (sudo, su, chmod 777), piping remote scripts to shell (curl ... | sh), accessing/exfiltrating secrets or files outside the workspace (~/.ssh, ~/.aws, /etc), killing external processes, or anything ambiguous/risky.
- When in doubt, return safe: false.`

// Verdict is the structured result returned by the safety classifier.
type Verdict struct {
	Safe   bool   `json:"safe"`
	Reason string `json:"reason"`
}

// GateConfig configures a live-switchable approval Gate.
type GateConfig struct {
	InitialMode Mode
	WorkDir     string
	Classifier  provider.Provider
	Prompt      tool.ApprovalGate
	Sink        core.EventSink
	Timeout     time.Duration
}

// Gate implements tool.ApprovalGate with live-switchable Ask / Auto / Allow-All modes.
type Gate struct {
	mu         sync.RWMutex
	mode       Mode
	workDir    string
	classifier provider.Provider
	prompt     tool.ApprovalGate
	sink       core.EventSink
	timeout    time.Duration
}

// NewGate constructs a new Gate.
func NewGate(cfg GateConfig) *Gate {
	mode := cfg.InitialMode
	if mode == "" {
		mode = ModeAsk
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}

	prompt := cfg.Prompt
	if prompt == nil {
		prompt = tool.DenyAllGate{}
	}

	workDir := cfg.WorkDir
	if workDir != "" {
		if abs, err := filepath.Abs(workDir); err == nil {
			workDir = resolvePathWithSymlinks(abs)
		}
	}

	return &Gate{
		mode:       mode,
		workDir:    workDir,
		classifier: cfg.Classifier,
		prompt:     prompt,
		sink:       cfg.Sink,
		timeout:    timeout,
	}
}

// Mode returns the current approval mode.
func (g *Gate) Mode() Mode {
	g.mu.RLock()
	m := g.mode
	g.mu.RUnlock()

	return m
}

// SetMode switches the approval mode live.
func (g *Gate) SetMode(m Mode) {
	g.mu.Lock()
	g.mode = m
	g.mu.Unlock()
}

// CycleMode advances the approval mode and returns the new mode.
func (g *Gate) CycleMode() Mode {
	g.mu.Lock()
	g.mode = g.mode.Next()
	m := g.mode
	g.mu.Unlock()

	return m
}

// Approve evaluates req according to the active Mode.
func (g *Gate) Approve(ctx context.Context, req tool.ApprovalRequest) (tool.ApprovalDecision, error) {
	switch g.Mode() {
	case ModeAllowAll:
		return tool.ApprovalAllow, nil
	case ModeAsk:
		return g.prompt.Approve(ctx, req)
	case ModeAuto:
		return g.approveAuto(ctx, req)
	default:
		return g.prompt.Approve(ctx, req)
	}
}

func (g *Gate) approveAuto(ctx context.Context, req tool.ApprovalRequest) (tool.ApprovalDecision, error) {
	// Routine in-workspace file edits auto-approve in auto mode; edits outside WorkDir escalate.
	if req.ToolName == "str_replace_editor" || req.ToolName == "write_to_file" {
		if g.isInsideWorkDir(req) {
			return tool.ApprovalAllow, nil
		}

		req = withSafetyReason(req, "Target path is outside the project working directory")

		return g.prompt.Approve(ctx, req)
	}

	// Shell commands and other risky ops go through the fast safety classifier.
	if req.ToolName == "bash" {
		verdict := g.classify(ctx, req)
		if verdict.Safe {
			g.emitNote(ctx, req, fmt.Sprintf("auto-approved bash (%s)", verdict.Reason))

			return tool.ApprovalAllow, nil
		}

		req = withSafetyReason(req, verdict.Reason)

		return g.prompt.Approve(ctx, req)
	}

	// Destructive/external tools (delete_file, github_pr_review, git_checkout_pr) escalate to prompt.
	req = withSafetyReason(req, fmt.Sprintf("Tool %q requires explicit user confirmation in auto mode", req.ToolName))

	return g.prompt.Approve(ctx, req)
}

func (g *Gate) classify(ctx context.Context, req tool.ApprovalRequest) Verdict {
	if g.classifier == nil {
		return Verdict{Safe: false, Reason: "no safety classifier configured"}
	}

	clsCtx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()

	cmdText, _ := req.Details["command"].(string)
	if cmdText == "" {
		cmdText = req.Summary
	}

	prompt := fmt.Sprintf("Workspace: %s\nTool: %s\nCommand: %s", g.workDir, req.ToolName, cmdText)

	resp, err := g.classifier.Generate(clsCtx, core.ModelRequest{
		System:   safetySystemPrompt,
		Messages: []core.Message{core.NewTextMessage(core.RoleUser, prompt)},
	})
	if err != nil {
		return Verdict{Safe: false, Reason: fmt.Sprintf("safety check failed: %v", err)}
	}

	raw := resp.Message.Text()
	verdict, err := parseVerdict(raw)
	if err != nil {
		return Verdict{Safe: false, Reason: formatUnparseableReason(raw, resp.StopReason)}
	}

	return verdict
}

func formatUnparseableReason(raw, stopReason string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		if stopReason != "" {
			return fmt.Sprintf("safety classifier returned empty response (stop_reason=%s)", stopReason)
		}

		return "safety classifier returned empty response"
	}

	snippet := strings.Join(strings.Fields(trimmed), " ")
	const maxSnippet = 120
	if len(snippet) > maxSnippet {
		snippet = snippet[:maxSnippet] + "..."
	}

	if stopReason != "" {
		return fmt.Sprintf("safety classifier returned unparseable response (stop_reason=%s): %q", stopReason, snippet)
	}

	return fmt.Sprintf("safety classifier returned unparseable response: %q", snippet)
}

func parseVerdict(raw string) (Verdict, error) {
	cleaned := strings.TrimSpace(raw)
	cleaned = strings.TrimPrefix(cleaned, "```json")
	cleaned = strings.TrimPrefix(cleaned, "```JSON")
	cleaned = strings.TrimPrefix(cleaned, "```")
	cleaned = strings.TrimSuffix(cleaned, "```")
	cleaned = strings.TrimSpace(cleaned)

	if cleaned == "" {
		return Verdict{}, fmt.Errorf("empty verdict response")
	}

	type wireVerdict struct {
		Safe   *bool  `json:"safe"`
		Reason string `json:"reason"`
	}

	var direct wireVerdict
	if err := json.Unmarshal([]byte(cleaned), &direct); err == nil && direct.Safe != nil {
		return Verdict{Safe: *direct.Safe, Reason: direct.Reason}, nil
	}

	// Fall back to scanning for a JSON object containing a "safe" boolean field
	// inside surrounding prose/fences. Scan backwards so echoed braces in any
	// preamble don't swallow the actual verdict object.
	for i := len(cleaned) - 1; i >= 0; i-- {
		if cleaned[i] != '{' {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(cleaned[i:]))
		var candidate wireVerdict
		if err := dec.Decode(&candidate); err == nil && candidate.Safe != nil {
			return Verdict{Safe: *candidate.Safe, Reason: candidate.Reason}, nil
		}
	}

	return Verdict{}, fmt.Errorf("no valid verdict JSON found")
}

func (g *Gate) isInsideWorkDir(req tool.ApprovalRequest) bool {
	if g.workDir == "" {
		return false
	}

	p, _ := req.Details["path"].(string)
	if p == "" {
		return false
	}

	abs := p
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(g.workDir, abs)
	}
	abs = filepath.Clean(abs)

	resolved := resolvePathWithSymlinks(abs)

	rel, err := filepath.Rel(g.workDir, resolved)
	if err != nil {
		return false
	}

	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolvePathWithSymlinks evaluates symlinks on path, walking up to the nearest
// existing ancestor when the leaf path does not yet exist (e.g. write_to_file).
func resolvePathWithSymlinks(abs string) string {
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}

	var tail []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{real}, tail...)

			return filepath.Join(parts...)
		}
	}
}

func withSafetyReason(req tool.ApprovalRequest, reason string) tool.ApprovalRequest {
	details := make(map[string]any, len(req.Details)+1)
	for k, v := range req.Details {
		details[k] = v
	}
	details["safety_reason"] = reason
	req.Details = details

	return req
}

func (g *Gate) emitNote(ctx context.Context, req tool.ApprovalRequest, text string) {
	if g.sink == nil {
		return
	}
	g.sink.Emit(ctx, core.Event{
		Type:      core.EventToolApprovalRequested,
		SessionID: req.SessionID,
		Timestamp: time.Now().UTC(),
		ToolName:  req.ToolName,
		Text:      text,
	})
}

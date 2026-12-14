package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/provider"
	"github.com/Shonei/agents/pkg/skill"
	"github.com/Shonei/agents/pkg/tool"
)

// State represents the lifecycle state of a Session.
type State string

const (
	StateIdle    State = "idle"
	StateRunning State = "running"
	StatePaused  State = "paused"
	StateStopped State = "stopped"
)

// Sentinel errors returned by Session control methods.
var (
	ErrSessionRunning  = errors.New("session is already running")
	ErrSessionStopped  = errors.New("session is stopped")
	ErrSessionNotPause = errors.New("session is not paused")
	ErrMaxStepsReached = errors.New("max steps reached")
	ErrNoProvider      = errors.New("provider is required")
)

type interruptMode int

const (
	interruptNone interruptMode = iota
	interruptPause
	interruptRedirect
)

// Config configures a v2 runtime Session.
type Config struct {
	ID                         string
	Provider                   provider.Provider
	SystemPrompt               string
	Tools                      *tool.Registry
	ServerTools                []core.ServerTool
	Skills                     *skill.Registry
	Sink                       core.EventSink
	Approval                   tool.ApprovalGate
	WorkDir                    string
	DisableProjectInstructions bool
	Streaming                  *bool // nil defaults to true
	MaxSteps                   int
	MaxToolConcurrency         int
	Middleware                 []Middleware
	EnvValues                  map[string]any
}

// TurnResult summarizes the outcome of a RunTurn or Resume call.
type TurnResult struct {
	State        State
	FinalMessage *core.Message
	Steps        int
	Usage        core.Usage
	Interrupted  bool
}

// Session drives the pluggable, interruptible core agent loop.
// It is completely decoupled from CLI stdin/stdout so it can power both
// interactive terminals and HTTP/SSE/WebSocket APIs.
type Session struct {
	id                  string
	provider            provider.Provider
	systemPrompt        string
	projectInstructions string
	instructionFiles    []InstructionFile
	tools               *tool.Registry
	executor            *tool.Executor
	serverTools         []core.ServerTool
	skills              *skill.Registry
	sink                core.EventSink
	approval            tool.ApprovalGate
	workDir             string
	streaming           bool
	maxSteps            int
	middleware          []Middleware
	envValues           map[string]any

	sessionCtx    context.Context
	sessionCancel context.CancelFunc

	mu              sync.Mutex
	state           State
	history         []core.Message
	lastUsage       core.Usage
	steeringQueue   []core.Message
	stepCancel      context.CancelFunc
	interruptMode   interruptMode
	interruptReason string
}

// NewSession constructs a new Session from Config.
func NewSession(cfg Config) (*Session, error) {
	if cfg.Provider == nil {
		return nil, ErrNoProvider
	}

	id := cfg.ID
	if id == "" {
		id = generateID("sess")
	}

	sink := cfg.Sink
	if sink == nil {
		sink = core.NoopSink{}
	}

	streaming := true
	if cfg.Streaming != nil {
		streaming = *cfg.Streaming
	}

	maxSteps := cfg.MaxSteps
	if maxSteps <= 0 {
		maxSteps = 100
	}

	var toolReg *tool.Registry
	if cfg.Tools != nil {
		toolReg = cfg.Tools.Clone()
	} else {
		toolReg = tool.NewRegistry()
	}

	if cfg.Skills != nil && len(cfg.Skills.List()) > 0 {
		skill.RegisterTools(toolReg, cfg.Skills)
	}

	envValues := make(map[string]any, len(cfg.EnvValues))
	for k, v := range cfg.EnvValues {
		envValues[k] = v
	}

	var (
		projectInstructions string
		instructionFiles    []InstructionFile
	)
	if cfg.WorkDir != "" && !cfg.DisableProjectInstructions {
		if instrFiles, loadErr := LoadProjectInstructions(cfg.WorkDir); loadErr == nil {
			instructionFiles = instrFiles
			projectInstructions = FormatInstructions(instrFiles)
		}
	}

	sCtx, sCancel := context.WithCancel(context.Background())

	return &Session{
		id:                  id,
		provider:            cfg.Provider,
		systemPrompt:        cfg.SystemPrompt,
		projectInstructions: projectInstructions,
		instructionFiles:    instructionFiles,
		tools:               toolReg,
		executor:            tool.NewExecutor(toolReg, cfg.MaxToolConcurrency),
		serverTools:         append([]core.ServerTool(nil), cfg.ServerTools...),
		skills:              cfg.Skills,
		sink:                sink,
		approval:            cfg.Approval,
		workDir:             cfg.WorkDir,
		streaming:           streaming,
		maxSteps:            maxSteps,
		middleware:          append([]Middleware(nil), cfg.Middleware...),
		envValues:           envValues,
		sessionCtx:          sCtx,
		sessionCancel:       sCancel,
		state:               StateIdle,
	}, nil
}

// ID returns the session's unique identifier.
func (s *Session) ID() string {
	return s.id
}

// State returns the session's current lifecycle state.
func (s *Session) State() State {
	s.mu.Lock()
	st := s.state
	s.mu.Unlock()

	return st
}

// Tools returns the session's tool registry (allowing dynamic tool registration).
func (s *Session) Tools() *tool.Registry {
	return s.tools
}

// History returns a shallow copy of the conversation history.
func (s *Session) History() []core.Message {
	s.mu.Lock()
	out := make([]core.Message, len(s.history))
	copy(out, s.history)
	s.mu.Unlock()

	return out
}

// SetHistory replaces the session's conversation history (useful when restoring
// a persisted session in an API or CLI).
func (s *Session) SetHistory(msgs []core.Message) {
	s.mu.Lock()
	s.history = make([]core.Message, len(msgs))
	copy(s.history, msgs)
	s.mu.Unlock()
}

// Steer enqueues additional user context to be injected at the next safe
// checkpoint (before the next model call or after in-flight tools finish)
// without cancelling the current step.
func (s *Session) Steer(msg core.Message) {
	s.mu.Lock()
	s.steeringQueue = append(s.steeringQueue, msg)
	s.mu.Unlock()
}

// Interrupt cancels the currently in-flight model call or tool execution and
// pauses the session cleanly so the caller can inspect state and call Resume.
func (s *Session) Interrupt(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.state != StateRunning {
		return
	}

	s.interruptMode = interruptPause
	s.interruptReason = reason
	if s.stepCancel != nil {
		s.stepCancel()
	}
}

// InterruptAndSteer cancels the currently in-flight model call or tool
// execution, injects msg into history (while keeping tool_use/tool_result
// invariants intact), and immediately continues the turn with the new context.
func (s *Session) InterruptAndSteer(msg core.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.steeringQueue = append(s.steeringQueue, msg)
	if s.state != StateRunning {
		return
	}

	s.interruptMode = interruptRedirect
	s.interruptReason = "redirected by user"
	if s.stepCancel != nil {
		s.stepCancel()
	}
}

// TrySteer atomically enqueues msg onto the steering queue if the session is
// currently running (optionally interrupting the active step) and returns true.
// If the session is not running, it does nothing and returns false.
func (s *Session) TrySteer(msg core.Message, interrupt bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.state != StateRunning {
		return false
	}

	s.steeringQueue = append(s.steeringQueue, msg)
	if interrupt {
		s.interruptMode = interruptRedirect
		s.interruptReason = "redirected by user"
		if s.stepCancel != nil {
			s.stepCancel()
		}
	}

	return true
}

// Stop permanently cancels the session and prevents further turns.
func (s *Session) Stop() {
	s.mu.Lock()
	s.state = StateStopped
	if s.stepCancel != nil {
		s.stepCancel()
	}
	s.mu.Unlock()

	s.sessionCancel()
}

// RunTurn appends userMsg to history and executes the agent loop until the
// model produces a final non-tool response, the session is interrupted/paused,
// or an error occurs.
func (s *Session) RunTurn(ctx context.Context, userMsg core.Message) (*TurnResult, error) {
	s.mu.Lock()
	switch s.state {
	case StateRunning:
		s.mu.Unlock()

		return nil, ErrSessionRunning
	case StateStopped:
		s.mu.Unlock()

		return nil, ErrSessionStopped
	}
	s.state = StateRunning
	s.interruptMode = interruptNone
	s.interruptReason = ""
	s.history = append(s.history, userMsg)
	s.mu.Unlock()

	return s.runLoop(ctx)
}

// Resume continues a paused session, optionally appending extraMsg first.
func (s *Session) Resume(ctx context.Context, extraMsg *core.Message) (*TurnResult, error) {
	s.mu.Lock()
	switch s.state {
	case StateRunning:
		s.mu.Unlock()

		return nil, ErrSessionRunning
	case StateStopped:
		s.mu.Unlock()

		return nil, ErrSessionStopped
	case StateIdle:
		s.mu.Unlock()

		return nil, ErrSessionNotPause
	}
	s.state = StateRunning
	s.interruptMode = interruptNone
	s.interruptReason = ""
	if extraMsg != nil {
		s.history = append(s.history, *extraMsg)
	}
	s.mu.Unlock()

	return s.runLoop(ctx)
}

func (s *Session) runLoop(parentCtx context.Context) (*TurnResult, error) {
	s.emit(parentCtx, core.Event{Type: core.EventTurnStarted})

	var (
		totalUsage core.Usage
		lastMsg    *core.Message
	)

	for step := 1; step <= s.maxSteps; step++ {
		if err := s.checkExternalCancellation(parentCtx); err != nil {
			s.finishNonPaused(err)

			return nil, err
		}

		// Drain any queued steering messages before calling the model.
		s.drainSteering(parentCtx, step)

		stepCtx, stepCancel := s.beginStep(parentCtx)

		resp, mctx, err := s.callModel(stepCtx, step)
		s.endStep(stepCancel)

		if err != nil {
			outcome, res := s.handleStepInterrupt(parentCtx, step, totalUsage, err)
			switch outcome {
			case interruptOutcomeContinue:
				continue
			case interruptOutcomePaused:
				return res, nil
			}
			s.emit(parentCtx, core.Event{Type: core.EventError, Step: step, Text: err.Error()})
			s.finishNonPaused(err)

			return nil, err
		}

		totalUsage.InputTokens += resp.Usage.InputTokens
		totalUsage.OutputTokens += resp.Usage.OutputTokens
		totalUsage.CachedTokens += resp.Usage.CachedTokens

		s.mu.Lock()
		s.lastUsage = resp.Usage
		s.history = append(s.history, resp.Message)
		s.mu.Unlock()

		mctx.Response = resp
		for _, mw := range s.middleware {
			if mwErr := mw.AfterModel(parentCtx, mctx); mwErr != nil {
				s.emit(parentCtx, core.Event{Type: core.EventError, Step: step, Text: mwErr.Error()})
				s.finishNonPaused(mwErr)

				return nil, mwErr
			}
		}

		msgCopy := resp.Message
		lastMsg = &msgCopy

		s.emit(parentCtx, core.Event{
			Type:    core.EventMessageCompleted,
			Step:    step,
			Message: &msgCopy,
			Usage:   &resp.Usage,
		})

		toolUses := resp.Message.ToolUses()
		if len(toolUses) == 0 {
			// Atomically check if steering arrived while the model was generating
			// before transitioning to StateIdle so TrySteer cannot race with turn end.
			s.mu.Lock()
			if len(s.steeringQueue) > 0 {
				s.mu.Unlock()
				s.drainSteering(parentCtx, step)

				continue
			}
			if s.state == StateRunning {
				s.state = StateIdle
			}
			s.mu.Unlock()

			s.emit(parentCtx, core.Event{
				Type:    core.EventTurnCompleted,
				Step:    step,
				Message: lastMsg,
				Usage:   &totalUsage,
			})

			return &TurnResult{
				State:        StateIdle,
				FinalMessage: lastMsg,
				Steps:        step,
				Usage:        totalUsage,
			}, nil
		}

		// Execute requested tool calls.
		stepCtx, stepCancel = s.beginStep(parentCtx)
		toolResultBlocks, toolErr := s.executeTools(stepCtx, step, toolUses)
		s.endStep(stepCancel)

		// Always append tool_result blocks (including synthetic interrupted results)
		// so provider conversation history invariants remain valid!
		if len(toolResultBlocks) > 0 {
			s.mu.Lock()
			s.history = append(s.history, core.Message{
				Role:   core.RoleUser,
				Blocks: toolResultBlocks,
			})
			s.mu.Unlock()
		}

		if toolErr != nil {
			outcome, res := s.handleStepInterrupt(parentCtx, step, totalUsage, toolErr)
			switch outcome {
			case interruptOutcomeContinue:
				continue
			case interruptOutcomePaused:
				return res, nil
			}
			s.emit(parentCtx, core.Event{Type: core.EventError, Step: step, Text: toolErr.Error()})
			s.finishNonPaused(toolErr)

			return nil, toolErr
		}
	}

	s.emit(parentCtx, core.Event{Type: core.EventWarning, Text: ErrMaxStepsReached.Error()})
	s.finishNonPaused(ErrMaxStepsReached)

	return &TurnResult{
		State:        StateIdle,
		FinalMessage: lastMsg,
		Steps:        s.maxSteps,
		Usage:        totalUsage,
	}, ErrMaxStepsReached
}

func (s *Session) callModel(stepCtx context.Context, step int) (*core.ModelResponse, *ModelCallContext, error) {
	req := &core.ModelRequest{
		System:      s.buildSystemPrompt(),
		Messages:    s.History(),
		Tools:       s.tools.Definitions(),
		ServerTools: s.serverTools,
	}

	s.mu.Lock()
	lastUsage := s.lastUsage
	s.mu.Unlock()

	mctx := &ModelCallContext{
		SessionID: s.id,
		Step:      step,
		Request:   req,
		LastUsage: lastUsage,
		SetHistory: func(msgs []core.Message) {
			s.SetHistory(msgs)
			req.Messages = s.History()
		},
	}

	for _, mw := range s.middleware {
		if err := mw.BeforeModel(stepCtx, mctx); err != nil {
			return nil, nil, err
		}
	}

	s.emit(stepCtx, core.Event{Type: core.EventModelRequestStarted, Step: step})

	var (
		resp *core.ModelResponse
		err  error
	)

	if s.streaming {
		ch, streamErr := s.provider.Stream(stepCtx, *req)
		if streamErr != nil {
			return nil, nil, streamErr
		}
		resp, err = provider.CollectStream(stepCtx, ch, func(ev core.StreamEvent) {
			switch ev.Type {
			case core.StreamEventTextDelta:
				s.emit(stepCtx, core.Event{Type: core.EventTextDelta, Step: step, Text: ev.Delta})
			case core.StreamEventThinkingDelta:
				s.emit(stepCtx, core.Event{Type: core.EventThinkingDelta, Step: step, Text: ev.Delta})
			}
		})
	} else {
		resp, err = s.provider.Generate(stepCtx, *req)
	}

	if err != nil {
		return nil, nil, err
	}

	return resp, mctx, nil
}

func (s *Session) executeTools(
	stepCtx context.Context,
	step int,
	calls []core.ToolUseBlock,
) ([]core.ContentBlock, error) {
	env := tool.Env{
		SessionID: s.id,
		WorkDir:   s.workDir,
		Sink:      s.sink,
		Approval:  s.approval,
		Values:    s.envValues,
	}

	// Emit ToolCallStarted and run BeforeTool middleware.
	for _, c := range calls {
		s.emit(stepCtx, core.Event{
			Type:       core.EventToolCallStarted,
			Step:       step,
			ToolCallID: c.ID,
			ToolName:   c.Name,
			ToolInput:  c.Input,
		})

		tctx := &ToolCallContext{SessionID: s.id, Step: step, Call: c}
		for _, mw := range s.middleware {
			if err := mw.BeforeTool(stepCtx, tctx); err != nil {
				// Synthesize error results for all calls so history stays valid.
				blocks := make([]core.ContentBlock, 0, len(calls))
				for _, pending := range calls {
					blocks = append(blocks, core.NewToolResultBlock(pending.ID, pending.Name, err.Error(), true))
				}

				return blocks, err
			}
		}
	}

	outcomes := s.executor.ExecuteBatch(stepCtx, env, calls)

	blocks := make([]core.ContentBlock, 0, len(outcomes))
	var firstFatal error

	for i := range outcomes {
		oc := &outcomes[i]

		tctx := &ToolCallContext{
			SessionID: s.id,
			Step:      step,
			Call:      oc.Call,
			Outcome:   oc,
		}
		for _, mw := range s.middleware {
			_ = mw.AfterTool(stepCtx, tctx)
		}

		resCopy := oc.Result.WithoutAttachmentData()
		s.emit(stepCtx, core.Event{
			Type:       core.EventToolCallCompleted,
			Step:       step,
			ToolCallID: oc.Call.ID,
			ToolName:   oc.Call.Name,
			ToolResult: &resCopy,
		})

		blocks = append(blocks, core.NewToolResultBlockWithAttachments(
			oc.Call.ID,
			oc.Call.Name,
			oc.Result.Content,
			oc.Result.IsError,
			oc.Result.Attachments,
		))

		if oc.Err != nil && firstFatal == nil {
			firstFatal = oc.Err
		}
	}

	return blocks, firstFatal
}

func (s *Session) buildSystemPrompt() string {
	var sections []string

	if base := strings.TrimSpace(s.systemPrompt); base != "" {
		sections = append(sections, base)
	}

	if s.projectInstructions != "" {
		sections = append(sections, s.projectInstructions)
	}

	if s.skills != nil {
		if skillSection := s.skills.FormatPromptSection(); skillSection != "" {
			sections = append(sections, skillSection)
		}
	}

	return strings.Join(sections, "\n\n")
}

func (s *Session) beginStep(parentCtx context.Context) (context.Context, context.CancelFunc) {
	combined, cancel := context.WithCancel(parentCtx)

	go func() {
		select {
		case <-s.sessionCtx.Done():
			cancel()
		case <-combined.Done():
		}
	}()

	s.mu.Lock()
	s.stepCancel = cancel
	// If an interrupt was already requested right before beginStep, trigger it immediately.
	if s.interruptMode != interruptNone {
		cancel()
	}
	s.mu.Unlock()

	return combined, cancel
}

func (s *Session) endStep(cancel context.CancelFunc) {
	s.mu.Lock()
	s.stepCancel = nil
	s.mu.Unlock()
	cancel()
}

func (s *Session) drainSteering(ctx context.Context, step int) bool {
	s.mu.Lock()
	if len(s.steeringQueue) == 0 {
		s.mu.Unlock()

		return false
	}
	queued := s.steeringQueue
	s.steeringQueue = nil
	s.history = append(s.history, queued...)
	s.mu.Unlock()

	for _, msg := range queued {
		s.emit(ctx, core.Event{
			Type: core.EventSteeringInjected,
			Step: step,
			Text: msg.Text(),
		})
	}

	return true
}

type interruptOutcome int

const (
	interruptOutcomeUnhandled interruptOutcome = iota
	interruptOutcomeContinue
	interruptOutcomePaused
)

func (s *Session) handleStepInterrupt(
	parentCtx context.Context,
	step int,
	usage core.Usage,
	stepErr error,
) (interruptOutcome, *TurnResult) {
	// If the caller's ctx or the whole session was cancelled, it's a hard stop, not a pause/redirect.
	if parentCtx.Err() != nil || s.sessionCtx.Err() != nil {
		return interruptOutcomeUnhandled, nil
	}

	if !errors.Is(stepErr, context.Canceled) {
		return interruptOutcomeUnhandled, nil
	}

	s.mu.Lock()
	mode := s.interruptMode
	reason := s.interruptReason
	s.interruptMode = interruptNone
	s.interruptReason = ""

	switch mode {
	case interruptRedirect:
		s.mu.Unlock()
		s.emit(parentCtx, core.Event{Type: core.EventInterrupted, Step: step, Text: reason})

		return interruptOutcomeContinue, nil
	case interruptPause:
		s.state = StatePaused
		s.mu.Unlock()

		s.emit(parentCtx, core.Event{Type: core.EventInterrupted, Step: step, Text: reason})
		s.emit(parentCtx, core.Event{Type: core.EventTurnPaused, Step: step, Text: reason})

		return interruptOutcomePaused, &TurnResult{
			State:       StatePaused,
			Steps:       step,
			Usage:       usage,
			Interrupted: true,
		}
	default:
		s.mu.Unlock()

		return interruptOutcomeUnhandled, nil
	}
}

func (s *Session) checkExternalCancellation(parentCtx context.Context) error {
	if s.sessionCtx.Err() != nil {
		return ErrSessionStopped
	}
	if parentCtx.Err() != nil {
		return parentCtx.Err()
	}

	return nil
}

func (s *Session) finishNonPaused(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.sessionCtx.Err() != nil || errors.Is(err, ErrSessionStopped) {
		s.state = StateStopped

		return
	}

	if s.state == StateRunning {
		s.state = StateIdle
	}
}

func (s *Session) emit(ctx context.Context, ev core.Event) {
	if s.sink == nil {
		return
	}
	ev.SessionID = s.id
	ev.Timestamp = time.Now().UTC()
	s.sink.Emit(ctx, ev)
}

func generateID(prefix string) string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])

	return fmt.Sprintf("%s_%s", prefix, hex.EncodeToString(buf[:]))
}

package sdk

import "errors"

// ToolExecutionChoice represents the user's decision when prompted to confirm a tool call.
type ToolExecutionChoice int

const (
	ToolExecutionUnknown ToolExecutionChoice = iota
	ToolExecutionYes
	ToolExecutionSkip
	ToolExecutionAbort
)

// ErrToolAborted is returned when the user chooses to abort tool execution
// (or provides an unknown confirmation choice).
// Unlike standard tool errors—which are sent back to the LLM as error tool_results—
// ErrToolAborted halts the turn immediately and bubbles out of RunTurn / Chat.
var ErrToolAborted = errors.New("tool execution aborted by user")

// ErrHandoffRequested is returned by the router handoff tool to signal that
// the current sub-agent's turn should end immediately after recording the tool
// result so control can transfer to the target sub-agent.
var ErrHandoffRequested = errors.New("agent requested handoff")

// ToolConfirmationDetail is an ordered key-value pair (or single line if Key is empty)
// describing what a tool is about to do.
type ToolConfirmationDetail struct {
	Key   string // Optional label, e.g. "repo", "pr", "branch"
	Value string // Value, e.g. "ls -la", "/path/to/file"
}

// ToolConfirmation describes a pending side-effecting tool action for user approval.
type ToolConfirmation struct {
	ToolName      string                   // e.g. "bash", "write_to_file", "delete_file", "git_checkout_pr", "browse_url"
	Prompt        string                   // e.g. "You are about to execute the following command:"
	AutoPrompt    string                   // e.g. "Executing command (auto-confirmed):"
	Details       []ToolConfirmationDetail // Ordered details to display under the prompt
	AutoConfirmed bool                     // True when require_confirmation is false
}

// IOAwareTool is an optional interface for tools that need to interact with the user
// (e.g. asking for execution confirmation or emitting warnings).
type IOAwareTool interface {
	SetIO(io IO)
}

// IO abstracts all interactive input and user-facing output for an AI agent session.
type IO interface {
	// --- Interactive Input ---

	// ChatStarted is called once when an interactive Chat() loop begins.
	ChatStarted()

	// ReadUserMessage prompts for and reads the next user message in an interactive session.
	// Returning ("", nil) signals the end of the conversation.
	ReadUserMessage() (string, error)

	// ConfirmTool notifies the user of a side-effecting tool action.
	// If conf.AutoConfirmed is true, the implementation should display the AutoPrompt
	// (if any) and return (ToolExecutionYes, nil) without blocking for input.
	// Otherwise, it should prompt the user and return their choice.
	ConfirmTool(conf ToolConfirmation) (ToolExecutionChoice, error)

	// --- Turn & Assistant Output ---

	// Usage reports token consumption for a completed model call.
	Usage(usage Usage)

	// Thinking outputs the model's reasoning block.
	Thinking(text string)

	// AssistantMessage outputs the model's text response.
	AssistantMessage(text string)

	// ImageSaved notifies the user that an inline image was written to disk.
	ImageSaved(fileName string)

	// Grounding outputs provider-side web search / URL context metadata.
	Grounding(metadata *GroundingMetadata)

	// ToolCall notifies the user that the model is invoking a local tool.
	ToolCall(name string, input map[string]any)

	// --- Lifecycle & Diagnostics ---

	// Compacting notifies the user that context compaction is running.
	Compacting(inputTokens, budget, evictedCount, totalCount int)

	// RouteHandoff notifies the user that RouterAI switched active sub-agents.
	RouteHandoff(from, to string, dropHistory bool)

	// Warn outputs a non-fatal warning (e.g. compaction failure, handoff limit).
	Warn(format string, args ...any)
}

// NoopIO is an IO implementation that discards all output and returns empty
// user messages. ConfirmTool succeeds only when AutoConfirmed is true;
// otherwise it returns ToolExecutionAbort.
type NoopIO struct{}

// NewNoopIO returns a new NoopIO instance.
func NewNoopIO() *NoopIO {
	return &NoopIO{}
}

func (n *NoopIO) ChatStarted() {}

func (n *NoopIO) ReadUserMessage() (string, error) {
	return "", nil
}

func (n *NoopIO) ConfirmTool(conf ToolConfirmation) (ToolExecutionChoice, error) {
	if conf.AutoConfirmed {
		return ToolExecutionYes, nil
	}

	return ToolExecutionAbort, nil
}

func (n *NoopIO) Usage(_ Usage) {}

func (n *NoopIO) Thinking(_ string) {}

func (n *NoopIO) AssistantMessage(_ string) {}

func (n *NoopIO) ImageSaved(_ string) {}

func (n *NoopIO) Grounding(_ *GroundingMetadata) {}

func (n *NoopIO) ToolCall(_ string, _ map[string]any) {}

func (n *NoopIO) Compacting(_, _, _, _ int) {}

func (n *NoopIO) RouteHandoff(_, _ string, _ bool) {}

func (n *NoopIO) Warn(_ string, _ ...any) {}

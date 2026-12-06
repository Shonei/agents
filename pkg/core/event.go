package core

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

// EventType identifies the kind of runtime event emitted by a Session.
type EventType string

const (
	EventTurnStarted           EventType = "turn_started"
	EventTurnCompleted         EventType = "turn_completed"
	EventTurnPaused            EventType = "turn_paused"
	EventModelRequestStarted   EventType = "model_request_started"
	EventTextDelta             EventType = "text_delta"
	EventThinkingDelta         EventType = "thinking_delta"
	EventMessageCompleted      EventType = "message_completed"
	EventToolCallStarted       EventType = "tool_call_started"
	EventToolApprovalRequested EventType = "tool_approval_requested"
	EventToolCallCompleted     EventType = "tool_call_completed"
	EventSteeringInjected      EventType = "steering_injected"
	EventInterrupted           EventType = "interrupted"
	EventCompacted             EventType = "compacted"
	EventSubagentSpawned       EventType = "subagent_spawned"
	EventSubagentStateChanged  EventType = "subagent_state_changed"
	EventSubagentMessage       EventType = "subagent_message"
	EventSubagentStopped       EventType = "subagent_stopped"
	EventSubagentEvent         EventType = "subagent_event"
	EventWarning               EventType = "warning"
	EventError                 EventType = "error"
)

// Event is a structured, JSON-serializable notification emitted by the runtime.
// Both CLI renderers and HTTP/SSE/WebSocket APIs consume this exact stream.
type Event struct {
	Type      EventType `json:"type"`
	SessionID string    `json:"session_id"`
	Timestamp time.Time `json:"timestamp"`
	Step      int       `json:"step,omitempty"`

	// Text / delta payload (TextDelta, ThinkingDelta, Warning, Error, SteeringInjected, Interrupted).
	Text string `json:"text,omitempty"`

	// Model completion payload.
	Message *Message `json:"message,omitempty"`
	Usage   *Usage   `json:"usage,omitempty"`

	// Tool execution payload.
	ToolCallID string          `json:"tool_call_id,omitempty"`
	ToolName   string          `json:"tool_name,omitempty"`
	ToolInput  json.RawMessage `json:"tool_input,omitempty"`
	ToolResult *ToolResult     `json:"tool_result,omitempty"`

	// Subagent forwarding / lifecycle payload.
	SubagentID    string `json:"subagent_id,omitempty"`
	SubagentRole  string `json:"subagent_role,omitempty"`
	SubagentState string `json:"subagent_state,omitempty"`
	Inner         *Event `json:"inner,omitempty"`

	// Extensible metadata for middleware / custom events.
	Metadata map[string]any `json:"metadata,omitempty"`
}

// EventSink receives runtime events from a Session.
type EventSink interface {
	Emit(ctx context.Context, event Event)
}

// EventSinkFunc adapts a plain function to EventSink.
type EventSinkFunc func(ctx context.Context, event Event)

// Emit calls f(ctx, event).
func (f EventSinkFunc) Emit(ctx context.Context, event Event) {
	if f != nil {
		f(ctx, event)
	}
}

// NoopSink discards all events.
type NoopSink struct{}

// Emit is a no-op.
func (NoopSink) Emit(context.Context, Event) {}

// MultiSink fans out every event to multiple sinks.
type MultiSink struct {
	mu    sync.RWMutex
	sinks []EventSink
}

// NewMultiSink creates a MultiSink with the given initial sinks.
func NewMultiSink(sinks ...EventSink) *MultiSink {
	filtered := make([]EventSink, 0, len(sinks))
	for _, s := range sinks {
		if s != nil {
			filtered = append(filtered, s)
		}
	}

	return &MultiSink{sinks: filtered}
}

// Add appends a sink to the fan-out list.
func (m *MultiSink) Add(sink EventSink) {
	if sink == nil {
		return
	}

	m.mu.Lock()
	m.sinks = append(m.sinks, sink)
	m.mu.Unlock()
}

// Emit forwards the event to all registered sinks.
func (m *MultiSink) Emit(ctx context.Context, event Event) {
	m.mu.RLock()
	snapshot := make([]EventSink, len(m.sinks))
	copy(snapshot, m.sinks)
	m.mu.RUnlock()

	for _, s := range snapshot {
		s.Emit(ctx, event)
	}
}

// ChanSink delivers events into a buffered channel without blocking the runtime
// when the consumer falls behind or the context is cancelled.
type ChanSink struct {
	mu     sync.RWMutex
	closed bool
	ch     chan Event
}

// NewChanSink creates a ChanSink with the given buffer capacity.
func NewChanSink(buffer int) *ChanSink {
	if buffer <= 0 {
		buffer = 64
	}

	return &ChanSink{ch: make(chan Event, buffer)}
}

// Events returns the read-only event channel.
func (c *ChanSink) Events() <-chan Event {
	return c.ch
}

// Emit sends the event to the channel without blocking if the buffer is full,
// the context is cancelled, or the sink has been closed.
func (c *ChanSink) Emit(ctx context.Context, event Event) {
	if ctx.Err() != nil {
		return
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	if c.closed {
		return
	}

	select {
	case c.ch <- event:
	default:
	}
}

// Close closes the underlying channel idempotently.
func (c *ChanSink) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !c.closed {
		c.closed = true
		close(c.ch)
	}
}

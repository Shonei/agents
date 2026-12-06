package provider

import (
	"context"
	"errors"

	"github.com/Shonei/agents/pkg/core"
)

// Provider is the minimal, context-aware interface implemented by every LLM backend.
type Provider interface {
	// Name returns the provider identifier (e.g. "gemini", "openrouter").
	Name() string

	// Model returns the default model configured for this provider instance.
	Model() string

	// Generate executes a single non-streaming completion request.
	Generate(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error)

	// Stream executes a streaming completion request. The returned channel emits
	// zero or more TextDelta / ThinkingDelta events followed by either a
	// StreamEventComplete (carrying the full aggregated ModelResponse) or a
	// StreamEventError, and is then closed.
	Stream(ctx context.Context, req core.ModelRequest) (<-chan core.StreamEvent, error)
}

// StreamFromGenerate adapts a synchronous Generate call into a Stream channel.
func StreamFromGenerate(
	ctx context.Context,
	fn func(context.Context) (*core.ModelResponse, error),
) <-chan core.StreamEvent {
	ch := make(chan core.StreamEvent, 4)

	go func() {
		defer close(ch)

		resp, err := fn(ctx)
		if err != nil {
			sendStreamEvent(ctx, ch, core.StreamEvent{Type: core.StreamEventError, Err: err})

			return
		}

		if thinking := resp.Message.Thinking(); thinking != "" {
			sendStreamEvent(ctx, ch, core.StreamEvent{
				Type:  core.StreamEventThinkingDelta,
				Delta: thinking,
			})
		}

		if text := resp.Message.Text(); text != "" {
			sendStreamEvent(ctx, ch, core.StreamEvent{
				Type:  core.StreamEventTextDelta,
				Delta: text,
			})
		}

		sendStreamEvent(ctx, ch, core.StreamEvent{
			Type:     core.StreamEventComplete,
			Response: resp,
		})
	}()

	return ch
}

// CollectStream consumes a StreamEvent channel, optionally forwarding deltas to
// onEvent, and returns the final ModelResponse or error.
func CollectStream(
	ctx context.Context,
	ch <-chan core.StreamEvent,
	onEvent func(core.StreamEvent),
) (*core.ModelResponse, error) {
	var final *core.ModelResponse

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case ev, ok := <-ch:
			if !ok {
				if final == nil {
					return nil, errors.New("provider stream closed without a complete response")
				}

				return final, nil
			}

			if ev.Type == core.StreamEventError {
				if ev.Err != nil {
					return nil, ev.Err
				}

				return nil, errors.New("provider stream emitted error event")
			}

			if onEvent != nil {
				onEvent(ev)
			}

			if ev.Type == core.StreamEventComplete && ev.Response != nil {
				final = ev.Response
			}
		}
	}
}

func sendStreamEvent(ctx context.Context, ch chan<- core.StreamEvent, ev core.StreamEvent) {
	select {
	case ch <- ev:
	case <-ctx.Done():
	}
}

package core

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChanSinkNonBlockingAndCloseSafe(t *testing.T) {
	sink := NewChanSink(1)

	// Emitting beyond capacity must not block.
	sink.Emit(context.Background(), Event{Type: EventTextDelta, Text: "first"})
	sink.Emit(context.Background(), Event{Type: EventTextDelta, Text: "dropped"})

	ev := <-sink.Events()
	require.Equal(t, "first", ev.Text)

	// Close is idempotent and subsequent Emit does not panic.
	sink.Close()
	sink.Close()
	require.NotPanics(t, func() {
		sink.Emit(context.Background(), Event{Type: EventTextDelta, Text: "after close"})
	})
}

package middleware

import (
	"context"
	"encoding/json"
	"io"
	"sync"

	"github.com/Shonei/agents/pkg/core"
)

// JSONLSink writes every runtime event as a single JSON line to an io.Writer.
// Useful for audit logs, structured tracing, or HTTP NDJSON streaming.
type JSONLSink struct {
	mu  sync.Mutex
	enc *json.Encoder
}

// NewJSONLSink creates a thread-safe JSONLSink writing to w.
func NewJSONLSink(w io.Writer) *JSONLSink {
	return &JSONLSink{enc: json.NewEncoder(w)}
}

// Emit serializes ev as one JSON line.
func (s *JSONLSink) Emit(_ context.Context, ev core.Event) {
	s.mu.Lock()
	_ = s.enc.Encode(ev)
	s.mu.Unlock()
}

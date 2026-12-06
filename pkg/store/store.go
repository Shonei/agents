package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/runtime"
)

// ErrNotFound is returned when a requested session does not exist.
var ErrNotFound = errors.New("session not found")

// SessionMeta holds lightweight metadata for listing and inspecting sessions.
type SessionMeta struct {
	ID              string         `json:"id"`
	Title           string         `json:"title,omitempty"`
	WorkDir         string         `json:"work_dir,omitempty"`
	Agent           string         `json:"agent,omitempty"`
	ParentSessionID string         `json:"parent_session_id,omitempty"`
	Provider        string         `json:"provider,omitempty"`
	Model           string         `json:"model,omitempty"`
	SystemPrompt    string         `json:"system_prompt,omitempty"`
	State           runtime.State  `json:"state,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	Metadata        map[string]any `json:"metadata,omitempty"`
}

// SessionRecord is the full persisted snapshot of a session (metadata + history).
type SessionRecord struct {
	Meta    SessionMeta    `json:"meta"`
	History []core.Message `json:"history"`
}

// Store persists session metadata, resumable conversation history, and append-only event logs.
type Store interface {
	SaveMeta(ctx context.Context, meta SessionMeta) error
	SaveHistory(ctx context.Context, sessionID string, history []core.Message) error
	LoadSession(ctx context.Context, sessionID string) (*SessionRecord, error)
	ListSessions(ctx context.Context) ([]SessionMeta, error)
	DeleteSession(ctx context.Context, sessionID string) error
	AppendEvent(ctx context.Context, sessionID string, ev core.Event) error
	LoadEvents(ctx context.Context, sessionID string) ([]core.Event, error)
}

// DefaultBaseDir returns the default agents data directory (~/agents).
func DefaultBaseDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}

	return filepath.Join(home, "agents")
}

// DefaultSessionsDir returns the default chat sessions directory (~/agents/sessions).
func DefaultSessionsDir() string {
	base := DefaultBaseDir()
	if base == "" {
		return ""
	}

	return filepath.Join(base, "sessions")
}

// NewEventSink returns a core.EventSink that appends every event to Store.
func NewEventSink(s Store) core.EventSink {
	return core.EventSinkFunc(func(ctx context.Context, ev core.Event) {
		if s == nil || ev.SessionID == "" {
			return
		}
		_ = s.AppendEvent(ctx, ev.SessionID, ev)
	})
}

// NewPersistenceMiddleware returns a runtime.Middleware that checkpoints session
// history after every model response so sessions remain resumable.
func NewPersistenceMiddleware(s Store, getHistory func() []core.Message) runtime.Middleware {
	return runtime.Hooks{
		OnAfterModel: func(ctx context.Context, mctx *runtime.ModelCallContext) error {
			if s == nil || getHistory == nil || mctx.SessionID == "" {
				return nil
			}

			return s.SaveHistory(ctx, mctx.SessionID, getHistory())
		},
	}
}

package store

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/Shonei/agents/pkg/core"
)

// MemoryStore is an in-memory Store implementation for tests and ephemeral sessions.
type MemoryStore struct {
	mu       sync.RWMutex
	sessions map[string]*SessionRecord
	events   map[string][]core.Event
}

// NewMemoryStore creates an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		sessions: make(map[string]*SessionRecord),
		events:   make(map[string][]core.Event),
	}
}

func (m *MemoryStore) SaveMeta(_ context.Context, meta SessionMeta) error {
	if err := validateSessionID(meta.ID); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now().UTC()
	if meta.CreatedAt.IsZero() {
		meta.CreatedAt = now
	}
	meta.UpdatedAt = now

	rec, ok := m.sessions[meta.ID]
	if !ok {
		rec = &SessionRecord{History: []core.Message{}}
		m.sessions[meta.ID] = rec
	}
	rec.Meta = meta

	return nil
}

func (m *MemoryStore) SaveHistory(_ context.Context, sessionID string, history []core.Message) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.sessions[sessionID]
	if !ok {
		now := time.Now().UTC()
		rec = &SessionRecord{
			Meta: SessionMeta{ID: sessionID, CreatedAt: now, UpdatedAt: now},
		}
		m.sessions[sessionID] = rec
	}

	cp := make([]core.Message, len(history))
	copy(cp, history)
	rec.History = cp
	rec.Meta.UpdatedAt = time.Now().UTC()

	return nil
}

func (m *MemoryStore) LoadSession(_ context.Context, sessionID string) (*SessionRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	rec, ok := m.sessions[sessionID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, sessionID)
	}

	histCopy := make([]core.Message, len(rec.History))
	copy(histCopy, rec.History)

	return &SessionRecord{
		Meta:    rec.Meta,
		History: histCopy,
	}, nil
}

func (m *MemoryStore) ListSessions(_ context.Context) ([]SessionMeta, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make([]SessionMeta, 0, len(m.sessions))
	for _, rec := range m.sessions {
		out = append(out, rec.Meta)
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}

		return out[i].ID < out[j].ID
	})

	return out, nil
}

func (m *MemoryStore) DeleteSession(_ context.Context, sessionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.sessions[sessionID]; !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, sessionID)
	}

	delete(m.sessions, sessionID)
	delete(m.events, sessionID)

	return nil
}

func (m *MemoryStore) AppendEvent(_ context.Context, sessionID string, ev core.Event) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}

	m.mu.Lock()
	m.events[sessionID] = append(m.events[sessionID], ev)
	m.mu.Unlock()

	return nil
}

func (m *MemoryStore) LoadEvents(_ context.Context, sessionID string) ([]core.Event, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	evs := m.events[sessionID]
	out := make([]core.Event, len(evs))
	copy(out, evs)

	return out, nil
}

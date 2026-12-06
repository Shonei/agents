package store

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Shonei/agents/pkg/core"
	"github.com/Shonei/agents/pkg/runtime"
)

func runStoreContractTests(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()

	meta := SessionMeta{
		ID:           "sess_1",
		Title:        "Refactor SDK",
		Provider:     "gemini",
		Model:        "gemini-test",
		SystemPrompt: "be concise",
		State:        runtime.StateIdle,
	}
	require.NoError(t, s.SaveMeta(ctx, meta))

	history := []core.Message{
		core.NewTextMessage(core.RoleUser, "hello"),
		core.NewTextMessage(core.RoleAssistant, "hi there"),
	}
	require.NoError(t, s.SaveHistory(ctx, "sess_1", history))

	sink := NewEventSink(s)
	sink.Emit(ctx, core.Event{
		Type:      core.EventTurnStarted,
		SessionID: "sess_1",
		Timestamp: time.Now().UTC(),
	})
	sink.Emit(ctx, core.Event{
		Type:      core.EventTurnCompleted,
		SessionID: "sess_1",
		Timestamp: time.Now().UTC(),
		Text:      "done",
	})

	rec, err := s.LoadSession(ctx, "sess_1")
	require.NoError(t, err)
	require.Equal(t, "Refactor SDK", rec.Meta.Title)
	require.Len(t, rec.History, 2)
	require.Equal(t, "hi there", rec.History[1].Text())

	events, err := s.LoadEvents(ctx, "sess_1")
	require.NoError(t, err)
	require.Len(t, events, 2)
	require.Equal(t, core.EventTurnStarted, events[0].Type)
	require.Equal(t, core.EventTurnCompleted, events[1].Type)

	list, err := s.ListSessions(ctx)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, "sess_1", list[0].ID)

	require.NoError(t, s.DeleteSession(ctx, "sess_1"))
	_, err = s.LoadSession(ctx, "sess_1")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestFileStore(t *testing.T) {
	fs, err := NewFileStore(t.TempDir())
	require.NoError(t, err)
	runStoreContractTests(t, fs)

	// Path traversal session IDs must be rejected.
	require.Error(t, fs.SaveMeta(context.Background(), SessionMeta{ID: "../escape"}))
}

func TestMemoryStore(t *testing.T) {
	runStoreContractTests(t, NewMemoryStore())
}

func TestPerDirectoryProjectStores(t *testing.T) {
	baseDir := t.TempDir()
	dirA := t.TempDir()
	dirB := t.TempDir()

	storeA, metaA, err := OpenForWorkDir(baseDir, dirA)
	require.NoError(t, err)
	require.NotEmpty(t, metaA.Slug)

	storeB, metaB, err := OpenForWorkDir(baseDir, dirB)
	require.NoError(t, err)
	require.NotEqual(t, metaA.Slug, metaB.Slug)

	ctx := context.Background()
	require.NoError(t, storeA.SaveMeta(ctx, SessionMeta{ID: "s_a", WorkDir: dirA, Title: "A"}))
	require.NoError(t, storeB.SaveMeta(ctx, SessionMeta{ID: "s_b", WorkDir: dirB, Title: "B"}))

	listA, err := storeA.ListSessions(ctx)
	require.NoError(t, err)
	require.Len(t, listA, 1)
	require.Equal(t, "s_a", listA[0].ID)

	listB, err := storeB.ListSessions(ctx)
	require.NoError(t, err)
	require.Len(t, listB, 1)
	require.Equal(t, "s_b", listB[0].ID)

	projects, err := ListAllProjects(baseDir)
	require.NoError(t, err)
	require.Len(t, projects, 2)
}

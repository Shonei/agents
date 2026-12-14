package store

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Shonei/agents/pkg/core"
)

const (
	metaFileName    = "meta.json"
	historyFileName = "history.json"
	eventsFileName  = "events.jsonl"
)

// FileStore stores each session as files under <baseDir>/<sessionID>/:
//   - meta.json
//   - history.json
//   - events.jsonl
type FileStore struct {
	baseDir string
	mu      sync.Mutex
}

// NewFileStore creates a FileStore rooted at baseDir (creating it if needed).
func NewFileStore(baseDir string) (*FileStore, error) {
	if strings.TrimSpace(baseDir) == "" {
		baseDir = DefaultSessionsDir()
	}
	if baseDir == "" {
		return nil, errors.New("sessions directory is required")
	}

	absDir, err := filepath.Abs(expandHome(baseDir))
	if err != nil {
		return nil, fmt.Errorf("resolve sessions dir: %w", err)
	}

	if err := os.MkdirAll(absDir, 0o750); err != nil {
		return nil, fmt.Errorf("create sessions dir %s: %w", absDir, err)
	}

	return &FileStore{baseDir: absDir}, nil
}

// BaseDir returns the resolved root directory where sessions are stored.
func (f *FileStore) BaseDir() string {
	return f.baseDir
}

// SessionDir returns the resolved directory path for a specific session ID.
func (f *FileStore) SessionDir(sessionID string) (string, error) {
	if err := validateSessionID(sessionID); err != nil {
		return "", err
	}

	return filepath.Join(f.baseDir, sessionID), nil
}

// SaveMeta writes session metadata atomically to meta.json.
func (f *FileStore) SaveMeta(_ context.Context, meta SessionMeta) error {
	if err := validateSessionID(meta.ID); err != nil {
		return err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	dir, err := f.ensureSessionDirLocked(meta.ID)
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	if meta.CreatedAt.IsZero() {
		meta.CreatedAt = now
	}
	meta.UpdatedAt = now

	return writeJSONAtomic(filepath.Join(dir, metaFileName), meta)
}

// SaveHistory writes conversation history atomically to history.json.
func (f *FileStore) SaveHistory(_ context.Context, sessionID string, history []core.Message) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	dir, err := f.ensureSessionDirLocked(sessionID)
	if err != nil {
		return err
	}

	if history == nil {
		history = []core.Message{}
	}

	if err := writeJSONAtomic(filepath.Join(dir, historyFileName), history); err != nil {
		return err
	}

	// Best-effort bump of UpdatedAt in meta.json if it exists.
	metaPath := filepath.Join(dir, metaFileName)
	if data, err := os.ReadFile(metaPath); err == nil { // #nosec G304 - validated sessionID under baseDir
		var meta SessionMeta
		if json.Unmarshal(data, &meta) == nil {
			meta.UpdatedAt = time.Now().UTC()
			_ = writeJSONAtomic(metaPath, meta)
		}
	}

	return nil
}

// LoadSession loads meta.json and history.json for sessionID.
func (f *FileStore) LoadSession(_ context.Context, sessionID string) (*SessionRecord, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	dir := filepath.Join(f.baseDir, sessionID)
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, sessionID)
		}

		return nil, err
	}

	rec := &SessionRecord{
		Meta:    SessionMeta{ID: sessionID},
		History: []core.Message{},
	}

	metaPath := filepath.Join(dir, metaFileName)
	if data, err := os.ReadFile(metaPath); err == nil { // #nosec G304 - validated sessionID under baseDir
		if err := json.Unmarshal(data, &rec.Meta); err != nil {
			return nil, fmt.Errorf("decode %s: %w", metaFileName, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	histPath := filepath.Join(dir, historyFileName)
	if data, err := os.ReadFile(histPath); err == nil { // #nosec G304 - validated sessionID under baseDir
		if err := json.Unmarshal(data, &rec.History); err != nil {
			return nil, fmt.Errorf("decode %s: %w", historyFileName, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	return rec, nil
}

// ListSessions returns metadata for all stored sessions sorted by UpdatedAt descending.
func (f *FileStore) ListSessions(_ context.Context) ([]SessionMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	entries, err := os.ReadDir(f.baseDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}

		return nil, fmt.Errorf("list sessions dir: %w", err)
	}

	out := make([]SessionMeta, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		metaPath := filepath.Join(f.baseDir, entry.Name(), metaFileName)
		data, readErr := os.ReadFile(metaPath) // #nosec G304 - entry.Name() is a single directory entry under baseDir
		if readErr != nil {
			continue
		}

		var meta SessionMeta
		if json.Unmarshal(data, &meta) != nil {
			continue
		}
		if meta.ID == "" {
			meta.ID = entry.Name()
		}
		out = append(out, meta)
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}

		return out[i].ID < out[j].ID
	})

	return out, nil
}

// DeleteSession removes the session directory and all its files.
func (f *FileStore) DeleteSession(_ context.Context, sessionID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	dir := filepath.Join(f.baseDir, sessionID)
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %s", ErrNotFound, sessionID)
		}

		return err
	}

	return os.RemoveAll(dir)
}

// AppendEvent appends a single JSON-encoded event line to events.jsonl.
func (f *FileStore) AppendEvent(_ context.Context, sessionID string, ev core.Event) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}

	line, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal event: %w", err)
	}
	line = append(line, '\n')

	f.mu.Lock()
	defer f.mu.Unlock()

	dir, err := f.ensureSessionDirLocked(sessionID)
	if err != nil {
		return err
	}

	evPath := filepath.Join(dir, eventsFileName)
	file, err := os.OpenFile(evPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) // #nosec G304 - validated sessionID under baseDir
	if err != nil {
		return fmt.Errorf("open events log: %w", err)
	}
	defer func() { _ = file.Close() }()

	if _, err := file.Write(line); err != nil {
		return fmt.Errorf("write event: %w", err)
	}

	return nil
}

// LoadEvents reads all events from events.jsonl for sessionID.
func (f *FileStore) LoadEvents(_ context.Context, sessionID string) ([]core.Event, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	evPath := filepath.Join(f.baseDir, sessionID, eventsFileName)
	file, err := os.Open(evPath) // #nosec G304 - validated sessionID under baseDir
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}

		return nil, fmt.Errorf("open events log: %w", err)
	}
	defer func() { _ = file.Close() }()

	var events []core.Event
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var ev core.Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		events = append(events, ev)
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan events log: %w", err)
	}

	return events, nil
}

func (f *FileStore) ensureSessionDirLocked(sessionID string) (string, error) {
	dir := filepath.Join(f.baseDir, sessionID)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("create session dir: %w", err)
	}

	return dir, nil
}

func writeJSONAtomic(targetPath string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal json: %w", err)
	}
	data = append(data, '\n')

	tmpPath := targetPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return fmt.Errorf("write temp file: %w", err)
	}

	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)

		return fmt.Errorf("rename temp file: %w", err)
	}

	return nil
}

func validateSessionID(id string) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("session ID is required")
	}
	if id == "." || id == ".." || strings.ContainsAny(id, `/\`) {
		return fmt.Errorf("invalid session ID %q", id)
	}

	return nil
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, p[2:])
		}
	}

	return p
}

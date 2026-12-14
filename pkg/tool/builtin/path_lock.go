package builtin

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

type pathLockEntry struct {
	mu   sync.Mutex
	refs int
}

var (
	pathLocksMu sync.Mutex
	pathLocks   = make(map[string]*pathLockEntry)
)

// lockPath acquires an exclusive in-process mutex for the normalized target path
// so concurrent tool calls (e.g. parallel str_replace_editor invocations on the
// same file) serialize cleanly without losing updates. Edits to distinct files
// still execute concurrently.
func lockPath(target string) func() {
	key := normalizeLockPath(target)

	pathLocksMu.Lock()
	entry, ok := pathLocks[key]
	if !ok {
		entry = &pathLockEntry{}
		pathLocks[key] = entry
	}
	entry.refs++
	pathLocksMu.Unlock()

	entry.mu.Lock()

	return func() {
		entry.mu.Unlock()

		pathLocksMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(pathLocks, key)
		}
		pathLocksMu.Unlock()
	}
}

func normalizeLockPath(p string) string {
	cleaned := filepath.Clean(p)
	if abs, err := filepath.Abs(cleaned); err == nil {
		return abs
	}

	return cleaned
}

// writeFileAtomic writes data to a temporary file in target's directory and
// renames it into place so concurrent readers never observe partial writes.
func writeFileAtomic(target string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".agents-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()

	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()

		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()

		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}

	if err := os.Rename(tmpPath, target); err != nil {
		return fmt.Errorf("rename temp file: %w", err)
	}
	cleanup = false

	return nil
}

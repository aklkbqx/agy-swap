package app

import (
	"os"
	"strings"
	"sync"
)

// FileFingerprint captures portable stat metadata used to gate file reloads
// and detect atomic renames without OS-specific filesystem watchers.
type FileFingerprint struct {
	Exists  bool
	ModNano int64
	Size    int64
	Ino     uint64
}

// StatFingerprint returns the current stat fingerprint of path. Missing or
// inaccessible paths return FileFingerprint{Exists: false}.
func StatFingerprint(path string) FileFingerprint {
	path = strings.TrimSpace(path)
	if path == "" {
		return FileFingerprint{}
	}
	info, err := os.Stat(path)
	if err != nil {
		return FileFingerprint{}
	}
	return FileFingerprint{
		Exists:  true,
		ModNano: info.ModTime().UnixNano(),
		Size:    info.Size(),
		Ino:     fileInode(info),
	}
}

// Equal reports whether two file fingerprints represent the same file state.
func (f FileFingerprint) Equal(other FileFingerprint) bool {
	return f == other
}

// MultiFileWatch tracks stat fingerprints across multiple files (for example
// accounts.json and quota-cache.json) and reports when any path changes.
type MultiFileWatch struct {
	mu    sync.Mutex
	paths []string
	last  []FileFingerprint
	seen  bool
}

// NewMultiFileWatch creates a watcher for the given non-empty paths.
func NewMultiFileWatch(paths ...string) *MultiFileWatch {
	clean := make([]string, 0, len(paths))
	for _, p := range paths {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			clean = append(clean, trimmed)
		}
	}
	return &MultiFileWatch{
		paths: clean,
		last:  make([]FileFingerprint, len(clean)),
	}
}

// Changed reports whether any watched path changed since the previous check.
// The first call primes the baseline fingerprints and returns false.
func (w *MultiFileWatch) Changed() bool {
	if w == nil || len(w.paths) == 0 {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	changed := false
	for i, p := range w.paths {
		fp := StatFingerprint(p)
		if w.seen && !fp.Equal(w.last[i]) {
			changed = true
		}
		w.last[i] = fp
	}
	if !w.seen {
		w.seen = true
		return false
	}
	return changed
}

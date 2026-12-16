package store

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAtomicWriteFileSyncOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested")
	target := filepath.Join(dir, "quota-cache.json")

	if err := AtomicWriteFileSyncOnly(target, []byte(`{"schema":1}`), 0o600); err != nil {
		t.Fatalf("initial AtomicWriteFileSyncOnly failed: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != `{"schema":1}` {
		t.Fatalf("read mismatch: %q err=%v", string(got), err)
	}
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(target)
		if statErr != nil {
			t.Fatalf("stat failed: %v", statErr)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected 0600 permissions, got %o", perm)
		}
	}

	if writeErr := AtomicWriteFileSyncOnly(target, []byte(`{"schema":1,"accounts":{}}`), 0o600); writeErr != nil {
		t.Fatalf("replace AtomicWriteFileSyncOnly failed: %v", writeErr)
	}
	got, err = os.ReadFile(target)
	if err != nil || string(got) != `{"schema":1,"accounts":{}}` {
		t.Fatalf("replaced read mismatch: %q err=%v", string(got), err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir failed: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".tmp.") || strings.HasSuffix(name, ".bak") {
			t.Fatalf("unexpected leftover or backup file: %s", name)
		}
	}
}

func TestTryAcquireFileLockReturnsErrLockBusy(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), ".busy.lock")
	lock1, err := TryAcquireFileLock(lockPath)
	if err != nil {
		t.Fatalf("first TryAcquireFileLock failed: %v", err)
	}
	defer func() { _ = lock1.Close() }()

	lock2, err := TryAcquireFileLock(lockPath)
	if lock2 != nil {
		_ = lock2.Close()
		t.Fatal("expected second TryAcquireFileLock to fail while lock is held")
	}
	if !errors.Is(err, ErrLockBusy) {
		t.Fatalf("expected ErrLockBusy, got %v", err)
	}

	if closeErr := lock1.Close(); closeErr != nil {
		t.Fatalf("close lock1 failed: %v", closeErr)
	}
	lock3, err := TryAcquireFileLock(lockPath)
	if err != nil {
		t.Fatalf("TryAcquireFileLock after release failed: %v", err)
	}
	_ = lock3.Close()
}

func TestAtomicWriteAppliesModeViaTempFileBeforeRename(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission mode test")
	}
	target := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(target, []byte(`old`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := AtomicWrite(target, []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatalf("AtomicWrite failed: %v", err)
	}
	info, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 on replaced target from temp file mode, got %o", info.Mode().Perm())
	}
}

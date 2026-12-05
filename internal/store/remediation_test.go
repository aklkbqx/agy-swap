package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAcquireFileLockAndTryAcquire(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "sub", "test.lock")

	lock, err := AcquireFileLock(lockPath)
	if err != nil {
		t.Fatalf("AcquireFileLock failed: %v", err)
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("expected lock file to exist: %v", err)
	}
	if _, err := TryAcquireFileLock(lockPath); err != ErrLockBusy {
		t.Fatalf("expected ErrLockBusy while lock held, got %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	lock2, err := TryAcquireFileLock(lockPath)
	if err != nil {
		t.Fatalf("TryAcquireFileLock after release failed: %v", err)
	}
	_ = lock2.Close()
}

func TestRestoreFilesDeterministicAndRollback(t *testing.T) {
	dir := t.TempDir()
	aPath := filepath.Join(dir, "a.txt")
	bPath := filepath.Join(dir, "b.txt")
	badParent := filepath.Join(dir, "notadir")
	cPath := filepath.Join(badParent, "c.txt")

	if err := os.WriteFile(aPath, []byte("cur-a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bPath, []byte("cur-b"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badParent, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}

	snap := FileSnapshot{
		aPath: []byte("old-a"),
		bPath: []byte("old-b"),
		cPath: []byte("old-c"),
	}
	if RestoreFiles(snap) {
		t.Fatal("expected RestoreFiles to fail when cPath parent is a file")
	}

	gotA, err := os.ReadFile(aPath)
	if err != nil || string(gotA) != "cur-a" {
		t.Fatalf("aPath rollback = %q, err=%v; want cur-a", string(gotA), err)
	}
	gotB, err := os.ReadFile(bPath)
	if err != nil || string(gotB) != "cur-b" {
		t.Fatalf("bPath rollback = %q, err=%v; want cur-b", string(gotB), err)
	}

	if !RestoreFiles(FileSnapshot{aPath: []byte("old-a"), bPath: nil}) {
		t.Fatal("expected RestoreFiles to succeed")
	}
	gotA, _ = os.ReadFile(aPath)
	if string(gotA) != "old-a" {
		t.Fatalf("aPath = %q, want old-a", string(gotA))
	}
	if _, err := os.Stat(bPath); !os.IsNotExist(err) {
		t.Fatalf("expected bPath to be removed, stat err=%v", err)
	}
}

package app

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestStatFingerprint(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.json")

	missing := StatFingerprint(path)
	if missing.Exists || missing.Size != 0 || missing.ModNano != 0 || missing.Ino != 0 {
		t.Fatalf("expected zero fingerprint for missing file, got %+v", missing)
	}
	if !missing.Equal(StatFingerprint("")) {
		t.Fatal("empty path should match missing fingerprint")
	}

	if err := os.WriteFile(path, []byte(`{"a":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fp1 := StatFingerprint(path)
	if !fp1.Exists || fp1.Size != 7 || fp1.ModNano == 0 {
		t.Fatalf("unexpected fingerprint for existing file: %+v", fp1)
	}
	if runtime.GOOS != "windows" && fp1.Ino == 0 {
		t.Fatalf("expected non-zero inode on %s, got %+v", runtime.GOOS, fp1)
	}
	if !fp1.Equal(StatFingerprint(path)) {
		t.Fatal("unchanged file fingerprint should be equal")
	}

	if err := os.WriteFile(path, []byte(`{"a":123}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fp2 := StatFingerprint(path)
	if fp1.Equal(fp2) {
		t.Fatalf("modified file fingerprint should differ: %+v vs %+v", fp1, fp2)
	}

	if runtime.GOOS != "windows" {
		// Same size and identical mtime after atomic replace must still differ by inode.
		fixedTime := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
		if err := os.Chtimes(path, fixedTime, fixedTime); err != nil {
			t.Fatal(err)
		}
		beforeReplace := StatFingerprint(path)
		if err := atomicWriteFileSyncOnly(path, []byte(`{"b":456}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, fixedTime, fixedTime); err != nil {
			t.Fatal(err)
		}
		afterReplace := StatFingerprint(path)
		if beforeReplace.Equal(afterReplace) {
			t.Fatalf("atomic rename with identical size+mtime must change inode: %+v vs %+v", beforeReplace, afterReplace)
		}
	}
}

func TestMultiFileWatchTracksCreateModifyDelete(t *testing.T) {
	dir := t.TempDir()
	accPath := filepath.Join(dir, "accounts.json")
	cachePath := filepath.Join(dir, "quota-cache.json")

	if err := os.WriteFile(accPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	watch := NewMultiFileWatch(accPath, cachePath)
	if watch.Changed() {
		t.Fatal("first Changed() call must prime and return false")
	}
	if watch.Changed() {
		t.Fatal("unchanged files must return false")
	}

	// Creating second file (previously missing) must report Changed() == true.
	if err := atomicWriteFileSyncOnly(cachePath, []byte(`{"schema":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !watch.Changed() {
		t.Fatal("creating quota-cache.json should trigger Changed()")
	}
	if watch.Changed() {
		t.Fatal("subsequent check without writes should return false")
	}

	// Updating first file must report Changed() == true.
	if err := atomicWrite(accPath, []byte(`{"a@example.com":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !watch.Changed() {
		t.Fatal("updating accounts.json should trigger Changed()")
	}
	if watch.Changed() {
		t.Fatal("subsequent check should return false")
	}

	// Removing second file must report Changed() == true.
	if err := os.Remove(cachePath); err != nil {
		t.Fatal(err)
	}
	if !watch.Changed() {
		t.Fatal("removing quota-cache.json should trigger Changed()")
	}
	if watch.Changed() {
		t.Fatal("check after removal should stabilize to false")
	}

	// Concurrent Changed() calls must be race-free.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_ = watch.Changed()
			}
		}()
	}
	wg.Wait()
}

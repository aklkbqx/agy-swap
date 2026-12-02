package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRefreshLockPathDeterministicAndNormalized(t *testing.T) {
	dir := t.TempDir()
	p1 := refreshLockPath(dir, "User@Example.COM")
	p2 := refreshLockPath(dir, "  user@example.com  ")
	if p1 != p2 {
		t.Fatalf("lock paths differed for normalized emails: %q vs %q", p1, p2)
	}
	base := filepath.Base(p1)
	if !strings.HasPrefix(base, ".refresh-") || !strings.HasSuffix(base, ".lock") {
		t.Fatalf("unexpected lock filename format: %q", base)
	}
	hashPart := strings.TrimSuffix(strings.TrimPrefix(base, ".refresh-"), ".lock")
	if len(hashPart) != 12 {
		t.Fatalf("expected 12 hex char hash, got %d (%q)", len(hashPart), hashPart)
	}
	p3 := refreshLockPath(dir, "other@example.com")
	if p1 == p3 {
		t.Fatalf("different emails collided on lock path: %q", p1)
	}
}

func TestRefreshLockAcquireWaitedAndPerEmailIsolation(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	// Uncontended acquire sets waited=false.
	lockA, waitedA, err := AcquireRefreshLock(ctx, dir, "a@example.com")
	if err != nil || lockA == nil || waitedA {
		t.Fatalf("first acquire failed: lock=%v waited=%v err=%v", lockA, waitedA, err)
	}

	// Different email acquires immediately with waited=false.
	lockB, waitedB, err := AcquireRefreshLock(ctx, dir, "b@example.com")
	if err != nil || lockB == nil || waitedB {
		t.Fatalf("other email should not contend: lock=%v waited=%v err=%v", lockB, waitedB, err)
	}
	_ = lockB.Close()

	// Non-blocking try on contended email returns (nil, false, nil).
	tryLock, ok, err := TryAcquireRefreshLock(dir, "A@Example.com")
	if err != nil || ok || tryLock != nil {
		t.Fatalf("expected busy try-lock, got lock=%v ok=%v err=%v", tryLock, ok, err)
	}

	// Contended waiter blocks until release and reports waited=true.
	type result struct {
		lock   *RefreshLock
		waited bool
		err    error
	}
	done := make(chan result, 1)
	go func() {
		l, w, e := AcquireRefreshLock(ctx, dir, "a@example.com")
		done <- result{lock: l, waited: w, err: e}
	}()

	select {
	case res := <-done:
		t.Fatalf("waiter acquired while lock was still held: %+v", res)
	case <-time.After(120 * time.Millisecond):
	}

	if err := lockA.Close(); err != nil {
		t.Fatalf("close lockA failed: %v", err)
	}
	// Double close and nil close must be safe no-ops.
	if err := lockA.Close(); err != nil {
		t.Fatalf("second close failed: %v", err)
	}
	if err := (*RefreshLock)(nil).Close(); err != nil {
		t.Fatalf("nil close failed: %v", err)
	}

	select {
	case res := <-done:
		if res.err != nil || res.lock == nil || !res.waited {
			t.Fatalf("expected contended acquire to succeed with waited=true, got %+v", res)
		}
		_ = res.lock.Close()
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for contended AcquireRefreshLock after release")
	}
}

func TestRefreshLockRespectsContextCancellation(t *testing.T) {
	dir := t.TempDir()
	holder, waited, err := AcquireRefreshLock(context.Background(), dir, "busy@example.com")
	if err != nil || waited {
		t.Fatalf("holder acquire failed: waited=%v err=%v", waited, err)
	}
	defer func() { _ = holder.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 140*time.Millisecond)
	defer cancel()
	got, waited2, err := AcquireRefreshLock(ctx, dir, "busy@example.com")
	if got != nil {
		_ = got.Close()
		t.Fatal("expected nil lock on timeout")
	}
	if !waited2 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected waited=true + DeadlineExceeded, got waited=%v err=%v", waited2, err)
	}
}

func TestRefreshLockRejectsEmptyInputs(t *testing.T) {
	if _, _, err := TryAcquireRefreshLock("", "a@example.com"); err == nil {
		t.Fatal("expected error for empty configDir")
	}
	if _, _, err := TryAcquireRefreshLock(t.TempDir(), "   "); err == nil {
		t.Fatal("expected error for empty email")
	}
}

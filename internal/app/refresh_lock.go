package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v2/internal/store"
)

const refreshLockPollInterval = 75 * time.Millisecond

// RefreshLock holds a cross-process kernel advisory lock for refreshing a single
// account email. The OS kernel automatically releases the lock if the holder crashes.
type RefreshLock struct {
	lock *fileLock
	path string
}

func refreshLockPath(configDir, email string) string {
	norm := normalizeEmail(email)
	if norm == "" {
		norm = strings.ToLower(strings.TrimSpace(email))
	}
	sum := sha256.Sum256([]byte(norm))
	return filepath.Join(configDir, ".refresh-"+hex.EncodeToString(sum[:6])+".lock")
}

// TryAcquireRefreshLock attempts to take the per-email refresh lock without waiting.
// Returns (nil, false, nil) when another process or goroutine holds the lock.
func TryAcquireRefreshLock(configDir, email string) (*RefreshLock, bool, error) {
	configDir = strings.TrimSpace(configDir)
	email = strings.TrimSpace(email)
	if configDir == "" {
		return nil, false, errors.New("refresh lock configDir is empty")
	}
	if email == "" {
		return nil, false, errors.New("refresh lock email is empty")
	}
	path := refreshLockPath(configDir, email)
	lock, err := tryAcquireFileLock(path)
	if err != nil {
		if errors.Is(err, store.ErrLockBusy) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return &RefreshLock{lock: lock, path: path}, true, nil
}

// AcquireRefreshLock obtains the per-email kernel advisory singleflight lock.
// If immediately available, waited is false. If contended, it polls every 75ms
// respecting ctx cancellation and returns waited=true once acquired so the caller
// can reload quota-cache.json and skip duplicate upstream HTTP calls.
func AcquireRefreshLock(ctx context.Context, configDir, email string) (*RefreshLock, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rl, ok, err := TryAcquireRefreshLock(configDir, email)
	if err != nil || ok {
		return rl, false, err
	}
	if err := ctx.Err(); err != nil {
		return nil, true, err
	}
	ticker := time.NewTicker(refreshLockPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, true, ctx.Err()
		case <-ticker.C:
			rl, ok, err := TryAcquireRefreshLock(configDir, email)
			if err != nil || ok {
				return rl, true, err
			}
		}
	}
}

// Close releases the underlying advisory file lock. Safe to call multiple times or on nil.
func (r *RefreshLock) Close() error {
	if r == nil || r.lock == nil {
		return nil
	}
	lock := r.lock
	r.lock = nil
	return lock.Close()
}

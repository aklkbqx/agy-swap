package app

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

func TestForgedLinksDoNotBlockSignedLink(t *testing.T) {
	origNow := autoSwapNow
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	autoSwapNow = func() time.Time { return now }
	t.Cleanup(func() { autoSwapNow = origNow })

	a, _, stderr := newPhaseTestApp(t)
	sec, err := hudipc.LoadOrCreateClickSecret(a.paths.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("a", 12)
	bucket := hudipc.ClickWindowBucket(now)
	forged := []string{
		hudipc.BuildClickURL("cancel", key, 0, bucket, strings.Repeat("b", 64)),
		"agy-swap://exec?k=" + key,
	}

	limited := false
	for i := range openURLRateLimitMax + 5 {
		stderr.Reset()
		if code := a.Run(context.Background(), []string{"_open-url", "--", forged[i%len(forged)]}); code == 0 {
			t.Fatalf("forged link %d was accepted", i)
		}
		limited = limited || strings.Contains(stderr.String(), "rate-limited")
	}
	if !limited {
		t.Fatal("forged links were never rate-limited")
	}

	signed := hudipc.BuildClickURL("cancel", key, 0, bucket, hudipc.SignClickToken(sec, "cancel", key, 0, bucket))
	stderr.Reset()
	if code := a.Run(context.Background(), []string{"_open-url", "--", signed}); code != 0 {
		t.Fatalf("signed link was blocked by forged ones: exit=%d stderr=%q", code, stderr.String())
	}
}

func TestConcurrentLinksAreAllCounted(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	for _, kind := range []string{openURLSigned, openURLRejected} {
		t.Run(fmt.Sprintf("kind=%s", kind), func(t *testing.T) {
			var allowed atomic.Int64
			var wg sync.WaitGroup
			for range openURLRateLimitMax * 3 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if allowOpenURLInvoke(dir, kind, now) {
						allowed.Add(1)
					}
				}()
			}
			wg.Wait()
			if got := allowed.Load(); got != openURLRateLimitMax {
				t.Fatalf("allowed %d concurrent links, want %d", got, openURLRateLimitMax)
			}
			if !allowOpenURLInvoke(dir, kind, now.Add(openURLRateLimitWindow+time.Second)) {
				t.Fatal("limit did not clear after the window")
			}
		})
	}
}

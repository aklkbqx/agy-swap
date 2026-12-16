package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

func TestSummarizeOAuthErrorBodySanitizesJSONAndRaw(t *testing.T) {
	jsonBody := `{"error":"invalid_grant\u001b[31m\r\n","error_description":"bad\u202etoken ` + strings.Repeat("a", 250) + `\u001b]8;;https://evil\u0007click\u001b]8;;\u0007"}`
	gotJSON := summarizeOAuthErrorBody([]byte(jsonBody))
	if strings.ContainsAny(gotJSON, "\x1b\r\n\x07") || strings.ContainsRune(gotJSON, '\u202e') || strings.Contains(gotJSON, "[31m") {
		t.Fatalf("JSON OAuth error leaked terminal control chars: %q", gotJSON)
	}
	if len(gotJSON) > 200 {
		t.Fatalf("JSON OAuth error exceeded 200 chars: len=%d", len(gotJSON))
	}

	rawBody := "\x1b[31mHTML\x1b[0m error\u202e " + strings.Repeat("z", 260)
	gotRaw := summarizeOAuthErrorBody([]byte(rawBody))
	if strings.ContainsAny(gotRaw, "\x1b\r\n") || strings.ContainsRune(gotRaw, '\u202e') || len(gotRaw) > 200 {
		t.Fatalf("raw OAuth error failed sanitization or cap: %q (len=%d)", gotRaw, len(gotRaw))
	}
}

func TestOpenURLRateLimitAndCrossProcessSignalGuard(t *testing.T) {
	origNow := autoSwapNow
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	autoSwapNow = func() time.Time { return now }
	t.Cleanup(func() { autoSwapNow = origNow })

	a, _, stderr := newPhaseTestApp(t)
	sec, err := hudipc.LoadOrCreateClickSecret(a.paths.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("a", 12)
	bucket := hudipc.ClickWindowBucket(now)
	sig := hudipc.SignClickToken(sec, "cancel", key, 0, bucket)
	uri := hudipc.BuildClickURL("cancel", key, 0, bucket, sig)

	hitRateLimit := false
	for i := 0; i < 25; i++ {
		stderr.Reset()
		code := a.Run(context.Background(), []string{"_open-url", "--", uri})
		if code != 0 && strings.Contains(stderr.String(), "rate-limited") {
			hitRateLimit = true
			break
		}
	}
	if !hitRateLimit {
		t.Fatal("expected _open-url burst >20 invocations to be rate-limited")
	}

	// Refuse SIGUSR1 to unrelated external process PID.
	if runtime.GOOS != "windows" {
		cmd := exec.Command("sleep", "5")
		if err := cmd.Start(); err == nil {
			defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
			if err := signalSupervisorManualSwitch(cmd.Process.Pid); err == nil {
				t.Fatal("expected signalSupervisorManualSwitch to refuse unrelated sleep process PID")
			}
		}
	}
}

func TestHUDClickSecretSymlinkRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink permissions differ on Windows")
	}
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside-secret")
	if err := os.WriteFile(outside, []byte(strings.Repeat("ab", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, hudipc.ClickSecretPath(dir)); err != nil {
		t.Fatal(err)
	}
	if _, err := hudipc.LoadClickSecret(dir); err == nil {
		t.Fatal("expected LoadClickSecret to reject symlink")
	}
	if _, err := hudipc.LoadOrCreateClickSecret(dir); err == nil {
		t.Fatal("expected LoadOrCreateClickSecret to reject symlink")
	}
}

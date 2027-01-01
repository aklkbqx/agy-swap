package app

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestUnifiedAccountShowsTheLimitsAgyReports(t *testing.T) {
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	out := []byte(`{"command":{"data":{"groups":[{"buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.48,"reset_time":"2027-01-01T20:53:37Z"},{"id":"3p-5h","remaining_fraction":1}]}]}}}`)
	flat := func() map[string]any {
		return map[string]any{"groups": []any{map[string]any{"id": "gemini", "buckets": []any{map[string]any{"window": "plan", "remaining_fraction": 1.0}}}}}
	}
	answer := agyUsageGroups(out, now)
	called := 0
	q := &QuotaService{agyUsage: func(context.Context, string, string) []any {
		called++
		return answer
	}}

	nonUnified := Account{"email": "legacy@example.test", "token_data": `{"token":{"access_token":"x"}}`}
	if got, usedFallback, err := q.withRealLimits(context.Background(), nonUnified, "legacy@example.test", flat()); err != nil || usedFallback || called != 0 || hasLimitWindow(got) {
		t.Fatalf("non-unified account must be untouched: called=%d fallback=%v err=%v got=%v", called, usedFallback, err, got)
	}

	missingToken := Account{"email": "missing@example.test"}
	if got, usedFallback, err := q.withRealLimits(context.Background(), missingToken, "missing@example.test", flat()); err == nil || usedFallback || got != nil {
		t.Fatalf("token lookup failure must return nil snapshot and err, got snap=%v fallback=%v err=%v", got, usedFallback, err)
	}

	account := Account{"email": "a@example.test", "token_data": `{"unified":true,"auth_method":"unified","token":{"access_token":"x"}}`}
	real, usedFallback, err := q.withRealLimits(context.Background(), account, "a@example.test", flat())
	if err != nil || usedFallback {
		t.Fatalf("unexpected fallback=%v err=%v", usedFallback, err)
	}
	bucket := getMap(getSlice(getMap(getSlice(real["groups"])[0])["buckets"])[0])
	if left, _ := getFloat(bucket["remaining_fraction"]); left != 0.48 || getString(bucket, "window") != "weekly" {
		t.Fatalf("limits of agy: %v", bucket)
	}

	answer = nil
	if got, fb, probeErr := q.withRealLimits(context.Background(), account, "a@example.test", flat()); probeErr != errUnifiedUsage || fb || got != nil {
		t.Fatalf("expected errUnifiedUsage when flat 100%% has no fallback, got err=%v fallback=%v snap=%v", probeErr, fb, got)
	}

	account["quota_snapshot"] = real
	got, usedFallback, err := q.withRealLimits(context.Background(), account, "a@example.test", flat())
	if err != nil || !usedFallback || !hasLimitWindow(got) {
		t.Fatalf("the last real limits are lost: %v fallback=%v err=%v", got, usedFallback, err)
	}
	got["mutated"] = true
	if _, leaked := real["mutated"]; leaked {
		t.Fatalf("fallback snapshot was not deep-copied")
	}
}

func TestReadAgyUsageTempHomeIsolationAndCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake agy runs on POSIX")
	}
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(t.TempDir(), "missing-runtime-dir"))
	t.Setenv("SHOULD_NOT_LEAK", "secret-env-value")
	for _, tc := range []struct {
		name      string
		exitCode  string
		wantGroup bool
	}{
		{name: "success", exitCode: "0", wantGroup: true},
		{name: "failure cleans temp home", exitCode: "1", wantGroup: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := filepath.Join(t.TempDir(), "probe.txt")
			fakeBin := filepath.Join(t.TempDir(), "agy")
			script := `#!/bin/sh
set -eu
mode="$(stat -c '%a' "$HOME" 2>/dev/null || stat -f '%Lp' "$HOME")"
markers="$(find "$HOME/.gemini" -maxdepth 4 -type f | sort | tr '\n' ',')"
printf 'HOME=%s\nMODE=%s\nDBUS=%s\nSKIP=%s\nNOUPD=%s\nLEAK=%s\nFILES=%s\n' "$HOME" "$mode" "${DBUS_SESSION_BUS_ADDRESS:-}" "${AGY_SWAP_SKIP_SYNC:-}" "${AGY_SWAP_NO_UPDATE_CHECK:-}" "${SHOULD_NOT_LEAK:-}" "$markers" > "` + record + `"
if [ "` + tc.exitCode + `" != "0" ]; then
  exit ` + tc.exitCode + `
fi
printf '%s\n' '{"command":{"data":{"groups":[{"buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.55,"reset_time":"2027-01-05T00:00:00Z"}]}]}}}'
`
			if err := os.WriteFile(fakeBin, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			tok := tokenBlob(t, "u@example.test", true, "r1", time.Time{})
			groups := readAgyUsageWithBin(context.Background(), fakeBin, tok, "u@example.test")
			if tc.wantGroup && len(groups) == 0 {
				t.Fatalf("expected groups from fake agy")
			}
			if !tc.wantGroup && len(groups) != 0 {
				t.Fatalf("expected nil groups on non-zero exit, got %v", groups)
			}
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			text := string(data)
			for _, want := range []string{
				"MODE=700",
				"DBUS=unix:path=/nonexistent",
				"SKIP=1",
				"NOUPD=1",
				"LEAK=\n",
				"antigravity-unified-session",
				"-unified-session",
				"antigravity-keyring-unavailable",
			} {
				if !strings.Contains(text, want) {
					t.Errorf("missing %q in probe env:\n%s", want, text)
				}
			}
			var recordedHome string
			for _, line := range strings.Split(text, "\n") {
				if strings.HasPrefix(line, "HOME=") {
					recordedHome = strings.TrimPrefix(line, "HOME=")
					break
				}
			}
			if recordedHome == "" {
				t.Fatalf("no HOME recorded:\n%s", text)
			}
			if _, err := os.Stat(recordedHome); !os.IsNotExist(err) {
				t.Fatalf("temp home %q survived probe: err=%v", recordedHome, err)
			}
		})
	}
}

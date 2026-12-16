package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

func TestClickDebugSnapshotFiltersAndClear(t *testing.T) {
	t.Setenv("AGY_SWAP_CLICK_DEBUG", "1")
	origNow := autoSwapNow
	origAlive := sessionProcessAliveFunc
	now := time.Date(2026, 12, 8, 17, 0, 0, 0, time.UTC)
	autoSwapNow = func() time.Time { return now }
	t.Cleanup(func() {
		autoSwapNow = origNow
		sessionProcessAliveFunc = origAlive
	})

	a, stdout, stderr := newPhaseTestApp(t)
	hudStateDir := t.TempDir()
	t.Setenv("AGY_STATUSLINE_STATE_DIR", hudStateDir)
	t.Setenv("AGY_SWAP_HANDLER_APP_DIR", t.TempDir())

	legacyPID := 66111
	freshPID := 66222
	sessionProcessAliveFunc = func(pid int) bool {
		return pid == legacyPID || pid == freshPID
	}

	if err := WriteSessionStateFile(a.paths, SessionStateRecord{
		PID:                  legacyPID,
		Account:              "legacy@example.invalid",
		State:                "active",
		CWD:                  "/tmp/legacy",
		SupportsManualSwitch: false,
	}); err != nil {
		t.Fatal(err)
	}
	if err := WriteSessionStateFile(a.paths, SessionStateRecord{
		PID:                  freshPID,
		Account:              "fresh@example.invalid",
		State:                "active",
		CWD:                  "/tmp/fresh",
		SupportsManualSwitch: true,
	}); err != nil {
		t.Fatal(err)
	}
	// Fresh session with a stale HitMap (>60s) should be surfaced clearly.
	if err := hudipc.WriteHitMap(hudStateDir, hudipc.HitMap{
		PID:         freshPID,
		Width:       120,
		TotalRows:   3,
		UpdatedAtMs: now.Add(-75 * time.Second).UnixMilli(),
		Targets: []hudipc.HitTarget{
			{Kind: "account", AccountKey: hudipc.AccountKey("other@example.invalid"), Alias: "Other", Status: "ready", RowFromBottom: 0, StartCol: 1, EndCol: 10},
		},
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := hudipc.LoadOrCreateClickSecret(a.paths.ConfigDir); err != nil {
		t.Fatal(err)
	}
	secretHexBytes, err := os.ReadFile(hudipc.ClickSecretPath(a.paths.ConfigDir))
	if err != nil {
		t.Fatal(err)
	}
	secretHex := strings.TrimSpace(string(secretHexBytes))

	hudipc.AppendClickDebugEvent(a.paths.ConfigDir, hudipc.ClickDebugEvent{
		PID:       901,
		SupPID:    legacyPID,
		Component: "url",
		Event:     "supervisor_check",
		Outcome:   "fallback_disk",
		Reason:    "legacy_supervisor_no_manual_switch",
	})
	hudipc.AppendClickDebugEvent(a.paths.ConfigDir, hudipc.ClickDebugEvent{
		PID:       freshPID,
		SupPID:    freshPID,
		Component: "pty",
		Event:     "click_press_miss",
		Outcome:   "miss",
		Reason:    "hitmap_stale",
	})

	// 1. Text report highlights LEGACY and STALE warnings without leaking secret hex.
	stdout.Reset()
	stderr.Reset()
	if code := a.Run(context.Background(), []string{"click-debug"}); code != 0 {
		t.Fatalf("click-debug text exit=%d stderr=%q", code, stderr.String())
	}
	outText := stdout.String()
	for _, want := range []string{
		"Click-to-Switch Diagnostic Snapshot",
		"LEGACY (restart tab)",
		"STALE (>60s)",
		"url/supervisor_check",
		"pty/click_press_miss",
	} {
		if !strings.Contains(outText, want) {
			t.Fatalf("expected %q in click-debug output:\n%s", want, outText)
		}
	}
	if strings.Contains(outText, secretHex) {
		t.Fatalf("click-debug output must NEVER contain raw click secret")
	}

	// 2. JSON output with --pid and --stage filters accurately.
	stdout.Reset()
	stderr.Reset()
	if code := a.Run(context.Background(), []string{"click-debug", "--json", "--pid", "66222", "--stage", "pty"}); code != 0 {
		t.Fatalf("click-debug json exit=%d stderr=%q", code, stderr.String())
	}
	var resp struct {
		OK   bool               `json:"ok"`
		Data clickDebugSnapshot `json:"data"`
	}
	if unmErr := json.Unmarshal(stdout.Bytes(), &resp); unmErr != nil {
		t.Fatalf("decode click-debug JSON: %v (%q)", unmErr, stdout.String())
	}
	if !resp.OK || len(resp.Data.LiveSessions) != 2 || len(resp.Data.Events) != 1 {
		t.Fatalf("unexpected filtered JSON snapshot: %+v", resp)
	}
	if resp.Data.Events[0].Reason != "hitmap_stale" || !resp.Data.ClickSecretExists {
		t.Fatalf("unexpected snapshot details: %+v", resp.Data)
	}
	if strings.Contains(stdout.String(), secretHex) {
		t.Fatalf("click-debug JSON must NEVER contain raw click secret")
	}

	// 3. --clear empties click-debug.jsonl cleanly.
	stdout.Reset()
	stderr.Reset()
	if code := a.Run(context.Background(), []string{"click-debug", "--clear", "--json"}); code != 0 {
		t.Fatalf("click-debug --clear exit=%d stderr=%q", code, stderr.String())
	}
	after, err := hudipc.ReadClickDebugEvents(a.paths.ConfigDir, hudipc.ClickDebugFilter{Limit: 10})
	if err != nil || len(after) != 0 {
		t.Fatalf("expected 0 events after --clear, got err=%v events=%+v", err, after)
	}
}

func TestResolveClickHandlerMtimeBundleExecutable(t *testing.T) {
	staleDirTime := time.Date(2026, 12, 7, 17, 13, 52, 0, time.UTC)

	cases := []struct {
		name      string
		installed bool
		isBundle  bool
		targetRel string
		mtime     time.Time
		want      string
	}{
		{
			name:      "cocoa executable inside bundle",
			installed: true,
			isBundle:  true,
			targetRel: filepath.Join("Contents", "MacOS", "AgySwapHandler"),
			mtime:     time.Date(2026, 12, 8, 18, 56, 57, 0, time.UTC),
			want:      "2026-12-08T18:56:57Z",
		},
		{
			name:      "applescript applet fallback inside bundle",
			installed: true,
			isBundle:  true,
			targetRel: filepath.Join("Contents", "MacOS", "applet"),
			mtime:     time.Date(2026, 12, 8, 19, 5, 0, 0, time.UTC),
			want:      "2026-12-08T19:05:00Z",
		},
		{
			name:      "regular desktop entry file",
			installed: true,
			isBundle:  false,
			targetRel: "agy-swap-handler.desktop",
			mtime:     time.Date(2026, 12, 8, 19, 10, 0, 0, time.UTC),
			want:      "2026-12-08T19:10:00Z",
		},
		{
			name:      "not installed returns empty",
			installed: false,
			isBundle:  false,
			targetRel: "AgySwapHandler.app",
			want:      "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			handlerPath := filepath.Join(root, tc.targetRel)
			targetFile := handlerPath
			if tc.isBundle {
				handlerPath = filepath.Join(root, "AgySwapHandler.app")
				targetFile = filepath.Join(handlerPath, tc.targetRel)
			}
			if tc.installed {
				if err := os.MkdirAll(filepath.Dir(targetFile), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(targetFile, []byte("handler"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(targetFile, tc.mtime, tc.mtime); err != nil {
					t.Fatal(err)
				}
				if tc.isBundle {
					// Backdate the .app directory after populating children so macOS/Linux keeps stale dir mtime.
					if err := os.Chtimes(handlerPath, staleDirTime, staleDirTime); err != nil {
						t.Fatal(err)
					}
				}
			}

			got := resolveClickHandlerMtime(ClickHandlerInfo{
				Installed: tc.installed,
				Path:      handlerPath,
			})
			if got != tc.want {
				t.Fatalf("resolveClickHandlerMtime(%+v) = %q, want %q", handlerPath, got, tc.want)
			}
		})
	}
}

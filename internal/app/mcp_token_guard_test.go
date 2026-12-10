package app

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMCPTokenGuardBlindIntegrityAndRTRSafety(t *testing.T) {
	origDelay := mcpGuardMissingRestatDelay
	origHook := mcpGuardBeforeDebounceHook
	t.Cleanup(func() {
		mcpGuardMissingRestatDelay = origDelay
		mcpGuardBeforeDebounceHook = origHook
	})
	mcpGuardMissingRestatDelay = 0
	mcpGuardBeforeDebounceHook = nil

	paths := testPaths(t)
	livePath := paths.MCPOAuthTokensPath()
	bakPath := paths.MCPOAuthTokensBackupPath()

	// 1. Neither live nor backup exists -> noop.
	res, err := SnapshotOrRestoreMCPOAuthTokens(paths, false)
	if err != nil || res.Action != MCPGuardNoop {
		t.Fatalf("empty state = (%+v, %v), want noop", res, err)
	}

	// 2. Valid non-empty JSON object is snapshotted atomically to LKG backup (0600).
	v1 := []byte(`{"synthetic_srv":{"access_token":"tok-v1","refresh_token":"rt-v1"}}`)
	if mkErr := os.MkdirAll(filepath.Dir(livePath), 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	if wErr := os.WriteFile(livePath, v1, 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	res, err = SnapshotOrRestoreMCPOAuthTokens(paths, false)
	if err != nil || res.Action != MCPGuardSnapshotted || res.LiveBytes != len(v1) || res.BackupBytes != len(v1) {
		t.Fatalf("initial snapshot = (%+v, %v), want snapshotted len=%d", res, err, len(v1))
	}
	gotBak, rErr := os.ReadFile(bakPath)
	if rErr != nil || !bytes.Equal(gotBak, v1) {
		t.Fatalf("backup mismatch: err=%v len=%d want=%d", rErr, len(gotBak), len(v1))
	}

	// 3. Re-running on identical valid live file returns unchanged without rewriting.
	res, err = SnapshotOrRestoreMCPOAuthTokens(paths, false)
	if err != nil || res.Action != MCPGuardUnchanged {
		t.Fatalf("unchanged snapshot = (%+v, %v), want unchanged", res, err)
	}

	// 4. RTR Safety Invariant: newer valid live file MUST NEVER be rolled back to older LKG backup;
	// instead LKG backup advances to the rotated token.
	v2 := []byte(`{"synthetic_srv":{"access_token":"tok-v2-rotated","refresh_token":"rt-v2-rotated"}}`)
	if wErr := os.WriteFile(livePath, v2, 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	res, err = SnapshotOrRestoreMCPOAuthTokens(paths, true)
	if err != nil || res.Action != MCPGuardSnapshotted {
		t.Fatalf("RTR rotation guard = (%+v, %v), want snapshotted", res, err)
	}
	gotLive, _ := os.ReadFile(livePath)
	gotBak, _ = os.ReadFile(bakPath)
	if !bytes.Equal(gotLive, v2) || !bytes.Equal(gotBak, v2) {
		t.Fatalf("RTR safety violated: live/backup must both hold v2 (liveLen=%d bakLen=%d want=%d)", len(gotLive), len(gotBak), len(v2))
	}

	// 5. Corrupt / truncated / 0-byte / null live files MUST restore from LKG backup once per backup version.
	// Valid empty JSON objects ({}) are handled separately and NEVER overwritten by LKG backup.
	corruptPayloads := [][]byte{
		{},
		[]byte(`null`),
		[]byte(`[]`),
		[]byte(`{"synthetic_srv":{"access_token":"trunc`),
	}
	for i, bad := range corruptPayloads {
		// Advance LKG backup to a unique valid version per iteration so each crash scenario
		// exercises a fresh 1-shot restore rather than tripping the repeat-restore circuit breaker.
		fresh := []byte(`{"synthetic_srv":{"access_token":"tok-v2-crash-case-` + string(rune('a'+i)) + `","refresh_token":"rt-v2"}}`)
		if wErr := os.WriteFile(livePath, fresh, 0o600); wErr != nil {
			t.Fatal(wErr)
		}
		if _, snapErr := SnapshotOrRestoreMCPOAuthTokens(paths, false); snapErr != nil {
			t.Fatal(snapErr)
		}
		if wErr := os.WriteFile(livePath, bad, 0o600); wErr != nil {
			t.Fatal(wErr)
		}
		res, err = SnapshotOrRestoreMCPOAuthTokens(paths, false)
		if err != nil || res.Action != MCPGuardRestored {
			t.Fatalf("case %d (len=%d): got (%+v, %v), want restored", i, len(bad), res, err)
		}
		restored, rLiveErr := os.ReadFile(livePath)
		if rLiveErr != nil || !bytes.Equal(restored, fresh) {
			t.Fatalf("case %d: live file not restored to fresh snapshot (err=%v len=%d)", i, rLiveErr, len(restored))
		}
	}
	// Restore v2 as baseline for steps 6-8.
	if wErr := os.WriteFile(livePath, v2, 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	if _, snapErr := SnapshotOrRestoreMCPOAuthTokens(paths, false); snapErr != nil {
		t.Fatal(snapErr)
	}

	// 6. Missing live file: allowMissingRestore=false does NOT restore; allowMissingRestore=true DOES restore after re-stat.
	if rmErr := os.Remove(livePath); rmErr != nil {
		t.Fatal(rmErr)
	}
	res, err = SnapshotOrRestoreMCPOAuthTokens(paths, false)
	if err != nil || res.Action != MCPGuardNoop {
		t.Fatalf("missing with allowMissingRestore=false: got (%+v, %v), want noop", res, err)
	}
	if _, statErr := os.Lstat(livePath); !os.IsNotExist(statErr) {
		t.Fatalf("expected live file to stay absent when allowMissingRestore=false")
	}

	res, err = SnapshotOrRestoreMCPOAuthTokens(paths, true)
	if err != nil || res.Action != MCPGuardRestored {
		t.Fatalf("missing with allowMissingRestore=true: got (%+v, %v), want restored", res, err)
	}
	restoredMissing, _ := os.ReadFile(livePath)
	if !bytes.Equal(restoredMissing, v2) {
		t.Fatalf("expected live restored to v2 after missing re-stat")
	}

	// 7. Transient missing mid-swap: if a newer valid file appears during the
	// debounce re-stat window, NEVER overwrite it with the older backup!
	v3 := []byte(`{"synthetic_srv":{"access_token":"tok-v3-reappeared","refresh_token":"rt-v3"}}`)
	if rmErr := os.Remove(livePath); rmErr != nil {
		t.Fatal(rmErr)
	}
	mcpGuardBeforeDebounceHook = func() {
		_ = atomicWrite(livePath, v3, 0o600)
	}
	res, err = SnapshotOrRestoreMCPOAuthTokens(paths, true)
	mcpGuardBeforeDebounceHook = nil
	if err != nil || res.Action != MCPGuardSnapshotted {
		t.Fatalf("transient reappear = (%+v, %v), want snapshotted", res, err)
	}
	gotLive, _ = os.ReadFile(livePath)
	if !bytes.Equal(gotLive, v3) {
		t.Fatalf("transiently reappeared v3 was overwritten!")
	}

	// 8. Transient O_TRUNC empty / partial corrupt write during concurrent RTR
	// refresh: debouncing before restore preserves the rotated v4/v5 token!
	v4 := []byte(`{"synthetic_srv":{"access_token":"tok-v4-rtr-empty","refresh_token":"rt-v4"}}`)
	if wErr := os.WriteFile(livePath, []byte{}, 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	mcpGuardBeforeDebounceHook = func() {
		_ = atomicWrite(livePath, v4, 0o600)
	}
	res, err = SnapshotOrRestoreMCPOAuthTokens(paths, false)
	mcpGuardBeforeDebounceHook = nil
	if err != nil || res.Action != MCPGuardSnapshotted {
		t.Fatalf("transient empty RTR write = (%+v, %v), want snapshotted", res, err)
	}
	gotLive, _ = os.ReadFile(livePath)
	gotBak, _ = os.ReadFile(bakPath)
	if !bytes.Equal(gotLive, v4) || !bytes.Equal(gotBak, v4) {
		t.Fatalf("transient empty RTR write was rolled back instead of advancing to v4")
	}

	v5 := []byte(`{"synthetic_srv":{"access_token":"tok-v5-rtr-corrupt","refresh_token":"rt-v5"}}`)
	if wErr := os.WriteFile(livePath, []byte(`{"synthetic_srv":{"access_token":"partial`), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	mcpGuardBeforeDebounceHook = func() {
		_ = atomicWrite(livePath, v5, 0o600)
	}
	res, err = SnapshotOrRestoreMCPOAuthTokens(paths, false)
	mcpGuardBeforeDebounceHook = nil
	if err != nil || res.Action != MCPGuardSnapshotted {
		t.Fatalf("transient partial-write RTR = (%+v, %v), want snapshotted", res, err)
	}
	gotLive, _ = os.ReadFile(livePath)
	gotBak, _ = os.ReadFile(bakPath)
	if !bytes.Equal(gotLive, v5) || !bytes.Equal(gotBak, v5) {
		t.Fatalf("transient partial RTR write was rolled back instead of advancing to v5")
	}
}

func TestMCPTokenGuardRejectsSymlinkAndOversizedFile(t *testing.T) {
	paths := testPaths(t)
	livePath := paths.MCPOAuthTokensPath()
	if err := os.MkdirAll(filepath.Dir(livePath), 0o700); err != nil {
		t.Fatal(err)
	}

	// Oversized (>1 MiB) live file must be rejected without snapshotting or leaking bytes.
	huge := make([]byte, maxMCPOAuthTokenBytes+128)
	huge[0] = '{'
	copy(huge[1:], `"a":"`)
	for i := 6; i < len(huge)-2; i++ {
		huge[i] = 'x'
	}
	huge[len(huge)-2] = '"'
	huge[len(huge)-1] = '}'
	if err := os.WriteFile(livePath, huge, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := SnapshotOrRestoreMCPOAuthTokens(paths, false)
	if err == nil || res.Action != MCPGuardSkipped {
		t.Fatalf("expected oversized file rejection, got (%+v, %v)", res, err)
	}
	if strings.Contains(err.Error(), "xxxx") {
		t.Fatalf("error message must never contain token content: %v", err)
	}

	// Symlink rejection (POSIX).
	if runtime.GOOS != "windows" {
		if rmErr := os.Remove(livePath); rmErr != nil {
			t.Fatal(rmErr)
		}
		target := filepath.Join(t.TempDir(), "real-target.json")
		if wErr := os.WriteFile(target, []byte(`{"k":"secret-do-not-follow"}`), 0o600); wErr != nil {
			t.Fatal(wErr)
		}
		if symErr := os.Symlink(target, livePath); symErr != nil {
			t.Fatal(symErr)
		}
		symRes, symCheckErr := SnapshotOrRestoreMCPOAuthTokens(paths, false)
		if symCheckErr == nil || symRes.Action != MCPGuardSkipped {
			t.Fatalf("expected symlink rejection, got (%+v, %v)", symRes, symCheckErr)
		}
		report := CheckMCPOAuthTokensHealth(paths)
		if report.Status != "error" || report.LiveState != "symlink" {
			t.Fatalf("expected symlink health error, got %+v", report)
		}
		if strings.Contains(report.Message, "secret-do-not-follow") {
			t.Fatalf("health report leaked file content: %+v", report)
		}
	}
}

func TestMCPTokenGuardHealthReadOnlyNeverMutates(t *testing.T) {
	paths := testPaths(t)
	livePath := paths.MCPOAuthTokensPath()
	bakPath := paths.MCPOAuthTokensBackupPath()
	if err := os.MkdirAll(filepath.Dir(livePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(bakPath), 0o700); err != nil {
		t.Fatal(err)
	}

	// Seed valid backup and empty ({}) live file; CheckMCPOAuthTokensHealth MUST report empty_object warning and NEVER mutate live file.
	if err := os.WriteFile(bakPath, []byte(`{"srv":{"access_token":"synthetic-lkg"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(livePath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	report := CheckMCPOAuthTokensHealth(paths)
	if report.Status != "warning" || report.LiveState != "empty_object" || report.BackupState != "valid" {
		t.Fatalf("unexpected empty_object health report: %+v", report)
	}
	if strings.Contains(report.Message, "synthetic-lkg") {
		t.Fatalf("health report leaked secret: %+v", report)
	}
	raw, err := os.ReadFile(livePath)
	if err != nil || string(raw) != "{}" {
		t.Fatalf("CheckMCPOAuthTokensHealth mutated live file: %q (err=%v)", string(raw), err)
	}

	// Genuine corrupt payload (truncated JSON) also reports warning without mutating live file.
	if wErr := os.WriteFile(livePath, []byte(`{"srv":`), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	corruptReport := CheckMCPOAuthTokensHealth(paths)
	if corruptReport.Status != "warning" || corruptReport.LiveState != "corrupt" || corruptReport.BackupState != "valid" {
		t.Fatalf("unexpected corrupt health report: %+v", corruptReport)
	}
	rawCorrupt, readErr := os.ReadFile(livePath)
	if readErr != nil || string(rawCorrupt) != `{"srv":` {
		t.Fatalf("CheckMCPOAuthTokensHealth mutated corrupt live file: %q (err=%v)", string(rawCorrupt), readErr)
	}
}

func TestMCPTokenGuardAdvancesLKGOnPartialEntryDropAndSurfacesHealthWarning(t *testing.T) {
	paths := testPaths(t)
	livePath := paths.MCPOAuthTokensPath()
	bakPath := paths.MCPOAuthTokensBackupPath()
	statePath := paths.MCPOAuthGuardStatePath()
	if err := os.MkdirAll(filepath.Dir(livePath), 0o700); err != nil {
		t.Fatal(err)
	}

	v2 := []byte(`{"https://mcp.notion.com/mcp":{"access_token":"secret-notion-a1","refresh_token":"rt-notion-1","nested":{"scope":"read"}},"https://mcp.tuhmo.com/mcp":{"access_token":"secret-tuhmo-b1","refresh_token":"rt-tuhmo-1"}}`)
	if err := os.WriteFile(livePath, v2, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := SnapshotOrRestoreMCPOAuthTokens(paths, false)
	if err != nil || res.Action != MCPGuardSnapshotted || res.LiveEntries != 2 || res.BackupEntries != 2 {
		t.Fatalf("initial 2-entry snapshot = (%+v, %v), want snapshotted with 2/2 entries", res, err)
	}

	// Partial drop ({notion, tuhmo} -> {tuhmo-rotated}) must advance LKG backup to rotated
	// Tuhmo RTR token so stale refresh_tokens are NEVER resurrected, while surfacing an entry-drop warning.
	partialRotated := []byte(`{"https://mcp.tuhmo.com/mcp":{"access_token":"secret-tuhmo-b2","refresh_token":"rt-tuhmo-2"}}`)
	if err = os.WriteFile(livePath, partialRotated, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = SnapshotOrRestoreMCPOAuthTokens(paths, false)
	if err != nil || res.Action != MCPGuardSnapshotted || res.Reason != "entry_count_drop_advanced" {
		t.Fatalf("partial entry drop = (%+v, %v), want snapshotted reason=entry_count_drop_advanced", res, err)
	}
	if res.LiveEntries != 1 || res.BackupEntries != 1 {
		t.Fatalf("partial entry drop counts = (%d, %d), want (1, 1)", res.LiveEntries, res.BackupEntries)
	}
	gotLive, _ := os.ReadFile(livePath)
	gotBak, _ := os.ReadFile(bakPath)
	if !bytes.Equal(gotLive, partialRotated) {
		t.Fatalf("partial drop violated RTR invariant: live overwritten")
	}
	if !bytes.Equal(gotBak, partialRotated) {
		t.Fatalf("partial drop froze LKG backup instead of advancing to rotated RTR token")
	}

	report := CheckMCPOAuthTokensHealth(paths)
	if report.Status != "warning" || report.LiveState != "valid" || report.BackupState != "valid" {
		t.Fatalf("partial drop health = %+v, want status=warning live=valid backup=valid", report)
	}
	if report.LiveEntries != 1 || report.BackupEntries != 1 || !strings.Contains(report.Message, "2 -> 1") {
		t.Fatalf("partial drop health unexpected: %+v", report)
	}

	// Equal-count 1 -> 1 key replacement while still degraded below 2 entries MUST preserve the 2 -> 1 warning.
	swappedOne := []byte(`{"https://mcp.other.example/mcp":{"access_token":"secret-other-c0"}}`)
	if err = os.WriteFile(livePath, swappedOne, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = SnapshotOrRestoreMCPOAuthTokens(paths, false)
	if err != nil || res.Action != MCPGuardSnapshotted || res.Reason != "key_set_changed_advanced" {
		t.Fatalf("degraded 1->1 swap = (%+v, %v), want snapshotted reason=key_set_changed_advanced", res, err)
	}
	report = CheckMCPOAuthTokensHealth(paths)
	if report.Status != "warning" || !strings.Contains(report.Message, "2 -> 1") {
		t.Fatalf("degraded 1->1 swap lost 2 -> 1 drop warning: %+v", report)
	}
	stateBytes, _ := os.ReadFile(statePath)
	for _, forbidden := range []string{"notion", "tuhmo", "secret-", "rt-"} {
		if strings.Contains(strings.ToLower(report.Message), forbidden) {
			t.Fatalf("health report leaked key or token fragment %q: %+v", forbidden, report)
		}
		if strings.Contains(strings.ToLower(string(stateBytes)), forbidden) {
			t.Fatalf("guard state leaked key or token fragment %q: %s", forbidden, string(stateBytes))
		}
	}

	// Re-authenticating back to 2+ entries clears the entry-drop warning cleanly.
	reauthed := []byte(`{"https://mcp.notion.com/mcp":{"access_token":"secret-notion-a2","refresh_token":"rt-notion-2"},"https://mcp.tuhmo.com/mcp":{"access_token":"secret-tuhmo-b3","refresh_token":"rt-tuhmo-3"}}`)
	if err = os.WriteFile(livePath, reauthed, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = SnapshotOrRestoreMCPOAuthTokens(paths, false)
	if err != nil || res.Action != MCPGuardSnapshotted || res.LiveEntries != 2 || res.BackupEntries != 2 {
		t.Fatalf("recovery snapshot = (%+v, %v), want snapshotted 2/2 entries", res, err)
	}
	gotBak, _ = os.ReadFile(bakPath)
	if !bytes.Equal(gotBak, reauthed) {
		t.Fatalf("recovery did not advance LKG backup")
	}
	report = CheckMCPOAuthTokensHealth(paths)
	if report.Status != "ok" || report.LiveEntries != 2 || report.BackupEntries != 2 {
		t.Fatalf("post-recovery health = %+v, want ok with 2/2 entries", report)
	}

	// Equal-count key replacement ({notion, tuhmo} -> {tuhmo, other}) must also advance LKG
	// without emitting a false drop warning.
	replaced := []byte(`{"https://mcp.tuhmo.com/mcp":{"access_token":"secret-tuhmo-b4","refresh_token":"rt-tuhmo-4"},"https://mcp.other.example/mcp":{"access_token":"secret-other-c1"}}`)
	if err = os.WriteFile(livePath, replaced, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = SnapshotOrRestoreMCPOAuthTokens(paths, false)
	if err != nil || res.Action != MCPGuardSnapshotted || res.Reason != "key_set_changed_advanced" {
		t.Fatalf("equal-count key replacement = (%+v, %v), want snapshotted reason=key_set_changed_advanced", res, err)
	}
	gotBak, _ = os.ReadFile(bakPath)
	if !bytes.Equal(gotBak, replaced) {
		t.Fatalf("equal-count key replacement did not advance LKG backup")
	}
	report = CheckMCPOAuthTokensHealth(paths)
	if report.Status != "ok" {
		t.Fatalf("equal-count healthy swap = %+v, want status=ok", report)
	}
}

func TestMCPTokenGuardEmptyObjectNeverRestoresAndPrunesStaleLKG(t *testing.T) {
	origDelay := mcpGuardMissingRestatDelay
	origHook := mcpGuardBeforeDebounceHook
	t.Cleanup(func() {
		mcpGuardMissingRestatDelay = origDelay
		mcpGuardBeforeDebounceHook = origHook
	})
	mcpGuardMissingRestatDelay = 0
	mcpGuardBeforeDebounceHook = nil

	for _, emptyPayload := range [][]byte{[]byte(`{}`), []byte(`{   }`), []byte("{\n\t}")} {
		for _, allowMissing := range []bool{false, true} {
			paths := testPaths(t)
			livePath := paths.MCPOAuthTokensPath()
			bakPath := paths.MCPOAuthTokensBackupPath()
			if err := os.MkdirAll(filepath.Dir(livePath), 0o700); err != nil {
				t.Fatal(err)
			}
			v1 := []byte(`{"notion":{"access_token":"secret-v1","refresh_token":"rt-v1"}}`)
			if err := os.WriteFile(livePath, v1, 0o600); err != nil {
				t.Fatal(err)
			}
			if res, err := SnapshotOrRestoreMCPOAuthTokens(paths, false); err != nil || res.Action != MCPGuardSnapshotted {
				t.Fatalf("seed snapshot = (%+v, %v)", res, err)
			}

			// Simulate agy intentionally clearing revoked/disconnected tokens to {}.
			if err := os.WriteFile(livePath, emptyPayload, 0o600); err != nil {
				t.Fatal(err)
			}
			res, err := SnapshotOrRestoreMCPOAuthTokens(paths, allowMissing)
			if err != nil || res.Action != MCPGuardPrunedStale || res.Reason != "live_empty_object" {
				t.Fatalf("empty object guard (allowMissing=%v) = (%+v, %v), want pruned_stale_backup reason=live_empty_object", allowMissing, res, err)
			}
			gotLive, rErr := os.ReadFile(livePath)
			if rErr != nil || !bytes.Equal(gotLive, emptyPayload) {
				t.Fatalf("empty object overwritten! got=%q err=%v", string(gotLive), rErr)
			}
			if _, statErr := os.Lstat(bakPath); !os.IsNotExist(statErr) {
				t.Fatalf("expected stale LKG backup pruned, statErr=%v", statErr)
			}

			// Subsequent run must be a no-op and health must be ok.
			res2, err2 := SnapshotOrRestoreMCPOAuthTokens(paths, allowMissing)
			if err2 != nil || res2.Action != MCPGuardNoop {
				t.Fatalf("subsequent empty object call = (%+v, %v), want noop", res2, err2)
			}
			report := CheckMCPOAuthTokensHealth(paths)
			if report.Status != "ok" || report.LiveState != "empty_object" {
				t.Fatalf("empty object post-prune health = %+v, want status=ok live_state=empty_object", report)
			}
		}
	}

	// Debounce safety: if live is {} initially and a valid token appears during debounce,
	// snapshot the new valid token rather than pruning.
	paths := testPaths(t)
	livePath := paths.MCPOAuthTokensPath()
	bakPath := paths.MCPOAuthTokensBackupPath()
	if err := os.MkdirAll(filepath.Dir(livePath), 0o700); err != nil {
		t.Fatal(err)
	}
	oldValid := []byte(`{"notion":{"access_token":"old-tok"}}`)
	newValid := []byte(`{"notion":{"access_token":"new-tok"}}`)
	if err := os.WriteFile(livePath, oldValid, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SnapshotOrRestoreMCPOAuthTokens(paths, false); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(livePath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mcpGuardBeforeDebounceHook = func() {
		_ = atomicWrite(livePath, newValid, 0o600)
	}
	res, err := SnapshotOrRestoreMCPOAuthTokens(paths, false)
	mcpGuardBeforeDebounceHook = nil
	if err != nil || res.Action != MCPGuardSnapshotted {
		t.Fatalf("debounce empty->valid = (%+v, %v), want snapshotted", res, err)
	}
	gotBak, _ := os.ReadFile(bakPath)
	if !bytes.Equal(gotBak, newValid) {
		t.Fatalf("expected LKG backup updated to newValid after debounce reappear")
	}
}

func TestMCPTokenGuardOneShotRestoreCircuitBreaker(t *testing.T) {
	origDelay := mcpGuardMissingRestatDelay
	origHook := mcpGuardBeforeDebounceHook
	t.Cleanup(func() {
		mcpGuardMissingRestatDelay = origDelay
		mcpGuardBeforeDebounceHook = origHook
	})
	mcpGuardMissingRestatDelay = 0
	mcpGuardBeforeDebounceHook = nil

	paths := testPaths(t)
	livePath := paths.MCPOAuthTokensPath()
	bakPath := paths.MCPOAuthTokensBackupPath()
	statePath := paths.MCPOAuthGuardStatePath()
	if err := os.MkdirAll(filepath.Dir(livePath), 0o700); err != nil {
		t.Fatal(err)
	}

	v1 := []byte(`{"tuhmo":{"access_token":"secret-tuhmo-v1","refresh_token":"rt-tuhmo-v1"}}`)
	if err := os.WriteFile(livePath, v1, 0o600); err != nil {
		t.Fatal(err)
	}
	if res, err := SnapshotOrRestoreMCPOAuthTokens(paths, false); err != nil || res.Action != MCPGuardSnapshotted {
		t.Fatalf("seed v1 = (%+v, %v)", res, err)
	}

	// First crash (0-byte): restores v1 once and records last_restored_sha256.
	if err := os.WriteFile(livePath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := SnapshotOrRestoreMCPOAuthTokens(paths, false)
	if err != nil || res.Action != MCPGuardRestored {
		t.Fatalf("first crash restore = (%+v, %v), want restored", res, err)
	}
	gotLive, _ := os.ReadFile(livePath)
	if !bytes.Equal(gotLive, v1) {
		t.Fatalf("first crash did not restore v1")
	}
	stateRaw, sErr := os.ReadFile(statePath)
	if sErr != nil || !strings.Contains(string(stateRaw), "last_restored_sha256") {
		t.Fatalf("expected guard state with last_restored_sha256, err=%v raw=%q", sErr, string(stateRaw))
	}
	for _, forbidden := range []string{"tuhmo", "secret-", "rt-"} {
		if strings.Contains(strings.ToLower(string(stateRaw)), forbidden) {
			t.Fatalf("guard state leaked secret/key %q: %s", forbidden, string(stateRaw))
		}
	}

	// Second crash with same backup hash (no new valid snapshot in between):
	// breaker must trip, NOT restore dead backup again, and prune stale LKG backup.
	if err := os.WriteFile(livePath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	res2, err2 := SnapshotOrRestoreMCPOAuthTokens(paths, false)
	if err2 != nil || res2.Action != MCPGuardPrunedStale || res2.Reason != "restore_breaker_tripped" {
		t.Fatalf("second crash breaker = (%+v, %v), want pruned_stale_backup reason=restore_breaker_tripped", res2, err2)
	}
	if gotAfter, _ := os.ReadFile(livePath); len(gotAfter) != 0 {
		t.Fatalf("breaker failed to stop second restore: live has %d bytes", len(gotAfter))
	}
	if _, statErr := os.Lstat(bakPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale backup pruned when breaker tripped, statErr=%v", statErr)
	}

	// A new valid snapshot (v2) resets the breaker so a subsequent crash can restore v2 once.
	v2 := []byte(`{"tuhmo":{"access_token":"secret-tuhmo-v2","refresh_token":"rt-tuhmo-v2"}}`)
	if err := os.WriteFile(livePath, v2, 0o600); err != nil {
		t.Fatal(err)
	}
	if res3, err3 := SnapshotOrRestoreMCPOAuthTokens(paths, false); err3 != nil || res3.Action != MCPGuardSnapshotted {
		t.Fatalf("new valid snapshot v2 = (%+v, %v)", res3, err3)
	}
	if err := os.WriteFile(livePath, []byte(`{"tuhmo":`), 0o600); err != nil {
		t.Fatal(err)
	}
	res4, err4 := SnapshotOrRestoreMCPOAuthTokens(paths, false)
	if err4 != nil || res4.Action != MCPGuardRestored {
		t.Fatalf("post-reset first crash restore = (%+v, %v), want restored", res4, err4)
	}
	if gotV2, _ := os.ReadFile(livePath); !bytes.Equal(gotV2, v2) {
		t.Fatalf("post-reset restore did not restore v2")
	}

	// Partial Paths without ConfigDir/MCPOAuthGuardState must still derive state next to backupPath
	// so the 1-shot breaker cannot be silently bypassed.
	partialDir := t.TempDir()
	partialPaths := Paths{
		MCPOAuthTokens:       filepath.Join(partialDir, "live.json"),
		MCPOAuthTokensBackup: filepath.Join(partialDir, "lkg.bak"),
		MCPOAuthGuardLock:    filepath.Join(partialDir, "guard.lock"),
	}
	if err := os.WriteFile(partialPaths.MCPOAuthTokens, v1, 0o600); err != nil {
		t.Fatal(err)
	}
	if resP1, errP1 := SnapshotOrRestoreMCPOAuthTokens(partialPaths, false); errP1 != nil || resP1.Action != MCPGuardSnapshotted {
		t.Fatalf("partial paths seed = (%+v, %v)", resP1, errP1)
	}
	if err := os.WriteFile(partialPaths.MCPOAuthTokens, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if resP2, errP2 := SnapshotOrRestoreMCPOAuthTokens(partialPaths, false); errP2 != nil || resP2.Action != MCPGuardRestored {
		t.Fatalf("partial paths first restore = (%+v, %v)", resP2, errP2)
	}
	if err := os.WriteFile(partialPaths.MCPOAuthTokens, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if resP3, errP3 := SnapshotOrRestoreMCPOAuthTokens(partialPaths, false); errP3 != nil || resP3.Action != MCPGuardPrunedStale || resP3.Reason != "restore_breaker_tripped" {
		t.Fatalf("partial paths second crash = (%+v, %v), want breaker tripped", resP3, errP3)
	}
}

func TestMCPTokenGuardTopLevelKeyCountingNestedObjects(t *testing.T) {
	nested := []byte(`{"srv_one":{"nested":{"a":{"b":"secret-val"}},"arr":[{"k":"v"},123,true,null]}}`)
	meta, ok := inspectBlindMCPEntries(nested)
	if !ok || meta.count != 1 {
		t.Fatalf("nested object top-level inspect = (%+v, %v), want count=1 ok=true", meta, ok)
	}

	for _, bad := range [][]byte{
		[]byte(`{}`),
		[]byte(`  {  }  `),
		[]byte(`["not-an-object"]`),
		[]byte(`{"a":1}{"b":2}`),
		[]byte(`{"a":{"unterminated":`),
	} {
		if m, valid := inspectBlindMCPEntries(bad); valid || m.count != 0 {
			t.Fatalf("invalid input %q returned (%+v, %v), want invalid", string(bad), m, valid)
		}
	}
}

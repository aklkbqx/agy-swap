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

	// 5. Corrupt / truncated / 0-byte / {} / whitespace-{} / null live files MUST restore from LKG backup.
	corruptPayloads := [][]byte{
		{},
		[]byte(`{}`),
		[]byte(`{   }`),
		[]byte("{\n\t}"),
		[]byte(`null`),
		[]byte(`[]`),
		[]byte(`{"synthetic_srv":{"access_token":"trunc`),
	}
	for i, bad := range corruptPayloads {
		if wErr := os.WriteFile(livePath, bad, 0o600); wErr != nil {
			t.Fatal(wErr)
		}
		res, err = SnapshotOrRestoreMCPOAuthTokens(paths, false)
		if err != nil || res.Action != MCPGuardRestored {
			t.Fatalf("case %d (len=%d): got (%+v, %v), want restored", i, len(bad), res, err)
		}
		restored, rLiveErr := os.ReadFile(livePath)
		if rLiveErr != nil || !bytes.Equal(restored, v2) {
			t.Fatalf("case %d: live file not restored to v2 (err=%v len=%d)", i, rLiveErr, len(restored))
		}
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

	// Seed valid backup and corrupt live file; CheckMCPOAuthTokensHealth MUST NOT restore live file.
	if err := os.WriteFile(bakPath, []byte(`{"srv":{"access_token":"synthetic-lkg"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(livePath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	report := CheckMCPOAuthTokensHealth(paths)
	if report.Status != "warning" || report.LiveState != "corrupt" || report.BackupState != "valid" {
		t.Fatalf("unexpected health report: %+v", report)
	}
	if strings.Contains(report.Message, "synthetic-lkg") {
		t.Fatalf("health report leaked secret: %+v", report)
	}
	raw, err := os.ReadFile(livePath)
	if err != nil || string(raw) != "{}" {
		t.Fatalf("CheckMCPOAuthTokensHealth mutated live file: %q (err=%v)", string(raw), err)
	}
}

func TestMCPTokenGuardPreservesLKGOnPartialEntryDropAndSurfacesHealthWarning(t *testing.T) {
	paths := testPaths(t)
	livePath := paths.MCPOAuthTokensPath()
	bakPath := paths.MCPOAuthTokensBackupPath()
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

	// Partial drop ({notion, tuhmo} -> {tuhmo-rotated}) must preserve both:
	// 1. Live retains rotated Tuhmo RTR token (never rolled back).
	// 2. LKG backup retains both Notion and Tuhmo (never downgraded to 1 entry).
	partialRotated := []byte(`{"https://mcp.tuhmo.com/mcp":{"access_token":"secret-tuhmo-b2","refresh_token":"rt-tuhmo-2"}}`)
	if err := os.WriteFile(livePath, partialRotated, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = SnapshotOrRestoreMCPOAuthTokens(paths, false)
	if err != nil || res.Action != MCPGuardSkipped || res.Reason != "live_key_count_drop" {
		t.Fatalf("partial entry drop = (%+v, %v), want skipped reason=live_key_count_drop", res, err)
	}
	if res.LiveEntries != 1 || res.BackupEntries != 2 {
		t.Fatalf("partial entry drop counts = (%d, %d), want (1, 2)", res.LiveEntries, res.BackupEntries)
	}
	gotLive, _ := os.ReadFile(livePath)
	gotBak, _ := os.ReadFile(bakPath)
	if !bytes.Equal(gotLive, partialRotated) {
		t.Fatalf("partial drop violated RTR invariant: live overwritten")
	}
	if !bytes.Equal(gotBak, v2) {
		t.Fatalf("partial drop overwrote 2-entry LKG backup")
	}

	report := CheckMCPOAuthTokensHealth(paths)
	if report.Status != "warning" || report.LiveState != "valid" || report.BackupState != "valid" {
		t.Fatalf("partial drop health = %+v, want status=warning live=valid backup=valid", report)
	}
	if report.LiveEntries != 1 || report.BackupEntries != 2 {
		t.Fatalf("partial drop health entry counts = (%d, %d), want (1, 2)", report.LiveEntries, report.BackupEntries)
	}
	for _, forbidden := range []string{"notion", "tuhmo", "secret-", "rt-"} {
		if strings.Contains(strings.ToLower(report.Message), forbidden) {
			t.Fatalf("health report leaked key or token fragment %q: %+v", forbidden, report)
		}
	}

	// Equal key count with a missing backup key ({notion, tuhmo} -> {tuhmo, other}) must also preserve LKG.
	replaced := []byte(`{"https://mcp.tuhmo.com/mcp":{"access_token":"secret-tuhmo-b3"},"https://mcp.other.example/mcp":{"access_token":"secret-other-c1"}}`)
	if err := os.WriteFile(livePath, replaced, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = SnapshotOrRestoreMCPOAuthTokens(paths, false)
	if err != nil || res.Action != MCPGuardSkipped || res.Reason != "live_key_set_shrunk" {
		t.Fatalf("missing key with equal count = (%+v, %v), want skipped reason=live_key_set_shrunk", res, err)
	}
	gotBak, _ = os.ReadFile(bakPath)
	if !bytes.Equal(gotBak, v2) {
		t.Fatalf("key replacement overwrote LKG backup containing dropped entry")
	}
	report = CheckMCPOAuthTokensHealth(paths)
	if report.Status != "warning" {
		t.Fatalf("missing backup key health = %+v, want warning", report)
	}

	// Re-authenticating Notion so live restores all backup keys advances LKG backup cleanly.
	reauthed := []byte(`{"https://mcp.notion.com/mcp":{"access_token":"secret-notion-a2","refresh_token":"rt-notion-2"},"https://mcp.tuhmo.com/mcp":{"access_token":"secret-tuhmo-b3","refresh_token":"rt-tuhmo-3"},"https://mcp.other.example/mcp":{"access_token":"secret-other-c1"}}`)
	if err := os.WriteFile(livePath, reauthed, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = SnapshotOrRestoreMCPOAuthTokens(paths, false)
	if err != nil || res.Action != MCPGuardSnapshotted || res.LiveEntries != 3 || res.BackupEntries != 3 {
		t.Fatalf("superset recovery = (%+v, %v), want snapshotted 3/3 entries", res, err)
	}
	gotBak, _ = os.ReadFile(bakPath)
	if !bytes.Equal(gotBak, reauthed) {
		t.Fatalf("superset recovery did not advance LKG backup")
	}
	report = CheckMCPOAuthTokensHealth(paths)
	if report.Status != "ok" || report.LiveEntries != 3 || report.BackupEntries != 3 {
		t.Fatalf("post-recovery health = %+v, want ok with 3/3 entries", report)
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

package app

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackupExcludesMCPOAuthTokensLKG(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	if err := ensurePrivateDir(a.paths.ConfigDir); err != nil {
		t.Fatal(err)
	}
	lkgPath := a.paths.MCPOAuthTokensBackupPath()
	sentinel := "MCP_LKG_SENTINEL_MUST_NOT_EXPORT_98765"
	if err := os.WriteFile(lkgPath, []byte(`{"mcp_srv":{"access_token":"`+sentinel+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if !isExcludedFromBackupExport(lkgPath) {
		t.Fatalf("expected %s to be excluded from backup export", lkgPath)
	}
	if !isExcludedFromBackupExport(a.paths.MCPOAuthTokensPath()) {
		t.Fatalf("expected live mcp_oauth_tokens.json to be excluded")
	}
	if !isExcludedFromBackupExport(a.paths.MCPOAuthGuardLockPath()) {
		t.Fatalf("expected .mcp-oauth-guard.lock to be excluded")
	}
	if !isExcludedFromBackupExport(a.paths.MCPOAuthGuardStatePath()) {
		t.Fatalf("expected mcp-oauth-guard-state.json to be excluded")
	}
	filtered := filterBackupExportPaths([]string{
		a.paths.Accounts,
		lkgPath,
		a.paths.AccountsBackup,
		a.paths.MCPOAuthTokensPath(),
		a.paths.Settings,
	})
	if len(filtered) != 3 {
		t.Fatalf("filtered paths = %v, want 3 standard paths", filtered)
	}

	if _, err := readBackup(lkgPath, ""); err == nil {
		t.Fatalf("expected readBackup to reject %s", lkgPath)
	}

	doc, err := a.backupDocument(context.Background(), false)
	if err != nil {
		t.Fatalf("backupDocument failed: %v", err)
	}
	if strings.Contains(string(doc), sentinel) || strings.Contains(string(doc), "mcp-oauth-tokens.lkg.bak") {
		t.Fatalf("backup export leaked MCP LKG data")
	}
}

func TestDoctorMCPOAuthTokensAndStaleWorktreesNonMutating(t *testing.T) {
	origAge := doctorStaleWorktreeAge
	t.Cleanup(func() { doctorStaleWorktreeAge = origAge })
	doctorStaleWorktreeAge = time.Hour

	a, out, errOut := newPhaseTestApp(t)
	liveMCP := a.paths.MCPOAuthTokensPath()
	bakMCP := a.paths.MCPOAuthTokensBackupPath()
	if err := os.MkdirAll(filepath.Dir(liveMCP), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(bakMCP), 0o700); err != nil {
		t.Fatal(err)
	}
	// Seed corrupt live MCP file + valid backup; doctor MUST report warning and NEVER mutate live file.
	if err := os.WriteFile(liveMCP, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bakMCP, []byte(`{"srv":{"token":"synthetic-lkg-doctor"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Create two stale git worktree directories under ~/.gemini/antigravity-cli/worktrees/<conv>/<wt>:
	// one clean (advisory warning), one dirty (must NEVER be deleted or flagged clean).
	gitBin, gitErr := exec.LookPath("git")
	hasGit := gitErr == nil && gitBin != ""
	var cleanWT, dirtyWT string
	if hasGit {
		wtConvDir := filepath.Join(a.paths.Home, ".gemini", "antigravity-cli", "worktrees", "conv-1234")
		cleanWT = filepath.Join(wtConvDir, "wt-clean")
		dirtyWT = filepath.Join(wtConvDir, "wt-dirty")
		for _, dir := range []string{cleanWT, dirtyWT} {
			if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
				t.Fatal(mkErr)
			}
			initCmd := exec.Command(gitBin, "-C", dir, "init", "-q")
			if runErr := initCmd.Run(); runErr != nil {
				t.Fatalf("git init %s failed: %v", dir, runErr)
			}
		}
		// Make dirtyWT dirty with an untracked file.
		dirtyFile := filepath.Join(dirtyWT, "wip.txt")
		if wErr := os.WriteFile(dirtyFile, []byte("uncommitted work\n"), 0o644); wErr != nil {
			t.Fatal(wErr)
		}
		oldTime := time.Now().Add(-48 * time.Hour)
		for _, p := range []string{cleanWT, filepath.Join(cleanWT, ".git"), dirtyWT, filepath.Join(dirtyWT, ".git")} {
			_ = os.Chtimes(p, oldTime, oldTime)
		}
	}

	code := a.Run(context.Background(), []string{"doctor", "--json"})
	if code != 0 && code != 1 {
		t.Fatalf("unexpected doctor exit code %d, err=%s", code, errOut.String())
	}
	var env struct {
		Data struct {
			Checks []doctorCheck `json:"checks"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("invalid doctor JSON: %v\nraw=%s", err, out.String())
	}
	byName := map[string]doctorCheck{}
	for _, c := range env.Data.Checks {
		byName[c.Name] = c
	}

	mcpCheck, ok := byName["mcp_oauth_tokens"]
	if !ok || mcpCheck.Status != "warning" {
		t.Fatalf("expected mcp_oauth_tokens warning, got %+v (ok=%v)", mcpCheck, ok)
	}
	if strings.Contains(mcpCheck.Message, "synthetic-lkg-doctor") {
		t.Fatalf("doctor leaked MCP token payload: %+v", mcpCheck)
	}
	// Verify doctor did NOT mutate live MCP file.
	liveAfter, readErr := os.ReadFile(liveMCP)
	if readErr != nil || string(liveAfter) != "{}" {
		t.Fatalf("doctor mutated live MCP file: %q (err=%v)", string(liveAfter), readErr)
	}

	if hasGit {
		wtCheck, wtOK := byName["stale_worktrees"]
		if !wtOK || wtCheck.Status != "warning" {
			t.Fatalf("expected stale_worktrees advisory warning, got %+v (ok=%v)", wtCheck, wtOK)
		}
		if !strings.Contains(wtCheck.Message, "1 stale clean worktree") || !strings.Contains(wtCheck.Message, "1 dirty worktree") {
			t.Fatalf("unexpected stale_worktrees message: %q", wtCheck.Message)
		}
		// Verify neither worktree was deleted.
		if _, statErr := os.Stat(filepath.Join(dirtyWT, "wip.txt")); statErr != nil {
			t.Fatalf("dirty worktree file missing after doctor: %v", statErr)
		}
		if _, statErr := os.Stat(cleanWT); statErr != nil {
			t.Fatalf("clean worktree missing after non-mutating doctor: %v", statErr)
		}
	}

	// Removing stale LKG backup when live file is {} must report status "ok" and empty_object state.
	if rmErr := os.Remove(bakMCP); rmErr != nil {
		t.Fatal(rmErr)
	}
	report := CheckMCPOAuthTokensHealth(a.paths)
	if report.Status != "ok" || report.LiveState != "empty_object" || report.BackupState != "missing" {
		t.Fatalf("empty {} with no backup health = %+v, want status=ok live_state=empty_object backup_state=missing", report)
	}
}

func TestMetricsV3PrometheusAndJSONGauges(t *testing.T) {
	origMemFn := metricsHostMemoryFunc
	origAliveFn := sessionProcessAliveFunc
	t.Cleanup(func() {
		metricsHostMemoryFunc = origMemFn
		sessionProcessAliveFunc = origAliveFn
	})

	metricsHostMemoryFunc = func() HostMemorySnapshot {
		return HostMemorySnapshot{
			Supported:       true,
			TotalMemMB:      16384,
			CompressorBytes: 2147483648,
			CompressorMB:    2048,
			SwapUsedBytes:   1073741824,
			SwapUsedMB:      1024,
			VMPressureLevel: vmPressureWarn,
		}
	}
	alive := map[int]bool{5001: true, 5002: true, 5003: true, 5999: false}
	sessionProcessAliveFunc = func(pid int) bool { return alive[pid] }

	a, out, errOut := newPhaseTestApp(t)
	// Seed 2 waiting_reset live sessions, 1 active live session, and 1 dead waiting_reset session.
	for _, rec := range []SessionStateRecord{
		{PID: 5001, State: "waiting_reset", Account: "a@example.com"},
		{PID: 5002, State: "waiting_reset", Account: "b@example.com"},
		{PID: 5003, State: "active", Account: "c@example.com"},
		{PID: 5999, State: "waiting_reset", Account: "dead@example.com"},
	} {
		if err := WriteSessionStateFile(a.paths, rec); err != nil {
			t.Fatal(err)
		}
	}

	// Seed 2 active chains (live supervisor_pid), 1 dead chain, and 1 completed chain.
	chainsDir := a.paths.ChainsDirPath()
	if err := ensurePrivateDir(chainsDir); err != nil {
		t.Fatal(err)
	}
	chainFixtures := map[string]string{
		"chain-live-1.json": `{"chain_id":"c1","supervisor_pid":5001,"status":"active"}`,
		"chain-live-2.json": `{"chain_id":"c2","supervisor_pid":5002}`,
		"chain-dead.json":   `{"chain_id":"c3","supervisor_pid":5999,"status":"active"}`,
		"chain-done.json":   `{"chain_id":"c4","supervisor_pid":5003,"status":"completed"}`,
	}
	for name, body := range chainFixtures {
		if err := os.WriteFile(filepath.Join(chainsDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if code := a.Run(context.Background(), []string{"metrics", "prometheus"}); code != 0 {
		t.Fatalf("metrics prometheus failed: code=%d err=%s", code, errOut.String())
	}
	prom := out.String()
	wantLines := []string{
		"# HELP agy_swap_local_compressor_bytes",
		"# TYPE agy_swap_local_compressor_bytes gauge",
		"agy_swap_local_compressor_bytes 2147483648",
		"# HELP agy_swap_local_swap_bytes",
		"# TYPE agy_swap_local_swap_bytes gauge",
		"agy_swap_local_swap_bytes 1073741824",
		"# HELP agy_swap_local_vm_pressure_level",
		"# TYPE agy_swap_local_vm_pressure_level gauge",
		"agy_swap_local_vm_pressure_level 2",
		"# HELP agy_swap_waiting_reset_sessions",
		"# TYPE agy_swap_waiting_reset_sessions gauge",
		"agy_swap_waiting_reset_sessions 2",
		"# HELP agy_swap_active_chains",
		"# TYPE agy_swap_active_chains gauge",
		"agy_swap_active_chains 2",
	}
	for _, want := range wantLines {
		if !strings.Contains(prom, want) {
			t.Fatalf("prometheus output missing %q:\n%s", want, prom)
		}
	}

	out.Reset()
	errOut.Reset()
	if code := a.Run(context.Background(), []string{"metrics", "json"}); code != 0 {
		t.Fatalf("metrics json failed: code=%d err=%s", code, errOut.String())
	}
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Local map[string]any `json:"local"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("metrics json unmarshal failed: %v\nraw=%s", err, out.String())
	}
	if !env.OK || env.Data.Local["waiting_reset_sessions"].(float64) != 2 || env.Data.Local["active_chains"].(float64) != 2 {
		t.Fatalf("unexpected metrics json local payload: %+v", env.Data.Local)
	}
}

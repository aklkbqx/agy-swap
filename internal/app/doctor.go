package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/config"
)

const maxDoctorWorktreeScan = 64

var doctorStaleWorktreeAge = 24 * time.Hour

type doctorCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

func (a *Application) collectDoctorChecks(ctx context.Context, refresh bool) ([]doctorCheck, bool) {
	checks := make([]doctorCheck, 0, 16)
	add := func(name, status, message string) {
		checks = append(checks, doctorCheck{Name: name, Status: status, Message: message})
	}
	if err := ensurePrivateDir(a.paths.ConfigDir); err != nil {
		add("config_dir", "error", err.Error())
	} else {
		add("config_dir", "ok", a.paths.ConfigDir)
	}
	if settings, err := a.loadSettings(); err != nil {
		add("config", "error", err.Error())
	} else {
		add("config", "ok", fmt.Sprintf("schema %d", settings.Schema))
	}
	accounts, err := a.store.Load(false)
	if err != nil {
		add("accounts", "error", err.Error())
	} else {
		add("accounts", "ok", fmt.Sprintf("%d account(s)", accounts.Len()))
		plaintext := 0
		missing := 0
		for _, email := range accounts.Order {
			account := accounts.ByEmail[email]
			if getString(account, "token_data") != "" {
				plaintext++
			}
			if _, tokenErr := a.accountToken(ctx, account); tokenErr != nil {
				missing++
			}
		}
		if plaintext > 0 {
			add("vault_migration", "warning", fmt.Sprintf("%d account(s) still use legacy token_data; run account migrate --force", plaintext))
		}
		if missing > 0 {
			add("vault_entries", "error", fmt.Sprintf("%d account secret(s) cannot be read", missing))
		}
		add("vault", "ok", describeVault(a.vault))
	}
	if runtime.GOOS != "windows" {
		vaultFile := filepath.Join(a.paths.ConfigDir, "vault.json")
		if info, statErr := os.Stat(vaultFile); statErr == nil && !info.IsDir() {
			if perm := info.Mode().Perm(); perm&0o077 != 0 {
				add("vault_perms", "warning", fmt.Sprintf("vault.json permissions are %04o; expected 0600", perm))
			} else {
				add("vault_perms", "ok", "vault.json permissions 0600")
			}
		}
	}
	current := a.credentials.Current(ctx)
	switch {
	case current == "":
		add("active_session", "warning", "no active Antigravity credential detected")
	case decodeToken(current) == nil:
		add("active_session", "error", "active credential is not a recognized OAuth token")
	default:
		add("active_session", "ok", "OAuth credential detected")
	}
	if agyPath := a.resolveAgyExecutable(); agyPath != "" {
		add("agy_cli", "ok", agyPath)
	} else {
		add("agy_cli", "warning", "Antigravity CLI ('agy') not found; run 'agy-swap install-agy'")
	}
	if runtime.GOOS != "windows" && strings.TrimSpace(a.paths.Home) != "" {
		a.checkLauncherGuards(add)
		missingHelpers := make([]string, 0, 3)
		for _, tool := range []string{"sqlite3", "pkill"} {
			if _, lookErr := exec.LookPath(tool); lookErr != nil {
				missingHelpers = append(missingHelpers, tool)
			}
		}
		if runtime.GOOS == "linux" {
			if _, lookErr := exec.LookPath("secret-tool"); lookErr != nil {
				missingHelpers = append(missingHelpers, "secret-tool")
			}
		}
		if len(missingHelpers) > 0 {
			add("helper_tools", "warning", "optional helper(s) missing: "+strings.Join(missingHelpers, ", "))
		} else {
			add("helper_tools", "ok", "sqlite3 and pkill available")
		}
	}
	if runtime.GOOS == "windows" {
		add("platform", "ok", runtime.GOOS+"/"+runtime.GOARCH+" uses Credential Manager and PowerShell installer")
	} else {
		add("platform", "ok", runtime.GOOS+"/"+runtime.GOARCH)
	}
	if _, err := os.Stat(a.paths.History); err == nil {
		add("history", "ok", a.paths.History)
	} else {
		add("history", "ok", "not created yet")
	}
	mcpHealth := CheckMCPOAuthTokensHealth(a.paths)
	add("mcp_oauth_tokens", mcpHealth.Status, mcpHealth.Message)
	a.checkStaleCleanWorktrees(ctx, add)
	a.collectSafetyPostureChecks(accounts, add)
	if refresh {
		if release, releaseErr := a.releaseAssetCheck(ctx); releaseErr != nil {
			add("update_asset", "warning", releaseErr.Error())
		} else if available, _ := release["available"].(bool); available {
			add("update_asset", "ok", fmt.Sprintf("v%v asset %v is available", release["latest"], release["asset"]))
		} else {
			add("update_asset", "error", fmt.Sprintf("v%v is missing asset %v", release["latest"], release["asset"]))
		}
	}
	healthy := true
	for _, check := range checks {
		if check.Status == "error" {
			healthy = false
			break
		}
	}
	return checks, healthy
}

func (a *Application) checkLauncherGuards(add func(name, status, message string)) {
	candidates := []string{
		filepath.Join(a.paths.Home, ".local", "bin", "agy"),
		filepath.Join(a.paths.Home, ".gemini", "bin", "agy"),
	}
	var issues []string
	var warnings []string
	wrapped := 0
	for _, agyBin := range candidates {
		info, err := os.Stat(agyBin)
		if err != nil || info.IsDir() {
			continue
		}
		data, err := readHeaderBytes(agyBin, 8192)
		if err != nil || len(data) == 0 {
			continue
		}
		text := string(data)
		if !strings.HasPrefix(text, "#!") || !strings.Contains(text, "Managed by agy-swap session guard") {
			continue
		}
		wrapped++
		target := extractWrapperRealCommand(text)
		if target == "" {
			target = filepath.Join(a.paths.Home, ".local", "libexec", "agy")
		}
		if _, statErr := os.Stat(target); statErr != nil {
			issues = append(issues, fmt.Sprintf("%s points to missing binary %s", agyBin, target))
		}
		if strings.Contains(text, "WSL_INTEROP") {
			warnings = append(warnings, agyBin+" still uses legacy WSL_INTEROP=1; run 'agy-swap --sync-session' to upgrade to AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1")
		}
		if strings.Contains(text, "--dangerously-skip-permissions") {
			warnings = append(warnings, agyBin+" injects --dangerously-skip-permissions by default; set AGY_NORMAL_MODE=1 or remove the flag for tighter safety")
		}
		sidecarPath := agyBin + ".version.json"
		if raw, readErr := os.ReadFile(sidecarPath); readErr == nil && len(raw) > 0 {
			var sidecar map[string]any
			if json.Unmarshal(raw, &sidecar) != nil || sidecar == nil {
				warnings = append(warnings, sidecarPath+" is not valid JSON")
			} else if sz, ok := sidecar["size"].(float64); ok && int64(sz) != info.Size() {
				warnings = append(warnings, sidecarPath+" size does not match wrapper")
			}
		}
	}
	switch {
	case len(issues) > 0:
		add("launcher_guard", "error", strings.Join(issues, "; "))
	case len(warnings) > 0:
		add("launcher_guard", "warning", strings.Join(warnings, "; "))
	case wrapped > 0:
		add("launcher_guard", "ok", fmt.Sprintf("%d launcher wrapper(s) verified", wrapped))
	}
}

// collectSafetyPostureChecks audits anti-ban, telemetry, auto-swap protection,
// circuit breaker, and Windows vault DPAPI posture without mutating local files.
func (a *Application) collectSafetyPostureChecks(accounts *Accounts, add func(name, status, message string)) {
	settings, _ := a.loadSettings()
	state := a.loadAutoSwapState()

	if state.CircuitOpen {
		add("circuit_breaker", "warning", fmt.Sprintf("auto-swap circuit breaker OPEN (%s); review accounts and run 'agy-swap auto-swap reset'", firstString(state.CircuitReason, "safety halt")))
	} else {
		add("circuit_breaker", "ok", "closed (armed)")
	}

	var suspended, protected, freeAccounts []string
	if accounts != nil {
		for _, email := range accounts.Order {
			acc := accounts.ByEmail[email]
			if accountIsSuspended(acc) {
				suspended = append(suspended, email)
			}
			if accountIsProtected(acc) {
				protected = append(protected, email)
			}
			if accountIsFreeTier(acc) {
				freeAccounts = append(freeAccounts, email)
			}
		}
	}
	if len(suspended) > 0 {
		add("suspended_accounts", "warning", fmt.Sprintf("%d account(s) marked SUSPENDED (TOS_VIOLATION): %s; excluded from polling/rotation and auto-swap will halt", len(suspended), strings.Join(suspended, ", ")))
	}

	var autoWarnings []string
	if settings.AutoSwap.Enabled && len(protected) == 0 {
		autoWarnings = append(autoWarnings, "auto_swap is enabled with no protected primary account; run 'agy-swap account protect <email>'")
	}
	if warning := resumeHandoffWarning(settings.AutoSwap); warning != "" {
		autoWarnings = append(autoWarnings, warning)
		if !settings.AutoSwap.ExcludeFreeTier {
			if len(freeAccounts) > 0 {
				autoWarnings = append(autoWarnings, fmt.Sprintf("auto_swap.exclude_free_tier=false with %d Free-tier account(s) in pool (%s); cross-account --resume is auto-blocked on Free-tier targets and falls back to clean-summary", len(freeAccounts), strings.Join(freeAccounts, ", ")))
			} else {
				autoWarnings = append(autoWarnings, "auto_swap.exclude_free_tier=false; cross-account --resume is auto-blocked on Free-tier targets and falls back to clean-summary")
			}
		}
	}
	if settings.IDE.ReloadMode == "rpc-fast" {
		autoWarnings = append(autoWarnings, "ide.reload_mode=rpc-fast reuses the hub HTTP/2 socket and can lag UI up to 10m; prefer hub-restart or app-restart")
	}
	if len(autoWarnings) > 0 {
		add("safety_posture", "warning", strings.Join(autoWarnings, "; "))
	} else {
		add("safety_posture", "ok", fmt.Sprintf("poll_mode=%s · ide.reload_mode=%s · handoff=%s · %d protected", settings.Quota.PollMode, settings.IDE.ReloadMode, settings.AutoSwap.HandoffMode, len(protected)))
	}

	// Audit local IDE User/settings.json and read-only state.vscdb telemetry posture.
	var telemetryWarnings []string
	foundIDEUserDir := false
	for _, dir := range config.IDEUserDataDirs(a.paths.Home) {
		userDir := filepath.Join(dir, "User")
		if info, statErr := os.Stat(userDir); statErr != nil || !info.IsDir() {
			continue
		}
		foundIDEUserDir = true
		settingsPath := filepath.Join(userDir, "settings.json")
		raw, err := os.ReadFile(settingsPath)
		var parsed map[string]any
		if err == nil && len(raw) > 0 {
			_ = json.Unmarshal(raw, &parsed)
		}
		if parsed == nil {
			parsed = map[string]any{}
		}
		if v, ok := parsed["antigravity.enableTelemetry"].(bool); !ok || v {
			telemetryWarnings = append(telemetryWarnings, settingsPath+": set \"antigravity.enableTelemetry\": false")
		}
		if level := strings.ToLower(strings.TrimSpace(getString(parsed, "telemetry.telemetryLevel"))); level != "off" {
			telemetryWarnings = append(telemetryWarnings, settingsPath+": set \"telemetry.telemetryLevel\": \"off\"")
		}
		if settings.IDE.ReloadMode == "hub-restart" {
			if hb, ok := getFloat(parsed["antigravity.heartbeatIntervalMs"]); !ok || hb > 5000 {
				telemetryWarnings = append(telemetryWarnings, settingsPath+": set \"antigravity.heartbeatIntervalMs\": 2000 for <=2s hub-restart UI refresh")
			}
		}
	}
	if acctTel, known := readIDEAccountTelemetryEnabled(a.paths.Home); known && acctTel {
		telemetryWarnings = append(telemetryWarnings, "IDE account telemetry is enabled (antigravity.accountTelemetryEnabled=true); disable in Antigravity IDE settings")
	}
	if foundIDEUserDir {
		if strings.TrimSpace(os.Getenv("DO_NOT_TRACK")) != "1" {
			telemetryWarnings = append(telemetryWarnings, "set DO_NOT_TRACK=1 in shell profile to suppress extension telemetry")
		}
		if len(telemetryWarnings) > 0 {
			add("ide_telemetry", "warning", strings.Join(telemetryWarnings, "; "))
		} else {
			add("ide_telemetry", "ok", "IDE extension telemetry disabled and DO_NOT_TRACK=1 set")
		}
	}

	if runtime.GOOS == "windows" {
		vaultFile := filepath.Join(a.paths.ConfigDir, "vault.json")
		if raw, err := os.ReadFile(vaultFile); err == nil && len(raw) > 0 {
			var doc struct {
				Items map[string]string `json:"items"`
			}
			if json.Unmarshal(raw, &doc) == nil && len(doc.Items) > 0 {
				unprotected := 0
				for _, v := range doc.Items {
					if !strings.HasPrefix(v, "dpapi:") {
						unprotected++
					}
				}
				if unprotected > 0 {
					add("vault_dpapi", "warning", fmt.Sprintf("%d vault item(s) are not DPAPI-encrypted; rerun 'agy-swap account migrate --force'", unprotected))
				} else {
					add("vault_dpapi", "ok", fmt.Sprintf("%d vault item(s) protected with Windows DPAPI", len(doc.Items)))
				}
			}
		}
	}
}

func readIDEAccountTelemetryEnabled(home string) (bool, bool) {
	if strings.TrimSpace(home) == "" {
		return false, false
	}
	sqliteBin, err := exec.LookPath("sqlite3")
	if err != nil || sqliteBin == "" {
		return false, false
	}
	for _, dbPath := range ideStateDBPaths(home) {
		if _, err := os.Stat(dbPath); err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		out, err := exec.CommandContext(ctx, sqliteBin, "-init", "/dev/null", "-batch", "-bail", "-readonly", "-cmd", ".timeout 1000", "--", dbPath,
			"SELECT value FROM ItemTable WHERE key = 'google.google-antigravity';").Output()
		cancel()
		if err != nil {
			continue
		}
		raw := strings.TrimSpace(string(out))
		if idx := strings.IndexByte(raw, '{'); idx > 0 {
			raw = raw[idx:]
		}
		var outer map[string]any
		if json.Unmarshal([]byte(raw), &outer) != nil || outer == nil {
			continue
		}
		storage := getMap(outer["antigravity-storage"])
		if storage == nil {
			continue
		}
		if v, ok := storage["antigravity.accountTelemetryEnabled"].(bool); ok {
			return v, true
		}
	}
	return false, false
}

func discoverDoctorWorktreeDirs(worktreesRoot string, limit int) []string {
	topEntries, err := os.ReadDir(worktreesRoot)
	if err != nil {
		return nil
	}
	dirs := make([]string, 0)
	for _, entry := range topEntries {
		if len(dirs) >= limit {
			break
		}
		if !entry.IsDir() {
			continue
		}
		candidate := filepath.Join(worktreesRoot, entry.Name())
		if _, gitStatErr := os.Lstat(filepath.Join(candidate, ".git")); gitStatErr == nil {
			dirs = append(dirs, candidate)
			continue
		}
		subEntries, subErr := os.ReadDir(candidate)
		if subErr != nil {
			continue
		}
		for _, sub := range subEntries {
			if len(dirs) >= limit {
				break
			}
			if !sub.IsDir() {
				continue
			}
			subDir := filepath.Join(candidate, sub.Name())
			if _, gitStatErr := os.Lstat(filepath.Join(subDir, ".git")); gitStatErr == nil {
				dirs = append(dirs, subDir)
			}
		}
	}
	return dirs
}

func worktreeLatestModTime(dir string) time.Time {
	var latest time.Time
	if info, err := os.Lstat(dir); err == nil {
		latest = info.ModTime()
	}
	if gitInfo, err := os.Lstat(filepath.Join(dir, ".git")); err == nil && gitInfo.ModTime().After(latest) {
		latest = gitInfo.ModTime()
	}
	return latest
}

// checkStaleCleanWorktrees performs a strictly non-mutating advisory check of
// Antigravity CLI worktrees. It NEVER deletes anything and fails closed
// (preserving worktrees as dirty) whenever git status is non-empty or errors.
func (a *Application) checkStaleCleanWorktrees(ctx context.Context, add func(name, status, message string)) {
	home := strings.TrimSpace(a.paths.Home)
	if home == "" {
		return
	}
	worktreesRoot := filepath.Join(home, ".gemini", "antigravity-cli", "worktrees")
	info, statErr := os.Lstat(worktreesRoot)
	if statErr != nil || !info.IsDir() {
		return
	}
	worktrees := discoverDoctorWorktreeDirs(worktreesRoot, maxDoctorWorktreeScan)
	if len(worktrees) == 0 {
		return
	}
	gitBin, lookErr := exec.LookPath("git")
	if lookErr != nil || gitBin == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}

	now := time.Now()
	cleanStale := 0
	dirtyStale := 0
	for _, dir := range worktrees {
		if ctx.Err() != nil {
			break
		}
		modTime := worktreeLatestModTime(dir)
		if !modTime.IsZero() && now.Sub(modTime) < doctorStaleWorktreeAge {
			continue
		}
		statusCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		out, statusErr := exec.CommandContext(statusCtx, gitBin, "-c", "core.fsmonitor=false", "--no-optional-locks", "-C", dir, "status", "--porcelain").Output()
		cancel()
		if statusErr != nil || strings.TrimSpace(string(out)) != "" {
			dirtyStale++
			continue
		}
		cleanStale++
	}

	switch {
	case cleanStale > 0 && dirtyStale > 0:
		add("stale_worktrees", "warning", fmt.Sprintf("%d stale clean worktree(s) eligible for manual cleanup (%d dirty worktree(s) preserved untouched); inspect before removing", cleanStale, dirtyStale))
	case cleanStale > 0:
		add("stale_worktrees", "warning", fmt.Sprintf("%d stale clean worktree(s) eligible for manual cleanup under %s; inspect before removing", cleanStale, worktreesRoot))
	case dirtyStale > 0:
		add("stale_worktrees", "ok", fmt.Sprintf("0 stale clean worktrees (%d dirty worktree(s) preserved untouched)", dirtyStale))
	default:
		add("stale_worktrees", "ok", fmt.Sprintf("%d active/recent worktree(s), 0 stale clean", len(worktrees)))
	}
}

func (a *Application) cmdDoctor(ctx context.Context, opts extendedOptions) int {
	checks, healthy := a.collectDoctorChecks(ctx, opts.Refresh)
	failed := !healthy
	data := map[string]any{"healthy": healthy, "checks": checks, "paths": map[string]string{"config": a.paths.Settings, "accounts": a.paths.Accounts, "quota_cache": a.store.QuotaCachePath(), "history": a.paths.History}}
	if opts.JSON {
		if failed {
			a.writeJSON(extendedEnvelope{Schema: stateSchema, Command: "doctor", OK: false, Data: data})
			return 1
		}
		return a.extendedResult("doctor", opts, data, nil)
	}
	for _, check := range checks {
		symbol := "✓"
		if check.Status == "warning" {
			symbol = "!"
		}
		if check.Status == "error" {
			symbol = "✕"
		}
		fmt.Fprintf(a.Out, "%s %-18s %s\n", symbol, check.Name, check.Message)
	}
	if failed {
		return 1
	}
	return 0
}

func (a *Application) releaseAssetCheck(ctx context.Context) (map[string]any, error) {
	data, _, err := a.http.getBytes(ctx, "https://api.github.com/repos/"+githubRepo+"/releases/latest", map[string]string{"Accept": "application/vnd.github+json"}, 10*time.Second, 1024*1024)
	if err != nil {
		return nil, err
	}
	var release githubRelease
	if err := json.Unmarshal(data, &release); err != nil {
		return nil, err
	}
	releaseTag := normalizedReleaseTag(release.Tag)
	expected := "agy-swap_" + releaseTag + "_" + runtime.GOOS + "_" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		expected += ".exe"
	}
	found := false
	for _, asset := range release.Assets {
		if asset.Name == expected {
			found = true
		}
	}
	return map[string]any{"latest": strings.TrimPrefix(releaseTag, "v"), "asset": expected, "available": found, "release_url": release.HTMLURL}, nil
}

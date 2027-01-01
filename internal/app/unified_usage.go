package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// Unified sign-ins receive per-model buckets at 100% with no 5h/weekly window
// from the cloud endpoint. On Linux, agy reports the real limits when run in an
// isolated temporary home containing only that account's sign-in.

var errUnifiedUsage = errors.New("agy did not report the limits of this account")

// hasLimitWindow reports whether a snapshot holds a real 5-hour or weekly window.
func hasLimitWindow(snapshot map[string]any) bool {
	for _, group := range getSlice(snapshot["groups"]) {
		for _, bucket := range getSlice(getMap(group)["buckets"]) {
			if window := getString(getMap(bucket), "window"); window == "5h" || window == "weekly" {
				return true
			}
		}
	}
	return false
}

func defaultAgyUsageBinary() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	bin := filepath.Join(home, ".local", "libexec", "agy")
	if isExecutableFile(bin) {
		return bin, nil
	}
	return exec.LookPath("agy")
}

// readAgyUsage returns the quota groups `agy usage --json` reports for tokenData, or nil.
func readAgyUsage(ctx context.Context, tokenData, email string) []any {
	bin, err := defaultAgyUsageBinary()
	if err != nil {
		return nil
	}
	return readAgyUsageWithBin(ctx, bin, tokenData, email)
}

func makeUnifiedUsageTempDir() (string, error) {
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir != "" && filepath.IsAbs(runtimeDir) {
		if info, err := os.Stat(runtimeDir); err == nil && info.IsDir() {
			if tmp, err := os.MkdirTemp(runtimeDir, "agy-swap-usage-"); err == nil {
				return tmp, nil
			}
		}
	}
	return os.MkdirTemp("", "agy-swap-usage-")
}

func readAgyUsageWithBin(ctx context.Context, bin, tokenData, email string) []any {
	if !isExecutableFile(bin) {
		return nil
	}
	tmp, err := makeUnifiedUsageTempDir()
	if err != nil {
		return nil
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if chmodErr := os.Chmod(tmp, 0o700); chmodErr != nil {
		return nil
	}
	paths := pathsForHome(tmp)
	paths.OAuthCredentials = filepath.Join(tmp, ".gemini", "oauth_creds.json")
	creds := NewCredentials(paths)
	for _, target := range []string{paths.OAuthToken, paths.IDEOAuthToken} {
		if mkErr := os.MkdirAll(filepath.Dir(target), 0o700); mkErr != nil {
			return nil
		}
	}
	for _, marker := range creds.unifiedMarkerPaths() {
		if mkErr := os.MkdirAll(filepath.Dir(marker), 0o700); mkErr != nil {
			return nil
		}
		if writeErr := os.WriteFile(marker, nil, 0o600); writeErr != nil {
			return nil
		}
	}
	creds.writeKeyringBypassMarker()
	if !creds.writeOAuthFiles(tokenData, email) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "usage", "--json")
	cmd.WaitDelay = 2 * time.Second
	// Isolate the probe from the active account keyring, update checks, and session sync.
	cmd.Env = []string{
		"HOME=" + tmp,
		"PATH=" + os.Getenv("PATH"),
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/nonexistent",
		"AGY_SWAP_SKIP_SYNC=1",
		"AGY_SWAP_NO_UPDATE_CHECK=1",
	}
	cmd.Dir = tmp
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return agyUsageGroups(out, time.Now().UTC())
}

func agyUsageGroups(out []byte, now time.Time) []any {
	var reply map[string]any
	if json.Unmarshal(out, &reply) != nil {
		return nil
	}
	buckets := map[string]any{}
	for _, group := range getSlice(getMap(getMap(reply["command"])["data"])["groups"]) {
		for _, raw := range getSlice(getMap(group)["buckets"]) {
			if bucket := getMap(raw); bucket != nil {
				buckets[getString(bucket, "id")] = bucket
			}
		}
	}
	return parseStatuslineQuotaMap(buckets, now).groups
}

// withRealLimits replaces a unified snapshot lacking 5h/weekly windows with the
// groups reported by agy. When the probe fails it returns a deep copy of the
// last real snapshot with usedFallback=true (so callers preserve backoff/hints)
// and never lets a flat 100% pass as real.
func (q *QuotaService) withRealLimits(ctx context.Context, account Account, email string, snapshot map[string]any) (map[string]any, bool, error) {
	if q.agyUsage == nil || snapshot == nil || hasLimitWindow(snapshot) {
		return snapshot, false, nil
	}
	tokenData, err := accountToken(ctx, account, q.vault)
	if err != nil {
		return nil, false, err
	}
	if !isUnifiedPayload(decodeToken(tokenData)) {
		return snapshot, false, nil
	}
	if groups := q.agyUsage(ctx, tokenData, email); len(groups) > 0 {
		snapshot["groups"] = groups
		return snapshot, false, nil
	}
	if last := getMap(account["quota_snapshot"]); hasLimitWindow(last) {
		return deepCopyMap(last), true, nil
	}
	return nil, false, errUnifiedUsage
}

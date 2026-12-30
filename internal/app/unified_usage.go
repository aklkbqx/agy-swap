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

// Google answers a unified sign-in with per-model buckets that all stand at
// 100 percent and carry no window (upstream issue 125). agy itself knows the
// real limits of the account it is signed in as, so it is asked once for each
// account, in a throwaway home that holds only that account's sign-in.

var errUnifiedUsage = errors.New("agy did not report the limits of this account")

// hasLimitWindow tells whether a snapshot holds a real 5-hour or weekly limit.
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

// readAgyUsage returns the quota groups `agy usage --json` prints for a sign-in, or nil.
func readAgyUsage(ctx context.Context, tokenData, email string) []any {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	bin := filepath.Join(home, ".local", "libexec", "agy") // the agy behind the session guard
	if !isExecutableFile(bin) {
		if bin, err = exec.LookPath("agy"); err != nil {
			return nil
		}
	}
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR") // in memory, for this user only
	tmp, err := os.MkdirTemp(runtimeDir, "agy-swap-usage-")
	if err != nil {
		return nil
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	paths := pathsForHome(tmp)
	paths.OAuthCredentials = filepath.Join(tmp, ".gemini", "oauth_creds.json")
	creds := NewCredentials(paths)
	for _, dir := range []string{paths.OAuthToken, paths.IDEOAuthToken} {
		if os.MkdirAll(filepath.Dir(dir), 0o700) != nil {
			return nil
		}
	}
	// The marker comes first: without it the unified token file is not written.
	marker := creds.unifiedMarkerPaths()[1]
	if os.WriteFile(marker, nil, 0o600) != nil || !creds.writeOAuthFiles(tokenData, email) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "usage", "--json")
	// No session bus: this agy must not reach the keyring of the active account.
	cmd.Env = []string{"HOME=" + tmp, "PATH=" + os.Getenv("PATH"), "DBUS_SESSION_BUS_ADDRESS=unix:path=/nonexistent"}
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

// withRealLimits replaces a snapshot without a window by what agy reports for
// the account. Without an answer the last real limits stay, never a flat 100.
func (q *QuotaService) withRealLimits(ctx context.Context, account Account, email string, snapshot map[string]any) (map[string]any, error) {
	if q.agyUsage == nil || hasLimitWindow(snapshot) {
		return snapshot, nil
	}
	tokenData, err := accountToken(ctx, account, q.vault)
	if err != nil || !isUnifiedPayload(decodeToken(tokenData)) {
		return snapshot, err
	}
	if groups := q.agyUsage(ctx, tokenData, email); len(groups) > 0 {
		snapshot["groups"] = groups
		return snapshot, nil
	}
	if last := getMap(account["quota_snapshot"]); hasLimitWindow(last) {
		return last, nil
	}
	return nil, errUnifiedUsage
}

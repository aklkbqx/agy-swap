package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// AgyBridge exposes agy-swap's native Go operations to the daemon without
// creating a circular import between internal/app and internal/daemon.
type AgyBridge interface {
	Snapshot(ctx context.Context, refresh bool) (ProviderSnapshot, error)
	Switch(ctx context.Context, req SwapRequest) (SwapResult, error)
	ToggleAutoSwap(ctx context.Context, enabled bool) error
	ResetBreaker(ctx context.Context) error
	Doctor(ctx context.Context) []DoctorCheck
}

// AgyAdapter wraps agy-swap's native bridge (when running in `agy-swap serve`)
// or reads non-secret metadata files (`accounts.json`, `quota-cache.json`,
// `config.json`, `runtime-state.json`, `google_accounts.json`) directly.
// It NEVER reads `vault.json` or OS keychains.
type AgyAdapter struct {
	bridge    AgyBridge
	configDir string
	homeDir   string
	runner    CommandRunner
	now       func() time.Time
}

// NewAgyAdapter creates an Antigravity adapter backed by an optional AgyBridge
// and non-secret filesystem paths.
func NewAgyAdapter(bridge AgyBridge, homeDir, configDir string, runner CommandRunner) *AgyAdapter {
	if configDir == "" && homeDir != "" {
		configDir = filepath.Join(homeDir, ".gemini", "agy-swap")
	}
	return &AgyAdapter{
		bridge:    bridge,
		configDir: configDir,
		homeDir:   homeDir,
		runner:    runner,
		now:       time.Now,
	}
}

func (a *AgyAdapter) ID() string { return "agy" }

func agyCapabilities() ProviderCapabilities {
	return ProviderCapabilities{
		SwapScope:              ScopeGlobal,
		SupportsAutoSwap:       true,
		SupportsQuotaRefresh:   true,
		SupportsDoctor:         true,
		SupportsIsolatedLaunch: false,
		PreferBoundarySwap:     true,
		SharedAuthWith:         []string{"gemini"},
	}
}

func (a *AgyAdapter) Snapshot(ctx context.Context) (ProviderSnapshot, error) {
	if a.bridge != nil {
		snap, err := a.bridge.Snapshot(ctx, false)
		if err == nil {
			return snap, nil
		}
		// Fall back to non-secret file reader if bridge returns transient error.
		if fileSnap, fErr := a.snapshotFromFiles(); fErr == nil {
			fileSnap.Stale = true
			fileSnap.Warnings = append(fileSnap.Warnings, "bridge fallback: "+err.Error())
			return fileSnap, nil
		}
		return snap, err
	}
	return a.snapshotFromFiles()
}

func (a *AgyAdapter) Refresh(ctx context.Context) (ProviderSnapshot, error) {
	if a.bridge != nil {
		return a.bridge.Snapshot(ctx, true)
	}
	var refreshWarn string
	if a.runner != nil {
		if bin, err := a.runner.LookPath("agy-swap"); err == nil && bin != "" {
			_, stderr, code, runErr := a.runner.Run(ctx, bin, "limits", "--refresh")
			if runErr != nil || code != 0 {
				msg := strings.TrimSpace(string(stderr))
				if msg == "" && runErr != nil {
					msg = runErr.Error()
				}
				if msg == "" {
					msg = fmt.Sprintf("exit %d", code)
				}
				refreshWarn = "quota refresh failed: " + msg
			}
		}
	}
	snap, err := a.snapshotFromFiles()
	if refreshWarn != "" {
		snap.Stale = true
		snap.Warnings = append(snap.Warnings, refreshWarn)
	}
	return snap, err
}

func (a *AgyAdapter) Swap(ctx context.Context, req SwapRequest) (SwapResult, error) {
	if strings.EqualFold(req.Mode, "isolated") {
		return SwapResult{}, errors.New("agy uses a shared ~/.gemini global session and does not support native per-pane isolation without synthetic HOME")
	}
	if req.DryRun {
		snap, err := a.Snapshot(ctx)
		if err != nil {
			return SwapResult{}, err
		}
		target := req.Account
		if target == "" || strings.EqualFold(target, "best") {
			target = snap.RecommendedID
		}
		return SwapResult{
			Provider:     "agy",
			Switched:     false,
			Mode:         "global",
			From:         snap.ActiveAccount,
			To:           target,
			Reason:       "dry_run",
			BoundaryNote: "global switch updates ~/.gemini session shared by agy panes and gemini OAuth",
		}, nil
	}
	if a.bridge != nil {
		return a.bridge.Switch(ctx, req)
	}
	if a.runner == nil {
		return SwapResult{}, errors.New("agy switch requires AgyBridge or CommandRunner")
	}
	bin, err := a.runner.LookPath("agy-swap")
	if err != nil {
		return SwapResult{}, fmt.Errorf("agy-swap binary not found: %w", err)
	}
	args := []string{}
	isBest := strings.TrimSpace(req.Account) == "" || strings.EqualFold(strings.TrimSpace(req.Account), "best")
	if isBest {
		args = append(args, "next")
		if fam := strings.TrimSpace(req.Family); fam != "" {
			cleanFam, famErr := ValidateCLIArg("family", fam, true)
			if famErr != nil {
				return SwapResult{Provider: "agy", Mode: "global", Switched: false, Reason: famErr.Error()}, famErr
			}
			args = append(args, "--family", cleanFam)
		}
		if req.NoRestartIDE {
			args = append(args, "--no-restart-ide")
		}
	} else {
		cleanAccount, accErr := ValidateCLIArg("account", req.Account, true)
		if accErr != nil {
			return SwapResult{Provider: "agy", Mode: "global", Switched: false, Reason: accErr.Error()}, accErr
		}
		args = append(args, "switch")
		if req.NoRestartIDE {
			args = append(args, "--no-restart-ide")
		}
		args = append(args, "--", cleanAccount)
	}
	_, stderr, code, runErr := a.runner.Run(ctx, bin, args...)
	if runErr != nil || code != 0 {
		msg := strings.TrimSpace(string(stderr))
		if msg == "" && runErr != nil {
			msg = runErr.Error()
		}
		return SwapResult{Provider: "agy", Mode: "global", Switched: false, Reason: msg}, fmt.Errorf("agy-swap failed (exit %d): %s", code, msg)
	}
	switchedTo := ""
	if snap, snapErr := a.snapshotFromFiles(); snapErr == nil {
		switchedTo = snap.ActiveAccount
	}
	return SwapResult{
		Provider:     "agy",
		Switched:     true,
		Mode:         "global",
		To:           switchedTo,
		Reason:       "switched",
		BoundaryNote: "global switch updated ~/.gemini session (shared with gemini OAuth)",
	}, nil
}

// BuildIsolatedLaunch constructs a manual/non-auto-swap agy argv using
// AGY_SWAP_NO_AUTO=1 to guarantee mutual exclusion with ~/.local/bin/agy wrapper.
func (a *AgyAdapter) BuildIsolatedLaunch(_ string, extraArgs []string) ([]string, map[string]string, error) {
	argv := make([]string, 0, 3+len(extraArgs))
	argv = append(argv, "env", "AGY_SWAP_NO_AUTO=1", "agy")
	argv = append(argv, extraArgs...)
	return argv, map[string]string{"AGY_SWAP_NO_AUTO": "1"}, nil
}

func (a *AgyAdapter) Doctor(ctx context.Context) []DoctorCheck {
	if a.bridge != nil {
		return a.bridge.Doctor(ctx)
	}
	checks := []DoctorCheck{}
	if _, err := os.Stat(filepath.Join(a.configDir, "accounts.json")); err != nil {
		checks = append(checks, DoctorCheck{Provider: "agy", Name: "accounts", Status: "warning", Message: "accounts.json not found"})
	} else {
		checks = append(checks, DoctorCheck{Provider: "agy", Name: "accounts", Status: "ok", Message: "accounts.json present"})
	}
	return checks
}

// ToggleAutoSwap delegates global auto-swap toggling to the native bridge.
func (a *AgyAdapter) ToggleAutoSwap(ctx context.Context, enabled bool) error {
	if a.bridge != nil {
		return a.bridge.ToggleAutoSwap(ctx, enabled)
	}
	if a.runner == nil {
		return errors.New("agy auto-swap toggle requires bridge or runner")
	}
	bin, err := a.runner.LookPath("agy-swap")
	if err != nil {
		return err
	}
	sub := "disable"
	if enabled {
		sub = "enable"
	}
	_, stderr, code, runErr := a.runner.Run(ctx, bin, "auto-swap", sub, "--json")
	if runErr != nil || code != 0 {
		return fmt.Errorf("agy-swap auto-swap %s failed (exit %d): %s", sub, code, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// ResetBreaker clears agy-swap's persisted circuit breaker.
func (a *AgyAdapter) ResetBreaker(ctx context.Context) error {
	if a.bridge != nil {
		return a.bridge.ResetBreaker(ctx)
	}
	if a.runner == nil {
		return nil
	}
	bin, err := a.runner.LookPath("agy-swap")
	if err != nil {
		return err
	}
	_, stderr, code, runErr := a.runner.Run(ctx, bin, "auto-swap", "reset", "--json")
	if runErr != nil || code != 0 {
		return fmt.Errorf("agy-swap auto-swap reset failed (exit %d): %s", code, strings.TrimSpace(string(stderr)))
	}
	return nil
}

type agyDiskMetadata struct {
	aliasByEmail    map[string]string
	autoSwapEnabled bool
	breakerOpen     bool
	breakerReason   string
	activeEmail     string
	quotaCache      map[string]map[string]any
}

func (a *AgyAdapter) loadDiskMetadata() agyDiskMetadata {
	meta := agyDiskMetadata{
		aliasByEmail: map[string]string{},
		quotaCache:   map[string]map[string]any{},
	}
	var qc struct {
		Accounts map[string]struct {
			QuotaSnapshot map[string]any `json:"quota_snapshot"`
		} `json:"accounts"`
	}
	if raw, err := os.ReadFile(filepath.Join(a.configDir, "quota-cache.json")); err == nil && json.Unmarshal(raw, &qc) == nil {
		for email, entry := range qc.Accounts {
			if entry.QuotaSnapshot != nil {
				meta.quotaCache[strings.ToLower(strings.TrimSpace(email))] = entry.QuotaSnapshot
			}
		}
	}
	var cfg struct {
		Aliases  map[string]string `json:"aliases"`
		AutoSwap struct {
			Enabled bool `json:"enabled"`
		} `json:"auto_swap"`
	}
	if raw, err := os.ReadFile(filepath.Join(a.configDir, "config.json")); err == nil && json.Unmarshal(raw, &cfg) == nil {
		for alias, email := range cfg.Aliases {
			meta.aliasByEmail[strings.ToLower(strings.TrimSpace(email))] = alias
		}
		meta.autoSwapEnabled = cfg.AutoSwap.Enabled
	}
	var rt struct {
		AutoSwap *struct {
			CircuitOpen   bool   `json:"circuit_open"`
			CircuitReason string `json:"circuit_reason"`
		} `json:"auto_swap"`
	}
	if raw, err := os.ReadFile(filepath.Join(a.configDir, "runtime-state.json")); err == nil && json.Unmarshal(raw, &rt) == nil && rt.AutoSwap != nil {
		meta.breakerOpen = rt.AutoSwap.CircuitOpen
		meta.breakerReason = rt.AutoSwap.CircuitReason
	}
	if a.homeDir != "" {
		var ga struct {
			Active string `json:"active"`
		}
		if raw, err := os.ReadFile(filepath.Join(a.homeDir, ".gemini", "google_accounts.json")); err == nil && json.Unmarshal(raw, &ga) == nil {
			meta.activeEmail = strings.ToLower(strings.TrimSpace(ga.Active))
		}
	}
	return meta
}

func buildAgyAccountSnapshot(key string, slot int, rawAcc map[string]any, meta agyDiskMetadata, now time.Time) AccountSnapshot {
	email := strings.ToLower(strings.TrimSpace(asString(rawAcc["email"])))
	if email == "" {
		email = strings.ToLower(strings.TrimSpace(key))
	}
	alias := meta.aliasByEmail[email]
	acct := AccountSnapshot{
		Provider:  "agy",
		ID:        email,
		Email:     email,
		Alias:     alias,
		Label:     ShortEmailLabel(email, alias),
		Slot:      slot,
		Active:    meta.activeEmail != "" && strings.EqualFold(meta.activeEmail, email),
		Protected: asBool(rawAcc["protected"]),
		Eligible:  true,
		Health:    HealthUnknown,
	}
	var qSnap map[string]any
	var snapObs time.Time
	var hasSnapObs bool
	if rawSnap, ok := rawAcc["quota_snapshot"].(map[string]any); ok && rawSnap != nil {
		qSnap = rawSnap
		if ts, err := parseISOTime(asString(rawSnap["observed_at"])); err == nil {
			snapObs = ts
			hasSnapObs = true
		}
	}
	if hot, ok := meta.quotaCache[email]; ok && hot != nil {
		hotTS, hotErr := parseISOTime(asString(hot["observed_at"]))
		if qSnap == nil || !hasSnapObs || (hotErr == nil && !hotTS.Before(snapObs)) {
			qSnap = hot
			if hotErr == nil {
				snapObs = hotTS
				hasSnapObs = true
			}
		}
	}
	if qSnap != nil {
		acct.ObservedAt = asString(qSnap["observed_at"])
		if tierMap, ok := qSnap["tier"].(map[string]any); ok {
			acct.Tier = asString(tierMap["name"])
			if acct.Tier == "" {
				acct.Tier = asString(tierMap["id"])
			}
		}
		acct.Pools = extractAgyPoolsAt(qSnap["groups"], rawAcc["quota_limits"], snapObs, now)
		acct.RemainingPct, acct.EarliestResetAt = FinalizePools(acct.Pools)
		acct.Health = HealthFromRemaining(acct.RemainingPct)
	} else if limits := extractAgyPoolsAt(nil, rawAcc["quota_limits"], time.Time{}, now); len(limits) > 0 {
		acct.Pools = limits
		acct.RemainingPct, acct.EarliestResetAt = FinalizePools(acct.Pools)
		acct.Health = HealthFromRemaining(acct.RemainingPct)
	}
	if elig, ok := rawAcc["eligibility"].(map[string]any); ok {
		eligState := strings.ToLower(strings.TrimSpace(asString(elig["state"])))
		if eligState == "" {
			eligState = strings.ToLower(strings.TrimSpace(asString(elig["status"])))
		}
		switch eligState {
		case "suspended":
			acct.Health = HealthSuspended
			acct.Eligible = false
			acct.Warnings = append(acct.Warnings, "account suspended")
		case "verify_required":
			acct.Health = HealthVerify
			acct.Eligible = false
			acct.Warnings = append(acct.Warnings, "verification required")
		}
	}
	if strings.EqualFold(asString(rawAcc["token_status"]), "reauth_required") {
		acct.Health = HealthReauth
		acct.Eligible = false
		acct.Warnings = append(acct.Warnings, "reauth required")
	}
	return acct
}

// snapshotFromFiles reads ONLY non-secret metadata files from ~/.gemini/agy-swap/
// and ~/.gemini/google_accounts.json. NEVER reads vault.json or oauth tokens.
func (a *AgyAdapter) snapshotFromFiles() (ProviderSnapshot, error) {
	now := a.now().UTC()
	snap := ProviderSnapshot{
		ID:           "agy",
		Name:         "Antigravity",
		Capabilities: agyCapabilities(),
		Health:       HealthOffline,
		Accounts:     []AccountSnapshot{},
		ObservedAt:   now.Format(time.RFC3339),
	}
	if a.runner != nil {
		if p, err := a.runner.LookPath("agy-swap"); err == nil {
			snap.BinaryPath = p
			snap.Available = true
		}
	}
	accRaw, err := os.ReadFile(filepath.Join(a.configDir, "accounts.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return snap, nil
		}
		return snap, err
	}
	snap.Available = true
	var rawAccounts map[string]map[string]any
	if err := json.Unmarshal(accRaw, &rawAccounts); err != nil {
		return snap, fmt.Errorf("parse agy accounts.json: %w", err)
	}
	meta := a.loadDiskMetadata()
	snap.AutoSwapEnabled = meta.autoSwapEnabled
	snap.BreakerOpen = meta.breakerOpen
	snap.BreakerReason = meta.breakerReason

	keys := make([]string, 0, len(rawAccounts))
	for key := range rawAccounts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for i, key := range keys {
		acct := buildAgyAccountSnapshot(key, i+1, rawAccounts[key], meta, now)
		if acct.Active {
			snap.ActiveAccount = acct.ID
			snap.ActiveLabel = acct.Label
			snap.RemainingPct = acct.RemainingPct
			snap.EarliestResetAt = acct.EarliestResetAt
			snap.Health = acct.Health
		}
		snap.Accounts = append(snap.Accounts, acct)
	}
	if snap.BreakerOpen {
		snap.Health = HealthBreaker
		snap.Warnings = append(snap.Warnings, "circuit breaker open: "+snap.BreakerReason)
	} else if snap.ActiveAccount == "" && len(snap.Accounts) > 0 {
		snap.Health = HealthUnknown
	}
	snap.RecommendedID = RecommendStickyFillFirst(snap.Accounts, 10)
	return snap, nil
}

func extractAgyPools(rawGroups any) []PoolSnapshot {
	return extractAgyPoolsAt(rawGroups, nil, time.Time{}, time.Time{})
}

func agyPoolResetPassed(resetAt, now time.Time) bool {
	return !now.IsZero() && !resetAt.IsZero() && now.After(resetAt.Add(15*time.Second))
}

func agyLimitAppliesToPool(family, poolID string) bool {
	fam := strings.ToLower(strings.TrimSpace(family))
	pid := strings.ToLower(strings.TrimSpace(poolID))
	if fam == "" || pid == "" {
		return fam == pid
	}
	if fam == pid || strings.Contains(pid, fam) || strings.Contains(fam, pid) {
		return true
	}
	isThird := fam == "claude" || fam == "gpt" || fam == "third_party" || strings.Contains(fam, "opus") || strings.Contains(fam, "sonnet") || strings.Contains(fam, "gpt")
	if isThird && (pid == "third_party" || strings.HasPrefix(pid, "3p-")) {
		return true
	}
	if strings.Contains(fam, "gemini") && (pid == "gemini" || strings.HasPrefix(pid, "g-")) {
		return true
	}
	if strings.Contains(fam, "argon") && strings.Contains(pid, "argon") {
		return true
	}
	return false
}

func extractAgyPoolsAt(rawGroups any, rawLimits any, snapObs, now time.Time) []PoolSnapshot {
	type bucketInfo struct {
		present bool
		frac    float64
		resetAt time.Time
		win     string
		id      string
		label   string
	}
	var out []PoolSnapshot
	if groups, ok := rawGroups.([]any); ok {
		out = make([]PoolSnapshot, 0, len(groups)*2)
		for _, rg := range groups {
			g, ok := rg.(map[string]any)
			if !ok {
				continue
			}
			gid := asString(g["id"])
			gname := asString(g["name"])
			buckets, ok := g["buckets"].([]any)
			if !ok {
				continue
			}
			var weekly, fiveHour, other bucketInfo
			for _, rb := range buckets {
				b, ok := rb.(map[string]any)
				if !ok {
					continue
				}
				frac, hasFrac := asFloat(b["remaining_fraction"])
				if !hasFrac {
					continue
				}
				win := asString(b["window"])
				id := asString(b["id"])
				if id == "" {
					id = gid + "-" + win
				}
				label := gname
				if bname := asString(b["name"]); bname != "" {
					label = strings.TrimSpace(gname + " " + bname)
				}
				resetTS, _ := parseISOTime(asString(b["reset_at"]))
				cand := bucketInfo{present: true, frac: frac, resetAt: resetTS, win: win, id: id, label: label}
				switch strings.ToLower(strings.TrimSpace(win)) {
				case "weekly":
					weekly = cand
				case "5h":
					fiveHour = cand
				default:
					if !other.present || cand.frac < other.frac {
						other = cand
					}
				}
			}
			emitBucket := func(bk bucketInfo) {
				if !bk.present {
					return
				}
				var remPtr, usedPtr *float64
				if !(bk.frac <= 0.0001 && agyPoolResetPassed(bk.resetAt, now)) {
					rem, used := RemainingFromFraction(bk.frac)
					remPtr, usedPtr = FloatPtr(rem), FloatPtr(used)
				}
				resetStr := ""
				if !bk.resetAt.IsZero() {
					resetStr = bk.resetAt.UTC().Format(time.RFC3339)
				}
				out = append(out, PoolSnapshot{
					ID:           bk.id,
					Label:        bk.label,
					Window:       bk.win,
					RemainingPct: remPtr,
					UsedPct:      usedPtr,
					ResetAt:      resetStr,
				})
			}
			if !now.IsZero() && fiveHour.present && fiveHour.frac <= 0.0001 && agyPoolResetPassed(fiveHour.resetAt, now) &&
				weekly.present && weekly.frac > 0.0001 && !agyPoolResetPassed(weekly.resetAt, now) {
				emitBucket(weekly)
				emitBucket(other)
				continue
			}
			emitBucket(fiveHour)
			emitBucket(weekly)
			emitBucket(other)
		}
	}
	if !now.IsZero() {
		if limits, ok := rawLimits.(map[string]any); ok {
			for _, raw := range limits {
				lim, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				resetAt, err := parseISOTime(asString(lim["reset_at"]))
				if err != nil || !resetAt.After(now) {
					continue
				}
				obsAt, obsErr := parseISOTime(asString(lim["observed_at"]))
				src := strings.ToLower(strings.TrimSpace(asString(lim["source"])))
				if !snapObs.IsZero() && src != "auto_429" && (obsErr != nil || obsAt.Before(snapObs)) {
					continue
				}
				fam := asString(lim["family"])
				if fam == "" {
					fam = asString(lim["model"])
				}
				covered := false
				for i := range out {
					if agyLimitAppliesToPool(fam, out[i].ID) {
						if out[i].RemainingPct == nil || *out[i].RemainingPct > 0 {
							out[i].RemainingPct = FloatPtr(0)
							out[i].UsedPct = FloatPtr(100)
							out[i].ResetAt = resetAt.UTC().Format(time.RFC3339)
						}
						covered = true
					}
				}
				if !covered {
					id := fam
					if id == "" {
						id = "cooldown"
					}
					out = append(out, PoolSnapshot{
						ID:           id,
						Label:        id,
						Window:       "cooldown",
						RemainingPct: FloatPtr(0),
						UsedPct:      FloatPtr(100),
						ResetAt:      resetAt.UTC().Format(time.RFC3339),
					})
				}
			}
		}
	}
	return out
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func asBool(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

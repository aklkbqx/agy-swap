package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// CodexAdapter reads non-secret account & quota metadata from
// `~/.codex/accounts/registry.json` (NEVER reading `*.auth.json`) and supports
// per-pane isolated launches via `CODEX_HOME` or `codex -p <profile>` without
// ever mutating `~/.codex/config.toml` (preserving `sha256-hooks-state` trust).
type CodexAdapter struct {
	homeDir string
	runner  CommandRunner
	now     func() time.Time
}

func NewCodexAdapter(homeDir string, runner CommandRunner) *CodexAdapter {
	return &CodexAdapter{
		homeDir: homeDir,
		runner:  runner,
		now:     time.Now,
	}
}

func (c *CodexAdapter) ID() string { return "codex" }

func codexCapabilities() ProviderCapabilities {
	return ProviderCapabilities{
		SwapScope:              ScopePaneIsolated,
		SupportsAutoSwap:       true,
		SupportsQuotaRefresh:   false, // read-only from registry.json; never touches *.auth.json
		SupportsDoctor:         true,
		SupportsIsolatedLaunch: true,
		PreferBoundarySwap:     true,
	}
}

type codexUsageWindow struct {
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes int     `json:"window_minutes"`
	ResetsAt      int64   `json:"resets_at"` // unix seconds or ms
}

type codexRegistry struct {
	SchemaVersion              int    `json:"schema_version"`
	ActiveAccountKey           string `json:"active_account_key"`
	ActiveAccountActivatedAtMs int64  `json:"active_account_activated_at_ms"`
	AutoSwitch                 struct {
		Enabled                bool `json:"enabled"`
		Threshold5hPercent     int  `json:"threshold_5h_percent"`
		ThresholdWeeklyPercent int  `json:"threshold_weekly_percent"`
	} `json:"auto_switch"`
	Accounts []struct {
		AccountKey string `json:"account_key"`
		Email      string `json:"email"`
		Alias      string `json:"alias"`
		Plan       string `json:"plan"`
		AuthMode   string `json:"auth_mode"`
		LastUsedAt int64  `json:"last_used_at"`
		LastUsage  *struct {
			Primary   *codexUsageWindow `json:"primary"`
			Secondary *codexUsageWindow `json:"secondary"`
			PlanType  string            `json:"plan_type"`
		} `json:"last_usage"`
		LastUsageAt int64 `json:"last_usage_at"`
	} `json:"accounts"`
}

func (c *CodexAdapter) registryPath() string {
	return filepath.Join(c.homeDir, ".codex", "accounts", "registry.json")
}

func (c *CodexAdapter) Snapshot(_ context.Context) (ProviderSnapshot, error) {
	now := c.now().UTC()
	snap := ProviderSnapshot{
		ID:           "codex",
		Name:         "OpenAI Codex",
		Capabilities: codexCapabilities(),
		Health:       HealthOffline,
		Accounts:     []AccountSnapshot{},
		ObservedAt:   now.Format(time.RFC3339),
	}
	if c.runner != nil {
		if p, err := c.runner.LookPath("codex"); err == nil && p != "" {
			snap.BinaryPath = p
			snap.Available = true
		}
	}
	raw, err := os.ReadFile(c.registryPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return snap, nil
		}
		return snap, err
	}
	snap.Available = true
	return ParseCodexRegistryJSON(raw, snap.BinaryPath, now)
}

// ParseCodexRegistryJSON parses `~/.codex/accounts/registry.json` into a
// normalized ProviderSnapshot with inverted remaining_pct polarity.
func ParseCodexRegistryJSON(raw []byte, bin string, now time.Time) (ProviderSnapshot, error) {
	var reg codexRegistry
	if err := json.Unmarshal(raw, &reg); err != nil {
		return ProviderSnapshot{}, fmt.Errorf("parse codex registry.json: %w", err)
	}
	snap := ProviderSnapshot{
		ID:              "codex",
		Name:            "OpenAI Codex",
		Available:       true,
		BinaryPath:      bin,
		Capabilities:    codexCapabilities(),
		Health:          HealthUnknown,
		AutoSwapEnabled: reg.AutoSwitch.Enabled,
		Accounts:        make([]AccountSnapshot, 0, len(reg.Accounts)),
		ObservedAt:      now.UTC().Format(time.RFC3339),
	}
	for i, item := range reg.Accounts {
		id := strings.TrimSpace(item.Email)
		if id == "" {
			id = strings.TrimSpace(item.AccountKey)
		}
		active := reg.ActiveAccountKey != "" && item.AccountKey == reg.ActiveAccountKey
		tier := strings.TrimSpace(item.Plan)
		if tier == "" && item.LastUsage != nil {
			tier = strings.TrimSpace(item.LastUsage.PlanType)
		}
		acct := AccountSnapshot{
			Provider:   "codex",
			ID:         id,
			Email:      strings.TrimSpace(item.Email),
			Alias:      strings.TrimSpace(item.Alias),
			Label:      ShortEmailLabel(item.Email, item.Alias),
			Slot:       i + 1,
			Tier:       tier,
			Active:     active,
			Eligible:   true,
			Health:     HealthUnknown,
			ObservedAt: unixTimestampISO(item.LastUsageAt),
		}
		if item.LastUsage != nil {
			var pools []PoolSnapshot
			if item.LastUsage.Primary != nil {
				rem, used := RemainingFromUsedPct(item.LastUsage.Primary.UsedPercent)
				winLabel, winID := codexWindowLabel(item.LastUsage.Primary.WindowMinutes, "5h", "Primary")
				pools = append(pools, PoolSnapshot{
					ID:           winID,
					Label:        winLabel,
					Window:       winID,
					RemainingPct: FloatPtr(rem),
					UsedPct:      FloatPtr(used),
					ResetAt:      unixTimestampISO(item.LastUsage.Primary.ResetsAt),
				})
			}
			if item.LastUsage.Secondary != nil {
				rem, used := RemainingFromUsedPct(item.LastUsage.Secondary.UsedPercent)
				winLabel, winID := codexWindowLabel(item.LastUsage.Secondary.WindowMinutes, "weekly", "Secondary")
				pools = append(pools, PoolSnapshot{
					ID:           winID,
					Label:        winLabel,
					Window:       winID,
					RemainingPct: FloatPtr(rem),
					UsedPct:      FloatPtr(used),
					ResetAt:      unixTimestampISO(item.LastUsage.Secondary.ResetsAt),
				})
			}
			acct.Pools = pools
			acct.RemainingPct, acct.EarliestResetAt = FinalizePools(acct.Pools)
			acct.Health = HealthFromRemaining(acct.RemainingPct)
		}
		if active {
			snap.ActiveAccount = acct.ID
			snap.ActiveLabel = acct.Label
			snap.RemainingPct = acct.RemainingPct
			snap.EarliestResetAt = acct.EarliestResetAt
			snap.Health = acct.Health
		}
		snap.Accounts = append(snap.Accounts, acct)
	}
	snap.RecommendedID = RecommendStickyFillFirst(snap.Accounts, 10)
	return snap, nil
}

func codexWindowLabel(minutes int, fallbackID, fallbackLabel string) (string, string) {
	switch {
	case minutes > 0 && minutes <= 360:
		return fmt.Sprintf("%dh", minutes/60), "5h"
	case minutes >= 1440:
		return "Weekly", "weekly"
	default:
		return fallbackLabel, fallbackID
	}
}

func unixTimestampISO(v int64) string {
	if v <= 0 {
		return ""
	}
	// Auto-detect milliseconds vs seconds.
	if v > 1e12 {
		return time.UnixMilli(v).UTC().Format(time.RFC3339)
	}
	return time.Unix(v, 0).UTC().Format(time.RFC3339)
}

func (c *CodexAdapter) Refresh(ctx context.Context) (ProviderSnapshot, error) {
	return c.Snapshot(ctx)
}

func (c *CodexAdapter) Swap(ctx context.Context, req SwapRequest) (SwapResult, error) {
	snap, err := c.Snapshot(ctx)
	if err != nil {
		return SwapResult{}, err
	}
	target := strings.TrimSpace(req.Account)
	if target == "" || strings.EqualFold(target, "best") {
		target = snap.RecommendedID
	}
	if target == "" {
		return SwapResult{}, errors.New("no eligible codex account found in registry.json")
	}
	// Codex preserves sha256-hooks-state in ~/.codex/config.toml and never
	// mutates ~/.codex/auth.json directly; always return an isolated launch plan.
	argv, env, err := c.BuildIsolatedLaunch(target, nil)
	if err != nil {
		return SwapResult{}, err
	}
	switched := !req.DryRun
	reason := "isolated_codex_home_prepared"
	if req.DryRun {
		reason = "dry_run"
	}
	return SwapResult{
		Provider:     "codex",
		Switched:     switched,
		Mode:         "isolated",
		From:         snap.ActiveAccount,
		To:           target,
		Reason:       reason,
		LaunchArgv:   argv,
		LaunchEnv:    env,
		BoundaryNote: "isolated CODEX_HOME / profile launch preserves ~/.codex/config.toml sha256-hooks-state trust",
	}, nil
}

var safeProfileSlugRE = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// BuildIsolatedLaunch prepares an isolated Codex launch using CODEX_HOME (or
// `-p <profile>` when prefixed with `profile:`) without mutating config.toml.
func (c *CodexAdapter) BuildIsolatedLaunch(account string, extraArgs []string) ([]string, map[string]string, error) {
	account = strings.TrimSpace(account)
	if account == "" {
		return nil, nil, errors.New("codex isolated launch requires an account or profile name")
	}
	if strings.HasPrefix(account, "profile:") {
		profile := strings.TrimSpace(strings.TrimPrefix(account, "profile:"))
		if profile == "" || strings.HasPrefix(profile, "-") || strings.Contains(profile, "..") || strings.ContainsAny(profile, `/\`) || RejectControlChars("codex profile", profile) != nil {
			return nil, nil, errors.New("invalid codex profile name")
		}
		argv := make([]string, 0, 3+len(extraArgs))
		argv = append(argv, "codex", "-p", profile)
		argv = append(argv, extraArgs...)
		return argv, nil, nil
	}
	slug := strings.Trim(safeProfileSlugRE.ReplaceAllString(strings.ToLower(account), "-"), "-.")
	for strings.Contains(slug, "..") {
		slug = strings.ReplaceAll(slug, "..", "-")
	}
	if slug == "" || slug == "." {
		slug = "default"
	}
	codexHome := filepath.Join(c.homeDir, ".codex-homes", slug)
	argv := make([]string, 0, 3+len(extraArgs))
	argv = append(argv, "env", "CODEX_HOME="+codexHome, "codex")
	argv = append(argv, extraArgs...)
	return argv, map[string]string{"CODEX_HOME": codexHome}, nil
}

func (c *CodexAdapter) Doctor(_ context.Context) []DoctorCheck {
	checks := []DoctorCheck{}
	if c.runner != nil {
		if bin, err := c.runner.LookPath("codex"); err == nil {
			checks = append(checks, DoctorCheck{Provider: "codex", Name: "binary", Status: "ok", Message: "codex at " + bin})
		} else {
			checks = append(checks, DoctorCheck{Provider: "codex", Name: "binary", Status: "warning", Message: "codex not on PATH"})
		}
	}
	if _, err := os.Stat(c.registryPath()); err != nil {
		checks = append(checks, DoctorCheck{Provider: "codex", Name: "registry", Status: "warning", Message: "registry.json not found"})
	} else {
		checks = append(checks, DoctorCheck{Provider: "codex", Name: "registry", Status: "ok", Message: "registry.json readable (read-only; hooks trust untouched)"})
	}
	return checks
}

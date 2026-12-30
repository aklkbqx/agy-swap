package providers

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// ValidateCLIArg rejects ASCII control characters and optionally a leading hyphen.
func ValidateCLIArg(field, raw string, forbidLeadingDash bool) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", fmt.Errorf("%s is required", field)
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] == 0x7f {
			return "", fmt.Errorf("invalid %s: control character disallowed", field)
		}
	}
	if forbidLeadingDash && strings.HasPrefix(v, "-") {
		return "", fmt.Errorf("invalid %s: leading '-' disallowed", field)
	}
	return v, nil
}

// RejectControlChars validates non-empty/optional strings against ASCII C0/DEL control bytes.
func RejectControlChars(field, raw string) error {
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return fmt.Errorf("invalid %s: control character disallowed", field)
		}
	}
	return nil
}

// ValidateEnvKey checks whether name is a safe POSIX environment variable identifier.
func ValidateEnvKey(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

// SwapScope declares whether a provider switches a single host-wide active
// session, isolates accounts per terminal pane, or supports both.
type SwapScope string

const (
	ScopeGlobal       SwapScope = "global"
	ScopePaneIsolated SwapScope = "pane"
	ScopeHybrid       SwapScope = "hybrid"
)

// AccountHealth is the normalized health status across all AI providers.
type AccountHealth string

const (
	HealthReady     AccountHealth = "ready"
	HealthLow       AccountHealth = "low"
	HealthLimited   AccountHealth = "limited"
	HealthBreaker   AccountHealth = "breaker"
	HealthVerify    AccountHealth = "verify"
	HealthReauth    AccountHealth = "reauth"
	HealthSuspended AccountHealth = "suspended"
	HealthOffline   AccountHealth = "offline"
	HealthUnknown   AccountHealth = "unknown"
)

// PoolSnapshot normalizes a single quota window across any provider so UI and
// policy engines ALWAYS see remaining_pct in [0, 100] (100 = full headroom).
type PoolSnapshot struct {
	ID           string   `json:"id"`
	Label        string   `json:"label"`
	Window       string   `json:"window,omitempty"` // "5h" | "weekly" | "7d" | "spend"
	RemainingPct *float64 `json:"remaining_pct"`
	UsedPct      *float64 `json:"used_pct"`
	ResetAt      string   `json:"reset_at,omitempty"`
	Binding      bool     `json:"binding,omitempty"`
}

// AccountSnapshot represents one non-secret account/profile entry.
type AccountSnapshot struct {
	// SkipRecommendation excludes an automated target without implying that
	// the user must leave an otherwise healthy active session.
	SkipRecommendation bool           `json:"-"`
	Provider           string         `json:"provider"`
	ID                 string         `json:"id"`
	Label              string         `json:"label"`
	Email              string         `json:"email,omitempty"`
	Alias              string         `json:"alias,omitempty"`
	Slot               int            `json:"slot,omitempty"`
	Tier               string         `json:"tier,omitempty"`
	Paid               *bool          `json:"paid,omitempty"`
	Trial              bool           `json:"trial,omitempty"`
	Restricted         bool           `json:"restricted,omitempty"`
	Active             bool           `json:"active"`
	Eligible           bool           `json:"eligible"`
	Protected          bool           `json:"protected,omitempty"`
	Disabled           bool           `json:"disabled,omitempty"`
	Health             AccountHealth  `json:"health"`
	RemainingPct       *float64       `json:"remaining_pct"`
	UsableRemainingPct *float64       `json:"usable_remaining_pct,omitempty"`
	ModelSummary       string         `json:"model_summary,omitempty"`
	Pools              []PoolSnapshot `json:"pools,omitempty"`
	EarliestResetAt    string         `json:"earliest_reset_at,omitempty"`
	ObservedAt         string         `json:"observed_at,omitempty"`
	Stale              bool           `json:"stale,omitempty"`
	Warnings           []string       `json:"warnings,omitempty"`
}

// ProviderCapabilities advertises how each provider can be controlled safely.
type ProviderCapabilities struct {
	SwapScope              SwapScope `json:"swap_scope"`
	SupportsAutoSwap       bool      `json:"supports_auto_swap"`
	SupportsQuotaRefresh   bool      `json:"supports_quota_refresh"`
	SupportsDoctor         bool      `json:"supports_doctor"`
	SupportsIsolatedLaunch bool      `json:"supports_isolated_launch"`
	PreferBoundarySwap     bool      `json:"prefer_boundary_swap"` // true for thinking-signature / trajectory safety
	SharedAuthWith         []string  `json:"shared_auth_with,omitempty"`
}

// ProviderSnapshot is the normalized read model for one provider.
type ProviderSnapshot struct {
	// Nil uses the supervisor default for providers without a local policy.
	SwitchOutPct    *float64             `json:"-"`
	ID              string               `json:"id"`
	Name            string               `json:"name"`
	Available       bool                 `json:"available"`
	BinaryPath      string               `json:"binary_path,omitempty"`
	Capabilities    ProviderCapabilities `json:"capabilities"`
	ActiveAccount   string               `json:"active_account,omitempty"`
	ActiveLabel     string               `json:"active_label,omitempty"`
	Health          AccountHealth        `json:"health"`
	RemainingPct    *float64             `json:"remaining_pct"`
	EarliestResetAt string               `json:"earliest_reset_at,omitempty"`
	BreakerOpen     bool                 `json:"breaker_open,omitempty"`
	BreakerReason   string               `json:"breaker_reason,omitempty"`
	AutoSwapEnabled bool                 `json:"auto_swap_enabled,omitempty"`
	Accounts        []AccountSnapshot    `json:"accounts"`
	RecommendedID   string               `json:"recommended_id,omitempty"`
	Warnings        []string             `json:"warnings,omitempty"`
	ObservedAt      string               `json:"observed_at,omitempty"`
	Stale           bool                 `json:"stale,omitempty"`
}

// SwapRequest describes a provider account switch or isolated launch request.
type SwapRequest struct {
	Provider     string `json:"provider"`
	Account      string `json:"account"`        // email, alias, slot, id, or "best"
	Mode         string `json:"mode,omitempty"` // "global" | "isolated"
	Family       string `json:"family,omitempty"`
	NoRestartIDE bool   `json:"no_restart_ide,omitempty"`
	Force        bool   `json:"force,omitempty"`
	DryRun       bool   `json:"dry_run,omitempty"`
	Automated    bool   `json:"automated,omitempty"`
}

// SwapResult summarizes the outcome of a switch or isolated launch preparation.
type SwapResult struct {
	Provider     string            `json:"provider"`
	Switched     bool              `json:"switched"`
	Mode         string            `json:"mode"` // "global" | "isolated"
	From         string            `json:"from,omitempty"`
	To           string            `json:"to,omitempty"`
	Reason       string            `json:"reason,omitempty"`
	LaunchArgv   []string          `json:"launch_argv,omitempty"`
	LaunchEnv    map[string]string `json:"launch_env,omitempty"`
	Warnings     []string          `json:"warnings,omitempty"`
	BoundaryNote string            `json:"boundary_note,omitempty"`
}

// DoctorCheck is a single non-secret diagnostic result.
type DoctorCheck struct {
	Provider string `json:"provider"`
	Name     string `json:"name"`
	Status   string `json:"status"` // "ok" | "warning" | "error"
	Message  string `json:"message"`
}

// ProviderAdapter defines the contract implemented by each AI CLI provider.
type ProviderAdapter interface {
	ID() string
	Snapshot(ctx context.Context) (ProviderSnapshot, error)
	Refresh(ctx context.Context) (ProviderSnapshot, error)
	Swap(ctx context.Context, req SwapRequest) (SwapResult, error)
	BuildIsolatedLaunch(account string, extraArgs []string) ([]string, map[string]string, error)
	Doctor(ctx context.Context) []DoctorCheck
}

// ClampPct clamps a percentage into [0, 100] rounded to 1 decimal place.
func ClampPct(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return math.Round(v*10) / 10
}

// FloatPtr returns a pointer to a clamped percentage value.
func FloatPtr(v float64) *float64 {
	c := ClampPct(v)
	return &c
}

// RemainingFromFraction converts a [0..1] remaining fraction (e.g. agy-swap)
// into (remainingPct, usedPct) in [0..100].
func RemainingFromFraction(fraction float64) (float64, float64) {
	rem := ClampPct(fraction * 100.0)
	used := ClampPct(100.0 - rem)
	return rem, used
}

// RemainingFromUsedPct inverts a [0..100] utilization percentage (e.g. Claude
// cswap or Codex registry.json) into (remainingPct, usedPct) in [0..100].
func RemainingFromUsedPct(usedPct float64) (float64, float64) {
	used := ClampPct(usedPct)
	rem := ClampPct(100.0 - used)
	return rem, used
}

// HealthFromRemaining computes the normalized health badge from remainingPct.
func HealthFromRemaining(rem *float64) AccountHealth {
	if rem == nil {
		return HealthUnknown
	}
	switch {
	case *rem <= 0:
		return HealthLimited
	case *rem <= 30:
		return HealthLow
	default:
		return HealthReady
	}
}

// FinalizePools marks the tightest binding pool and computes the headline
// remaining percentage and earliest reset timestamp.
func FinalizePools(pools []PoolSnapshot) (*float64, string) {
	if len(pools) == 0 {
		return nil, ""
	}
	minIdx := -1
	var minVal float64
	var earliestReset time.Time
	var earliestRaw string
	for i := range pools {
		pools[i].Binding = false
		if pools[i].RemainingPct != nil {
			v := *pools[i].RemainingPct
			if minIdx == -1 || v < minVal {
				minIdx = i
				minVal = v
			}
		}
		if pools[i].ResetAt != "" {
			if ts, err := parseISOTime(pools[i].ResetAt); err == nil {
				if earliestReset.IsZero() || ts.Before(earliestReset) {
					earliestReset = ts
					earliestRaw = ts.UTC().Format(time.RFC3339)
				}
			}
		}
	}
	if minIdx >= 0 {
		pools[minIdx].Binding = true
		return FloatPtr(minVal), earliestRaw
	}
	return nil, earliestRaw
}

// RecommendStickyFillFirst selects the recommended account following Sticky +
// Fill-First physics:
//  1. Keep the currently active account while it is eligible and above stickyFloorPct
//     (avoids 10x prompt-cache thrashing).
//  2. Otherwise pick the best eligible, non-protected, non-disabled candidate
//     with the highest remaining_pct (tie-break: earliest reset, then stable ID).
func RecommendStickyFillFirst(accounts []AccountSnapshot, stickyFloorPct float64) string {
	if stickyFloorPct < 0 {
		stickyFloorPct = 10
	}
	// Sticky check: stay on active account while it still has usable headroom.
	for _, acc := range accounts {
		if acc.SkipRecommendation || !acc.Active || !acc.Eligible || acc.Disabled {
			continue
		}
		if acc.RemainingPct == nil || (*acc.RemainingPct > 0 && *acc.RemainingPct >= stickyFloorPct) {
			return acc.ID
		}
	}
	// Fill-first candidate selection among eligible non-protected accounts.
	candidates := make([]AccountSnapshot, 0, len(accounts))
	for _, acc := range accounts {
		if acc.SkipRecommendation || !acc.Eligible || acc.Protected || acc.Disabled {
			continue
		}
		if acc.RemainingPct != nil && *acc.RemainingPct <= 0 {
			continue
		}
		candidates = append(candidates, acc)
	}
	if len(candidates) == 0 {
		// Allow active account as last resort if eligible.
		for _, acc := range accounts {
			if !acc.SkipRecommendation && acc.Active && acc.Eligible && !acc.Disabled && (acc.RemainingPct == nil || *acc.RemainingPct > 0) {
				return acc.ID
			}
		}
		return ""
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		// Prefer non-active candidates when active dropped below sticky floor.
		if candidates[i].Active != candidates[j].Active {
			return !candidates[i].Active
		}
		if candidates[i].Restricted != candidates[j].Restricted {
			return !candidates[i].Restricted
		}
		if candidates[i].Trial != candidates[j].Trial {
			return !candidates[i].Trial
		}
		ri := -1.0
		if candidates[i].RemainingPct != nil {
			ri = *candidates[i].RemainingPct
		}
		rj := -1.0
		if candidates[j].RemainingPct != nil {
			rj = *candidates[j].RemainingPct
		}
		if ri != rj {
			return ri > rj
		}
		if candidates[i].EarliestResetAt != candidates[j].EarliestResetAt {
			if candidates[i].EarliestResetAt == "" {
				return false
			}
			if candidates[j].EarliestResetAt == "" {
				return true
			}
			return candidates[i].EarliestResetAt < candidates[j].EarliestResetAt
		}
		return candidates[i].ID < candidates[j].ID
	})
	return candidates[0].ID
}

// ShortEmailLabel produces a compact non-secret label from an email address.
func ShortEmailLabel(email, alias string) string {
	if a := strings.TrimSpace(alias); a != "" {
		return a
	}
	email = strings.TrimSpace(email)
	if at := strings.IndexByte(email, '@'); at > 0 {
		return email[:at]
	}
	return email
}

func parseISOTime(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05"} {
		if ts, err := time.Parse(layout, raw); err == nil {
			return ts.UTC(), nil
		}
	}
	return time.Time{}, context.Canceled
}

// CommandRunner abstracts subprocess execution so provider adapters are 100%
// testable without invoking live external CLIs or touching real accounts.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, []byte, int, error)
	LookPath(file string) (string, error)
}

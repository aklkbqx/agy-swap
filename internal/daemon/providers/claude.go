package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ClaudeAdapter integrates claude-swap (`cswap`) as a first-class provider.
// Polarity: cswap reports utilization % USED; this adapter ALWAYS inverts to
// remaining_pct = 100 - usedPct so UI and policy engines stay uniform.
type ClaudeAdapter struct {
	runner CommandRunner
	now    func() time.Time

	mu       sync.Mutex
	lastGood *ProviderSnapshot
}

func NewClaudeAdapter(runner CommandRunner) *ClaudeAdapter {
	return &ClaudeAdapter{
		runner: runner,
		now:    time.Now,
	}
}

func (c *ClaudeAdapter) ID() string { return "claude" }

func claudeCapabilities() ProviderCapabilities {
	return ProviderCapabilities{
		SwapScope:              ScopeHybrid,
		SupportsAutoSwap:       true,
		SupportsQuotaRefresh:   true,
		SupportsDoctor:         true,
		SupportsIsolatedLaunch: true,
		PreferBoundarySwap:     true, // Protects Extended Thinking cryptographic signatures
	}
}

type cswapWindow struct {
	Name     string  `json:"name,omitempty"`
	Pct      float64 `json:"pct"`
	ResetsAt string  `json:"resetsAt,omitempty"`
}

type cswapSpend struct {
	Used     float64 `json:"used"`
	Limit    float64 `json:"limit"`
	Pct      float64 `json:"pct"`
	Currency string  `json:"currency"`
	ResetsAt string  `json:"resetsAt,omitempty"`
}

type cswapUsage struct {
	FiveHour *cswapWindow  `json:"fiveHour,omitempty"`
	SevenDay *cswapWindow  `json:"sevenDay,omitempty"`
	Spend    *cswapSpend   `json:"spend,omitempty"`
	Scoped   []cswapWindow `json:"scoped,omitempty"`
}

type cswapAccountRow struct {
	Number           int         `json:"number"`
	Email            string      `json:"email"`
	OrganizationName string      `json:"organizationName"`
	OrganizationUUID string      `json:"organizationUuid"`
	IsOrganization   bool        `json:"isOrganization"`
	Active           bool        `json:"active"`
	UsageStatus      string      `json:"usageStatus"`
	Usage            *cswapUsage `json:"usage"`
	Alias            string      `json:"alias,omitempty"`
	Disabled         bool        `json:"disabled,omitempty"`
	UsageFetchedAt   string      `json:"usageFetchedAt,omitempty"`
	UsageAgeSeconds  *float64    `json:"usageAgeSeconds,omitempty"`
}

type cswapListPayload struct {
	SchemaVersion       int               `json:"schemaVersion"`
	ActiveAccountNumber *int              `json:"activeAccountNumber"`
	Accounts            []cswapAccountRow `json:"accounts"`
	DuplicateWarnings   []string          `json:"duplicateAccountWarnings,omitempty"`
	LockstepWarnings    []string          `json:"lockstepUsageWarnings,omitempty"`
}

type cswapSwitchPayload struct {
	SchemaVersion int  `json:"schemaVersion"`
	Switched      bool `json:"switched"`
	From          *struct {
		Number int    `json:"number"`
		Email  string `json:"email"`
	} `json:"from"`
	To *struct {
		Number int    `json:"number"`
		Email  string `json:"email"`
	} `json:"to"`
	Strategy string   `json:"strategy"`
	Reason   string   `json:"reason"`
	Message  string   `json:"message"`
	Warnings []string `json:"warnings"`
}

func (c *ClaudeAdapter) findBinary() (string, error) {
	if c.runner == nil {
		return "", errors.New("command runner unavailable")
	}
	for _, cand := range []string{"cswap", "claude-swap"} {
		if path, err := c.runner.LookPath(cand); err == nil && path != "" {
			return path, nil
		}
	}
	return "", errors.New("cswap / claude-swap not found on PATH")
}

func (c *ClaudeAdapter) Snapshot(ctx context.Context) (ProviderSnapshot, error) {
	now := c.now().UTC()
	bin, err := c.findBinary()
	if err != nil {
		return ProviderSnapshot{
			ID:           "claude",
			Name:         "Claude Code",
			Available:    false,
			Capabilities: claudeCapabilities(),
			Health:       HealthOffline,
			Accounts:     []AccountSnapshot{},
			ObservedAt:   now.Format(time.RFC3339),
			Warnings:     []string{"cswap not installed"},
		}, nil
	}

	stdout, stderr, code, runErr := c.runner.Run(ctx, bin, "list", "--json")
	if runErr != nil || code != 0 {
		msg := strings.TrimSpace(string(stderr))
		if msg == "" && runErr != nil {
			msg = runErr.Error()
		}
		c.mu.Lock()
		cached := c.lastGood
		c.mu.Unlock()
		if cached != nil {
			staleCopy := *cached
			staleCopy.Stale = true
			staleCopy.Warnings = append([]string{"stale snapshot: cswap list failed: " + msg}, staleCopy.Warnings...)
			return staleCopy, nil
		}
		return ProviderSnapshot{
			ID:           "claude",
			Name:         "Claude Code",
			Available:    true,
			BinaryPath:   bin,
			Capabilities: claudeCapabilities(),
			Health:       HealthUnknown,
			Accounts:     []AccountSnapshot{},
			ObservedAt:   now.Format(time.RFC3339),
			Stale:        true,
			Warnings:     []string{"cswap list failed: " + msg},
		}, nil
	}

	snap, parseErr := ParseCswapListJSON(stdout, bin, now)
	if parseErr != nil {
		return ProviderSnapshot{}, parseErr
	}
	c.mu.Lock()
	snapCopy := snap
	c.lastGood = &snapCopy
	c.mu.Unlock()
	return snap, nil
}

// ParseCswapListJSON parses `cswap list --json` output into a normalized
// ProviderSnapshot with inverted remaining_pct polarity.
func ParseCswapListJSON(raw []byte, bin string, now time.Time) (ProviderSnapshot, error) {
	var payload cswapListPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return ProviderSnapshot{}, fmt.Errorf("parse cswap list --json: %w", err)
	}
	snap := ProviderSnapshot{
		ID:           "claude",
		Name:         "Claude Code",
		Available:    true,
		BinaryPath:   bin,
		Capabilities: claudeCapabilities(),
		Health:       HealthUnknown,
		Accounts:     make([]AccountSnapshot, 0, len(payload.Accounts)),
		ObservedAt:   now.UTC().Format(time.RFC3339),
	}
	snap.Warnings = append(snap.Warnings, payload.DuplicateWarnings...)
	snap.Warnings = append(snap.Warnings, payload.LockstepWarnings...)

	for _, row := range payload.Accounts {
		tier := "Personal"
		if row.IsOrganization && row.OrganizationName != "" {
			tier = row.OrganizationName
		} else if row.UsageStatus == "api_key" {
			tier = "API Key"
		}
		id := strings.TrimSpace(row.Email)
		if id == "" {
			id = strconv.Itoa(row.Number)
		}
		acct := AccountSnapshot{
			Provider:   "claude",
			ID:         id,
			Email:      strings.TrimSpace(row.Email),
			Alias:      strings.TrimSpace(row.Alias),
			Label:      ShortEmailLabel(row.Email, row.Alias),
			Slot:       row.Number,
			Tier:       tier,
			Active:     row.Active,
			Disabled:   row.Disabled,
			Eligible:   !row.Disabled,
			ObservedAt: row.UsageFetchedAt,
			Health:     HealthUnknown,
		}
		if row.Usage != nil {
			pools := make([]PoolSnapshot, 0, 3+len(row.Usage.Scoped))
			if row.Usage.FiveHour != nil {
				rem, used := RemainingFromUsedPct(row.Usage.FiveHour.Pct)
				pools = append(pools, PoolSnapshot{
					ID:           "5h",
					Label:        "5-Hour",
					Window:       "5h",
					RemainingPct: FloatPtr(rem),
					UsedPct:      FloatPtr(used),
					ResetAt:      row.Usage.FiveHour.ResetsAt,
				})
			}
			if row.Usage.SevenDay != nil {
				rem, used := RemainingFromUsedPct(row.Usage.SevenDay.Pct)
				pools = append(pools, PoolSnapshot{
					ID:           "7d",
					Label:        "7-Day",
					Window:       "7d",
					RemainingPct: FloatPtr(rem),
					UsedPct:      FloatPtr(used),
					ResetAt:      row.Usage.SevenDay.ResetsAt,
				})
			}
			for _, sc := range row.Usage.Scoped {
				rem, used := RemainingFromUsedPct(sc.Pct)
				pools = append(pools, PoolSnapshot{
					ID:           "model-" + strings.ToLower(strings.TrimSpace(sc.Name)),
					Label:        strings.TrimSpace(sc.Name) + " Weekly",
					Window:       "weekly",
					RemainingPct: FloatPtr(rem),
					UsedPct:      FloatPtr(used),
					ResetAt:      sc.ResetsAt,
				})
			}
			if row.Usage.Spend != nil {
				rem, used := RemainingFromUsedPct(row.Usage.Spend.Pct)
				pools = append(pools, PoolSnapshot{
					ID:           "spend",
					Label:        fmt.Sprintf("Spend (%s)", row.Usage.Spend.Currency),
					Window:       "spend",
					RemainingPct: FloatPtr(rem),
					UsedPct:      FloatPtr(used),
					ResetAt:      row.Usage.Spend.ResetsAt,
				})
			}
			acct.Pools = pools
			acct.RemainingPct, acct.EarliestResetAt = FinalizePools(acct.Pools)
		}

		switch row.UsageStatus {
		case "ok":
			acct.Health = HealthFromRemaining(acct.RemainingPct)
		case "relogin_required":
			acct.Health = HealthReauth
			acct.Eligible = false
			acct.Warnings = append(acct.Warnings, "re-login required")
		case "token_expired":
			acct.Health = HealthReauth
			acct.Eligible = false
			acct.Warnings = append(acct.Warnings, "token expired")
		case "keychain_unavailable":
			acct.Health = HealthUnknown
			acct.Warnings = append(acct.Warnings, "keychain unavailable")
		case "no_credentials":
			acct.Health = HealthReauth
			acct.Eligible = false
			acct.Warnings = append(acct.Warnings, "no credentials")
		case "api_key":
			acct.Health = HealthReady
			acct.Warnings = append(acct.Warnings, "pay-as-you-go API key")
		default:
			acct.Health = HealthUnknown
			acct.Stale = true
		}

		if acct.Active {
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

func (c *ClaudeAdapter) Refresh(ctx context.Context) (ProviderSnapshot, error) {
	return c.Snapshot(ctx)
}

func (c *ClaudeAdapter) Swap(ctx context.Context, req SwapRequest) (SwapResult, error) {
	if strings.EqualFold(req.Mode, "isolated") {
		argv, env, err := c.BuildIsolatedLaunch(req.Account, nil)
		if err != nil {
			return SwapResult{}, err
		}
		switched := !req.DryRun
		reason := "isolated_launch_prepared"
		if req.DryRun {
			reason = "dry_run"
		}
		return SwapResult{
			Provider:     "claude",
			Switched:     switched,
			Mode:         "isolated",
			To:           req.Account,
			Reason:       reason,
			LaunchArgv:   argv,
			LaunchEnv:    env,
			BoundaryNote: "isolated pane uses CLAUDE_CONFIG_DIR via cswap run without touching global default",
		}, nil
	}
	bin, err := c.findBinary()
	if err != nil {
		return SwapResult{}, err
	}
	if req.DryRun {
		snap, sErr := c.Snapshot(ctx)
		if sErr != nil {
			return SwapResult{}, sErr
		}
		target := req.Account
		if target == "" || strings.EqualFold(target, "best") {
			target = snap.RecommendedID
		}
		return SwapResult{
			Provider:     "claude",
			Switched:     false,
			Mode:         "global",
			From:         snap.ActiveAccount,
			To:           target,
			Reason:       "dry_run",
			BoundaryNote: "prefer turn-boundary /compact + handoff to avoid thinking-signature 400 errors; macOS Keychain cache ~30s",
		}, nil
	}
	args := []string{"switch"}
	if req.Force {
		args = append(args, "--force")
	}
	args = append(args, "--json")
	if strings.TrimSpace(req.Account) == "" || strings.EqualFold(strings.TrimSpace(req.Account), "best") {
		args = append(args, "--strategy", "best")
	} else {
		cleanAccount, accErr := ValidateCLIArg("account", req.Account, true)
		if accErr != nil {
			return SwapResult{Provider: "claude", Mode: "global", Switched: false, Reason: accErr.Error()}, accErr
		}
		args = append(args, "--", cleanAccount)
	}

	stdout, stderr, code, runErr := c.runner.Run(ctx, bin, args...)
	if runErr != nil || code != 0 {
		msg := strings.TrimSpace(string(stderr))
		if msg == "" {
			msg = strings.TrimSpace(string(stdout))
		}
		if msg == "" && runErr != nil {
			msg = runErr.Error()
		}
		return SwapResult{Provider: "claude", Mode: "global", Switched: false, Reason: msg}, fmt.Errorf("cswap switch failed (exit %d): %s", code, msg)
	}
	var res cswapSwitchPayload
	if err := json.Unmarshal(stdout, &res); err != nil {
		return SwapResult{Provider: "claude", Mode: "global", Switched: true, To: req.Account, Reason: "switched"}, nil
	}
	from, to := "", req.Account
	if res.From != nil {
		from = res.From.Email
	}
	if res.To != nil {
		to = res.To.Email
	}
	if !res.Switched {
		reason := strings.TrimSpace(res.Reason)
		if reason == "" {
			reason = "cswap switch reported switched=false"
		}
		return SwapResult{
			Provider:     "claude",
			Switched:     false,
			Mode:         "global",
			From:         from,
			To:           to,
			Reason:       reason,
			Warnings:     res.Warnings,
			BoundaryNote: "switch at turn boundary; running Claude Code picks up global Keychain change within ~30s",
		}, fmt.Errorf("cswap switch did not switch: %s", reason)
	}
	return SwapResult{
		Provider:     "claude",
		Switched:     res.Switched,
		Mode:         "global",
		From:         from,
		To:           to,
		Reason:       res.Reason,
		Warnings:     res.Warnings,
		BoundaryNote: "switch at turn boundary; running Claude Code picks up global Keychain change within ~30s",
	}, nil
}

// BuildIsolatedLaunch prepares `cswap run <acct> -- <extraArgs>` which isolates
// CLAUDE_CONFIG_DIR per pane without modifying global ~/.claude credentials.
func (c *ClaudeAdapter) BuildIsolatedLaunch(account string, extraArgs []string) ([]string, map[string]string, error) {
	clean, err := ValidateCLIArg("claude account", account, true)
	if err != nil {
		return nil, nil, errors.New("claude isolated launch requires a valid account email, alias, or slot number")
	}
	if strings.ContainsAny(clean, " \t") {
		return nil, nil, errors.New("invalid claude account: whitespace disallowed")
	}
	argv := make([]string, 0, 4+len(extraArgs))
	argv = append(argv, "cswap", "run", clean)
	if len(extraArgs) > 0 {
		argv = append(argv, "--")
		argv = append(argv, extraArgs...)
	}
	return argv, nil, nil
}

func (c *ClaudeAdapter) Doctor(ctx context.Context) []DoctorCheck {
	bin, err := c.findBinary()
	if err != nil {
		return []DoctorCheck{{Provider: "claude", Name: "binary", Status: "warning", Message: err.Error()}}
	}
	_, stderr, code, runErr := c.runner.Run(ctx, bin, "status", "--json")
	if runErr != nil || code != 0 {
		return []DoctorCheck{{Provider: "claude", Name: "status", Status: "warning", Message: "cswap status failed: " + strings.TrimSpace(string(stderr))}}
	}
	return []DoctorCheck{{Provider: "claude", Name: "cswap", Status: "ok", Message: "cswap ready at " + bin}}
}

package providers

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// GeminiAdapter models Gemini CLI (`gemini`) and explicitly surfaces its
// shared `~/.gemini/oauth_creds.json` + `google_accounts.json` coupling with
// Antigravity (`agy`), while supporting isolated `GEMINI_API_KEY` env profiles
// without ever reading or returning raw API key values.
type GeminiAdapter struct {
	homeDir string
	agy     *AgyAdapter
	runner  CommandRunner
	getenv  func(string) string
	now     func() time.Time
}

func NewGeminiAdapter(homeDir string, agy *AgyAdapter, runner CommandRunner) *GeminiAdapter {
	return &GeminiAdapter{
		homeDir: homeDir,
		agy:     agy,
		runner:  runner,
		getenv:  os.Getenv,
		now:     time.Now,
	}
}

func (g *GeminiAdapter) ID() string { return "gemini" }

func (g *GeminiAdapter) hasAPIKeyEnv() bool {
	if g.getenv == nil {
		return false
	}
	return strings.TrimSpace(g.getenv("GEMINI_API_KEY")) != ""
}

func (g *GeminiAdapter) hasOAuthFile() bool {
	if g.homeDir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(g.homeDir, ".gemini", "oauth_creds.json"))
	return err == nil
}

func (g *GeminiAdapter) readActiveGoogleEmail() string {
	if g.homeDir == "" {
		return ""
	}
	var doc struct {
		Active string `json:"active"`
	}
	raw, err := os.ReadFile(filepath.Join(g.homeDir, ".gemini", "google_accounts.json"))
	if err != nil || json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(doc.Active))
}

func (g *GeminiAdapter) Snapshot(ctx context.Context) (ProviderSnapshot, error) {
	now := g.now().UTC()
	apiKeyMode := g.hasAPIKeyEnv()
	oauthPresent := g.hasOAuthFile()
	caps := ProviderCapabilities{
		SwapScope:              ScopeGlobal,
		SupportsAutoSwap:       false,
		SupportsQuotaRefresh:   false,
		SupportsDoctor:         true,
		SupportsIsolatedLaunch: true, // via GEMINI_API_KEY env profile
		PreferBoundarySwap:     true,
		SharedAuthWith:         []string{"agy"},
	}
	if apiKeyMode {
		caps.SwapScope = ScopeHybrid
	}

	snap := ProviderSnapshot{
		ID:           "gemini",
		Name:         "Gemini CLI",
		Capabilities: caps,
		Health:       HealthOffline,
		Accounts:     []AccountSnapshot{},
		ObservedAt:   now.Format(time.RFC3339),
	}
	if g.runner != nil {
		if p, err := g.runner.LookPath("gemini"); err == nil && p != "" {
			snap.BinaryPath = p
			snap.Available = true
		}
	}

	activeEmail := g.readActiveGoogleEmail()
	if oauthPresent || activeEmail != "" {
		snap.Available = true
		snap.Warnings = append(snap.Warnings, "gemini OAuth shares ~/.gemini/oauth_creds.json with agy; global agy swaps update both")
		if g.agy != nil {
			if agySnap, err := g.agy.Snapshot(ctx); err == nil && len(agySnap.Accounts) > 0 {
				for _, acc := range agySnap.Accounts {
					gAcc := filterGeminiPools(acc)
					if apiKeyMode {
						gAcc.Active = false
					} else if gAcc.Active {
						snap.ActiveAccount = gAcc.ID
						snap.ActiveLabel = gAcc.Label
						snap.RemainingPct = gAcc.RemainingPct
						snap.EarliestResetAt = gAcc.EarliestResetAt
						snap.Health = gAcc.Health
					}
					snap.Accounts = append(snap.Accounts, gAcc)
				}
			}
		} else if activeEmail != "" {
			snap.ActiveAccount = activeEmail
			snap.ActiveLabel = ShortEmailLabel(activeEmail, "")
			snap.Health = HealthReady
			snap.Accounts = append(snap.Accounts, AccountSnapshot{
				Provider: "gemini",
				ID:       activeEmail,
				Email:    activeEmail,
				Label:    ShortEmailLabel(activeEmail, ""),
				Tier:     "OAuth (shared w/ agy)",
				Active:   !apiKeyMode,
				Eligible: true,
				Health:   HealthReady,
			})
		}
	}

	if apiKeyMode {
		snap.Available = true
		apiAcct := AccountSnapshot{
			Provider: "gemini",
			ID:       "env:GEMINI_API_KEY",
			Label:    "GEMINI_API_KEY (env)",
			Tier:     "API Key",
			Active:   true,
			Eligible: true,
			Health:   HealthReady,
			Warnings: []string{"isolated API-key mode (independent of agy OAuth)"},
		}
		snap.Accounts = append(snap.Accounts, apiAcct)
		snap.ActiveAccount = apiAcct.ID
		snap.ActiveLabel = apiAcct.Label
		snap.Health = HealthReady
	}

	snap.RecommendedID = RecommendStickyFillFirst(snap.Accounts, 10)
	return snap, nil
}

func filterGeminiPools(acc AccountSnapshot) AccountSnapshot {
	out := acc
	out.Provider = "gemini"
	var gemPools []PoolSnapshot
	for _, p := range acc.Pools {
		low := strings.ToLower(p.ID + " " + p.Label)
		if strings.Contains(low, "gemini") || strings.Contains(low, "argon") {
			gemPools = append(gemPools, p)
		}
	}
	if len(gemPools) > 0 {
		out.Pools = gemPools
		out.RemainingPct, out.EarliestResetAt = FinalizePools(out.Pools)
		switch out.Health {
		case HealthSuspended, HealthVerify, HealthReauth:
		default:
			out.Health = HealthFromRemaining(out.RemainingPct)
		}
	}
	return out
}

func (g *GeminiAdapter) Refresh(ctx context.Context) (ProviderSnapshot, error) {
	return g.Snapshot(ctx)
}

func (g *GeminiAdapter) Swap(ctx context.Context, req SwapRequest) (SwapResult, error) {
	if strings.EqualFold(req.Mode, "isolated") || strings.HasPrefix(req.Account, "env:") {
		argv, env, err := g.BuildIsolatedLaunch(req.Account, nil)
		if err != nil {
			return SwapResult{}, err
		}
		switched := !req.DryRun
		reason := "isolated_api_key_mode"
		if req.DryRun {
			reason = "dry_run"
		}
		return SwapResult{
			Provider:     "gemini",
			Switched:     switched,
			Mode:         "isolated",
			To:           req.Account,
			Reason:       reason,
			LaunchArgv:   argv,
			LaunchEnv:    env,
			BoundaryNote: "isolated pane uses GEMINI_API_KEY env var without mutating shared ~/.gemini OAuth",
		}, nil
	}
	if g.agy == nil {
		return SwapResult{}, errors.New("gemini OAuth global switch requires agy adapter")
	}
	res, err := g.agy.Swap(ctx, SwapRequest{
		Provider:     "agy",
		Account:      req.Account,
		Mode:         "global",
		Family:       "gemini",
		NoRestartIDE: req.NoRestartIDE,
		Force:        req.Force,
		DryRun:       req.DryRun,
		Automated:    req.Automated,
	})
	if err != nil {
		return SwapResult{}, err
	}
	res.Provider = "gemini"
	res.Warnings = append(res.Warnings, "shared OAuth updated for both gemini and agy")
	return res, nil
}

// BuildIsolatedLaunch prepares a Gemini launch in API-key mode (never embeds
// any literal API key value — relies on inherited/brokered GEMINI_API_KEY).
func (g *GeminiAdapter) BuildIsolatedLaunch(account string, extraArgs []string) ([]string, map[string]string, error) {
	argv := make([]string, 0, 1+len(extraArgs))
	argv = append(argv, "gemini")
	argv = append(argv, extraArgs...)
	env := map[string]string{}
	if strings.HasPrefix(account, "profile:") {
		profile := strings.TrimSpace(strings.TrimPrefix(account, "profile:"))
		if profile == "" || strings.HasPrefix(profile, "-") || strings.Contains(profile, "..") || strings.ContainsAny(profile, `/\`) || RejectControlChars("gemini profile", profile) != nil {
			return nil, nil, errors.New("invalid gemini profile name")
		}
		env["GEMINI_PROFILE"] = profile
	} else if err := RejectControlChars("gemini account", account); err != nil {
		return nil, nil, err
	}
	return argv, env, nil
}

func (g *GeminiAdapter) Doctor(_ context.Context) []DoctorCheck {
	checks := []DoctorCheck{}
	if g.runner != nil {
		if bin, err := g.runner.LookPath("gemini"); err == nil {
			checks = append(checks, DoctorCheck{Provider: "gemini", Name: "binary", Status: "ok", Message: "gemini at " + bin})
		} else {
			checks = append(checks, DoctorCheck{Provider: "gemini", Name: "binary", Status: "warning", Message: "gemini not on PATH"})
		}
	}
	if g.hasAPIKeyEnv() {
		checks = append(checks, DoctorCheck{Provider: "gemini", Name: "auth_mode", Status: "ok", Message: "GEMINI_API_KEY set (isolated from agy OAuth)"})
	} else if g.hasOAuthFile() {
		checks = append(checks, DoctorCheck{Provider: "gemini", Name: "auth_mode", Status: "warning", Message: "using ~/.gemini/oauth_creds.json shared with agy"})
	}
	return checks
}

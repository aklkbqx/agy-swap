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

// GenericProviderSpec defines a declarative custom provider (e.g., kimi,
// opencode, cursor, or pay-as-you-go API-key routers) loaded from
// `~/.config/herdr-app/agent-providers.json` or `~/.gemini/agy-swap/providers.json`.
// Specs must NEVER contain literal secrets — only env var NAMES (`env_key`).
type GenericProviderSpec struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Binary     string   `json:"binary"`
	Profiles   []string `json:"profiles,omitempty"`
	EnvKey     string   `json:"env_key,omitempty"`
	ProfileArg string   `json:"profile_arg,omitempty"`
	ResumeArgs []string `json:"resume_args,omitempty"`
}

// GenericAdapter handles extensible non-builtin CLI agents (kimi, opencode,
// cursor, API-key routers, etc.) using declarative specs.
type GenericAdapter struct {
	spec   GenericProviderSpec
	runner CommandRunner
	getenv func(string) string
	now    func() time.Time
}

func NewGenericAdapter(spec GenericProviderSpec, runner CommandRunner) *GenericAdapter {
	if spec.Name == "" {
		spec.Name = spec.ID
	}
	if spec.Binary == "" {
		spec.Binary = spec.ID
	}
	return &GenericAdapter{
		spec:   spec,
		runner: runner,
		getenv: os.Getenv,
		now:    time.Now,
	}
}

func (g *GenericAdapter) ID() string { return g.spec.ID }

func (g *GenericAdapter) Snapshot(_ context.Context) (ProviderSnapshot, error) {
	now := g.now().UTC()
	snap := ProviderSnapshot{
		ID:   g.spec.ID,
		Name: g.spec.Name,
		Capabilities: ProviderCapabilities{
			SwapScope:              ScopePaneIsolated,
			SupportsAutoSwap:       false,
			SupportsQuotaRefresh:   false,
			SupportsDoctor:         true,
			SupportsIsolatedLaunch: true,
			PreferBoundarySwap:     true,
		},
		Health:     HealthOffline,
		Accounts:   []AccountSnapshot{},
		ObservedAt: now.Format(time.RFC3339),
	}
	if g.runner != nil {
		if p, err := g.runner.LookPath(g.spec.Binary); err == nil && p != "" {
			snap.BinaryPath = p
			snap.Available = true
			snap.Health = HealthReady
		}
	}
	for i, prof := range g.spec.Profiles {
		prof = strings.TrimSpace(prof)
		if prof == "" {
			continue
		}
		acct := AccountSnapshot{
			Provider: g.spec.ID,
			ID:       prof,
			Label:    prof,
			Alias:    prof,
			Slot:     i + 1,
			Active:   i == 0 && snap.Available,
			Eligible: snap.Available,
			Health:   snap.Health,
		}
		snap.Accounts = append(snap.Accounts, acct)
	}
	if len(snap.Accounts) == 0 && snap.Available {
		label := "default"
		if g.spec.EnvKey != "" && g.getenv != nil && strings.TrimSpace(g.getenv(g.spec.EnvKey)) != "" {
			label = "env:" + g.spec.EnvKey
		}
		snap.Accounts = append(snap.Accounts, AccountSnapshot{
			Provider: g.spec.ID,
			ID:       label,
			Label:    label,
			Slot:     1,
			Active:   true,
			Eligible: true,
			Health:   HealthReady,
		})
	}
	if len(snap.Accounts) > 0 && snap.Available {
		snap.ActiveAccount = snap.Accounts[0].ID
		snap.ActiveLabel = snap.Accounts[0].Label
		snap.RecommendedID = snap.Accounts[0].ID
	}
	return snap, nil
}

func (g *GenericAdapter) Refresh(ctx context.Context) (ProviderSnapshot, error) {
	return g.Snapshot(ctx)
}

func (g *GenericAdapter) Swap(_ context.Context, req SwapRequest) (SwapResult, error) {
	argv, env, err := g.BuildIsolatedLaunch(req.Account, nil)
	if err != nil {
		return SwapResult{}, err
	}
	switched := !req.DryRun
	reason := "generic_profile_launch_prepared"
	if req.DryRun {
		reason = "dry_run"
	}
	return SwapResult{
		Provider:     g.spec.ID,
		Switched:     switched,
		Mode:         "isolated",
		To:           req.Account,
		Reason:       reason,
		LaunchArgv:   argv,
		LaunchEnv:    env,
		BoundaryNote: "declarative provider launches isolated per pane",
	}, nil
}

func (g *GenericAdapter) BuildIsolatedLaunch(account string, extraArgs []string) ([]string, map[string]string, error) {
	if _, err := ValidateCLIArg("provider binary", g.spec.Binary, true); err != nil {
		return nil, nil, err
	}
	argv := []string{g.spec.Binary}
	acct := strings.TrimSpace(account)
	if g.spec.ProfileArg != "" && acct != "" && acct != "default" {
		cleanAcct, err := ValidateCLIArg("profile", acct, true)
		if err != nil {
			return nil, nil, err
		}
		cleanFlag, flagErr := ValidateCLIArg("profile_arg", g.spec.ProfileArg, false)
		if flagErr != nil {
			return nil, nil, flagErr
		}
		argv = append(argv, cleanFlag, cleanAcct)
	} else if err := RejectControlChars("account", acct); err != nil {
		return nil, nil, err
	}
	argv = append(argv, extraArgs...)
	return argv, nil, nil
}

func (g *GenericAdapter) Doctor(_ context.Context) []DoctorCheck {
	if g.runner != nil {
		if bin, err := g.runner.LookPath(g.spec.Binary); err == nil {
			return []DoctorCheck{{Provider: g.spec.ID, Name: "binary", Status: "ok", Message: g.spec.Binary + " at " + bin}}
		}
	}
	return []DoctorCheck{{Provider: g.spec.ID, Name: "binary", Status: "warning", Message: g.spec.Binary + " not found on PATH"}}
}

// LoadGenericSpecs loads custom provider specs from herdr-app or agy-swap
// config files plus built-in defaults (kimi, opencode) when absent.
func LoadGenericSpecs(homeDir, agyConfigDir string) []GenericProviderSpec {
	paths := []string{}
	if agyConfigDir != "" {
		paths = append(paths, filepath.Join(agyConfigDir, "providers.json"))
	}
	if homeDir != "" {
		paths = append(paths, filepath.Join(homeDir, ".config", "herdr-app", "agent-providers.json"))
	}
	seen := map[string]bool{"agy": true, "claude": true, "codex": true, "gemini": true}
	var out []GenericProviderSpec
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var list []GenericProviderSpec
		if json.Unmarshal(raw, &list) != nil {
			var wrapped struct {
				Providers []GenericProviderSpec `json:"providers"`
			}
			if json.Unmarshal(raw, &wrapped) == nil {
				list = wrapped.Providers
			}
		}
		for _, spec := range list {
			id := strings.ToLower(strings.TrimSpace(spec.ID))
			if id == "" || seen[id] {
				continue
			}
			spec.ID = id
			if !isValidGenericSpec(&spec) {
				continue
			}
			seen[id] = true
			out = append(out, spec)
		}
	}
	// Built-in extensible fallbacks so installed kimi/opencode appear automatically.
	defaults := []GenericProviderSpec{
		{ID: "kimi", Name: "Kimi Code", Binary: "kimi"},
		{ID: "opencode", Name: "OpenCode", Binary: "opencode"},
	}
	for _, spec := range defaults {
		if !seen[spec.ID] {
			seen[spec.ID] = true
			out = append(out, spec)
		}
	}
	return out
}

// isValidGenericSpec validates declarative provider config entries against flag/env/control injection.
func isValidGenericSpec(spec *GenericProviderSpec) bool {
	if spec == nil {
		return false
	}
	if strings.TrimSpace(spec.Binary) == "" {
		spec.Binary = spec.ID
	}
	if strings.ContainsAny(spec.Binary, " \t") {
		return false
	}
	if _, err := ValidateCLIArg("binary", spec.Binary, true); err != nil {
		return false
	}
	if strings.TrimSpace(spec.ProfileArg) != "" {
		if strings.ContainsAny(spec.ProfileArg, " \t") || RejectControlChars("profile_arg", spec.ProfileArg) != nil {
			return false
		}
	}
	if strings.TrimSpace(spec.EnvKey) != "" && !ValidateEnvKey(strings.TrimSpace(spec.EnvKey)) {
		return false
	}
	for _, rarg := range spec.ResumeArgs {
		if RejectControlChars("resume_arg", rarg) != nil {
			return false
		}
	}
	cleanProfiles := make([]string, 0, len(spec.Profiles))
	for _, prof := range spec.Profiles {
		if clean, err := ValidateCLIArg("profile", prof, true); err == nil {
			cleanProfiles = append(cleanProfiles, clean)
		}
	}
	spec.Profiles = cleanProfiles
	return true
}

// ErrProviderNotFound is returned when an unknown provider ID is requested.
var ErrProviderNotFound = errors.New("provider not found")

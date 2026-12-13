package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// AppSettings is deliberately small and versioned. Unknown future fields are
// ignored on read, while all writes are atomic and private.
type AppSettings struct {
	Schema        int                     `json:"schema"`
	Aliases       map[string]string       `json:"aliases,omitempty"`
	Tags          map[string][]string     `json:"tags,omitempty"`
	Profiles      map[string]Profile      `json:"profiles,omitempty"`
	Bindings      []Binding               `json:"bindings,omitempty"`
	Policy        PolicyConfig            `json:"policy,omitempty"`
	Notifications NotificationConfig      `json:"notifications,omitempty"`
	History       HistoryConfig           `json:"history,omitempty"`
	Statusline    StatuslineConfig        `json:"statusline,omitempty"`
	Targets       map[string]TargetConfig `json:"targets,omitempty"`
	UI            UIConfig                `json:"ui,omitempty"`
	Quota         QuotaConfig             `json:"quota,omitempty"`
	IDE           IDEConfig               `json:"ide,omitempty"`
	AutoSwap      AutoSwapConfig          `json:"auto_swap,omitempty"`
	Colab         ColabConfig             `json:"colab,omitempty,omitzero"`
	UpdatedAt     string                  `json:"updated_at,omitempty"`
	revision      string
	loaded        bool
}

type QuotaConfig struct {
	PollMode              string `json:"poll_mode,omitempty"` // safe, smart, balanced, live
	ActiveMinGapSeconds   int    `json:"active_min_gap_seconds,omitempty"`
	CandidateStaleSeconds int    `json:"candidate_stale_seconds,omitempty"`
	ProjectMemoTTLHours   int    `json:"project_memo_ttl_hours,omitempty"`
	MaxConcurrency        int    `json:"max_concurrency,omitempty"`
}

type IDEConfig struct {
	ReloadMode           string `json:"reload_mode,omitempty"` // hub-restart, app-restart, manual, rpc-fast
	WaitForIdleTimeoutMs int    `json:"wait_for_idle_timeout_ms,omitempty"`
}

// ColabConfig holds optional overrides for `agy-swap colab` paths, proxy fallback, and timeouts.
type ColabConfig struct {
	AccountsDir        string `json:"accounts_dir,omitempty"`
	LedgerPath         string `json:"ledger_path,omitempty"`
	FallbackProxy      string `json:"fallback_proxy,omitempty"`
	LiveTimeoutSeconds int    `json:"live_timeout_seconds,omitempty"`
	StaleAfterSeconds  int    `json:"stale_after_seconds,omitempty"`
}

type AutoSwapConfig struct {
	Enabled            bool   `json:"enabled,omitempty"`
	Mode               string `json:"mode,omitempty"`         // turn-boundary, reactive-only
	HandoffMode        string `json:"handoff_mode,omitempty"` // clean-summary, resume
	TierPolicy         string `json:"tier_policy,omitempty"`  // same-tier-first, same-tier-only, highest-paid
	SwitchOutPct       int    `json:"switch_out_pct,omitempty"`
	SwitchInPct        int    `json:"switch_in_pct,omitempty"`
	MinDwellSeconds    int    `json:"min_dwell_seconds,omitempty"`
	MaxSwapsPerHour    int    `json:"max_swaps_per_hour,omitempty"`
	MaxSwapsPerDay     int    `json:"max_swaps_per_day,omitempty"`
	PaceJitterMinMs    int    `json:"pace_jitter_min_ms,omitempty"`
	PaceJitterMaxMs    int    `json:"pace_jitter_max_ms,omitempty"`
	HaltOnTosViolation bool   `json:"halt_on_tos_violation"`
	PreferPaidTiers    bool   `json:"prefer_paid_tiers"`
	ExcludeFreeTier    bool   `json:"exclude_free_tier,omitempty"`
	HandoffMaxBytes    int    `json:"handoff_max_bytes,omitempty"`
	MaxWaitSeconds     int    `json:"max_wait_seconds,omitempty"`
	// AllowCrossAccountResume lets handoff_mode=resume reopen a conversation
	// on an account other than the one that started it. Off by default.
	AllowCrossAccountResume bool `json:"allow_cross_account_resume,omitempty"`
	// PreCompactPct compacts the conversation on the current account while it
	// still has this much quota left, before the swap threshold is reached.
	PreCompactPct int `json:"pre_compact_pct,omitempty"`
	// PreCompactMinContextTokens skips the compact for short conversations.
	PreCompactMinContextTokens int `json:"pre_compact_min_context_tokens,omitempty"`
	// IdleBeforeInjectMs is how long agy must be quiet before a command is typed.
	IdleBeforeInjectMs int `json:"idle_before_inject_ms,omitempty"`
	// ReadinessDeadlineMs bounds the wait for agy's prompt after launch or compact.
	ReadinessDeadlineMs int `json:"readiness_deadline_ms,omitempty"`
	// AccountCooldownAfter429Seconds keeps an account out of rotation after a 429.
	AccountCooldownAfter429Seconds int `json:"account_cooldown_after_429_seconds,omitempty"`
	// ModelPolicy controls how auto-swap handles accounts lacking the session's model
	// or with an unknown catalog: "ask" (default), "same-model-only", or "allow-fallback".
	ModelPolicy string `json:"model_policy,omitempty"`
	// SameAccountModelPolicy controls how auto-swap handles pool exhaustion on
	// the active account when another pool on that same account still has usable
	// quota: "ask" (default), "auto", or "off".
	SameAccountModelPolicy string `json:"same_account_model_policy,omitempty"`
	// ModelPromptTimeoutSeconds bounds how long interactive model-mismatch prompts
	// wait for a choice before falling back to the safe default (wait or stop).
	ModelPromptTimeoutSeconds int `json:"model_prompt_timeout_seconds,omitempty"`
	// BootGateEnabled gates adaptive multi-terminal launch staggering (default true).
	BootGateEnabled *bool `json:"boot_gate_enabled,omitempty"`
	// BootGateMinGapMs sets the minimum spacing between staggered terminal boots.
	BootGateMinGapMs int `json:"boot_gate_min_gap_ms"`
	// BootGateHoldCapMs caps how long one booting terminal holds the boot gate.
	BootGateHoldCapMs int `json:"boot_gate_hold_cap_ms,omitempty"`
	// SwarmDrainDeadlineSeconds bounds Stage-2 swarm quiescence before proactive compact/swap.
	SwarmDrainDeadlineSeconds int `json:"swarm_drain_deadline_seconds,omitempty"`
}

const (
	minAutoSwapDwellSeconds   = 300
	minPaceJitterMinMs        = 3000
	maxPaceJitterMinMs        = 30000
	maxPaceJitterMaxMs        = 60000
	defaultMaxWaitSeconds     = 21600
	minMaxWaitSeconds         = 300
	maxMaxWaitSeconds         = 28800
	minBootGateMinGapMs       = 0
	maxBootGateMinGapMs       = 15000
	defaultBootGateMinGapMs   = 1000
	minBootGateHoldCapMs      = 2000
	maxBootGateHoldCapMs      = 30000
	defaultBootGateHoldCapMs  = 3000
	minSwarmDrainDeadlineSec  = 15
	maxSwarmDrainDeadlineSec  = 600
	defaultSwarmDrainDeadline = 120
)

func boolPtr(v bool) *bool { return &v }

// BootGateEnabledOrDefault reports whether the adaptive multi-terminal boot
// gate is enabled, defaulting to true when unset.
func (c AutoSwapConfig) BootGateEnabledOrDefault() bool {
	if c.BootGateEnabled == nil {
		return true
	}
	return *c.BootGateEnabled
}

type Profile struct {
	Account            string   `json:"account"`
	Family             string   `json:"family,omitempty"`
	Policy             string   `json:"policy,omitempty"`
	ReserveAccounts    []string `json:"reserve_accounts,omitempty"`
	NotifyThreshold    int      `json:"notify_threshold,omitempty"`
	NotifyThresholdSet bool     `json:"notify_threshold_set,omitempty"`
}

type Binding struct {
	Path    string `json:"path"`
	Profile string `json:"profile"`
	Mode    string `json:"mode,omitempty"` // prompt, recommend, auto, disabled
}

type PolicyConfig struct {
	Name            string `json:"name,omitempty"`
	MinRemainingPct int    `json:"min_remaining_pct,omitempty"`
	PreferFamily    string `json:"prefer_family,omitempty"`
	AllowApply      bool   `json:"allow_apply,omitempty"`
}

type NotificationConfig struct {
	Enabled         bool `json:"enabled,omitempty"`
	Threshold       int  `json:"threshold"`
	Reset           bool `json:"reset,omitempty"`
	AuthFailure     bool `json:"auth_failure,omitempty"`
	Stale           bool `json:"stale,omitempty"`
	CooldownSeconds int  `json:"cooldown_seconds"`
}

type HistoryConfig struct {
	Enabled       bool `json:"enabled,omitempty"`
	RetentionDays int  `json:"retention_days,omitempty"`
	MaxBytes      int  `json:"max_bytes,omitempty"`
}

type StatuslineConfig struct {
	Installed bool   `json:"installed,omitempty"`
	Command   string `json:"command,omitempty"`
}

type TargetConfig struct {
	Command string `json:"command"`
	Enabled bool   `json:"enabled,omitempty"`
}

type UIConfig struct {
	SplitOffset int `json:"split_offset,omitempty"`
	// StackOffset is how many rows the stacked dashboard's list grows (or
	// shrinks, when negative) from its default height.
	StackOffset int    `json:"stack_offset,omitempty"`
	Language    string `json:"language,omitempty"`
	Motion      string `json:"motion,omitempty"`
}

func defaultIDEReloadMode() string {
	if runtime.GOOS == "windows" {
		return "manual"
	}
	return "hub-restart"
}

func defaultSettings() AppSettings {
	return AppSettings{
		Schema:        stateSchema,
		Aliases:       map[string]string{},
		Tags:          map[string][]string{},
		Profiles:      map[string]Profile{},
		Bindings:      []Binding{},
		Policy:        PolicyConfig{Name: "sticky", MinRemainingPct: 10},
		Notifications: NotificationConfig{Threshold: 20, CooldownSeconds: 1800},
		History:       HistoryConfig{Enabled: true, RetentionDays: 30, MaxBytes: maxHistoryBytes},
		Targets:       map[string]TargetConfig{},
		UI:            UIConfig{Language: "en"},
		Quota: QuotaConfig{
			PollMode:              "smart",
			ActiveMinGapSeconds:   60,
			CandidateStaleSeconds: 600,
			ProjectMemoTTLHours:   24,
			MaxConcurrency:        4,
		},
		IDE: IDEConfig{
			ReloadMode:           defaultIDEReloadMode(),
			WaitForIdleTimeoutMs: 30000,
		},
		AutoSwap: AutoSwapConfig{
			Enabled:            false,
			Mode:               "turn-boundary",
			HandoffMode:        "clean-summary",
			TierPolicy:         "same-tier-first",
			SwitchOutPct:       5,
			SwitchInPct:        25,
			MinDwellSeconds:    900,
			MaxSwapsPerHour:    2,
			MaxSwapsPerDay:     6,
			PaceJitterMinMs:    3000,
			PaceJitterMaxMs:    8000,
			HaltOnTosViolation: true,
			PreferPaidTiers:    true,
			ExcludeFreeTier:    false,
			HandoffMaxBytes:    defaultHandoffMaxBytes,
			MaxWaitSeconds:     defaultMaxWaitSeconds,

			PreCompactPct:                  12,
			PreCompactMinContextTokens:     50000,
			IdleBeforeInjectMs:             2000,
			ReadinessDeadlineMs:            10000,
			AccountCooldownAfter429Seconds: 900,
			ModelPolicy:                    "ask",
			SameAccountModelPolicy:         "ask",
			ModelPromptTimeoutSeconds:      60,
			BootGateEnabled:                boolPtr(true),
			BootGateMinGapMs:               defaultBootGateMinGapMs,
			BootGateHoldCapMs:              defaultBootGateHoldCapMs,
			SwarmDrainDeadlineSeconds:      defaultSwarmDrainDeadline,
		},
	}
}

func normalizeSettings(s AppSettings) (AppSettings, error) {
	defaults := defaultSettings()
	wasZeroSchema := s.Schema == 0
	if s.Schema == 0 {
		s.Schema = defaults.Schema
	}
	if s.Schema != stateSchema {
		return AppSettings{}, fmt.Errorf("unsupported config schema %d", s.Schema)
	}
	if s.Aliases == nil {
		s.Aliases = defaults.Aliases
	}
	if s.Tags == nil {
		s.Tags = defaults.Tags
	}
	if s.Profiles == nil {
		s.Profiles = defaults.Profiles
	}
	if s.Bindings == nil {
		s.Bindings = defaults.Bindings
	}
	if s.Targets == nil {
		s.Targets = defaults.Targets
	}
	if s.Policy.Name == "" {
		s.Policy.Name = defaults.Policy.Name
	}
	if !oneOf(s.Policy.Name, "sticky", "balanced", "round-robin") {
		return AppSettings{}, errors.New("policy must be sticky, balanced, or round-robin")
	}
	if s.Notifications.CooldownSeconds < 0 {
		return AppSettings{}, errors.New("notification cooldown must be non-negative")
	}
	if s.Policy.MinRemainingPct < 0 || s.Policy.MinRemainingPct > 100 {
		return AppSettings{}, errors.New("policy min_remaining_pct must be between 0 and 100")
	}
	if wasZeroSchema && s.Notifications == (NotificationConfig{}) {
		s.Notifications = defaults.Notifications
	}
	if s.Notifications.Threshold < 0 || s.Notifications.Threshold > 100 {
		return AppSettings{}, errors.New("notification threshold must be between 0 and 100")
	}
	if s.History.RetentionDays == 0 {
		s.History.RetentionDays = defaults.History.RetentionDays
	}
	if s.History.MaxBytes == 0 {
		s.History.MaxBytes = defaults.History.MaxBytes
	}
	if s.UI.SplitOffset < -40 || s.UI.SplitOffset > 40 {
		s.UI.SplitOffset = 0
	}
	if s.UI.StackOffset < -40 || s.UI.StackOffset > 40 {
		s.UI.StackOffset = 0
	}
	s.UI.Language = normalizeTUILanguage(s.UI.Language)
	switch strings.ToLower(strings.TrimSpace(s.UI.Motion)) {
	case "subtle", "off":
		s.UI.Motion = strings.ToLower(strings.TrimSpace(s.UI.Motion))
	default:
		s.UI.Motion = ""
	}
	if s.History.RetentionDays < 1 || s.History.RetentionDays > 3650 {
		return AppSettings{}, errors.New("history retention_days must be between 1 and 3650")
	}
	if s.History.MaxBytes < 64*1024 || s.History.MaxBytes > 256*1024*1024 {
		return AppSettings{}, errors.New("history max_bytes is outside the supported range")
	}
	if err := normalizeQuotaConfig(&s.Quota, defaults.Quota); err != nil {
		return AppSettings{}, err
	}
	if err := normalizeIDEConfig(&s.IDE, defaults.IDE); err != nil {
		return AppSettings{}, err
	}
	if err := normalizeAutoSwapConfig(&s.AutoSwap, defaults.AutoSwap); err != nil {
		return AppSettings{}, err
	}
	if err := normalizeProfiles(s.Profiles, s.Policy.Name); err != nil {
		return AppSettings{}, err
	}
	if err := normalizeBindings(s.Bindings); err != nil {
		return AppSettings{}, err
	}
	if err := normalizeTargets(s.Targets); err != nil {
		return AppSettings{}, err
	}
	normalizeColabConfig(&s.Colab)
	return s, nil
}

// normalizeQuotaConfig fills quota polling defaults and clamps them.
func normalizeQuotaConfig(q *QuotaConfig, defaults QuotaConfig) error {
	// Quota polling & cache hygiene defaults.
	if strings.TrimSpace(q.PollMode) == "" {
		q.PollMode = defaults.PollMode
	}
	if !oneOf(q.PollMode, "safe", "smart", "balanced", "live") {
		return errors.New("quota poll_mode must be safe, smart, balanced, or live")
	}
	if q.ActiveMinGapSeconds <= 0 {
		q.ActiveMinGapSeconds = defaults.ActiveMinGapSeconds
	}
	if q.ActiveMinGapSeconds < 10 {
		q.ActiveMinGapSeconds = 10
	}
	if q.CandidateStaleSeconds <= 0 {
		q.CandidateStaleSeconds = defaults.CandidateStaleSeconds
	}
	if q.CandidateStaleSeconds < 60 {
		q.CandidateStaleSeconds = 60
	}
	if q.ProjectMemoTTLHours <= 0 {
		q.ProjectMemoTTLHours = defaults.ProjectMemoTTLHours
	}
	if q.ProjectMemoTTLHours > 168 {
		q.ProjectMemoTTLHours = 168
	}
	if q.MaxConcurrency <= 0 {
		q.MaxConcurrency = defaults.MaxConcurrency
	}
	if q.MaxConcurrency > 8 {
		q.MaxConcurrency = 8
	}
	return nil
}

// normalizeIDEConfig fills IDE reload defaults and clamps them.
func normalizeIDEConfig(c *IDEConfig, defaults IDEConfig) error {
	// IDE reload policy defaults.
	if strings.TrimSpace(c.ReloadMode) == "" {
		c.ReloadMode = defaults.ReloadMode
	}
	if !oneOf(c.ReloadMode, "hub-restart", "app-restart", "manual", "rpc-fast") {
		return errors.New("ide reload_mode must be hub-restart, app-restart, manual, or rpc-fast")
	}
	if c.WaitForIdleTimeoutMs <= 0 {
		c.WaitForIdleTimeoutMs = defaults.WaitForIdleTimeoutMs
	}
	if c.WaitForIdleTimeoutMs < 1000 {
		c.WaitForIdleTimeoutMs = 1000
	}
	if c.WaitForIdleTimeoutMs > 120000 {
		c.WaitForIdleTimeoutMs = 120000
	}
	return nil
}

// normalizeAutoSwapConfig fills auto-swap defaults and enforces its safety floors.
func normalizeAutoSwapConfig(c *AutoSwapConfig, defaults AutoSwapConfig) error {
	// Auto-swap defaults and non-bypassable safety hard floors.
	if strings.TrimSpace(c.Mode) == "" {
		c.Mode = defaults.Mode
	}
	if !oneOf(c.Mode, "turn-boundary", "reactive-only") {
		return errors.New("auto_swap mode must be turn-boundary or reactive-only")
	}
	if strings.TrimSpace(c.HandoffMode) == "" {
		c.HandoffMode = defaults.HandoffMode
	}
	if !oneOf(c.HandoffMode, "clean-summary", "resume") {
		return errors.New("auto_swap handoff_mode must be clean-summary or resume")
	}
	if strings.TrimSpace(c.TierPolicy) == "" {
		c.TierPolicy = defaults.TierPolicy
	}
	if !oneOf(c.TierPolicy, "same-tier-first", "same-tier-only", "highest-paid") {
		return errors.New("auto_swap tier_policy must be same-tier-first, same-tier-only, or highest-paid")
	}
	if c.SwitchOutPct < 0 {
		c.SwitchOutPct = 0
	}
	if c.SwitchOutPct > 50 {
		c.SwitchOutPct = 50
	}
	if c.SwitchInPct < c.SwitchOutPct+10 {
		c.SwitchInPct = c.SwitchOutPct + 10
	}
	if c.SwitchInPct > 100 {
		c.SwitchInPct = 100
	}
	if c.MinDwellSeconds <= 0 {
		c.MinDwellSeconds = defaults.MinDwellSeconds
	}
	if c.MinDwellSeconds < minAutoSwapDwellSeconds {
		c.MinDwellSeconds = minAutoSwapDwellSeconds
	}
	if c.MaxSwapsPerHour <= 0 {
		c.MaxSwapsPerHour = defaults.MaxSwapsPerHour
	}
	if c.MaxSwapsPerHour > 4 {
		c.MaxSwapsPerHour = 4
	}
	if c.MaxSwapsPerDay <= 0 {
		c.MaxSwapsPerDay = defaults.MaxSwapsPerDay
	}
	if c.MaxSwapsPerDay > 12 {
		c.MaxSwapsPerDay = 12
	}
	// Non-bypassable human pacing floor (>= 3000ms); unit tests keep instant runs via autoSwapPaceSleep.
	if c.PaceJitterMinMs < minPaceJitterMinMs {
		c.PaceJitterMinMs = minPaceJitterMinMs
	}
	if c.PaceJitterMinMs > maxPaceJitterMinMs {
		c.PaceJitterMinMs = maxPaceJitterMinMs
	}
	if c.PaceJitterMaxMs < c.PaceJitterMinMs {
		c.PaceJitterMaxMs = c.PaceJitterMinMs
	}
	if c.PaceJitterMaxMs > maxPaceJitterMaxMs {
		c.PaceJitterMaxMs = maxPaceJitterMaxMs
	}
	// Non-bypassable safety invariant: always halt auto-swap on TOS violations.
	c.HaltOnTosViolation = true
	normalizeAutoSwapLimits(c, defaults)
	if err := normalizeAutoSwapModelPolicy(c, defaults); err != nil {
		return err
	}
	normalizeHandoffTiming(c, defaults)
	return nil
}

func normalizeAutoSwapLimits(c *AutoSwapConfig, defaults AutoSwapConfig) {
	if c.HandoffMaxBytes <= 0 {
		c.HandoffMaxBytes = defaults.HandoffMaxBytes
	}
	c.HandoffMaxBytes = minInt(65536, maxInt(4096, c.HandoffMaxBytes))
	if c.MaxWaitSeconds <= 0 {
		c.MaxWaitSeconds = defaults.MaxWaitSeconds
	}
	c.MaxWaitSeconds = minInt(maxMaxWaitSeconds, maxInt(minMaxWaitSeconds, c.MaxWaitSeconds))
	if c.BootGateEnabled == nil {
		c.BootGateEnabled = boolPtr(defaults.BootGateEnabledOrDefault())
	}
	if c.BootGateMinGapMs < minBootGateMinGapMs {
		c.BootGateMinGapMs = minBootGateMinGapMs
	}
	if c.BootGateMinGapMs > maxBootGateMinGapMs {
		c.BootGateMinGapMs = maxBootGateMinGapMs
	}
	c.BootGateHoldCapMs = clampOrDefault(c.BootGateHoldCapMs, defaults.BootGateHoldCapMs, minBootGateHoldCapMs, maxBootGateHoldCapMs)
	c.SwarmDrainDeadlineSeconds = clampOrDefault(c.SwarmDrainDeadlineSeconds, defaults.SwarmDrainDeadlineSeconds, minSwarmDrainDeadlineSec, maxSwarmDrainDeadlineSec)
}

func normalizeAutoSwapModelPolicy(c *AutoSwapConfig, defaults AutoSwapConfig) error {
	if strings.TrimSpace(c.ModelPolicy) == "" {
		c.ModelPolicy = defaults.ModelPolicy
	}
	if !oneOf(c.ModelPolicy, "ask", "same-model-only", "allow-fallback") {
		return errors.New("auto_swap model_policy must be ask, same-model-only, or allow-fallback")
	}
	if strings.TrimSpace(c.SameAccountModelPolicy) == "" {
		c.SameAccountModelPolicy = defaults.SameAccountModelPolicy
	}
	if !oneOf(c.SameAccountModelPolicy, "ask", "auto", "off") {
		return errors.New("auto_swap same_account_model_policy must be ask, auto, or off")
	}
	if c.ModelPromptTimeoutSeconds <= 0 {
		c.ModelPromptTimeoutSeconds = defaults.ModelPromptTimeoutSeconds
	}
	if c.ModelPromptTimeoutSeconds < 10 {
		c.ModelPromptTimeoutSeconds = 10
	}
	if c.ModelPromptTimeoutSeconds > 600 {
		c.ModelPromptTimeoutSeconds = 600
	}
	return nil
}

// normalizeProfiles validates profiles in place; defaultPolicy fills a missing policy.
func normalizeProfiles(profiles map[string]Profile, defaultPolicy string) error {
	for name, profile := range profiles {
		if strings.TrimSpace(name) == "" || strings.TrimSpace(profile.Account) == "" {
			return errors.New("profiles require a name and account")
		}
		profile.Account = normalizeEmail(profile.Account)
		if profile.Family != "" && !isQuotaFamily(profile.Family) {
			return fmt.Errorf("profile %s has invalid family", name)
		}
		if profile.Policy == "" {
			profile.Policy = defaultPolicy
		}
		if !oneOf(profile.Policy, "sticky", "balanced", "round-robin") {
			return fmt.Errorf("profile %s has invalid policy", name)
		}
		for i, email := range profile.ReserveAccounts {
			profile.ReserveAccounts[i] = normalizeEmail(email)
			if profile.ReserveAccounts[i] == "" {
				return errors.New("invalid reserve account")
			}
		}
		if profile.NotifyThreshold < 0 || profile.NotifyThreshold > 100 {
			return fmt.Errorf("profile %s has invalid notify threshold", name)
		}
		profiles[name] = profile
	}
	return nil
}

// normalizeBindings cleans binding paths and validates their mode and profile.
func normalizeBindings(bindings []Binding) error {
	for i := range bindings {
		bindings[i].Path = filepath.Clean(strings.TrimSpace(bindings[i].Path))
		if bindings[i].Path == "." || bindings[i].Path == "" {
			return errors.New("binding path must be non-empty")
		}
		if bindings[i].Mode == "" {
			bindings[i].Mode = "prompt"
		}
		if !oneOf(bindings[i].Mode, "prompt", "recommend", "auto", "disabled") {
			return errors.New("binding mode must be prompt, recommend, auto, or disabled")
		}
		if strings.TrimSpace(bindings[i].Profile) == "" {
			return errors.New("binding profile must be non-empty")
		}
	}
	return nil
}

// normalizeTargets validates executable mappings and trims their commands.
func normalizeTargets(targets map[string]TargetConfig) error {
	for name, target := range targets {
		if strings.TrimSpace(name) == "" || strings.ContainsAny(name, " /\\\t\r\n") || strings.TrimSpace(target.Command) == "" || strings.ContainsAny(target.Command, "\t\r\n") {
			return fmt.Errorf("target %s has an invalid executable mapping", name)
		}
		target.Command = strings.TrimSpace(target.Command)
		targets[name] = target
	}
	return nil
}

func (s *Store) LoadSettings() (AppSettings, error) {
	if err := s.recoverRestore(); err != nil {
		return AppSettings{}, err
	}
	lock, err := acquireFileLock(s.paths.Settings + ".lock")
	if err != nil {
		return AppSettings{}, err
	}
	defer func() { _ = lock.Close() }()
	return s.readSettingsUnlocked()
}

func (s *Store) readSettingsUnlocked() (AppSettings, error) {
	data, err := os.ReadFile(s.paths.Settings)
	if errors.Is(err, os.ErrNotExist) {
		settings := defaultSettings()
		settings.loaded = true
		return settings, nil
	}
	if err != nil {
		return AppSettings{}, fmt.Errorf("cannot read %s: %w", s.paths.Settings, err)
	}
	settings := defaultSettings()
	if err := json.Unmarshal(data, &settings); err != nil {
		return AppSettings{}, fmt.Errorf("cannot parse %s: %w", s.paths.Settings, err)
	}
	settings.revision, settings.loaded = contentRevision(data), true
	return normalizeSettings(settings)
}

func (s *Store) SaveSettings(settings AppSettings) error {
	if err := s.recoverRestore(); err != nil {
		return err
	}
	lock, err := acquireFileLock(s.paths.Settings + ".lock")
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	return s.saveSettingsUnlocked(settings)
}

func (s *Store) saveSettingsUnlocked(settings AppSettings) error {
	data, readErr := os.ReadFile(s.paths.Settings)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	if settings.loaded && settings.revision != contentRevision(data) {
		return errors.New("config.json changed in another process; retry the command")
	}
	settings, err := normalizeSettings(settings)
	if err != nil {
		return err
	}
	settings.UpdatedAt = isoTime(time.Now().UTC())
	if err := atomicWriteJSON(s.paths.Settings, settings); err != nil {
		return err
	}
	syncAutoSwapMarker(s.paths.ConfigDir, settings.AutoSwap.Enabled)
	return nil
}

func (s *Store) UpdateSettings(fn func(*AppSettings) error) (AppSettings, error) {
	if err := s.recoverRestore(); err != nil {
		return AppSettings{}, err
	}
	lock, err := acquireFileLock(s.paths.Settings + ".lock")
	if err != nil {
		return AppSettings{}, err
	}
	defer func() { _ = lock.Close() }()
	settings, err := s.readSettingsUnlocked()
	if err != nil {
		return AppSettings{}, err
	}
	if err := fn(&settings); err != nil {
		return AppSettings{}, err
	}
	if err := s.saveSettingsUnlocked(settings); err != nil {
		return AppSettings{}, err
	}
	return s.readSettingsUnlocked()
}

func normalizeColabConfig(c *ColabConfig) {
	c.AccountsDir = strings.TrimSpace(c.AccountsDir)
	c.LedgerPath = strings.TrimSpace(c.LedgerPath)
	c.FallbackProxy = strings.TrimSpace(c.FallbackProxy)
	if c.LiveTimeoutSeconds > 0 {
		c.LiveTimeoutSeconds = clampOrDefault(c.LiveTimeoutSeconds, c.LiveTimeoutSeconds, minColabLiveTimeoutSeconds, maxColabLiveTimeoutSeconds)
	}
	if c.StaleAfterSeconds > 0 {
		c.StaleAfterSeconds = clampOrDefault(c.StaleAfterSeconds, c.StaleAfterSeconds, minColabStaleAfterSeconds, maxColabStaleAfterSeconds)
	}
}

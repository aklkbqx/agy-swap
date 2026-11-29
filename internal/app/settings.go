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
	UpdatedAt     string                  `json:"updated_at,omitempty"`
	revision      string
	loaded        bool
}

type QuotaConfig struct {
	PollMode              string `json:"poll_mode,omitempty"` // safe, balanced, live
	ActiveMinGapSeconds   int    `json:"active_min_gap_seconds,omitempty"`
	CandidateStaleSeconds int    `json:"candidate_stale_seconds,omitempty"`
	ProjectMemoTTLHours   int    `json:"project_memo_ttl_hours,omitempty"`
	MaxConcurrency        int    `json:"max_concurrency,omitempty"`
}

type IDEConfig struct {
	ReloadMode           string `json:"reload_mode,omitempty"` // hub-restart, app-restart, manual, rpc-fast
	WaitForIdleTimeoutMs int    `json:"wait_for_idle_timeout_ms,omitempty"`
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
			PollMode:              "safe",
			ActiveMinGapSeconds:   60,
			CandidateStaleSeconds: 600,
			ProjectMemoTTLHours:   24,
			MaxConcurrency:        1,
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
			MaxWaitSeconds:     7200,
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
	// Quota polling & cache hygiene defaults.
	if strings.TrimSpace(s.Quota.PollMode) == "" {
		s.Quota.PollMode = defaults.Quota.PollMode
	}
	if !oneOf(s.Quota.PollMode, "safe", "balanced", "live") {
		return AppSettings{}, errors.New("quota poll_mode must be safe, balanced, or live")
	}
	if s.Quota.ActiveMinGapSeconds <= 0 {
		s.Quota.ActiveMinGapSeconds = defaults.Quota.ActiveMinGapSeconds
	}
	if s.Quota.ActiveMinGapSeconds < 10 {
		s.Quota.ActiveMinGapSeconds = 10
	}
	if s.Quota.CandidateStaleSeconds <= 0 {
		s.Quota.CandidateStaleSeconds = defaults.Quota.CandidateStaleSeconds
	}
	if s.Quota.CandidateStaleSeconds < 60 {
		s.Quota.CandidateStaleSeconds = 60
	}
	if s.Quota.ProjectMemoTTLHours <= 0 {
		s.Quota.ProjectMemoTTLHours = defaults.Quota.ProjectMemoTTLHours
	}
	if s.Quota.ProjectMemoTTLHours > 168 {
		s.Quota.ProjectMemoTTLHours = 168
	}
	if s.Quota.MaxConcurrency <= 0 {
		s.Quota.MaxConcurrency = defaults.Quota.MaxConcurrency
	}
	if s.Quota.MaxConcurrency > 4 {
		s.Quota.MaxConcurrency = 4
	}
	// IDE reload policy defaults.
	if strings.TrimSpace(s.IDE.ReloadMode) == "" {
		s.IDE.ReloadMode = defaults.IDE.ReloadMode
	}
	if !oneOf(s.IDE.ReloadMode, "hub-restart", "app-restart", "manual", "rpc-fast") {
		return AppSettings{}, errors.New("ide reload_mode must be hub-restart, app-restart, manual, or rpc-fast")
	}
	if s.IDE.WaitForIdleTimeoutMs <= 0 {
		s.IDE.WaitForIdleTimeoutMs = defaults.IDE.WaitForIdleTimeoutMs
	}
	if s.IDE.WaitForIdleTimeoutMs < 1000 {
		s.IDE.WaitForIdleTimeoutMs = 1000
	}
	if s.IDE.WaitForIdleTimeoutMs > 120000 {
		s.IDE.WaitForIdleTimeoutMs = 120000
	}
	// Auto-swap defaults and non-bypassable safety hard floors.
	if strings.TrimSpace(s.AutoSwap.Mode) == "" {
		s.AutoSwap.Mode = defaults.AutoSwap.Mode
	}
	if !oneOf(s.AutoSwap.Mode, "turn-boundary", "reactive-only") {
		return AppSettings{}, errors.New("auto_swap mode must be turn-boundary or reactive-only")
	}
	if strings.TrimSpace(s.AutoSwap.HandoffMode) == "" {
		s.AutoSwap.HandoffMode = defaults.AutoSwap.HandoffMode
	}
	if !oneOf(s.AutoSwap.HandoffMode, "clean-summary", "resume") {
		return AppSettings{}, errors.New("auto_swap handoff_mode must be clean-summary or resume")
	}
	if strings.TrimSpace(s.AutoSwap.TierPolicy) == "" {
		s.AutoSwap.TierPolicy = defaults.AutoSwap.TierPolicy
	}
	if !oneOf(s.AutoSwap.TierPolicy, "same-tier-first", "same-tier-only", "highest-paid") {
		return AppSettings{}, errors.New("auto_swap tier_policy must be same-tier-first, same-tier-only, or highest-paid")
	}
	if s.AutoSwap.SwitchOutPct < 0 {
		s.AutoSwap.SwitchOutPct = 0
	}
	if s.AutoSwap.SwitchOutPct > 50 {
		s.AutoSwap.SwitchOutPct = 50
	}
	if s.AutoSwap.SwitchInPct < s.AutoSwap.SwitchOutPct+10 {
		s.AutoSwap.SwitchInPct = s.AutoSwap.SwitchOutPct + 10
	}
	if s.AutoSwap.SwitchInPct > 100 {
		s.AutoSwap.SwitchInPct = 100
	}
	if s.AutoSwap.MinDwellSeconds <= 0 {
		s.AutoSwap.MinDwellSeconds = defaults.AutoSwap.MinDwellSeconds
	}
	if s.AutoSwap.MinDwellSeconds < 300 {
		s.AutoSwap.MinDwellSeconds = 300
	}
	if s.AutoSwap.MaxSwapsPerHour <= 0 {
		s.AutoSwap.MaxSwapsPerHour = defaults.AutoSwap.MaxSwapsPerHour
	}
	if s.AutoSwap.MaxSwapsPerHour > 4 {
		s.AutoSwap.MaxSwapsPerHour = 4
	}
	if s.AutoSwap.MaxSwapsPerDay <= 0 {
		s.AutoSwap.MaxSwapsPerDay = defaults.AutoSwap.MaxSwapsPerDay
	}
	if s.AutoSwap.MaxSwapsPerDay > 12 {
		s.AutoSwap.MaxSwapsPerDay = 12
	}
	if s.AutoSwap.PaceJitterMinMs < 0 {
		s.AutoSwap.PaceJitterMinMs = 0
	}
	if s.AutoSwap.PaceJitterMinMs > 30000 {
		s.AutoSwap.PaceJitterMinMs = 30000
	}
	if s.AutoSwap.PaceJitterMaxMs < s.AutoSwap.PaceJitterMinMs {
		s.AutoSwap.PaceJitterMaxMs = s.AutoSwap.PaceJitterMinMs
	}
	if s.AutoSwap.PaceJitterMaxMs > 60000 {
		s.AutoSwap.PaceJitterMaxMs = 60000
	}
	// Non-bypassable safety invariant: always halt auto-swap on TOS violations.
	s.AutoSwap.HaltOnTosViolation = true
	if s.AutoSwap.HandoffMaxBytes <= 0 {
		s.AutoSwap.HandoffMaxBytes = defaults.AutoSwap.HandoffMaxBytes
	}
	if s.AutoSwap.HandoffMaxBytes < 4096 {
		s.AutoSwap.HandoffMaxBytes = 4096
	}
	if s.AutoSwap.HandoffMaxBytes > 65536 {
		s.AutoSwap.HandoffMaxBytes = 65536
	}
	if s.AutoSwap.MaxWaitSeconds <= 0 {
		s.AutoSwap.MaxWaitSeconds = defaults.AutoSwap.MaxWaitSeconds
	}
	if s.AutoSwap.MaxWaitSeconds < 300 {
		s.AutoSwap.MaxWaitSeconds = 300
	}
	if s.AutoSwap.MaxWaitSeconds > 28800 {
		s.AutoSwap.MaxWaitSeconds = 28800
	}
	for name, profile := range s.Profiles {
		if strings.TrimSpace(name) == "" || strings.TrimSpace(profile.Account) == "" {
			return AppSettings{}, errors.New("profiles require a name and account")
		}
		profile.Account = normalizeEmail(profile.Account)
		if profile.Family != "" && !isQuotaFamily(profile.Family) {
			return AppSettings{}, fmt.Errorf("profile %s has invalid family", name)
		}
		if profile.Policy == "" {
			profile.Policy = s.Policy.Name
		}
		if !oneOf(profile.Policy, "sticky", "balanced", "round-robin") {
			return AppSettings{}, fmt.Errorf("profile %s has invalid policy", name)
		}
		for i, email := range profile.ReserveAccounts {
			profile.ReserveAccounts[i] = normalizeEmail(email)
			if profile.ReserveAccounts[i] == "" {
				return AppSettings{}, errors.New("invalid reserve account")
			}
		}
		if profile.NotifyThreshold < 0 || profile.NotifyThreshold > 100 {
			return AppSettings{}, fmt.Errorf("profile %s has invalid notify threshold", name)
		}
		s.Profiles[name] = profile
	}
	for i := range s.Bindings {
		s.Bindings[i].Path = filepath.Clean(strings.TrimSpace(s.Bindings[i].Path))
		if s.Bindings[i].Path == "." || s.Bindings[i].Path == "" {
			return AppSettings{}, errors.New("binding path must be non-empty")
		}
		if s.Bindings[i].Mode == "" {
			s.Bindings[i].Mode = "prompt"
		}
		if !oneOf(s.Bindings[i].Mode, "prompt", "recommend", "auto", "disabled") {
			return AppSettings{}, errors.New("binding mode must be prompt, recommend, auto, or disabled")
		}
		if strings.TrimSpace(s.Bindings[i].Profile) == "" {
			return AppSettings{}, errors.New("binding profile must be non-empty")
		}
	}
	for name, target := range s.Targets {
		if strings.TrimSpace(name) == "" || strings.ContainsAny(name, " /\\\t\r\n") || strings.TrimSpace(target.Command) == "" || strings.ContainsAny(target.Command, "\t\r\n") {
			return AppSettings{}, fmt.Errorf("target %s has an invalid executable mapping", name)
		}
		target.Command = strings.TrimSpace(target.Command)
		s.Targets[name] = target
	}
	return s, nil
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

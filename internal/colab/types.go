package colab

import (
	"context"
	"math"
	"strings"
	"time"
)

const (
	// SchemaVersion is the JSON payload schema version for Colab snapshots.
	SchemaVersion = 1

	// DefaultLiveTimeout is the per-command timeout for read-only --live probes.
	DefaultLiveTimeout = 12 * time.Second

	// DefaultStaleAfter is the age after which passive GPU load telemetry is marked stale.
	DefaultStaleAfter = 15 * time.Minute

	// DefaultWatchInterval is the default polling interval for `agy-swap colab watch`.
	DefaultWatchInterval = 2 * time.Second

	// MaxHistoryTailBytes caps backward reading of a single history JSONL file.
	MaxHistoryTailBytes = 4 * 1024 * 1024
)

// AllowedSubcommands is the hard read-only allowlist for live Colab CLI probes.
var AllowedSubcommands = map[string]bool{
	"whoami":   true,
	"sessions": true,
	"usage":    true,
}

var forbiddenSecretKeys = map[string]bool{
	"token":         true,
	"refresh_token": true,
	"access_token":  true,
	"client_secret": true,
	"id_token":      true,
	"code_verifier": true,
	"api_key":       true,
	"authorization": true,
	"bearer":        true,
	"private_key":   true,
	"accesstoken":   true,
	"refreshtoken":  true,
	"idtoken":       true,
	"clientsecret":  true,
	"oauth_token":   true,
	"session_token": true,
	"xsrf_token":    true,
	"secret":        true,
	"password":      true,
	"cookie":        true,
	"set-cookie":    true,
}

// Config controls paths, timeouts, and optional overrides for Colab monitoring.
type Config struct {
	DefaultColabDir string
	AccountsDir     string
	HistoryDir      string
	LedgerPath      string
	MetaCachePath   string
	ColabBin        string
	ColabSlotBin    string
	FallbackProxy   string
	LiveTimeout     time.Duration
	StaleAfter      time.Duration
	SlotFilter      string
	Clock           func() time.Time
}

// AccountRef represents non-secret metadata from agy-swap's managed account store.
type AccountRef struct {
	Email  string `json:"email"`
	Name   string `json:"name,omitempty"`
	Active bool   `json:"active"`
	Tier   string `json:"tier,omitempty"`
	Index  int    `json:"account_index"`
}

// UsageInfo holds non-secret compute-unit balance and burn rate for a Colab account.
type UsageInfo struct {
	BalanceUnits      *float64 `json:"balance_units"`
	UsageRatePerHr    *float64 `json:"usage_rate_per_hr"`
	ActiveAssignments *int     `json:"active_assignments"`
	ObservedAtUTC     string   `json:"observed_at_utc,omitempty"`
	Source            string   `json:"source"` // live | cache | none
}

// GPULoadInfo holds passive local GPU load telemetry extracted from history/keepalive logs.
type GPULoadInfo struct {
	Status            string   `json:"status"` // busy | warm | active | idle | stale | unknown
	GPUModel          string   `json:"gpu_model,omitempty"`
	GPUUtilPct        *float64 `json:"gpu_util_pct"`
	VRAMUsedMiB       *float64 `json:"vram_used_mib"`
	VRAMTotalMiB      *float64 `json:"vram_total_mib"`
	TempC             *float64 `json:"temp_c"`
	PowerW            *float64 `json:"power_w"`
	ObservedAtUTC     string   `json:"observed_at_utc,omitempty"`
	TelemetrySource   string   `json:"telemetry_source"` // history | keepalive_log | sessions_only | none
	LastActivity      string   `json:"last_activity,omitempty"`
	LastActivityAtUTC string   `json:"last_activity_at_utc,omitempty"`
	Stale             bool     `json:"stale"`
}

// GPURental describes a single Colab GPU (or foreign [?] runtime) assignment on a slot.
type GPURental struct {
	Slot                string      `json:"slot"`
	SessionName         string      `json:"session_name"`
	GPUType             string      `json:"gpu_type"`
	EndpointID          string      `json:"endpoint_id,omitempty"`
	Variant             string      `json:"variant"`
	MachineShape        string      `json:"machine_shape,omitempty"`
	Region              string      `json:"region,omitempty"`
	Source              string      `json:"source"` // local | cloud | both | ledger_only
	IsForeign           bool        `json:"is_foreign"`
	Running             string      `json:"running,omitempty"`
	LastExecTarget      string      `json:"last_exec_target,omitempty"`
	LastExecAt          string      `json:"last_exec_at,omitempty"`
	TokenExpiresAt      string      `json:"token_expires_at,omitempty"`
	Project             string      `json:"project,omitempty"`
	Purpose             string      `json:"purpose,omitempty"`
	OwnerAgent          string      `json:"owner_agent,omitempty"`
	OwnerConversationID string      `json:"owner_conversation_id,omitempty"`
	CreatedAtUTC        string      `json:"created_at_utc,omitempty"`
	LedgerStatus        string      `json:"ledger_status,omitempty"`
	SharingPolicy       string      `json:"sharing_policy,omitempty"` // shared | locked
	KeepaliveLog        string      `json:"keepalive_log,omitempty"`
	Load                GPULoadInfo `json:"load"`
}

// StableKey returns a stable identifier for diffing across snapshots.
func (g GPURental) StableKey() string {
	if g.EndpointID != "" {
		return g.Slot + "::" + g.EndpointID
	}
	return g.Slot + "::" + g.SessionName
}

// IsActiveGPU reports whether this rental counts as an active GPU assignment (excluding CPU, TPU, empty, and ledger-only ghosts).
func (g GPURental) IsActiveGPU() bool {
	if strings.EqualFold(strings.TrimSpace(g.Source), "ledger_only") {
		return false
	}
	gpu := strings.ToUpper(strings.TrimSpace(g.GPUType))
	variant := strings.ToUpper(strings.TrimSpace(g.Variant))
	if (gpu == "" && variant == "") || gpu == "CPU" || gpu == "NONE" || gpu == "TPU" || variant == "CPU" || variant == "DEFAULT" || variant == "TPU" {
		return false
	}
	return true
}

// SlotInfo represents a discovered local Colab CLI slot joined with account, usage, and GPUs.
type SlotInfo struct {
	Slot               string      `json:"slot"`
	AuthType           string      `json:"auth_type"`   // oauth2_keyring | adc | unknown
	AuthStatus         string      `json:"auth_status"` // ready | pending_auth | unconfigured
	ConfigDir          string      `json:"config_dir"`
	SessionsFile       string      `json:"sessions_file"`
	Email              string      `json:"email,omitempty"`
	EmailSource        string      `json:"email_source"` // live | cache | readme | unknown
	Account            *AccountRef `json:"agy_account,omitempty"`
	Usage              UsageInfo   `json:"usage"`
	GPUs               []GPURental `json:"gpus"`
	PermissionWarnings []string    `json:"permission_warnings,omitempty"`
	ProbeError         string      `json:"probe_error,omitempty"`
}

// AlertItem captures a structured drift, foreign-GPU, permission, or probe warning.
type AlertItem struct {
	Level       string `json:"level"` // info | warn | error
	Code        string `json:"code"`  // foreign_gpu | ledger_drift | unregistered_gpu | token_expired | permission | probe_error
	Slot        string `json:"slot,omitempty"`
	SessionName string `json:"session_name,omitempty"`
	Message     string `json:"message"`
}

// Summary aggregates fleet-wide slot, GPU, and compute-unit metrics.
type Summary struct {
	TotalSlots          int            `json:"total_slots"`
	ReadySlots          int            `json:"ready_slots"`
	PendingSlots        int            `json:"pending_slots"`
	TotalRentedGPUs     int            `json:"total_rented_gpus"`
	ForeignGPUs         int            `json:"foreign_gpus"`
	GPUCounts           map[string]int `json:"gpu_counts"`
	TotalComputeUnits   *float64       `json:"total_compute_units"`
	TotalUsageRatePerHr *float64       `json:"total_usage_rate_per_hr"`
	AlertCount          int            `json:"alert_count"`
}

// Snapshot is a point-in-time inventory of local Colab slots and rented GPUs.
type Snapshot struct {
	SchemaVersion  int          `json:"schema_version"`
	GeneratedAtUTC string       `json:"generated_at_utc"`
	LiveProbed     bool         `json:"live_probed"`
	Summary        Summary      `json:"summary"`
	Slots          []SlotInfo   `json:"slots"`
	Unbound        []AccountRef `json:"unbound_agy_accounts"`
	Alerts         []AlertItem  `json:"alerts"`
}

// ComputeSummary calculates deterministic fleet totals, deduplicating compute units by email.
func (s *Snapshot) ComputeSummary() Summary {
	out := Summary{
		TotalSlots: len(s.Slots),
		GPUCounts:  make(map[string]int),
		AlertCount: len(s.Alerts),
	}
	seenBalance := make(map[string]bool)
	seenRate := make(map[string]bool)
	seenEndpoints := make(map[string]bool)
	var totalUnits float64
	var hasUnits bool
	var totalRate float64
	var hasRate bool

	for _, slot := range s.Slots {
		switch slot.AuthStatus {
		case "ready":
			out.ReadySlots++
		case "pending_auth":
			out.PendingSlots++
		}
		dedupKey := strings.ToLower(strings.TrimSpace(slot.Email))
		if dedupKey == "" {
			dedupKey = "slot:" + slot.Slot
		}
		if slot.Usage.BalanceUnits != nil && !seenBalance[dedupKey] {
			seenBalance[dedupKey] = true
			totalUnits += *slot.Usage.BalanceUnits
			hasUnits = true
		}
		if slot.Usage.UsageRatePerHr != nil && !seenRate[dedupKey] {
			seenRate[dedupKey] = true
			totalRate += *slot.Usage.UsageRatePerHr
			hasRate = true
		}
		for _, g := range slot.GPUs {
			if !g.IsActiveGPU() {
				continue
			}
			epKey := strings.TrimSpace(g.EndpointID)
			if epKey != "" {
				if seenEndpoints[epKey] {
					continue
				}
				seenEndpoints[epKey] = true
			}
			out.TotalRentedGPUs++
			if g.IsForeign {
				out.ForeignGPUs++
			}
			key := strings.ToUpper(strings.TrimSpace(g.GPUType))
			if key == "" {
				key = "UNKNOWN"
			}
			out.GPUCounts[key]++
		}
	}
	if hasUnits {
		rounded := round2(totalUnits)
		out.TotalComputeUnits = &rounded
	}
	if hasRate {
		rounded := round2(totalRate)
		out.TotalUsageRatePerHr = &rounded
	}
	return out
}

// WatchEvent represents a state transition detected between two snapshots.
type WatchEvent struct {
	TimestampUTC string         `json:"timestamp_utc"`
	EventType    string         `json:"event_type"` // SLOT_ADDED | SLOT_REMOVED | SLOT_AUTH_CHANGED | GPU_RENTED | GPU_RELEASED | GPU_UPDATED | FOREIGN_GPU_DETECTED | FOREIGN_GPU_CLEARED
	Slot         string         `json:"slot"`
	Summary      string         `json:"summary"`
	GPUType      string         `json:"gpu_type,omitempty"`
	SessionName  string         `json:"session_name,omitempty"`
	EndpointID   string         `json:"endpoint_id,omitempty"`
	Details      map[string]any `json:"details,omitempty"`
}

// DoctorCheck represents a single diagnostic check row in `agy-swap colab doctor`.
type DoctorCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // ok | warn | error
	Message string `json:"message"`
}

// DoctorReport summarizes local Colab slot hygiene, readiness, and consistency.
type DoctorReport struct {
	Healthy  bool          `json:"healthy"`
	Errors   int           `json:"errors"`
	Warnings int           `json:"warnings"`
	Checks   []DoctorCheck `json:"checks"`
	Snapshot Snapshot      `json:"snapshot"`
}

// CommandRunner abstracts subprocess execution for deterministic testing of live probes.
type CommandRunner func(ctx context.Context, name string, args []string, env []string) (stdout string, stderr string, exitCode int, err error)

// ScrubSecrets recursively removes forbidden secret keys and inline secret
// patterns from generic maps, slices, and strings.
func ScrubSecrets(val any) any {
	switch typed := val.(type) {
	case string:
		return scrubInlineSecrets(typed)
	case []string:
		out := make([]string, len(typed))
		for i, item := range typed {
			out[i] = scrubInlineSecrets(item)
		}
		return out
	case map[string]any:
		cleaned := make(map[string]any, len(typed))
		for k, v := range typed {
			if forbiddenSecretKeys[strings.ToLower(strings.TrimSpace(k))] {
				continue
			}
			cleaned[k] = ScrubSecrets(v)
		}
		return cleaned
	case map[string]string:
		cleaned := make(map[string]string, len(typed))
		for k, v := range typed {
			if forbiddenSecretKeys[strings.ToLower(strings.TrimSpace(k))] {
				continue
			}
			cleaned[k] = scrubInlineSecrets(v)
		}
		return cleaned
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = ScrubSecrets(item)
		}
		return out
	default:
		return val
	}
}

// Scrubbed returns a copy of Snapshot with inline secrets redacted from string fields.
func (s Snapshot) Scrubbed() Snapshot {
	if len(s.Slots) > 0 {
		slots := make([]SlotInfo, len(s.Slots))
		for i, slot := range s.Slots {
			slot.ProbeError = scrubInlineSecrets(slot.ProbeError)
			if len(slot.GPUs) > 0 {
				gpus := make([]GPURental, len(slot.GPUs))
				for j, g := range slot.GPUs {
					g.LastExecTarget = scrubInlineSecrets(g.LastExecTarget)
					g.Load.LastActivity = scrubInlineSecrets(g.Load.LastActivity)
					gpus[j] = g
				}
				slot.GPUs = gpus
			}
			slots[i] = slot
		}
		s.Slots = slots
	}
	if len(s.Alerts) > 0 {
		alerts := make([]AlertItem, len(s.Alerts))
		for i, alert := range s.Alerts {
			alert.Message = scrubInlineSecrets(alert.Message)
			alerts[i] = alert
		}
		s.Alerts = alerts
	}
	return s
}

// Scrubbed returns a copy of DoctorReport with inline secrets redacted from messages and snapshot.
func (r DoctorReport) Scrubbed() DoctorReport {
	r.Snapshot = r.Snapshot.Scrubbed()
	if len(r.Checks) > 0 {
		checks := make([]DoctorCheck, len(r.Checks))
		for i, chk := range r.Checks {
			chk.Message = scrubInlineSecrets(chk.Message)
			checks[i] = chk
		}
		r.Checks = checks
	}
	return r
}

func round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}

// ParseTimestampUTC parses RFC3339/ISO-8601 or space-separated timestamps to UTC.
// When assumeLocal is true, timezone-naive timestamps are interpreted in time.Local.
func ParseTimestampUTC(raw string, assumeLocal bool) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	layoutsWithZone := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999 UTC",
		"2006-01-02 15:04:05 UTC",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02T15:04:05.999999999-0700",
		"2006-01-02T15:04:05-0700",
		"2006-01-02 15:04:05-0700",
	}
	for _, layout := range layoutsWithZone {
		if t, parseErr := time.Parse(layout, trimmed); parseErr == nil {
			return t.UTC(), true
		}
	}
	loc := time.UTC
	if assumeLocal {
		loc = time.Local
	}
	naiveLayouts := []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	}
	for _, layout := range naiveLayouts {
		if t, parseErr := time.ParseInLocation(layout, trimmed, loc); parseErr == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

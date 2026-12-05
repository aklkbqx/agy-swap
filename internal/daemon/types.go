package daemon

import (
	"context"

	"github.com/aklkbqx/agy-swap/v3/internal/daemon/providers"
)

const (
	DefaultPort         = 37919
	DiscoveryVersion    = 1
	DefaultPollInterval = 15 // seconds
)

// DiscoveryInfo is written atomically to ~/.gemini/agy-swap/swapd.json so
// herdr-app's LoopbackDaemonBackend discovers the running loopback daemon.
type DiscoveryInfo struct {
	Version   int    `json:"version"`
	PID       int    `json:"pid"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	StartedAt string `json:"started_at"`
	TokenFile string `json:"token_file"`
}

// APIEnvelope matches Track 1's LoopbackDaemonBackend contract.
type APIEnvelope struct {
	OK       bool     `json:"ok"`
	Data     any      `json:"data,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Error    string   `json:"error,omitempty"`
}

// Event is pushed over WS /v1/events (coalesced >=250ms for QuickJS safety).
type Event struct {
	Type string `json:"type"` // "snapshot" | "delta" | "alert" | "swap_event"
	Seq  uint64 `json:"seq"`
	Data any    `json:"data,omitempty"`
}

// FleetSession merges live herdr-core terminals with provider session telemetry.
type FleetSession struct {
	TerminalID    string            `json:"terminal_id,omitempty"`
	PID           int               `json:"pid,omitempty"`
	Provider      string            `json:"provider"`
	Account       string            `json:"account,omitempty"`
	AccountScope  string            `json:"account_scope,omitempty"`
	SessionID     string            `json:"session_id,omitempty"`
	CWD           string            `json:"cwd,omitempty"`
	Project       string            `json:"project,omitempty"`
	State         string            `json:"state"` // "working" | "idle" | "blocked" | "done" | "waiting_reset" | "draining" | "hub"
	AutoSwap      bool              `json:"auto_swap"`
	FailoverChain []string          `json:"failover_chain,omitempty"`
	SwapCount     int               `json:"swap_count,omitempty"`
	RSSMB         int64             `json:"rss_mb,omitempty"`
	CPUPct        float64           `json:"cpu_pct,omitempty"`
	Labels        map[string]string `json:"labels,omitempty"`
}

// MemoryBudget mirrors agy-swap's macOS compressor/swap/session budget.
type MemoryBudget struct {
	Supported        bool     `json:"supported"`
	AgySessions      int      `json:"agy_sessions"`
	ClaudeSessions   int      `json:"claude_sessions"`
	TotalSessions    int      `json:"total_sessions"`
	MaxLocalSessions int      `json:"max_local_sessions"`
	CompressorMB     int64    `json:"compressor_mb"`
	MaxCompressorMB  int64    `json:"max_compressor_mb"`
	SwapUsedMB       int64    `json:"swap_used_mb"`
	VMPressureLevel  int      `json:"vm_pressure_level"`
	OverBudget       bool     `json:"over_budget"`
	Reasons          []string `json:"reasons,omitempty"`
}

// HandoffSummary describes one discovered redacted handoff brief or anchor.
type HandoffSummary struct {
	ID        string `json:"id"`
	Source    string `json:"source"` // "agy-swap" | "claude-swap" | "task-brain" | "swapd"
	FileName  string `json:"file_name"`
	Path      string `json:"path"`
	RepoSlug  string `json:"repo_slug,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Goal      string `json:"goal,omitempty"`
	SizeBytes int64  `json:"size_bytes"`
	UpdatedAt string `json:"updated_at"`
}

// HandoffChainSummary summarizes one persisted multi-swap HandoffChain ledger.
type HandoffChainSummary struct {
	ChainID    string `json:"chain_id"`
	Status     string `json:"status"`
	Generation int    `json:"generation"`
	CWD        string `json:"cwd,omitempty"`
	UpdatedAt  string `json:"updated_at,omitempty"`
}

// ProviderBreaker tracks per-provider circuit breaker status.
type ProviderBreaker struct {
	Open      bool   `json:"open"`
	Reason    string `json:"reason,omitempty"`
	TrippedAt string `json:"tripped_at,omitempty"`
}

// BreakerState combines host-wide fail-closed halts and per-provider breakers.
type BreakerState struct {
	HostOpen   bool                       `json:"host_open"`
	HostReason string                     `json:"host_reason,omitempty"`
	TrippedAt  string                     `json:"tripped_at,omitempty"`
	ByProvider map[string]ProviderBreaker `json:"by_provider"`
}

// AutoSwapSummary reports global + per-pane supervision state.
type AutoSwapSummary struct {
	GlobalAgyEnabled bool   `json:"global_agy_enabled"`
	SupervisorActive bool   `json:"supervisor_active"`
	SupervisedPanes  int    `json:"supervised_panes"`
	DryRun           bool   `json:"dry_run,omitempty"`
	LastActionAt     string `json:"last_action_at,omitempty"`
	LastAction       string `json:"last_action,omitempty"`
}

// Snapshot is returned by GET /v1/snapshot and pushed over WS /v1/events.
type Snapshot struct {
	GeneratedAt  string                       `json:"generated_at"`
	Providers    []providers.ProviderSnapshot `json:"providers"`
	Fleet        []FleetSession               `json:"fleet"`
	MemoryBudget MemoryBudget                 `json:"memory_budget"`
	Handoffs     []HandoffSummary             `json:"handoffs"`
	Chains       []HandoffChainSummary        `json:"chains"`
	Breaker      BreakerState                 `json:"breaker"`
	AutoSwap     AutoSwapSummary              `json:"auto_swap"`
	Warnings     []string                     `json:"warnings,omitempty"`
}

// RefreshRequest is the JSON body for POST /v1/refresh.
type RefreshRequest struct {
	Provider string `json:"provider,omitempty"`
}

// AutoSwapRequest is the JSON body for POST /v1/auto-swap.
type AutoSwapRequest struct {
	TerminalID    string   `json:"terminal_id,omitempty"`
	Enabled       bool     `json:"enabled"`
	Scope         string   `json:"scope,omitempty"` // "pane" | "global"
	FailoverChain []string `json:"failover_chain,omitempty"`
}

// HandoffRequest is the JSON body for POST /v1/handoff.
type HandoffRequest struct {
	TerminalID     string `json:"terminal_id,omitempty"`
	CWD            string `json:"cwd"`
	SourceProvider string `json:"source_provider,omitempty"`
	TargetProvider string `json:"target_provider"`
	TargetAccount  string `json:"target_account,omitempty"`
	Placement      string `json:"placement,omitempty"` // "in-place" | "split" | "tab"
	HandoffFile    string `json:"handoff_file,omitempty"`
	Goal           string `json:"goal,omitempty"`
	DryRun         bool   `json:"dry_run,omitempty"`
	Force          bool   `json:"force,omitempty"`
}

// HandoffResult is returned by POST /v1/handoff.
type HandoffResult struct {
	Executed       bool              `json:"executed"`
	Placement      string            `json:"placement"`
	TerminalID     string            `json:"terminal_id,omitempty"`
	HandoffFile    string            `json:"handoff_file"`
	SourceProvider string            `json:"source_provider,omitempty"`
	TargetProvider string            `json:"target_provider"`
	TargetAccount  string            `json:"target_account,omitempty"`
	LaunchArgv     []string          `json:"launch_argv,omitempty"`
	LaunchEnv      map[string]string `json:"launch_env,omitempty"`
	Warnings       []string          `json:"warnings,omitempty"`
}

// BreakerResetRequest is the JSON body for POST /v1/breaker/reset.
type BreakerResetRequest struct {
	Provider string `json:"provider,omitempty"`
}

// TelemetryProvider supplies agy-swap's native local sessions, macOS memory
// budget, history, and forecast without introducing circular imports.
type TelemetryProvider interface {
	LocalSessions(ctx context.Context) ([]FleetSession, MemoryBudget)
	HistoryAndForecast(ctx context.Context, limit int) (events any, forecast any, err error)
}

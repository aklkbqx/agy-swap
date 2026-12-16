package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	MaxLimitDuration = 7 * 24 * time.Hour
	MaxTokenBytes    = 1024 * 1024
	LogScanBytes     = 8 * 1024 * 1024
	LogTotalBytes    = 64 * 1024 * 1024
	QuotaSchema      = 2
	StateSchema      = 1
	HistorySchema    = 1
	MaxHistoryBytes  = 8 * 1024 * 1024
	QuotaCache       = 60 * time.Second
	TUIAutoRefresh   = 60 * time.Second
	CloudCodeAPI     = "https://daily-cloudcode-pa.googleapis.com/v1internal:"
	GCPCloudCodeAPI  = "https://cloudcode-pa.googleapis.com/v1internal:"
	OAuthTokenURL    = "https://oauth2.googleapis.com/token"
	GithubRepo       = "aklkbqx/agy-swap"
)

const (
	DefaultOAuthClientID = "1071006060591-tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com"
	GCPOAuthClientID     = "884354919052-36trc1jjb3tguiac32ov6cod268c5blh.apps.googleusercontent.com"
	WIFOAuthClientID     = "a2a6f0e3e-3ff0-462b-869a-47277df4c806"
)

var OAuthClientSecrets = map[string]string{
	DefaultOAuthClientID: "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",
	GCPOAuthClientID:     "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",
}

var TierNames = map[string]string{
	"free-tier":          "Free",
	"g1-pro-tier":        "Google AI Pro",
	"g1-ultra-tier":      "Google AI Ultra",
	"g1-ultra-lite-tier": "Google AI Ultra Lite",
}

// Paths contains resolved filesystem locations for agy-swap storage and Google Antigravity tokens.
type Paths struct {
	Home                 string
	ConfigDir            string
	Accounts             string
	AccountsBackup       string
	AccountsLock         string
	QuotaCache           string
	QuotaCacheLock       string
	SessionLock          string
	LogCache             string
	Settings             string
	History              string
	RuntimeState         string
	JournalDir           string
	OAuthToken           string
	IDEOAuthToken        string
	OAuthCredentials     string
	GoogleAccounts       string
	JetskiToken          string
	UnifiedOAuthToken    string
	UnifiedSessionMarker string
	BootGateLock         string
	BootGateState        string
	MCPOAuthTokens       string
	MCPOAuthTokensBackup string
	MCPOAuthGuardLock    string
	MCPOAuthGuardState   string
	SessionsDir          string
	PaneCheckpointsDir   string
	RecoveryLedger       string
	RecoveryLock         string
	WatchdogState        string
	ChainsDir            string
	PoolWake             string
	LoginInProgress      string
}

// DefaultPaths resolves user home and configuration file paths across platforms.
func DefaultPaths() (Paths, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return Paths{}, errors.New("cannot determine user home directory")
	}
	config := filepath.Join(home, ".gemini", "agy-swap")
	return Paths{
		Home:                 home,
		ConfigDir:            config,
		Accounts:             filepath.Join(config, "accounts.json"),
		AccountsBackup:       filepath.Join(config, "accounts.json.bak"),
		AccountsLock:         filepath.Join(config, ".accounts.lock"),
		QuotaCache:           filepath.Join(config, "quota-cache.json"),
		QuotaCacheLock:       filepath.Join(config, ".quota-cache.lock"),
		SessionLock:          filepath.Join(config, ".session.lock"),
		LogCache:             filepath.Join(config, "log-cache-v1.json"),
		Settings:             filepath.Join(config, "config.json"),
		History:              filepath.Join(config, "history-v1.jsonl"),
		RuntimeState:         filepath.Join(config, "runtime-state.json"),
		JournalDir:           filepath.Join(config, "journals"),
		OAuthToken:           filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token"),
		IDEOAuthToken:        filepath.Join(home, ".gemini", "antigravity", "antigravity-oauth-token"),
		OAuthCredentials:     filepath.Join(home, ".gemini", "oauth_creds.json"),
		GoogleAccounts:       filepath.Join(home, ".gemini", "google_accounts.json"),
		JetskiToken:          filepath.Join(home, ".gemini", "jetski-standalone-oauth-token"),
		UnifiedOAuthToken:    filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token-unified"),
		UnifiedSessionMarker: filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token-unified-session"),
		BootGateLock:         filepath.Join(config, ".boot-gate.lock"),
		BootGateState:        filepath.Join(config, "boot-gate.json"),
		MCPOAuthTokens:       filepath.Join(home, ".gemini", "antigravity-cli", "mcp_oauth_tokens.json"),
		MCPOAuthTokensBackup: filepath.Join(config, "mcp-oauth-tokens.lkg.bak"),
		MCPOAuthGuardLock:    filepath.Join(config, ".mcp-oauth-guard.lock"),
		MCPOAuthGuardState:   filepath.Join(config, "mcp-oauth-guard-state.json"),
		SessionsDir:          filepath.Join(config, "sessions"),
		PaneCheckpointsDir:   filepath.Join(config, "pane-checkpoints"),
		RecoveryLedger:       filepath.Join(config, "recovery-ledger-v1.json"),
		RecoveryLock:         filepath.Join(config, ".recover.lock"),
		WatchdogState:        filepath.Join(config, "oom-watchdog-v1.json"),
		ChainsDir:            filepath.Join(config, "handoffs", "chains"),
		PoolWake:             filepath.Join(config, ".pool-wake"),
		LoginInProgress:      filepath.Join(config, ".login-in-progress"),
	}, nil
}

// BootGateLockPath returns the configured boot gate lock path or derives it from ConfigDir.
func (p Paths) BootGateLockPath() string {
	if s := strings.TrimSpace(p.BootGateLock); s != "" {
		return s
	}
	if dir := strings.TrimSpace(p.ConfigDir); dir != "" {
		return filepath.Join(dir, ".boot-gate.lock")
	}
	return ""
}

// BootGateStatePath returns the configured boot gate state path or derives it from ConfigDir.
func (p Paths) BootGateStatePath() string {
	if s := strings.TrimSpace(p.BootGateState); s != "" {
		return s
	}
	if dir := strings.TrimSpace(p.ConfigDir); dir != "" {
		return filepath.Join(dir, "boot-gate.json")
	}
	return ""
}

// MCPOAuthTokensPath returns the configured MCP OAuth token file path or derives it from Home.
func (p Paths) MCPOAuthTokensPath() string {
	if s := strings.TrimSpace(p.MCPOAuthTokens); s != "" {
		return s
	}
	if home := strings.TrimSpace(p.Home); home != "" {
		return filepath.Join(home, ".gemini", "antigravity-cli", "mcp_oauth_tokens.json")
	}
	return ""
}

// MCPOAuthTokensBackupPath returns the configured MCP OAuth LKG backup path or derives it from ConfigDir.
func (p Paths) MCPOAuthTokensBackupPath() string {
	if s := strings.TrimSpace(p.MCPOAuthTokensBackup); s != "" {
		return s
	}
	if dir := strings.TrimSpace(p.ConfigDir); dir != "" {
		return filepath.Join(dir, "mcp-oauth-tokens.lkg.bak")
	}
	return ""
}

// MCPOAuthGuardLockPath returns the configured MCP OAuth guard lock path or derives it from ConfigDir.
func (p Paths) MCPOAuthGuardLockPath() string {
	if s := strings.TrimSpace(p.MCPOAuthGuardLock); s != "" {
		return s
	}
	if dir := strings.TrimSpace(p.ConfigDir); dir != "" {
		return filepath.Join(dir, ".mcp-oauth-guard.lock")
	}
	return ""
}

// MCPOAuthGuardStatePath returns the configured MCP OAuth guard state path or derives it from ConfigDir.
func (p Paths) MCPOAuthGuardStatePath() string {
	if s := strings.TrimSpace(p.MCPOAuthGuardState); s != "" {
		return s
	}
	if dir := strings.TrimSpace(p.ConfigDir); dir != "" {
		return filepath.Join(dir, "mcp-oauth-guard-state.json")
	}
	return ""
}

// SessionsDirPath returns the configured per-PID sessions directory or derives it from ConfigDir.
func (p Paths) SessionsDirPath() string {
	if s := strings.TrimSpace(p.SessionsDir); s != "" {
		return s
	}
	if dir := strings.TrimSpace(p.ConfigDir); dir != "" {
		return filepath.Join(dir, "sessions")
	}
	return ""
}

// PaneCheckpointsDirPath returns the configured per-pane checkpoint directory or derives it from ConfigDir.
func (p Paths) PaneCheckpointsDirPath() string {
	if s := strings.TrimSpace(p.PaneCheckpointsDir); s != "" {
		return s
	}
	if dir := p.fallbackConfigDir(); dir != "" {
		return filepath.Join(dir, "pane-checkpoints")
	}
	return ""
}

// RecoveryLedgerPath returns the configured recovery ledger path or derives it from ConfigDir.
func (p Paths) RecoveryLedgerPath() string {
	if s := strings.TrimSpace(p.RecoveryLedger); s != "" {
		return s
	}
	if dir := p.fallbackConfigDir(); dir != "" {
		return filepath.Join(dir, "recovery-ledger-v1.json")
	}
	return ""
}

// RecoveryLockPath returns the configured crash-recovery lock path or derives it from ConfigDir.
func (p Paths) RecoveryLockPath() string {
	if s := strings.TrimSpace(p.RecoveryLock); s != "" {
		return s
	}
	if dir := p.fallbackConfigDir(); dir != "" {
		return filepath.Join(dir, ".recover.lock")
	}
	return ""
}

// WatchdogStatePath returns the configured pre-OOM watchdog state path or derives it from ConfigDir.
func (p Paths) WatchdogStatePath() string {
	if s := strings.TrimSpace(p.WatchdogState); s != "" {
		return s
	}
	if dir := p.fallbackConfigDir(); dir != "" {
		return filepath.Join(dir, "oom-watchdog-v1.json")
	}
	return ""
}

// ChainsDirPath returns the configured handoff chains directory or derives it from ConfigDir.
func (p Paths) ChainsDirPath() string {
	if s := strings.TrimSpace(p.ChainsDir); s != "" {
		return s
	}
	if dir := strings.TrimSpace(p.ConfigDir); dir != "" {
		return filepath.Join(dir, "handoffs", "chains")
	}
	return ""
}

// JournalDirPath returns the configured supervisor journal directory or derives it from ConfigDir.
func (p Paths) JournalDirPath() string {
	if s := strings.TrimSpace(p.JournalDir); s != "" {
		return s
	}
	if dir := p.fallbackConfigDir(); dir != "" {
		return filepath.Join(dir, "journals")
	}
	return ""
}

func (p Paths) fallbackConfigDir() string {
	if dir := strings.TrimSpace(p.ConfigDir); dir != "" {
		return dir
	}
	if acc := strings.TrimSpace(p.Accounts); acc != "" {
		return filepath.Dir(acc)
	}
	return ""
}

// PoolWakePath returns the configured pool wake stamp file path or derives it from ConfigDir.
func (p Paths) PoolWakePath() string {
	if s := strings.TrimSpace(p.PoolWake); s != "" {
		return s
	}
	if dir := p.fallbackConfigDir(); dir != "" {
		return filepath.Join(dir, ".pool-wake")
	}
	return ""
}

// LoginInProgressPath returns the configured interactive login sentinel path or derives it from ConfigDir.
func (p Paths) LoginInProgressPath() string {
	if s := strings.TrimSpace(p.LoginInProgress); s != "" {
		return s
	}
	if dir := p.fallbackConfigDir(); dir != "" {
		return filepath.Join(dir, ".login-in-progress")
	}
	return ""
}

// PrivateDirMode returns restrictive directory permissions (0700 on POSIX, 0777 on Windows).
func PrivateDirMode() os.FileMode {
	if runtime.GOOS == "windows" {
		return 0o777
	}
	return 0o700
}

// IDEUserDataDirs returns the OS-appropriate Antigravity IDE user data
// directories (matching Antigravity IDE's product.json nameShort).
func IDEUserDataDirs(home string) []string {
	if home == "" {
		return nil
	}
	switch runtime.GOOS {
	case "darwin":
		return []string{filepath.Join(home, "Library", "Application Support", "Antigravity IDE")}
	case "windows":
		dirs := make([]string, 0, 2)
		if appData := os.Getenv("APPDATA"); appData != "" {
			dirs = append(dirs, filepath.Join(appData, "Antigravity IDE"))
		}
		fallback := filepath.Join(home, "AppData", "Roaming", "Antigravity IDE")
		if len(dirs) == 0 || filepath.Clean(dirs[0]) != filepath.Clean(fallback) {
			dirs = append(dirs, fallback)
		}
		return dirs
	default:
		dirs := make([]string, 0, 2)
		if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
			dirs = append(dirs, filepath.Join(xdg, "Antigravity IDE"))
		}
		fallback := filepath.Join(home, ".config", "Antigravity IDE")
		if len(dirs) == 0 || filepath.Clean(dirs[0]) != filepath.Clean(fallback) {
			dirs = append(dirs, fallback)
		}
		return dirs
	}
}

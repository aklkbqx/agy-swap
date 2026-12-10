package config

import (
	"path/filepath"
	"testing"
)

func TestDefaultPathsV3Fields(t *testing.T) {
	paths, err := DefaultPaths()
	if err != nil {
		t.Fatalf("DefaultPaths failed: %v", err)
	}
	want := map[string][2]string{
		"BootGateLock":         {paths.BootGateLock, filepath.Join(paths.ConfigDir, ".boot-gate.lock")},
		"BootGateState":        {paths.BootGateState, filepath.Join(paths.ConfigDir, "boot-gate.json")},
		"MCPOAuthTokens":       {paths.MCPOAuthTokens, filepath.Join(paths.Home, ".gemini", "antigravity-cli", "mcp_oauth_tokens.json")},
		"MCPOAuthTokensBackup": {paths.MCPOAuthTokensBackup, filepath.Join(paths.ConfigDir, "mcp-oauth-tokens.lkg.bak")},
		"MCPOAuthGuardLock":    {paths.MCPOAuthGuardLock, filepath.Join(paths.ConfigDir, ".mcp-oauth-guard.lock")},
		"MCPOAuthGuardState":   {paths.MCPOAuthGuardState, filepath.Join(paths.ConfigDir, "mcp-oauth-guard-state.json")},
		"SessionsDir":          {paths.SessionsDir, filepath.Join(paths.ConfigDir, "sessions")},
		"ChainsDir":            {paths.ChainsDir, filepath.Join(paths.ConfigDir, "handoffs", "chains")},
		"PoolWake":             {paths.PoolWake, filepath.Join(paths.ConfigDir, ".pool-wake")},
		"LoginInProgress":      {paths.LoginInProgress, filepath.Join(paths.ConfigDir, ".login-in-progress")},
	}
	for name, pair := range want {
		if pair[0] != pair[1] {
			t.Errorf("%s = %q, want %q", name, pair[0], pair[1])
		}
	}
}

func TestPathsFallbackResolvers(t *testing.T) {
	home := t.TempDir()
	cfg := filepath.Join(home, ".gemini", "agy-swap")
	partial := Paths{Home: home, ConfigDir: cfg}

	if got, want := partial.BootGateLockPath(), filepath.Join(cfg, ".boot-gate.lock"); got != want {
		t.Errorf("BootGateLockPath() = %q, want %q", got, want)
	}
	if got, want := partial.BootGateStatePath(), filepath.Join(cfg, "boot-gate.json"); got != want {
		t.Errorf("BootGateStatePath() = %q, want %q", got, want)
	}
	if got, want := partial.MCPOAuthTokensPath(), filepath.Join(home, ".gemini", "antigravity-cli", "mcp_oauth_tokens.json"); got != want {
		t.Errorf("MCPOAuthTokensPath() = %q, want %q", got, want)
	}
	if got, want := partial.MCPOAuthTokensBackupPath(), filepath.Join(cfg, "mcp-oauth-tokens.lkg.bak"); got != want {
		t.Errorf("MCPOAuthTokensBackupPath() = %q, want %q", got, want)
	}
	if got, want := partial.MCPOAuthGuardLockPath(), filepath.Join(cfg, ".mcp-oauth-guard.lock"); got != want {
		t.Errorf("MCPOAuthGuardLockPath() = %q, want %q", got, want)
	}
	if got, want := partial.MCPOAuthGuardStatePath(), filepath.Join(cfg, "mcp-oauth-guard-state.json"); got != want {
		t.Errorf("MCPOAuthGuardStatePath() = %q, want %q", got, want)
	}
	if got, want := partial.SessionsDirPath(), filepath.Join(cfg, "sessions"); got != want {
		t.Errorf("SessionsDirPath() = %q, want %q", got, want)
	}
	if got, want := partial.ChainsDirPath(), filepath.Join(cfg, "handoffs", "chains"); got != want {
		t.Errorf("ChainsDirPath() = %q, want %q", got, want)
	}
	if got, want := partial.PoolWakePath(), filepath.Join(cfg, ".pool-wake"); got != want {
		t.Errorf("PoolWakePath() = %q, want %q", got, want)
	}
	if got, want := partial.LoginInProgressPath(), filepath.Join(cfg, ".login-in-progress"); got != want {
		t.Errorf("LoginInProgressPath() = %q, want %q", got, want)
	}

	empty := Paths{}
	if empty.BootGateLockPath() != "" || empty.MCPOAuthTokensPath() != "" || empty.MCPOAuthGuardStatePath() != "" || empty.SessionsDirPath() != "" || empty.ChainsDirPath() != "" || empty.PoolWakePath() != "" || empty.LoginInProgressPath() != "" {
		t.Fatalf("empty Paths resolvers should return empty strings, got %+v", empty)
	}
}

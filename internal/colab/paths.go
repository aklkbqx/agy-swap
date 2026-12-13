package colab

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func defaultClock() time.Time {
	return time.Now().UTC()
}

// DefaultConfig returns cross-platform default paths, timeouts, and clock settings.
func DefaultConfig() Config {
	homeDir, homeErr := os.UserHomeDir()
	if homeErr != nil {
		homeDir = ""
	}

	defaultColabDir := envOrDefault("AGY_SWAP_COLAB_DIR", joinHome(homeDir, ".config", "colab-cli"))
	historyDefault := ""
	if defaultColabDir != "" {
		historyDefault = filepath.Join(defaultColabDir, "history")
	}

	return Config{
		DefaultColabDir: defaultColabDir,
		AccountsDir:     envOrDefault("AGY_SWAP_COLAB_ACCOUNTS_DIR", joinHome(homeDir, ".config", "colab-cli-accounts")),
		HistoryDir:      envOrDefault("AGY_SWAP_COLAB_HISTORY_DIR", historyDefault),
		LedgerPath:      envOrDefault("AGY_SWAP_COLAB_LEDGER_PATH", joinHome(homeDir, ".local", "state", "colab_gpu_ledger.json")),
		MetaCachePath:   envOrDefault("AGY_SWAP_COLAB_CACHE_PATH", joinHome(homeDir, ".cache", "agy-swap-colab", "meta_cache.json")),
		ColabBin:        envOrDefault("AGY_SWAP_COLAB_BIN", "colab"),
		ColabSlotBin:    envOrDefault("AGY_SWAP_COLAB_SLOT_BIN", "colab-slot"),
		FallbackProxy:   strings.TrimSpace(os.Getenv("AGY_SWAP_COLAB_FALLBACK_PROXY")),
		LiveTimeout:     DefaultLiveTimeout,
		StaleAfter:      DefaultStaleAfter,
		Clock:           defaultClock,
	}
}

// ResolveConfig fills any zero-valued fields in cfg from DefaultConfig().
func ResolveConfig(cfg Config) Config {
	def := DefaultConfig()
	if strings.TrimSpace(cfg.DefaultColabDir) == "" {
		cfg.DefaultColabDir = def.DefaultColabDir
	}
	if strings.TrimSpace(cfg.AccountsDir) == "" {
		cfg.AccountsDir = def.AccountsDir
	}
	if strings.TrimSpace(cfg.HistoryDir) == "" {
		if envHist := strings.TrimSpace(os.Getenv("AGY_SWAP_COLAB_HISTORY_DIR")); envHist != "" {
			cfg.HistoryDir = envHist
		} else if cfg.DefaultColabDir != "" {
			cfg.HistoryDir = filepath.Join(cfg.DefaultColabDir, "history")
		} else {
			cfg.HistoryDir = def.HistoryDir
		}
	}
	if strings.TrimSpace(cfg.LedgerPath) == "" {
		cfg.LedgerPath = def.LedgerPath
	}
	if strings.TrimSpace(cfg.MetaCachePath) == "" {
		cfg.MetaCachePath = def.MetaCachePath
	}
	if strings.TrimSpace(cfg.ColabBin) == "" {
		cfg.ColabBin = def.ColabBin
	}
	if strings.TrimSpace(cfg.ColabSlotBin) == "" {
		cfg.ColabSlotBin = def.ColabSlotBin
	}
	if strings.TrimSpace(cfg.FallbackProxy) == "" {
		cfg.FallbackProxy = def.FallbackProxy
	}
	if cfg.LiveTimeout <= 0 {
		cfg.LiveTimeout = def.LiveTimeout
	}
	if cfg.StaleAfter <= 0 {
		cfg.StaleAfter = def.StaleAfter
	}
	if cfg.Clock == nil {
		cfg.Clock = def.Clock
	}
	return cfg
}

// WatchPaths returns existing filesystem paths relevant to Colab slot and GPU monitoring.
func WatchPaths(cfg Config) []string {
	resolved := ResolveConfig(cfg)
	seen := make(map[string]bool)
	var out []string

	addIfExists := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			return
		}
		if _, statErr := os.Stat(p); statErr == nil {
			seen[p] = true
			out = append(out, p)
		}
	}

	addIfExists(resolved.DefaultColabDir)
	addIfExists(resolved.AccountsDir)

	if resolved.AccountsDir != "" {
		if entries, readErr := os.ReadDir(resolved.AccountsDir); readErr == nil {
			var subdirs []string
			for _, entry := range entries {
				if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
					continue
				}
				subdirs = append(subdirs, filepath.Join(resolved.AccountsDir, entry.Name()))
			}
			sort.Strings(subdirs)
			for _, dir := range subdirs {
				addIfExists(dir)
			}
		}
	}

	addIfExists(resolved.HistoryDir)
	addIfExists(resolved.LedgerPath)
	return out
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func joinHome(home string, elems ...string) string {
	if strings.TrimSpace(home) == "" {
		return ""
	}
	parts := make([]string, 0, len(elems)+1)
	parts = append(parts, home)
	parts = append(parts, elems...)
	return filepath.Join(parts...)
}

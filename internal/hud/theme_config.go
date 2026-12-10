package hud

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ResolveConfigDir locates the persistent configuration directory for user overrides.
func ResolveConfigDir(getenv func(string) string) string {
	if getenv != nil {
		if dir := strings.TrimSpace(getenv("AGY_STATUSLINE_CONFIG_DIR")); dir != "" {
			return dir
		}
		if xdg := strings.TrimSpace(getenv("XDG_CONFIG_HOME")); xdg != "" {
			return filepath.Join(xdg, "agy-statusline")
		}
		if home := strings.TrimSpace(getenv("HOME")); home != "" {
			return filepath.Join(home, ".config", "agy-statusline")
		}
		if appData := strings.TrimSpace(getenv("APPDATA")); appData != "" {
			return filepath.Join(appData, "agy-statusline")
		}
		if profile := strings.TrimSpace(getenv("USERPROFILE")); profile != "" {
			return filepath.Join(profile, ".config", "agy-statusline")
		}
		// Keep tests that only override AGY_SETTINGS_PATH or AGY_STATUSLINE_STATE_DIR hermetic from host config files.
		if strings.TrimSpace(getenv("AGY_SETTINGS_PATH")) != "" || strings.TrimSpace(getenv("AGY_STATUSLINE_STATE_DIR")) != "" {
			return ""
		}
	}
	if cfgBase, err := os.UserConfigDir(); err == nil && strings.TrimSpace(cfgBase) != "" {
		return filepath.Join(cfgBase, "agy-statusline")
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".config", "agy-statusline")
	}
	return ""
}

// ResolveThemeConfigPath returns the path where the CLI-selected theme name is saved.
func ResolveThemeConfigPath(getenv func(string) string) string {
	dir := ResolveConfigDir(getenv)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "theme")
}

// SaveThemePreference persists a validated theme selection to the user config dir.
func SaveThemePreference(raw string, getenv func(string) string) (path string, canonical string, err error) {
	canonical, ok := IsValidThemeName(raw)
	if !ok {
		return "", "", errors.New("unknown theme " + strconv.Quote(raw))
	}
	if existing, hasCfg := readUserConfigFile(getenv); hasCfg {
		existing.Theme = canonical
		savedPath, err := SaveUserConfig(existing, getenv)
		if err != nil {
			return "", "", err
		}
		return savedPath, canonical, nil
	}
	cfgPath := ResolveThemeConfigPath(getenv)
	if cfgPath == "" {
		return "", "", errors.New("cannot resolve config directory for theme preference")
	}
	if err := writeBytesAtomic(filepath.Dir(cfgPath), cfgPath, []byte(canonical+"\n"), false); err != nil {
		return "", "", err
	}
	return cfgPath, canonical, nil
}

// ClearThemePreference removes the saved theme override, reverting to settings.json auto-match.
func ClearThemePreference(getenv func(string) string) (path string, removed bool, err error) {
	if existing, hasCfg := readUserConfigFile(getenv); hasCfg {
		cfgPath := ResolveConfigPath(getenv)
		hadTheme := existing.Theme != ""
		if hadTheme {
			existing.Theme = ""
			if _, err := SaveUserConfig(existing, getenv); err != nil {
				return cfgPath, false, err
			}
			return cfgPath, true, nil
		}
	}
	cfgPath := ResolveThemeConfigPath(getenv)
	if cfgPath == "" {
		return "", false, nil
	}
	if err := os.Remove(cfgPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfgPath, false, nil
		}
		return cfgPath, false, err
	}
	return cfgPath, true, nil
}

func readSavedThemePreference(getenv func(string) string) string {
	cfgPath := ResolveThemeConfigPath(getenv)
	if cfgPath == "" {
		return ""
	}
	raw, err := readSmallFile(cfgPath, 64)
	if err != nil {
		return ""
	}
	if canonical, ok := IsValidThemeName(raw); ok {
		return canonical
	}
	return ""
}

// ResolveTheme selects a theme and reports its precedence source ("flag", "env", "config", "settings.json", or "default").
func ResolveTheme(explicit string, getenv func(string) string) (name string, source string) {
	if strings.TrimSpace(explicit) != "" {
		return NormalizeThemeName(explicit), "flag"
	}
	if getenv != nil {
		if envTheme := strings.TrimSpace(getenv("AGY_STATUSLINE_THEME")); envTheme != "" {
			return NormalizeThemeName(envTheme), "env"
		}
	}
	if cfg, hasCfg := readUserConfigFile(getenv); hasCfg && cfg.Theme != "" {
		return cfg.Theme, "config"
	}
	if saved := readSavedThemePreference(getenv); saved != "" {
		return saved, "config"
	}
	if scheme := readSettingsColorScheme(getenv); scheme != "" {
		return NormalizeThemeName(scheme), "settings.json"
	}
	return "tokyo-night", "default"
}

// ResolveAutoTheme resolves the theme name and source ("env", "settings.json", or "default")
// without consulting saved config.json or legacy theme overrides.
func ResolveAutoTheme(getenv func(string) string) (name string, source string) {
	if getenv != nil {
		if envTheme := strings.TrimSpace(getenv("AGY_STATUSLINE_THEME")); envTheme != "" {
			return NormalizeThemeName(envTheme), "env"
		}
	}
	if scheme := readSettingsColorScheme(getenv); scheme != "" {
		return NormalizeThemeName(scheme), "settings.json"
	}
	return "tokyo-night", "default"
}

// ResolveAutoThemeName returns the theme name that "auto" mode resolves to.
func ResolveAutoThemeName(getenv func(string) string) string {
	name, _ := ResolveAutoTheme(getenv)
	return name
}

// ResolveThemeName selects a theme via explicit override, env var, saved preference, or agy colorScheme.
func ResolveThemeName(explicit string, getenv func(string) string) string {
	name, _ := ResolveTheme(explicit, getenv)
	return name
}

func resolveThemeWithConfig(explicit string, cfg UserConfig, checkLegacy bool, getenv func(string) string) string {
	if strings.TrimSpace(explicit) != "" {
		return NormalizeThemeName(explicit)
	}
	if getenv != nil {
		if envTheme := strings.TrimSpace(getenv("AGY_STATUSLINE_THEME")); envTheme != "" {
			return NormalizeThemeName(envTheme)
		}
	}
	if cfg.Theme != "" {
		return NormalizeThemeName(cfg.Theme)
	}
	if checkLegacy {
		if saved := readSavedThemePreference(getenv); saved != "" {
			return saved
		}
	}
	if scheme := readSettingsColorScheme(getenv); scheme != "" {
		return NormalizeThemeName(scheme)
	}
	return "tokyo-night"
}

func readSettingsColorScheme(getenv func(string) string) string {
	var path string
	if getenv != nil {
		path = strings.TrimSpace(getenv("AGY_SETTINGS_PATH"))
	}
	if path == "" {
		home := ""
		if getenv != nil {
			home = strings.TrimSpace(getenv("HOME"))
		}
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if home == "" {
			return ""
		}
		path = filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if val, ok := extractJSONStringField(raw, "colorScheme"); ok {
		return val
	}
	var doc struct {
		ColorScheme string `json:"colorScheme"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ""
	}
	return doc.ColorScheme
}

// extractJSONStringField performs a zero-allocation top-level JSON string lookup,
// falling back (returning ok=false) on escapes or unexpected structure.
func extractJSONStringField(raw []byte, key string) (string, bool) {
	n := len(raw)
	i := skipJSONSpace(raw, 0)
	if i >= n || raw[i] != '{' {
		return "", false
	}
	depth := 0
	for i < n {
		switch raw[i] {
		case '"':
			end, escaped, ok := scanJSONStringEnd(raw, i)
			if !ok {
				return "", false
			}
			keyBytes := raw[i+1 : end]
			i = end + 1
			if depth != 1 || escaped {
				continue
			}
			j := skipJSONSpace(raw, i)
			if j >= n || raw[j] != ':' {
				continue
			}
			j = skipJSONSpace(raw, j+1)
			isTarget := string(keyBytes) == key
			if j < n && raw[j] == '"' {
				vEnd, vEsc, ok := scanJSONStringEnd(raw, j)
				if !ok {
					return "", false
				}
				if isTarget {
					if vEsc {
						return "", false
					}
					return string(raw[j+1 : vEnd]), true
				}
				i = vEnd + 1
			} else if isTarget {
				return "", true
			}
		case '{', '[':
			depth++
			i++
		case '}', ']':
			depth--
			i++
			if depth <= 0 {
				return "", true
			}
		default:
			i++
		}
	}
	return "", false
}

func scanJSONStringEnd(raw []byte, quoteIdx int) (endIdx int, escaped bool, ok bool) {
	i := quoteIdx + 1
	n := len(raw)
	for i < n {
		if raw[i] == '\\' {
			escaped = true
			i += 2
			continue
		}
		if raw[i] == '"' {
			return i, escaped, true
		}
		i++
	}
	return 0, escaped, false
}

func skipJSONSpace(raw []byte, i int) int {
	for i < len(raw) {
		switch raw[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

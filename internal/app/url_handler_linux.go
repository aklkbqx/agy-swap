//go:build linux

package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const linuxDesktopFileName = "agy-swap-handler.desktop"

func linuxDesktopPath() (string, error) {
	if custom := strings.TrimSpace(os.Getenv("AGY_SWAP_HANDLER_APP_DIR")); custom != "" {
		return filepath.Join(custom, linuxDesktopFileName), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".local", "share", "applications", linuxDesktopFileName), nil
}

func quoteDesktopExecArg(s string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`").Replace(s)
	return `"` + escaped + `"`
}

func installClickHandlerOS(binPath string) (ClickHandlerInfo, error) {
	if strings.TrimSpace(binPath) == "" || strings.ContainsAny(binPath, "\r\n\x00") {
		return ClickHandlerInfo{}, fmt.Errorf("invalid click handler binary path")
	}
	desktopPath, err := linuxDesktopPath()
	if err != nil {
		return ClickHandlerInfo{}, err
	}
	if err := os.MkdirAll(filepath.Dir(desktopPath), 0o755); err != nil {
		return ClickHandlerInfo{}, err
	}
	content := strings.Join([]string{
		"[Desktop Entry]",
		"Type=Application",
		"Name=agy-swap Click Handler",
		fmt.Sprintf("Exec=%s _open-url -- %%u", quoteDesktopExecArg(binPath)),
		"NoDisplay=true",
		"Terminal=false",
		"MimeType=x-scheme-handler/agy-swap;",
		"",
	}, "\n")
	if err := os.WriteFile(desktopPath, []byte(content), 0o644); err != nil {
		return ClickHandlerInfo{}, err
	}
	if os.Getenv("AGY_SWAP_SKIP_LSREGISTER") != "1" {
		if xdg, lookErr := exec.LookPath("xdg-mime"); lookErr == nil && xdg != "" {
			_ = exec.Command(xdg, "default", linuxDesktopFileName, "x-scheme-handler/agy-swap").Run() // best-effort XDG registration
		}
	}
	return ClickHandlerInfo{
		Supported: true,
		Installed: true,
		Method:    "xdg-desktop",
		Path:      desktopPath,
		Detail:    "x-scheme-handler/agy-swap",
	}, nil
}

func uninstallClickHandlerOS() error {
	desktopPath, err := linuxDesktopPath()
	if err != nil {
		return err
	}
	err = os.Remove(desktopPath)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func inspectClickHandlerOS() ClickHandlerInfo {
	desktopPath, err := linuxDesktopPath()
	if err != nil {
		return ClickHandlerInfo{Supported: true, Method: "xdg-desktop", Detail: err.Error()}
	}
	info := ClickHandlerInfo{
		Supported: true,
		Method:    "xdg-desktop",
		Path:      desktopPath,
		Detail:    "x-scheme-handler/agy-swap",
	}
	raw, readErr := os.ReadFile(desktopPath)
	if readErr == nil && strings.Contains(string(raw), "x-scheme-handler/agy-swap") && strings.Contains(string(raw), "_open-url") {
		info.Installed = true
	}
	return info
}

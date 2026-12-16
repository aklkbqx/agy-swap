//go:build windows

package app

import (
	"fmt"
	"os/exec"
	"strings"
)

const (
	winSchemeKey = `HKCU\Software\Classes\agy-swap`
	winCmdKey    = `HKCU\Software\Classes\agy-swap\shell\open\command`
)

func installClickHandlerOS(binPath string) (ClickHandlerInfo, error) {
	if strings.TrimSpace(binPath) == "" || strings.ContainsAny(binPath, "\r\n\x00\"&|<>^%!") {
		return ClickHandlerInfo{}, fmt.Errorf("invalid click handler binary path")
	}
	if _, err := exec.Command("reg", "add", winSchemeKey, "/ve", "/d", "URL:agy-swap Protocol", "/f").CombinedOutput(); err != nil {
		return ClickHandlerInfo{}, fmt.Errorf("register protocol key: %w", err)
	}
	if _, err := exec.Command("reg", "add", winSchemeKey, "/v", "URL Protocol", "/t", "REG_SZ", "/d", "", "/f").CombinedOutput(); err != nil {
		return ClickHandlerInfo{}, fmt.Errorf("register URL Protocol marker: %w", err)
	}
	cmdVal := fmt.Sprintf(`"%s" _open-url -- "%%1"`, binPath)
	if _, err := exec.Command("reg", "add", winCmdKey, "/ve", "/d", cmdVal, "/f").CombinedOutput(); err != nil {
		return ClickHandlerInfo{}, fmt.Errorf("register command key: %w", err)
	}
	return ClickHandlerInfo{
		Supported: true,
		Installed: true,
		Method:    "hkcu-registry",
		Path:      winSchemeKey,
	}, nil
}

func uninstallClickHandlerOS() error {
	if _, qErr := exec.Command("reg", "query", winSchemeKey).CombinedOutput(); qErr != nil {
		return nil
	}
	if _, err := exec.Command("reg", "delete", winSchemeKey, "/f").CombinedOutput(); err != nil {
		if _, checkErr := exec.Command("reg", "query", winSchemeKey).CombinedOutput(); checkErr != nil {
			return nil
		}
		return fmt.Errorf("delete protocol key: %w", err)
	}
	return nil
}

func inspectClickHandlerOS() ClickHandlerInfo {
	info := ClickHandlerInfo{
		Supported: true,
		Method:    "hkcu-registry",
		Path:      winSchemeKey,
	}
	out, err := exec.Command("reg", "query", winCmdKey, "/ve").CombinedOutput()
	if err == nil && strings.Contains(string(out), "_open-url") {
		info.Installed = true
	}
	return info
}

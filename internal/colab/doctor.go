package colab

import (
	"fmt"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// RunDoctor evaluates local Colab configuration, permissions, auth readiness, proxy syntax, and snapshot alerts.
func RunDoctor(snap Snapshot, cfg Config) DoctorReport {
	resolved := ResolveConfig(cfg)
	report := DoctorReport{
		Healthy:  true,
		Checks:   []DoctorCheck{},
		Snapshot: snap,
	}

	defaultExists := dirExists(resolved.DefaultColabDir)
	accountsExists := dirExists(resolved.AccountsDir)
	if defaultExists || accountsExists {
		report.Checks = append(report.Checks, DoctorCheck{
			Name:    "config_dirs",
			Status:  "ok",
			Message: fmt.Sprintf("colab directories present (default=%t, accounts=%t)", defaultExists, accountsExists),
		})
	} else {
		report.Checks = append(report.Checks, DoctorCheck{
			Name:    "config_dirs",
			Status:  "warn",
			Message: "neither default colab-cli nor colab-cli-accounts directory exists",
		})
	}

	if resolved.FallbackProxy != "" {
		if proxyErr := validateProxyURL(resolved.FallbackProxy); proxyErr != nil {
			report.Checks = append(report.Checks, DoctorCheck{
				Name:    "fallback_proxy",
				Status:  "error",
				Message: scrubInlineSecrets(fmt.Sprintf("invalid fallback proxy %q: %v", resolved.FallbackProxy, proxyErr)),
			})
		} else {
			report.Checks = append(report.Checks, DoctorCheck{
				Name:    "fallback_proxy",
				Status:  "ok",
				Message: "fallback proxy URL syntax valid",
			})
		}
	}

	permWarnCount := 0
	for _, slot := range snap.Slots {
		switch slot.AuthStatus {
		case "ready":
			report.Checks = append(report.Checks, DoctorCheck{
				Name:    "auth:" + slot.Slot,
				Status:  "ok",
				Message: fmt.Sprintf("slot %s ready (%s)", slot.Slot, slot.AuthType),
			})
		case "pending_auth":
			report.Checks = append(report.Checks, DoctorCheck{
				Name:    "auth:" + slot.Slot,
				Status:  "warn",
				Message: fmt.Sprintf("slot %s has pending OAuth flow", slot.Slot),
			})
		default:
			report.Checks = append(report.Checks, DoctorCheck{
				Name:    "auth:" + slot.Slot,
				Status:  "warn",
				Message: fmt.Sprintf("slot %s is unconfigured", slot.Slot),
			})
		}

		for _, pw := range slot.PermissionWarnings {
			permWarnCount++
			report.Checks = append(report.Checks, DoctorCheck{
				Name:    "permission:" + slot.Slot,
				Status:  "warn",
				Message: fmt.Sprintf("slot %s: %s", slot.Slot, pw),
			})
		}
	}
	if runtime.GOOS != "windows" && permWarnCount == 0 && len(snap.Slots) > 0 {
		report.Checks = append(report.Checks, DoctorCheck{
			Name:    "permissions",
			Status:  "ok",
			Message: "all discovered slot directories and credential files match 0700/0600",
		})
	}

	for _, alert := range snap.Alerts {
		// Permission alerts are already emitted above from slot.PermissionWarnings; skip to avoid double-counting.
		if alert.Code == "permission" {
			continue
		}
		status := "ok"
		switch alert.Level {
		case "error":
			status = "error"
		case "warn":
			status = "warn"
		}
		name := alert.Code
		if alert.Slot != "" {
			name = alert.Code + ":" + alert.Slot
		}
		report.Checks = append(report.Checks, DoctorCheck{
			Name:    name,
			Status:  status,
			Message: alert.Message,
		})
	}

	for _, chk := range report.Checks {
		switch chk.Status {
		case "error":
			report.Errors++
		case "warn":
			report.Warnings++
		}
	}
	report.Healthy = report.Errors == 0
	return report
}

func dirExists(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, statErr := os.Stat(path)
	return statErr == nil && info.IsDir()
}

func validateProxyURL(raw string) error {
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("proxy URL cannot contain control characters")
		}
	}
	u, parseErr := url.Parse(strings.TrimSpace(raw))
	if parseErr != nil {
		return parseErr
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("proxy URL cannot include embedded credentials")
	}
	if strings.TrimSpace(u.Host) == "" || strings.TrimSpace(u.Hostname()) == "" || strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("missing host")
	}
	if portStr := u.Port(); portStr != "" {
		port, portErr := strconv.Atoi(portStr)
		if portErr != nil || port <= 0 || port > 65535 {
			return fmt.Errorf("invalid port %q", portStr)
		}
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("proxy URL cannot include a path, query, or fragment")
	}
	return nil
}

//go:build !darwin

package app

import (
	"os"
	"strings"
)

func currentBootSessionID() string {
	if raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		if trimmed := strings.TrimSpace(string(raw)); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

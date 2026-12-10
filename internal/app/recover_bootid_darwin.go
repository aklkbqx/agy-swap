//go:build darwin

package app

import (
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func currentBootSessionID() string {
	if id, err := unix.Sysctl("kern.bootsessionuuid"); err == nil {
		if trimmed := strings.TrimSpace(strings.TrimRight(id, "\x00")); trimmed != "" {
			return trimmed
		}
	}
	if tv, err := unix.SysctlTimeval("kern.boottime"); err == nil && tv.Sec > 0 {
		return fmt.Sprintf("boottime-%d.%d", tv.Sec, tv.Usec)
	}
	return fmt.Sprintf("pid-%d", os.Getpid())
}

//go:build !windows

package hudipc

import (
	"fmt"
	"os"
	"syscall"
)

// ensurePrivateHUDStateDir verifies a shared-tmp fallback directory is a real
// directory (never a symlink) owned by the current user with 0700 permissions.
func ensurePrivateHUDStateDir(dir string) string {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			return ""
		}
		info, err = os.Lstat(dir)
	}
	if err == nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir() {
		if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) == os.Getuid() {
			if info.Mode().Perm() != 0o700 {
				if chErr := os.Chmod(dir, 0o700); chErr != nil {
					return ""
				}
			}
			return dir
		}
	}
	unique, mkErr := os.MkdirTemp(os.TempDir(), fmt.Sprintf("agy-statusline-%d-*", os.Getuid()))
	if mkErr != nil {
		return ""
	}
	return unique
}

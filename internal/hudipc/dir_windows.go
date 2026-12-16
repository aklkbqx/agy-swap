//go:build windows

package hudipc

import "os"

func ensurePrivateHUDStateDir(dir string) string {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			return ""
		}
		info, err = os.Lstat(dir)
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		unique, mkErr := os.MkdirTemp(os.TempDir(), "agy-statusline-*")
		if mkErr != nil {
			return ""
		}
		return unique
	}
	return dir
}

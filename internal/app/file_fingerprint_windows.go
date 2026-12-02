//go:build windows

package app

import "os"

func fileInode(_ os.FileInfo) uint64 {
	return 0
}

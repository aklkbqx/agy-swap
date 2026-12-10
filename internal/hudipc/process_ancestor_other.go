//go:build !darwin && !linux && !windows

package hudipc

import "os"

func isLiveSupervisorAncestorOS(supPID, selfPID int) bool {
	return supPID > 1 && (supPID == selfPID || supPID == os.Getppid())
}

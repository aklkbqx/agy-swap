package hudipc

import "os"

const maxSupervisorAncestorHops = 32

// IsLiveSupervisorAncestor reports whether supPID refers to a live process in
// the current process's ancestor chain, rejecting stale leaked PIDs from dead
// supervisors or detached daemon trees.
func IsLiveSupervisorAncestor(supPID int) bool {
	if supPID <= 1 {
		return false
	}
	return isLiveSupervisorAncestorOS(supPID, os.Getpid())
}

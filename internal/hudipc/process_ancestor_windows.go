//go:build windows

package hudipc

import (
	"syscall"
	"unsafe"
)

func isLiveSupervisorAncestorOS(supPID, selfPID int) bool {
	snap, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return supPID == selfPID
	}
	defer func() { _ = syscall.CloseHandle(snap) }()

	ppids := make(map[int]int, 128)
	var pe syscall.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	for iterErr := syscall.Process32First(snap, &pe); iterErr == nil; iterErr = syscall.Process32Next(snap, &pe) {
		ppids[int(pe.ProcessID)] = int(pe.ParentProcessID)
	}
	if _, alive := ppids[supPID]; !alive {
		return false
	}
	cur := selfPID
	for hop := 0; hop < maxSupervisorAncestorHops && cur > 1; hop++ {
		if cur == supPID {
			return true
		}
		ppid, ok := ppids[cur]
		if !ok || ppid <= 1 || ppid == cur {
			break
		}
		cur = ppid
	}
	return false
}

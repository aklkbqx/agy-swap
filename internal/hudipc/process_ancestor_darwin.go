//go:build darwin

package hudipc

import (
	"encoding/binary"
	"errors"
	"syscall"
	"unsafe"
)

const (
	darwinProcInfoCallPIDInfo   = 2
	darwinProcPIDTBSDInfo       = 3
	darwinProcBSDInfoSize       = 136
	darwinProcBSDInfoPPIDOffset = 16
)

func isProcessAliveDarwin(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func parentPIDDarwin(pid int) int {
	if pid <= 1 {
		return 0
	}
	var buf [darwinProcBSDInfoSize]byte
	r1, _, errno := syscall.Syscall6(
		syscall.SYS_PROC_INFO,
		uintptr(darwinProcInfoCallPIDInfo),
		uintptr(pid),
		uintptr(darwinProcPIDTBSDInfo),
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
	)
	if errno != 0 || int(r1) < darwinProcBSDInfoPPIDOffset+4 {
		return 0
	}
	return int(binary.LittleEndian.Uint32(buf[darwinProcBSDInfoPPIDOffset : darwinProcBSDInfoPPIDOffset+4]))
}

func isLiveSupervisorAncestorOS(supPID, selfPID int) bool {
	if !isProcessAliveDarwin(supPID) {
		return false
	}
	cur := selfPID
	for hop := 0; hop < maxSupervisorAncestorHops && cur > 1; hop++ {
		if cur == supPID {
			return true
		}
		ppid := parentPIDDarwin(cur)
		if ppid <= 1 || ppid == cur {
			break
		}
		cur = ppid
	}
	return false
}

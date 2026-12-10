//go:build linux

package hudipc

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func isProcessAliveLinux(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func parentPIDLinux(pid int) int {
	if pid <= 1 {
		return 0
	}
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0
	}
	text := string(raw)
	rparen := strings.LastIndexByte(text, ')')
	if rparen < 0 || rparen+1 >= len(text) {
		return 0
	}
	fields := strings.Fields(text[rparen+1:])
	if len(fields) < 2 {
		return 0
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil || ppid <= 0 {
		return 0
	}
	return ppid
}

func isLiveSupervisorAncestorOS(supPID, selfPID int) bool {
	if !isProcessAliveLinux(supPID) {
		return false
	}
	cur := selfPID
	for hop := 0; hop < maxSupervisorAncestorHops && cur > 1; hop++ {
		if cur == supPID {
			return true
		}
		ppid := parentPIDLinux(cur)
		if ppid <= 1 || ppid == cur {
			break
		}
		cur = ppid
	}
	return false
}

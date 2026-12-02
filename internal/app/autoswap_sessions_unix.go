//go:build !windows

package app

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func discoverSupervisedSessions(home string) ([]SupervisedSession, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-axo", "pid=,ppid=,tty=,lstart=,command=").Output()
	if err != nil {
		return nil, err
	}
	rows := parsePSRows(string(out))
	var pidArgs []string
	for _, r := range rows {
		if isAgyChildRow(r.cmd) {
			pidArgs = append(pidArgs, strconv.Itoa(r.pid))
		} else if _, ok := isSupervisorRow(r.cmd); ok {
			pidArgs = append(pidArgs, strconv.Itoa(r.pid))
		}
	}
	cwdByPID := make(map[int]string)
	if len(pidArgs) > 0 {
		if lsofBin, lookErr := exec.LookPath("lsof"); lookErr == nil && lsofBin != "" {
			lCtx, lCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer lCancel()
			lOut, lErr := exec.CommandContext(lCtx, lsofBin, "-a", "-p", strings.Join(pidArgs, ","), "-d", "cwd", "-Fn").Output()
			if lErr == nil || len(lOut) > 0 {
				curPID := 0
				for _, line := range strings.Split(string(lOut), "\n") {
					if strings.HasPrefix(line, "p") {
						if parsed, convErr := strconv.Atoi(strings.TrimSpace(line[1:])); convErr == nil {
							curPID = parsed
						}
					} else if strings.HasPrefix(line, "n") && curPID > 0 {
						cwdByPID[curPID] = strings.TrimSpace(line[1:])
					}
				}
			}
		}
	}
	sessions := parseSupervisedSessions(string(out), cwdByPID)
	populateSupervisedSessionStatus(home, sessions)
	return sessions, nil
}

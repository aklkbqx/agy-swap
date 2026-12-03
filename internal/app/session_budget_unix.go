//go:build !windows

package app

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func parseLsofCWDOutput(output string) map[int]string {
	cwdByPID := make(map[int]string)
	curPID := 0
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, "p") {
			if parsed, convErr := strconv.Atoi(strings.TrimSpace(line[1:])); convErr == nil {
				curPID = parsed
			}
			continue
		}
		if strings.HasPrefix(line, "n") && curPID > 0 {
			cwdByPID[curPID] = strings.TrimSpace(line[1:])
		}
	}
	return cwdByPID
}

func lookupProcessCWDs(pidArgs []string) map[int]string {
	if len(pidArgs) == 0 {
		return map[int]string{}
	}
	lsofBin, err := exec.LookPath("lsof")
	if err != nil || lsofBin == "" {
		return map[int]string{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, lErr := exec.CommandContext(ctx, lsofBin, "-a", "-p", strings.Join(pidArgs, ","), "-d", "cwd", "-Fn").Output()
	if lErr != nil && len(out) == 0 {
		return map[int]string{}
	}
	return parseLsofCWDOutput(string(out))
}

func discoverLocalSessions(_ string) ([]LocalSessionInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-axo", "pid=,ppid=,tty=,stat=,pcpu=,rss=,lstart=,command=").Output()
	if err != nil {
		return nil, err
	}
	rows := parseLocalPSRows(string(out))
	var pidArgs []string
	for _, r := range rows {
		if isAgyChildRow(r.cmd) {
			pidArgs = append(pidArgs, strconv.Itoa(r.pid))
		} else if _, ok := isSupervisorRow(r.cmd); ok {
			pidArgs = append(pidArgs, strconv.Itoa(r.pid))
		}
	}
	return parseLocalSessionInfos(string(out), lookupProcessCWDs(pidArgs)), nil
}

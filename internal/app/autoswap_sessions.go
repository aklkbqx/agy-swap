package app

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// SupervisedSession describes a live Antigravity CLI process and whether it is
// wrapped by agy-swap auto-swap supervision.
type SupervisedSession struct {
	PID           int    `json:"pid"`
	SupervisorPID int    `json:"supervisor_pid,omitempty"`
	TTY           string `json:"tty,omitempty"`
	CWD           string `json:"cwd,omitempty"`
	Project       string `json:"project,omitempty"`
	AutoSwap      bool   `json:"auto_swap"`
	SwapCount     int    `json:"swap_count"`
	SupervisorBin string `json:"supervisor_bin,omitempty"`
	StartedAt     string `json:"started_at,omitempty"`
	IsHub         bool   `json:"is_hub,omitempty"`
}

var cliSwapLogAttemptRE = regexp.MustCompile(`cli-swap-(\d+)-(\d+)-\d+\.log`)

type psRow struct {
	pid       int
	ppid      int
	tty       string
	startedAt string
	cmd       string
}

func parsePSRows(psOutput string) []psRow {
	lines := strings.Split(psOutput, "\n")
	rows := make([]psRow, 0, len(lines))
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		// Expected ps format: pid ppid tty Day Mon DD HH:MM:SS YYYY command...
		if len(fields) < 9 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || pid <= 0 {
			continue
		}
		// Find exact start index of fields[8] after the 8 header tokens.
		cmdStart := 0
		idx := 0
		for tok := 0; tok < 8; tok++ {
			for idx < len(line) && (line[idx] == ' ' || line[idx] == '\t') {
				idx++
			}
			for idx < len(line) && line[idx] != ' ' && line[idx] != '\t' {
				idx++
			}
		}
		for idx < len(line) && (line[idx] == ' ' || line[idx] == '\t') {
			idx++
		}
		cmdStart = idx
		if cmdStart >= len(line) {
			continue
		}
		rows = append(rows, psRow{
			pid:       pid,
			ppid:      ppid,
			tty:       fields[2],
			startedAt: strings.Join(fields[3:8], " "),
			cmd:       line[cmdStart:],
		})
	}
	return rows
}

func isSupervisorRow(cmd string) (string, bool) {
	tokens := strings.Fields(cmd)
	if len(tokens) < 2 {
		return "", false
	}
	base := strings.ToLower(filepath.Base(tokens[0]))
	if base != "agy-swap" && base != "agy-swap.exe" {
		return "", false
	}
	hasRun := false
	hasAuto := false
	for _, tok := range tokens[1:] {
		if tok == "run" {
			hasRun = true
		}
		if tok == "--auto-swap" {
			hasAuto = true
		}
	}
	return tokens[0], hasRun && hasAuto
}

func isAgyChildRow(cmd string) bool {
	tokens := strings.Fields(cmd)
	if len(tokens) == 0 {
		return false
	}
	base := strings.ToLower(filepath.Base(tokens[0]))
	return base == "agy" || base == "agy.exe"
}

// parseSupervisedSessions parses `ps -axo pid=,ppid=,tty=,lstart=,command=`
// output and optional per-PID CWD mappings into SupervisedSession entries.
func parseSupervisedSessions(psOutput string, cwdByPID map[int]string) []SupervisedSession {
	rows := parsePSRows(psOutput)
	type supInfo struct {
		bin string
	}
	supervisors := make(map[int]supInfo)
	for _, r := range rows {
		if bin, ok := isSupervisorRow(r.cmd); ok {
			supervisors[r.pid] = supInfo{bin: bin}
		}
	}

	sessions := make([]SupervisedSession, 0)
	for _, r := range rows {
		if !isAgyChildRow(r.cmd) {
			continue
		}
		tokens := strings.Fields(r.cmd)
		isHub := false
		for _, tok := range tokens[1:] {
			if tok == "--hub" {
				isHub = true
				break
			}
		}

		sess := SupervisedSession{
			PID:       r.pid,
			TTY:       r.tty,
			StartedAt: r.startedAt,
			IsHub:     isHub,
		}
		if sup, ok := supervisors[r.ppid]; ok {
			sess.SupervisorPID = r.ppid
			sess.SupervisorBin = sup.bin
			sess.AutoSwap = true
		} else if strings.Contains(r.cmd, "cli-swap-") {
			sess.AutoSwap = true
		}

		if logPath, hasLog := hasLogFileFlag(tokens[1:]); hasLog && logPath != "" {
			if m := cliSwapLogAttemptRE.FindStringSubmatch(filepath.Base(logPath)); len(m) == 3 {
				if supPID, err := strconv.Atoi(m[1]); err == nil && sess.SupervisorPID == 0 {
					sess.SupervisorPID = supPID
				}
				if attempt, err := strconv.Atoi(m[2]); err == nil {
					sess.SwapCount = attempt
				}
			}
		}

		cwd := strings.TrimSpace(cwdByPID[r.pid])
		if cwd == "" && sess.SupervisorPID > 0 {
			cwd = strings.TrimSpace(cwdByPID[sess.SupervisorPID])
		}
		sess.CWD = cwd
		if cwd != "" {
			clean := filepath.Clean(cwd)
			base := filepath.Base(clean)
			if base == "" || base == "." || base == string(filepath.Separator) {
				sess.Project = clean
			} else {
				sess.Project = base
			}
		}
		sessions = append(sessions, sess)
	}

	sort.Slice(sessions, func(i, j int) bool {
		if sessions[i].TTY != sessions[j].TTY {
			return sessions[i].TTY < sessions[j].TTY
		}
		return sessions[i].PID < sessions[j].PID
	})
	return sessions
}

func renderAutoSwapSessionsTable(sessions []SupervisedSession, color bool) string {
	p := makePalette(color)
	rail := operatorRailGlyph(color)
	if len(sessions) == 0 {
		return fmt.Sprintf("%s%s%s No running agy sessions found.\n", p.Gray, rail, p.Reset)
	}

	autoCount := 0
	for _, s := range sessions {
		if s.AutoSwap {
			autoCount++
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s%s%s %sActive agy sessions%s (%d total · %d auto-swap)\n",
		p.Orange, rail, p.Reset,
		p.Bold+p.White, p.Reset,
		len(sessions), autoCount,
	)
	for _, s := range sessions {
		statusColor := p.Red
		statusWord := "MANUAL"
		if s.IsHub {
			statusColor = p.Gray
			statusWord = "HUB   "
		} else if s.AutoSwap {
			statusColor = p.Green
			statusWord = "AUTO  "
		}
		tty := s.TTY
		if tty == "" || tty == "?" || tty == "??" {
			tty = "-"
		}
		project := s.Project
		if project == "" {
			project = "-"
		}
		sup := ""
		if s.SupervisorBin != "" {
			sup = " · " + s.SupervisorBin
		}
		fmt.Fprintf(&b, "%s%s%s %-8s %s%s%s  %-22s  swaps=%d  pid=%d%s\n",
			p.Gray, rail, p.Reset,
			tty,
			statusColor, statusWord, p.Reset,
			truncateVisible(project, 22, p),
			s.SwapCount,
			s.PID,
			sup,
		)
	}
	return b.String()
}

func (a *Application) cmdAutoSwapSessions(opts extendedOptions) int {
	sessions, err := discoverSupervisedSessions(a.paths.Home)
	if err != nil {
		return a.extendedError("auto-swap sessions", opts, err)
	}
	autoCount := 0
	for _, s := range sessions {
		if s.AutoSwap {
			autoCount++
		}
	}
	if opts.JSON {
		return a.extendedResult("auto-swap sessions", opts, map[string]any{
			"sessions":   sessions,
			"count":      len(sessions),
			"auto_count": autoCount,
		}, nil)
	}
	fmt.Fprint(a.Out, renderAutoSwapSessionsTable(sessions, a.color))
	return 0
}

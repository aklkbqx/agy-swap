package app

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	defaultMaxLocalSessions = 6
	defaultMaxCompressorMB  = 3072
	defaultOverflowHint     = "close idle sessions or offload extra sessions to a remote machine to keep macOS responsive."
)

// LocalSessionBudget captures a fast local AI session & memory-pressure snapshot
// used to warn before launching additional local agy sessions on macOS.
type LocalSessionBudget struct {
	AgySessions      int      `json:"agy_sessions"`
	ClaudeSessions   int      `json:"claude_sessions"`
	TotalSessions    int      `json:"total_sessions"`
	MaxLocalSessions int      `json:"max_local_sessions"`
	CompressorMB     int64    `json:"compressor_mb"`
	MaxCompressorMB  int64    `json:"max_compressor_mb"`
	SwapUsedMB       int64    `json:"swap_used_mb"`
	Supported        bool     `json:"supported"`
	OverBudget       bool     `json:"over_budget"`
	Reasons          []string `json:"reasons,omitempty"`
}

// LocalSessionInfo describes a discovered local agy process with its activity state.
type LocalSessionInfo struct {
	SupervisedSession
	State    string  `json:"state"` // active, idle, hub
	CPUPct   float64 `json:"cpu_pct"`
	ProcStat string  `json:"proc_stat,omitempty"`
}

var (
	probeLocalSessionBudgetFunc = probeLocalSessionBudget
	discoverLocalSessionsFunc   = discoverLocalSessions
)

func parseMaxLocalSessionsEnv() int {
	raw := strings.TrimSpace(os.Getenv("AGY_SWAP_MAX_LOCAL_SESSIONS"))
	if raw == "" {
		return defaultMaxLocalSessions
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return defaultMaxLocalSessions
	}
	return n
}

func evaluateLocalSessionBudget(agyCount, claudeCount int, compMB, swapMB int64, maxSessions int, maxCompMB int64) LocalSessionBudget {
	total := agyCount + claudeCount
	b := LocalSessionBudget{
		AgySessions:      agyCount,
		ClaudeSessions:   claudeCount,
		TotalSessions:    total,
		MaxLocalSessions: maxSessions,
		CompressorMB:     compMB,
		MaxCompressorMB:  maxCompMB,
		SwapUsedMB:       swapMB,
		Supported:        true,
	}
	if maxSessions > 0 && total >= maxSessions {
		b.OverBudget = true
		b.Reasons = append(b.Reasons, fmt.Sprintf("sessions=%d>=%d", total, maxSessions))
	}
	if maxCompMB > 0 && compMB >= maxCompMB {
		b.OverBudget = true
		b.Reasons = append(b.Reasons, fmt.Sprintf("compressor=%dMB>=%dMB", compMB, maxCompMB))
	}
	return b
}

func overflowHintText() string {
	if custom := strings.TrimSpace(os.Getenv("AGY_SWAP_OVERFLOW_HINT")); custom != "" {
		return custom
	}
	return defaultOverflowHint
}

func formatLocalSessionBudgetWarning(b LocalSessionBudget, color bool) string {
	if !b.Supported || !b.OverBudget {
		return ""
	}
	p := makePalette(color)
	rail := operatorRailGlyph(color)
	var out strings.Builder
	fmt.Fprintf(&out,
		"%s%s%s %s[local-budget]%s %d local AI sessions (%d agy + %d claude; limit %d), compressor %d MB, swap %d MB.\n",
		p.Orange, rail, p.Reset,
		p.Bold+p.Orange, p.Reset,
		b.TotalSessions, b.AgySessions, b.ClaudeSessions, b.MaxLocalSessions,
		b.CompressorMB, b.SwapUsedMB,
	)
	fmt.Fprintf(&out,
		"%s%s%s %sOverflow hint:%s %s\n",
		p.Gray, rail, p.Reset,
		p.Gray, p.Reset,
		overflowHintText(),
	)
	return out.String()
}

func (a *Application) warnLocalSessionBudget() {
	if strings.TrimSpace(os.Getenv("AGY_SWAP_SESSION_GUARD")) == "0" {
		return
	}
	b := probeLocalSessionBudgetFunc(parseMaxLocalSessionsEnv(), defaultMaxCompressorMB)
	if msg := formatLocalSessionBudgetWarning(b, a.color); msg != "" {
		fmt.Fprint(a.Err, msg)
	}
}

type localPSRow struct {
	pid       int
	ppid      int
	tty       string
	stat      string
	cpuPct    float64
	startedAt string
	cmd       string
}

func parseLocalPSRows(psOutput string) []localPSRow {
	lines := strings.Split(psOutput, "\n")
	rows := make([]localPSRow, 0, len(lines))
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		// Expected ps format: pid ppid tty stat pcpu Day Mon DD HH:MM:SS YYYY command...
		if len(fields) < 11 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || pid <= 0 {
			continue
		}
		cpuPct, _ := strconv.ParseFloat(fields[4], 64)

		idx := 0
		for tok := 0; tok < 10; tok++ {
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
		if idx >= len(line) {
			continue
		}
		rows = append(rows, localPSRow{
			pid:       pid,
			ppid:      ppid,
			tty:       fields[2],
			stat:      fields[3],
			cpuPct:    cpuPct,
			startedAt: strings.Join(fields[5:10], " "),
			cmd:       line[idx:],
		})
	}
	return rows
}

func classifyLocalSessionState(isHub bool, stat string, cpuPct float64) string {
	if isHub {
		return "hub"
	}
	if cpuPct >= 1.0 || strings.HasPrefix(stat, "R") {
		return "active"
	}
	return "idle"
}

func parseLocalSessionInfos(psOutput string, cwdByPID map[int]string) []LocalSessionInfo {
	rows := parseLocalPSRows(psOutput)
	supervisors := make(map[int]string)
	for _, r := range rows {
		if bin, ok := isSupervisorRow(r.cmd); ok {
			supervisors[r.pid] = bin
		}
	}

	out := make([]LocalSessionInfo, 0)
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
		if supBin, ok := supervisors[r.ppid]; ok {
			sess.SupervisorPID = r.ppid
			sess.SupervisorBin = supBin
			sess.AutoSwap = true
		} else if strings.Contains(r.cmd, "cli-swap-") {
			sess.AutoSwap = true
		}
		if logPath, hasLog := hasLogFileFlag(tokens[1:]); hasLog && logPath != "" {
			if m := cliSwapLogAttemptRE.FindStringSubmatch(filepath.Base(logPath)); len(m) == 3 {
				if supPID, convErr := strconv.Atoi(m[1]); convErr == nil && sess.SupervisorPID == 0 {
					sess.SupervisorPID = supPID
				}
				if attempt, convErr := strconv.Atoi(m[2]); convErr == nil {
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
		out = append(out, LocalSessionInfo{
			SupervisedSession: sess,
			State:             classifyLocalSessionState(isHub, r.stat, r.cpuPct),
			CPUPct:            r.cpuPct,
			ProcStat:          r.stat,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].State != out[j].State {
			return out[i].State < out[j].State
		}
		if out[i].TTY != out[j].TTY {
			return out[i].TTY < out[j].TTY
		}
		return out[i].PID < out[j].PID
	})
	return out
}

func renderLocalSessionsReport(sessions []LocalSessionInfo, budget LocalSessionBudget, color bool) string {
	p := makePalette(color)
	rail := operatorRailGlyph(color)

	activeCount, idleCount, hubCount, autoCount := 0, 0, 0, 0
	for _, s := range sessions {
		switch s.State {
		case "active":
			activeCount++
		case "hub":
			hubCount++
		default:
			idleCount++
		}
		if s.AutoSwap {
			autoCount++
		}
	}

	var b strings.Builder
	if len(sessions) == 0 {
		fmt.Fprintf(&b, "%s%s%s No running local agy sessions found.\n", p.Gray, rail, p.Reset)
	} else {
		fmt.Fprintf(&b, "%s%s%s %sLocal agy sessions%s (%d total · %d active · %d idle · %d hub · %d auto-swap)\n",
			p.Orange, rail, p.Reset,
			p.Bold+p.White, p.Reset,
			len(sessions), activeCount, idleCount, hubCount, autoCount,
		)
		for _, s := range sessions {
			stateColor := p.Gray
			stateWord := "IDLE  "
			switch s.State {
			case "active":
				stateColor = p.Green
				stateWord = "ACTIVE"
			case "hub":
				stateColor = p.Gray
				stateWord = "HUB   "
			}
			modeWord := "MANUAL"
			switch {
			case s.IsHub:
				modeWord = "HUB   "
			case s.AutoSwap:
				modeWord = "AUTO  "
			}
			tty := s.TTY
			if tty == "" || tty == "?" || tty == "??" {
				tty = "-"
			}
			project := s.Project
			if project == "" {
				project = "-"
			}
			fmt.Fprintf(&b, "%s%s%s %-8s %s%s%s  %-6s  %-22s  cpu=%4.1f%%  pid=%d\n",
				p.Gray, rail, p.Reset,
				tty,
				stateColor, stateWord, p.Reset,
				modeWord,
				truncateVisible(project, 22, p),
				s.CPUPct,
				s.PID,
			)
		}
	}

	if budget.Supported {
		fmt.Fprintf(&b, "%s%s%s Local AI budget: %d/%d sessions (%d agy + %d claude) · compressor %d MB · swap %d MB\n",
			p.Gray, rail, p.Reset,
			budget.TotalSessions, budget.MaxLocalSessions,
			budget.AgySessions, budget.ClaudeSessions,
			budget.CompressorMB, budget.SwapUsedMB,
		)
		if warn := formatLocalSessionBudgetWarning(budget, color); warn != "" {
			b.WriteString(warn)
		}
	}
	return b.String()
}

func (a *Application) cmdSessions(opts extendedOptions) int {
	sessions, err := discoverLocalSessionsFunc(a.paths.Home)
	if err != nil {
		return a.extendedError("sessions", opts, err)
	}
	budget := probeLocalSessionBudgetFunc(parseMaxLocalSessionsEnv(), defaultMaxCompressorMB)

	activeCount, idleCount, hubCount, autoCount := 0, 0, 0, 0
	for _, s := range sessions {
		switch s.State {
		case "active":
			activeCount++
		case "hub":
			hubCount++
		default:
			idleCount++
		}
		if s.AutoSwap {
			autoCount++
		}
	}

	if opts.JSON {
		return a.extendedResult("sessions", opts, map[string]any{
			"sessions":     sessions,
			"count":        len(sessions),
			"active_count": activeCount,
			"idle_count":   idleCount,
			"hub_count":    hubCount,
			"auto_count":   autoCount,
			"local_budget": budget,
		}, nil)
	}
	fmt.Fprint(a.Out, renderLocalSessionsReport(sessions, budget, a.color))
	return 0
}

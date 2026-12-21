package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultMaxLocalSessions = 6
	defaultMaxCompressorMB  = 3072
	defaultOverflowHint     = "close idle sessions or offload extra sessions to a remote machine to keep macOS responsive."

	vmPressureNormal   = 1
	vmPressureWarn     = 2
	vmPressureCritical = 4

	maxSessionStateBytes = 64 * 1024
)

// HostMemorySnapshot captures host-level physical RAM, compressor, swap, and
// kernel VM pressure metrics (populated on macOS via sysctl).
type HostMemorySnapshot struct {
	Supported       bool  `json:"supported"`
	TotalMemMB      int64 `json:"total_mem_mb,omitempty"`
	CompressorBytes int64 `json:"compressor_bytes,omitempty"`
	CompressorMB    int64 `json:"compressor_mb"`
	SwapUsedBytes   int64 `json:"swap_used_bytes,omitempty"`
	SwapUsedMB      int64 `json:"swap_used_mb"`
	VMPressureLevel int   `json:"vm_pressure_level,omitempty"` // 0=unknown, 1=normal, 2=warn, 4=critical
}

// LocalSessionBudget captures a fast local AI session & memory-pressure snapshot
// used to warn before launching additional local agy sessions on macOS.
type LocalSessionBudget struct {
	AgySessions      int      `json:"agy_sessions"`
	ClaudeSessions   int      `json:"claude_sessions"`
	TotalSessions    int      `json:"total_sessions"`
	MaxLocalSessions int      `json:"max_local_sessions"`
	TotalMemMB       int64    `json:"total_mem_mb,omitempty"`
	CompressorBytes  int64    `json:"compressor_bytes,omitempty"`
	CompressorMB     int64    `json:"compressor_mb"`
	MaxCompressorMB  int64    `json:"max_compressor_mb"`
	SwapUsedBytes    int64    `json:"swap_used_bytes,omitempty"`
	SwapUsedMB       int64    `json:"swap_used_mb"`
	VMPressureLevel  int      `json:"vm_pressure_level,omitempty"`
	Supported        bool     `json:"supported"`
	OverBudget       bool     `json:"over_budget"`
	Reasons          []string `json:"reasons,omitempty"`
}

// LocalSessionInfo describes a discovered local agy process with its activity state.
type LocalSessionInfo struct {
	SupervisedSession
	State         string  `json:"state"` // active, idle, hub
	TurnState     string  `json:"turn_state,omitempty"`
	AutoSwapState string  `json:"autoswap_state,omitempty"`
	WaitReason    string  `json:"wait_reason,omitempty"`
	CPUPct        float64 `json:"cpu_pct"`
	RSSMB         int64   `json:"rss_mb,omitempty"`
	ProcStat      string  `json:"proc_stat,omitempty"`
}

// SessionStateRecord is the non-secret per-PID supervisor state written under
// ~/.gemini/agy-swap/sessions/<pid>.json for cross-terminal observability.
type SessionStateRecord struct {
	PID        int    `json:"pid"`
	ChildPID   int    `json:"child_pid,omitempty"`
	Account    string `json:"account,omitempty"`
	State      string `json:"state"` // active, waiting_reset, draining, swapping, boot_gate, idle, blocked
	CWD        string `json:"cwd,omitempty"`
	Project    string `json:"project,omitempty"`
	ChainID    string `json:"chain_id,omitempty"`
	SwapCount  int    `json:"swap_count,omitempty"`
	WaitReason string `json:"wait_reason,omitempty"`
	// BlockedReason explains why auto-swap is paused while the child keeps
	// running (State == "blocked", WaitReason holds the status).
	BlockedReason        string `json:"blocked_reason,omitempty"`
	SupportsManualSwitch bool   `json:"supports_manual_switch,omitempty"`
	ResumeAt             string `json:"resume_at,omitempty"`
	RSSMB                int64  `json:"rss_mb,omitempty"`
	PendingSwitchEmail   string `json:"pending_switch_email,omitempty"`
	PendingSwitchAlias   string `json:"pending_switch_alias,omitempty"`
	PendingSwitchAt      string `json:"pending_switch_at,omitempty"`
	LastSwitchedEmail    string `json:"last_switched_email,omitempty"`
	LastSwitchedAt       string `json:"last_switched_at,omitempty"`
	StartedAt            string `json:"started_at,omitempty"`
	UpdatedAt            string `json:"updated_at"`
	PaneID               string `json:"pane_id,omitempty"`
	ConversationID       string `json:"conversation_id,omitempty"`
	TurnState            string `json:"turn_state,omitempty"`
	HasSubagents         bool   `json:"has_subagents,omitempty"`
}

var (
	probeLocalSessionBudgetFunc = probeLocalSessionBudget
	probeHostMemoryFunc         = probeHostMemory
	discoverLocalSessionsFunc   = discoverLocalSessions
	sessionProcessAliveFunc     = isProcessAlive
)

func dynamicCompressorCeilingMB(memMB int64) int64 {
	if memMB <= 0 {
		return defaultMaxCompressorMB
	}
	scaled := memMB * 22 / 100
	if scaled <= 0 {
		return defaultMaxCompressorMB
	}
	if scaled < defaultMaxCompressorMB {
		return scaled
	}
	return defaultMaxCompressorMB
}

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

func evaluateLocalSessionBudgetWithMemory(agyCount, claudeCount int, mem HostMemorySnapshot, maxSessions int, maxCompMB int64) LocalSessionBudget {
	if !mem.Supported {
		return LocalSessionBudget{
			AgySessions:      agyCount,
			ClaudeSessions:   claudeCount,
			TotalSessions:    agyCount + claudeCount,
			MaxLocalSessions: maxSessions,
			MaxCompressorMB:  maxCompMB,
			Supported:        false,
		}
	}
	effectiveMaxComp := maxCompMB
	if mem.TotalMemMB > 0 {
		dynCeiling := dynamicCompressorCeilingMB(mem.TotalMemMB)
		if effectiveMaxComp <= 0 || dynCeiling < effectiveMaxComp {
			effectiveMaxComp = dynCeiling
		}
	}
	b := evaluateLocalSessionBudget(agyCount, claudeCount, mem.CompressorMB, mem.SwapUsedMB, maxSessions, effectiveMaxComp)
	b.TotalMemMB = mem.TotalMemMB
	b.CompressorBytes = mem.CompressorBytes
	b.SwapUsedBytes = mem.SwapUsedBytes
	b.VMPressureLevel = mem.VMPressureLevel
	if mem.VMPressureLevel >= vmPressureWarn {
		b.OverBudget = true
		b.Reasons = append(b.Reasons, fmt.Sprintf("vm_pressure=%d", mem.VMPressureLevel))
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

const (
	budgetAdmissionExitCode = 75
	defaultHardBlockSwapMB  = int64(4096)
)

// SessionAdmissionDecision describes whether a new local session launch should
// proceed, warn, or be hard-blocked under host session/memory pressure.
type SessionAdmissionDecision struct {
	Allowed      bool               `json:"allowed"`
	HardBlocked  bool               `json:"hard_blocked"`
	Mode         string             `json:"mode"`
	Budget       LocalSessionBudget `json:"budget"`
	BlockReasons []string           `json:"block_reasons,omitempty"`
}

func parseBudgetEnforceMode() string {
	if strings.TrimSpace(os.Getenv("AGY_SWAP_SESSION_GUARD")) == "0" {
		return "off"
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AGY_SWAP_BUDGET_ENFORCE"))) {
	case "off", "0", "false", "disabled":
		return "off"
	case "warn", "soft":
		return "warn"
	case "hard", "strict":
		return "hard"
	default:
		return "auto"
	}
}

func evaluateLocalSessionAdmission(b LocalSessionBudget, mode string, force bool, realAgy bool) SessionAdmissionDecision {
	dec := SessionAdmissionDecision{
		Allowed: true,
		Mode:    mode,
		Budget:  b,
	}
	if mode == "off" || !b.Supported {
		return dec
	}
	if force || mode == "warn" {
		return dec
	}

	var blockReasons []string
	switch mode {
	case "hard":
		if b.MaxLocalSessions > 0 && b.TotalSessions >= b.MaxLocalSessions {
			blockReasons = append(blockReasons, fmt.Sprintf("sessions=%d>=%d", b.TotalSessions, b.MaxLocalSessions))
		}
		if b.VMPressureLevel >= vmPressureWarn {
			blockReasons = append(blockReasons, fmt.Sprintf("vm_pressure=%d", b.VMPressureLevel))
		}
		if b.MaxCompressorMB > 0 && b.CompressorMB >= b.MaxCompressorMB {
			blockReasons = append(blockReasons, fmt.Sprintf("compressor=%dMB>=%dMB", b.CompressorMB, b.MaxCompressorMB))
		}
	case "auto":
		if !realAgy {
			return dec
		}
		if b.VMPressureLevel >= vmPressureCritical {
			blockReasons = append(blockReasons, fmt.Sprintf("vm_pressure=%d (critical)", b.VMPressureLevel))
		} else if b.MaxLocalSessions > 0 && b.TotalSessions >= b.MaxLocalSessions {
			if b.VMPressureLevel >= vmPressureWarn {
				blockReasons = append(blockReasons, fmt.Sprintf("sessions=%d>=%d with vm_pressure=%d", b.TotalSessions, b.MaxLocalSessions, b.VMPressureLevel))
			}
			if b.MaxCompressorMB > 0 && b.CompressorMB >= b.MaxCompressorMB {
				blockReasons = append(blockReasons, fmt.Sprintf("sessions=%d>=%d with compressor=%dMB>=%dMB", b.TotalSessions, b.MaxLocalSessions, b.CompressorMB, b.MaxCompressorMB))
			}
			if b.SwapUsedMB >= defaultHardBlockSwapMB {
				blockReasons = append(blockReasons, fmt.Sprintf("sessions=%d>=%d with swap=%dMB>=%dMB", b.TotalSessions, b.MaxLocalSessions, b.SwapUsedMB, defaultHardBlockSwapMB))
			}
		}
	}

	if len(blockReasons) > 0 {
		dec.Allowed = false
		dec.HardBlocked = true
		dec.BlockReasons = blockReasons
	}
	return dec
}

func formatLocalSessionBudgetBlock(dec SessionAdmissionDecision, color bool) string {
	if !dec.HardBlocked {
		return ""
	}
	b := dec.Budget
	p := makePalette(color)
	rail := operatorRailGlyph(color)
	var out strings.Builder
	fmt.Fprintf(&out,
		"%s%s%s %s[local-budget BLOCKED]%s %d local AI sessions (%d agy + %d claude; limit %d), compressor %d MB, swap %d MB, vm_pressure %d.\n",
		p.Red, rail, p.Reset,
		p.Bold+p.Red, p.Reset,
		b.TotalSessions, b.AgySessions, b.ClaudeSessions, b.MaxLocalSessions,
		b.CompressorMB, b.SwapUsedMB, b.VMPressureLevel,
	)
	if len(dec.BlockReasons) > 0 {
		fmt.Fprintf(&out,
			"%s%s%s %sReasons:%s %s\n",
			p.Gray, rail, p.Reset,
			p.Gray, p.Reset,
			strings.Join(dec.BlockReasons, "; "),
		)
	}
	fmt.Fprintf(&out,
		"%s%s%s %sPark idle:%s agy-swap watchdog --once\n",
		p.Gray, rail, p.Reset,
		p.Gray, p.Reset,
	)
	fmt.Fprintf(&out,
		"%s%s%s %sOffload:%s %s\n",
		p.Gray, rail, p.Reset,
		p.Gray, p.Reset,
		overflowHintText(),
	)
	fmt.Fprintf(&out,
		"%s%s%s %sOverride:%s pass --force or set AGY_SWAP_BUDGET_ENFORCE=warn\n",
		p.Gray, rail, p.Reset,
		p.Gray, p.Reset,
	)
	return out.String()
}

func (a *Application) checkLocalSessionAdmission(s *runNowSession) (SessionAdmissionDecision, bool) {
	mode := parseBudgetEnforceMode()
	if mode == "off" {
		return SessionAdmissionDecision{Allowed: true, Mode: mode}, true
	}
	b := probeLocalSessionBudgetFunc(parseMaxLocalSessionsEnv(), defaultMaxCompressorMB)
	force := s != nil && s.opts.Force
	realAgy := s != nil && isRealAgyBinary(s.execPath)
	dec := evaluateLocalSessionAdmission(b, mode, force, realAgy)
	if dec.HardBlocked {
		fmt.Fprint(a.Err, formatLocalSessionBudgetBlock(dec, a.color))
		return dec, false
	}
	if msg := formatLocalSessionBudgetWarning(b, a.color); msg != "" {
		fmt.Fprint(a.Err, msg)
	}
	return dec, true
}

type localPSRow struct {
	pid       int
	ppid      int
	tty       string
	stat      string
	cpuPct    float64
	rssMB     int64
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
		// Supports both legacy format:
		//   pid ppid tty stat pcpu Day Mon DD HH:MM:SS YYYY command...
		// and extended RSS format:
		//   pid ppid tty stat pcpu rss_kb Day Mon DD HH:MM:SS YYYY command...
		if len(fields) < 11 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || pid <= 0 {
			continue
		}
		cpuPct, _ := strconv.ParseFloat(fields[4], 64)

		headerTokens := 10
		var rssMB int64
		startedAt := strings.Join(fields[5:10], " ")
		if len(fields) >= 12 {
			if rssKB, rssErr := strconv.ParseInt(fields[5], 10, 64); rssErr == nil && rssKB >= 0 {
				rssMB = rssKB / 1024
				headerTokens = 11
				startedAt = strings.Join(fields[6:11], " ")
			}
		}

		idx := 0
		for tok := 0; tok < headerTokens; tok++ {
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
			rssMB:     rssMB,
			startedAt: startedAt,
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
			RSSMB:             r.rssMB,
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
			rssSuffix := ""
			if s.RSSMB > 0 {
				rssSuffix = fmt.Sprintf("  rss=%dMB", s.RSSMB)
			}
			stateSuffix := ""
			if s.TurnState != "" || s.AutoSwapState == "blocked" {
				turnWord := firstString(s.TurnState, "unknown")
				stateSuffix = fmt.Sprintf("  turn=%s  autoswap=%s", turnWord, formatAutoSwapTag(s.AutoSwapState, s.WaitReason))
			}
			fmt.Fprintf(&b, "%s%s%s %-8s %s%s%s  %-6s  %-22s  cpu=%4.1f%%  pid=%d%s%s\n",
				p.Gray, rail, p.Reset,
				tty,
				stateColor, stateWord, p.Reset,
				modeWord,
				truncateVisible(project, 22, p),
				s.CPUPct,
				s.PID,
				rssSuffix,
				stateSuffix,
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

func (a *Application) enrichLocalSessionStates(sessions []LocalSessionInfo) {
	if a == nil || len(sessions) == 0 {
		return
	}
	liveRecs, err := ReadLiveSessionStates(a.paths)
	if err != nil || len(liveRecs) == 0 {
		return
	}
	byPID := make(map[int]SessionStateRecord, len(liveRecs))
	for _, rec := range liveRecs {
		byPID[rec.PID] = rec
	}
	for i := range sessions {
		supPID := sessions[i].SupervisorPID
		if supPID <= 0 {
			continue
		}
		rec, ok := byPID[supPID]
		if !ok {
			continue
		}
		turn, autoSwap, wait := classifySessionStates(rec)
		sessions[i].TurnState = turn
		sessions[i].AutoSwapState = autoSwap
		sessions[i].WaitReason = wait
	}
}

func (a *Application) cmdSessions(opts extendedOptions) int {
	sessions, err := discoverLocalSessionsFunc(a.paths.Home)
	if err != nil {
		return a.extendedError("sessions", opts, err)
	}
	a.enrichLocalSessionStates(sessions)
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

func parseSessionStatePID(name string) (int, bool) {
	if !strings.HasSuffix(name, ".json") {
		return 0, false
	}
	base := strings.TrimSuffix(name, ".json")
	if base == "" {
		return 0, false
	}
	for i := 0; i < len(base); i++ {
		if base[i] < '0' || base[i] > '9' {
			return 0, false
		}
	}
	pid, err := strconv.Atoi(base)
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

type sessionStateLockEntry struct {
	mu   sync.Mutex
	refs int
}

var (
	sessionStateLocksMu sync.Mutex
	sessionStateLocks   = make(map[string]*sessionStateLockEntry)
)

func lockSessionState(paths Paths, pid int) func() {
	key := paths.SessionsDirPath() + ":" + strconv.Itoa(pid)
	sessionStateLocksMu.Lock()
	entry := sessionStateLocks[key]
	if entry == nil {
		entry = &sessionStateLockEntry{}
		sessionStateLocks[key] = entry
	}
	entry.refs++
	sessionStateLocksMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		sessionStateLocksMu.Lock()
		entry.refs--
		if entry.refs <= 0 {
			delete(sessionStateLocks, key)
		}
		sessionStateLocksMu.Unlock()
	}
}

// WriteSessionStateFile atomically writes a non-secret supervisor state file to
// paths.SessionsDir/<pid>.json (0600).
func WriteSessionStateFile(paths Paths, state SessionStateRecord) error {
	if state.PID <= 0 {
		return errors.New("session state PID must be positive")
	}
	unlock := lockSessionState(paths, state.PID)
	defer unlock()
	return writeSessionStateFileLocked(paths, state)
}

func writeSessionStateFileLocked(paths Paths, state SessionStateRecord) error {
	dir := paths.SessionsDirPath()
	if dir == "" {
		return errors.New("sessions directory path is empty")
	}
	if state.PID <= 0 {
		return errors.New("session state PID must be positive")
	}
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	if strings.TrimSpace(state.UpdatedAt) == "" {
		state.UpdatedAt = isoTime(time.Now().UTC())
	}
	return atomicWriteJSON(filepath.Join(dir, strconv.Itoa(state.PID)+".json"), state)
}

// UpdateSessionStateFields atomically mutates non-secret session state fields
// for pid while preserving existing metadata such as pending or switched badges.
func UpdateSessionStateFields(paths Paths, pid int, mutate func(*SessionStateRecord)) error {
	if pid <= 0 || mutate == nil {
		return nil
	}
	unlock := lockSessionState(paths, pid)
	defer unlock()
	rec, ok := readSessionStateRecordForPID(paths, pid)
	if !ok {
		rec = SessionStateRecord{
			PID:   pid,
			State: "active",
		}
	}
	mutate(&rec)
	rec.PID = pid
	if strings.TrimSpace(rec.State) == "" {
		rec.State = "active"
	}
	rec.UpdatedAt = isoTime(time.Now().UTC())
	return writeSessionStateFileLocked(paths, rec)
}

// RemoveSessionStateFile removes paths.SessionsDir/<pid>.json if present.
func RemoveSessionStateFile(paths Paths, pid int) error {
	if pid <= 0 {
		return nil
	}
	dir := paths.SessionsDirPath()
	if dir == "" {
		return nil
	}
	unlock := lockSessionState(paths, pid)
	defer unlock()
	err := os.Remove(filepath.Join(dir, strconv.Itoa(pid)+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// ReadLiveSessionStates returns all session state records under paths.SessionsDir
// whose PID is currently alive, sorted by PID ascending. Does not mutate disk.
func ReadLiveSessionStates(paths Paths) ([]SessionStateRecord, error) {
	dir := paths.SessionsDirPath()
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	records := make([]SessionStateRecord, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		pid, ok := parseSessionStatePID(entry.Name())
		if !ok || !sessionProcessAliveFunc(pid) {
			continue
		}
		raw, readErr := readLimited(filepath.Join(dir, entry.Name()), maxSessionStateBytes)
		if readErr != nil || len(raw) == 0 {
			continue
		}
		var rec SessionStateRecord
		if unmarshalErr := json.Unmarshal(raw, &rec); unmarshalErr != nil {
			continue
		}
		if rec.PID > 0 && rec.PID != pid {
			continue
		}
		rec.PID = pid
		records = append(records, rec)
	}
	sort.Slice(records, func(i, j int) bool {
		return records[i].PID < records[j].PID
	})
	return records, nil
}

// PruneDeadSessionStateFiles deletes stale <pid>.json files under paths.SessionsDir
// whose PID is no longer alive and returns the number of removed files.
func PruneDeadSessionStateFiles(paths Paths) (int, error) {
	dir := paths.SessionsDirPath()
	if dir == "" {
		return 0, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	pruned := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		pid, ok := parseSessionStatePID(entry.Name())
		if !ok || sessionProcessAliveFunc(pid) {
			continue
		}
		removeErr := os.Remove(filepath.Join(dir, entry.Name()))
		if removeErr == nil {
			pruned++
		}
	}
	return pruned, nil
}

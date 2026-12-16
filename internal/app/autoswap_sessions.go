package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var discoverSupervisedSessionsFunc = discoverSupervisedSessions

// SupervisedSession describes a live Antigravity CLI process and whether it is
// wrapped by agy-swap auto-swap supervision.
type SupervisedSession struct {
	PID           int    `json:"pid"`
	SupervisorPID int    `json:"supervisor_pid,omitempty"`
	TTY           string `json:"tty,omitempty"`
	CWD           string `json:"cwd,omitempty"`
	Project       string `json:"project,omitempty"`
	Email         string `json:"email,omitempty"`
	LogPath       string `json:"log_path,omitempty"`
	Stale         bool   `json:"stale,omitempty"`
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
			sess.LogPath = logPath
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

	autoCount, staleCount := 0, 0
	for _, s := range sessions {
		if s.AutoSwap {
			autoCount++
		}
		if s.Stale {
			staleCount++
		}
	}

	staleSuffix := ""
	if staleCount > 0 {
		staleSuffix = fmt.Sprintf(" · %d stale", staleCount)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s%s%s %sActive agy sessions%s (%d total · %d auto-swap%s)\n",
		p.Orange, rail, p.Reset,
		p.Bold+p.White, p.Reset,
		len(sessions), autoCount, staleSuffix,
	)
	for _, s := range sessions {
		b.WriteString(renderSupervisedSessionRow(s, p, rail))
	}
	return b.String()
}

func renderSupervisedSessionRow(s SupervisedSession, p palette, rail string) string {
	statusColor := p.Red
	statusWord := "MANUAL"
	if s.IsHub {
		statusColor = p.Gray
		statusWord = "HUB   "
	} else if s.AutoSwap {
		statusColor = p.Green
		statusWord = "AUTO  "
	}
	tty := cleanDisplayText(firstString(nilIfQuestion(s.TTY), "-"))
	project := cleanDisplayText(firstString(s.Project, "-"))
	acctPart := ""
	if s.Email != "" {
		acctPart = "  " + cleanDisplayText(s.Email)
		if s.Stale {
			acctPart += fmt.Sprintf(" %s[STALE]%s", p.Yellow, p.Reset)
		}
	}
	sup := ""
	if s.SupervisorBin != "" {
		sup = " · " + cleanDisplayText(s.SupervisorBin)
	}
	return fmt.Sprintf("%s%s%s %-8s %s%s%s  %-22s%s  swaps=%d  pid=%d%s\n",
		p.Gray, rail, p.Reset,
		tty,
		statusColor, statusWord, p.Reset,
		truncateVisible(project, 22, p),
		acctPart,
		s.SwapCount,
		s.PID,
		sup,
	)
}

func nilIfQuestion(tty string) string {
	if tty == "?" || tty == "??" {
		return ""
	}
	return tty
}

func (a *Application) cmdAutoSwapSessions(opts extendedOptions) int {
	sessions, err := discoverSupervisedSessionsFunc(a.paths.Home)
	if err != nil {
		return a.extendedError("auto-swap sessions", opts, err)
	}
	if accs, loadErr := a.store.Load(false); loadErr == nil && accs != nil {
		active := firstString(a.activeEmail(context.Background(), accs, a.credentials.Current(context.Background())), a.credentials.StoredActiveEmail())
		applySessionStaleness(sessions, active, accs)
	}
	autoCount, staleCount := 0, 0
	for _, s := range sessions {
		if s.AutoSwap {
			autoCount++
		}
		if s.Stale {
			staleCount++
		}
	}
	if opts.JSON {
		return a.extendedResult("auto-swap sessions", opts, map[string]any{
			"sessions":    sessions,
			"count":       len(sessions),
			"auto_count":  autoCount,
			"stale_count": staleCount,
		}, nil)
	}
	fmt.Fprint(a.Out, renderAutoSwapSessionsTable(sessions, a.color))
	return 0
}

func pathsForHome(home string) Paths {
	cfg := filepath.Join(home, ".gemini", "agy-swap")
	return Paths{
		Home:           home,
		ConfigDir:      cfg,
		Accounts:       filepath.Join(cfg, "accounts.json"),
		AccountsBackup: filepath.Join(cfg, "accounts.json.bak"),
		AccountsLock:   filepath.Join(cfg, ".accounts.lock"),
		SessionLock:    filepath.Join(cfg, ".session.lock"),
		Settings:       filepath.Join(cfg, "config.json"),
		OAuthToken:     filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token"),
		IDEOAuthToken:  filepath.Join(home, ".gemini", "antigravity", "antigravity-oauth-token"),
		GoogleAccounts: filepath.Join(home, ".gemini", "google_accounts.json"),
		JetskiToken:    filepath.Join(home, ".gemini", "jetski-standalone-oauth-token"),

		UnifiedOAuthToken:    filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token-unified"),
		UnifiedSessionMarker: filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token-unified-session"),
	}
}

func extractSessionLogEmail(logPath string) string {
	f, err := os.Open(strings.TrimSpace(logPath))
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	var text strings.Builder
	info, statErr := f.Stat()
	if statErr == nil && info.Size() > 1024*1024 {
		head := make([]byte, 64*1024)
		if n, _ := f.Read(head); n > 0 {
			text.Write(head[:n])
			text.WriteByte('\n')
		}
		_, _ = f.Seek(info.Size()-1024*1024, io.SeekStart)
	}
	if tail, readErr := io.ReadAll(io.LimitReader(f, 1024*1024)); readErr == nil {
		text.Write(tail)
	}
	last := ""
	for _, line := range strings.Split(text.String(), "\n") {
		if email := parseApplyAuthResultEmail(line); email != "" {
			last = email
		}
	}
	return last
}

func findSupervisorLogPath(home string, supPID int) string {
	if strings.TrimSpace(home) == "" || supPID <= 0 {
		return ""
	}
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "log")
	entries, err := os.ReadDir(logDir)
	if err != nil {
		return ""
	}
	prefix := fmt.Sprintf("cli-swap-%d-", supPID)
	bestPath := ""
	bestAttempt := -1
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".log") {
			continue
		}
		if m := cliSwapLogAttemptRE.FindStringSubmatch(name); len(m) == 3 {
			if attempt, convErr := strconv.Atoi(m[2]); convErr == nil && attempt >= bestAttempt {
				bestAttempt = attempt
				bestPath = filepath.Join(logDir, name)
			}
		}
	}
	return bestPath
}

func populateSupervisedSessionStatus(home string, sessions []SupervisedSession) {
	if len(sessions) == 0 {
		return
	}
	for i := range sessions {
		logPath := firstString(sessions[i].LogPath, findSupervisorLogPath(home, sessions[i].SupervisorPID))
		if logPath != "" {
			sessions[i].LogPath = logPath
			if sessions[i].Email == "" {
				sessions[i].Email = extractSessionLogEmail(logPath)
			}
		}
	}
	if strings.TrimSpace(home) == "" {
		return
	}
	paths := pathsForHome(home)
	accs, _ := NewStore(paths).Load(false)
	creds := &Credentials{paths: paths}
	active := creds.StoredActiveEmail()
	if active == "" && accs != nil {
		if tok := creds.readOAuthToken(); tok != "" {
			active = localActiveEmail(accs, tok)
		}
	}
	applySessionStaleness(sessions, active, accs)
}

func applySessionStaleness(sessions []SupervisedSession, activeEmail string, accounts *Accounts) {
	active := normalizeEmail(activeEmail)
	for i := range sessions {
		if sessions[i].IsHub || sessions[i].Email == "" {
			continue
		}
		email := normalizeEmail(sessions[i].Email)
		sessions[i].Email = email
		saved := true
		if accounts != nil {
			_, saved = accounts.Get(email)
		}
		sessions[i].Stale = !saved || (active != "" && !strings.EqualFold(email, active))
	}
}

func (a *Application) warnStaleBackgroundSessions(ctx context.Context) {
	sessions, err := discoverSupervisedSessionsFunc(a.paths.Home)
	if err != nil || len(sessions) == 0 {
		return
	}
	accs, _ := a.store.Load(false)
	active := ""
	if accs != nil {
		active = a.activeEmail(ctx, accs, a.credentials.Current(ctx))
	}
	if active == "" {
		active = a.credentials.StoredActiveEmail()
	}
	applySessionStaleness(sessions, active, accs)
	selfPID := os.Getpid()
	var conflicts []SupervisedSession
	for _, s := range sessions {
		if s.IsHub || s.PID == selfPID || s.SupervisorPID == selfPID || s.Email == "" || !s.Stale {
			continue
		}
		conflicts = append(conflicts, s)
	}
	if len(conflicts) == 0 {
		return
	}
	fmt.Fprint(a.Err, formatStaleBackgroundSessionsWarning(conflicts, accs, a.color))
}

func formatStaleBackgroundSessionsWarning(conflicts []SupervisedSession, accounts *Accounts, color bool) string {
	p := makePalette(color)
	rail := operatorRailGlyph(color)
	parts := make([]string, 0, len(conflicts))
	for _, s := range conflicts {
		tag := s.Email
		if accounts != nil {
			if _, saved := accounts.Get(s.Email); !saved {
				tag += " [deleted]"
			}
		}
		parts = append(parts, fmt.Sprintf("pid=%d (%s)", s.PID, tag))
	}
	return fmt.Sprintf("%s%s%s ! Background agy session(s) hold another/deleted account: %s\n",
		p.Yellow, rail, p.Reset, strings.Join(parts, ", "))
}

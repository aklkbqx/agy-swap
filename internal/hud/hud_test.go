package hud

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*m|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

func stripANSI(s string) string {
	return ansiRe.ReplaceAllString(s, "")
}

func f64Ptr(v float64) *float64 { return &v }
func i64Ptr(v int64) *int64     { return &v }

func writeMockAgySwap(t *testing.T, now time.Time) string {
	t.Helper()
	dir := t.TempDir()

	cfg := map[string]any{
		"schema": 1,
		"policy": map[string]any{
			"name":              "sticky",
			"min_remaining_pct": 10,
		},
	}
	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if writeErr := os.WriteFile(filepath.Join(dir, "config.json"), cfgBytes, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}

	obs := now.Add(-1 * time.Minute).Format(time.RFC3339)
	futureReset5h := now.Add(2*time.Hour + 4*time.Minute).Format(time.RFC3339)
	futureReset7d := now.Add(6*24*time.Hour + 11*time.Hour).Format(time.RFC3339)
	cooldownUntil := now.Add(2*24*time.Hour + 21*time.Hour).Format(time.RFC3339)

	makeGroups := func(tierID, tierName string, gem5h, gem7d, p3_5h, p3_7d float64) map[string]any {
		return map[string]any{
			"observed_at": obs,
			"tier":        map[string]any{"id": tierID, "name": tierName},
			"groups": []map[string]any{
				{
					"id":   "gemini",
					"name": "Gemini Models",
					"buckets": []map[string]any{
						{"id": "gemini-weekly", "name": "Weekly", "remaining_fraction": gem7d, "reset_at": futureReset7d, "window": "weekly"},
						{"id": "gemini-5h", "name": "5h", "remaining_fraction": gem5h, "reset_at": futureReset5h, "window": "5h"},
					},
				},
				{
					"id":   "third_party",
					"name": "Claude and GPT models",
					"buckets": []map[string]any{
						{"id": "3p-weekly", "name": "Weekly", "remaining_fraction": p3_7d, "reset_at": futureReset7d, "window": "weekly"},
						{"id": "3p-5h", "name": "5h", "remaining_fraction": p3_5h, "reset_at": futureReset5h, "window": "5h"},
					},
				},
			},
		}
	}

	accounts := map[string]any{
		"alex@example.com": map[string]any{
			"email":          "alex@example.com",
			"name":           "Studio Ultra",
			"secret_ref":     "vault:1",
			"quota_snapshot": makeGroups("g1-ultra-tier", "Google AI Ultra", 0.09, 0.47, 1.0, 1.0),
		},
		"sam@example.com": map[string]any{
			"email":          "sam@example.com",
			"name":           "Dev Pro",
			"secret_ref":     "vault:2",
			"quota_snapshot": makeGroups("g1-pro-tier", "Google AI Pro", 1.0, 1.0, 1.0, 1.0),
		},
		"riley@example.com": map[string]any{
			"email":          "riley@example.com",
			"name":           "Ship Pro",
			"secret_ref":     "vault:3",
			"quota_snapshot": makeGroups("g1-pro-tier", "Google AI Pro", 1.0, 1.0, 1.0, 1.0),
		},
		"morgan@example.com": map[string]any{
			"email":          "morgan@example.com",
			"name":           "Build Pro",
			"secret_ref":     "vault:4",
			"quota_snapshot": makeGroups("g1-pro-tier", "Google AI Pro", 0.953, 0.987, 1.0, 1.0),
		},
		"jordan@example.com": map[string]any{
			"email":      "jordan@example.com",
			"name":       "Lab Ultra",
			"secret_ref": "vault:5",
			"quota_limits": map[string]any{
				"gemini-4-carbon-high": map[string]any{
					"family":   "gemini",
					"reset_at": cooldownUntil,
				},
			},
			"quota_snapshot": makeGroups("g1-ultra-tier", "Google AI Ultra", 1.0, 1.0, 1.0, 1.0),
		},
	}

	accBytes, err := json.Marshal(accounts)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "accounts.json"), accBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestFullWidthExactJustificationAndFleetDeck(t *testing.T) {
	now := time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC)
	swapDir := writeMockAgySwap(t, now)
	stateDir := t.TempDir()

	data := &StatusLineData{
		ConversationID:    "conv-142",
		ConversationTitle: "Cockpit V2",
		Email:             "alex@example.com",
		TerminalWidth:     142,
		Model:             &ModelInfo{ID: "gemini-pro-orchestrator", DisplayName: "Orchestrator (Carbon)"},
		Workspace:         &WorkspaceInfo{CurrentDir: "/Users/demo", ProjectDir: "/Users/demo"},
		VCS:               &VCSInfo{Type: "git", Branch: "main", Dirty: true},
		ContextWindow: &ContextInfo{
			ContextWindowSize: 1_000_000,
			UsedPercentage:    f64Ptr(28),
			CurrentUsage:      &CurrentUsageInfo{InputTokens: 40_000, CacheReadInputTokens: 214_000},
		},
		Quota: map[string]QuotaBucket{
			"gemini-5h":     {RemainingFraction: f64Ptr(0.09), ResetInSeconds: i64Ptr(2*3600 + 4*60)},
			"gemini-weekly": {RemainingFraction: f64Ptr(0.47), ResetInSeconds: i64Ptr(6*86400 + 11*3600)},
			"3p-5h":         {RemainingFraction: f64Ptr(1.0), ResetInSeconds: i64Ptr(5 * 3600)},
			"3p-weekly":     {RemainingFraction: f64Ptr(1.0), ResetInSeconds: i64Ptr(7 * 86400)},
		},
		Cost: &CostInfo{TotalUSD: 0.42},
	}

	rendered := Render(data, now, envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"HOME":                     "/Users/demo",
		"TERM":                     "xterm-256color",
	}))
	lines := strings.Split(rendered, "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines at 142 cols, got %d:\n%s", len(lines), stripANSI(rendered))
	}

	line1 := stripANSI(lines[0])
	line2 := stripANSI(lines[1])

	if w := DisplayWidth(line1); w != 142 {
		t.Fatalf("line 1 must justify to exact width 142, got %d: %q", w, line1)
	}
	if w := DisplayWidth(line2); w != 142 {
		t.Fatalf("line 2 must justify to exact width 142, got %d: %q", w, line2)
	}

	for _, want := range []string{"⬢ Studio Ultra", "ULTRA", "GEM 5h", "9%", "↻2h04m", "7d", "47%", "3P 100%", "CTX", "28%", "254k/1M", "⌁", "⌂ ~", "⎇ main"} {
		if !strings.Contains(line1, want) {
			t.Fatalf("line 1 missing %q in %q", want, line1)
		}
	}
	for _, want := range []string{"Dev Pro", "Ship Pro", "Build Pro", "Lab Ultra", "◷2d21h", "3P 100%", "SWAP READY ▸ Dev Pro (3/4)"} {
		if !strings.Contains(line2, want) {
			t.Fatalf("line 2 missing %q in %q", want, line2)
		}
	}
	if strings.Contains(line1+line2, "@example.com") {
		t.Fatalf("never expose full emails: %q / %q", line1, line2)
	}
}

func TestClaudeModelPromotesPartialAccountInFleet(t *testing.T) {
	now := time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC)
	swapDir := writeMockAgySwap(t, now)
	stateDir := t.TempDir()

	data := &StatusLineData{
		Email:         "alex@example.com",
		TerminalWidth: 142,
		Model:         &ModelInfo{ID: "claude-opus-5-5", DisplayName: "Claude Opus 5.5"},
		ContextWindow: &ContextInfo{ContextWindowSize: 250_000, UsedPercentage: f64Ptr(38)},
		Quota: map[string]QuotaBucket{
			"gemini-5h":     {RemainingFraction: f64Ptr(0.09), ResetInSeconds: i64Ptr(3600)},
			"gemini-weekly": {RemainingFraction: f64Ptr(0.47), ResetInSeconds: i64Ptr(86400)},
			"3p-5h":         {RemainingFraction: f64Ptr(0.82), ResetInSeconds: i64Ptr(4 * 3600)},
			"3p-weekly":     {RemainingFraction: f64Ptr(0.95), ResetInSeconds: i64Ptr(6 * 86400)},
		},
	}

	rendered := Render(data, now, envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"NO_COLOR":                 "1",
	}))
	lines := strings.Split(rendered, "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d", len(lines))
	}
	if !strings.Contains(lines[0], "3P 5h") || !strings.Contains(lines[0], "82%") {
		t.Fatalf("expected 3P foregrounded on row 1, got %q", lines[0])
	}
	if !strings.Contains(lines[1], "FLEET 4/4 READY") {
		t.Fatalf("expected Lab Ultra promoted to ready (4/4 READY) for 3P, got %q", lines[1])
	}
}

func TestHybridAnimationsAndDeltaTracker(t *testing.T) {
	t0 := time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC)
	swapDir := writeMockAgySwap(t, t0)
	stateDir := t.TempDir()

	data := &StatusLineData{
		ConversationID: "conv-anim",
		Email:          "alex@example.com",
		TerminalWidth:  142,
		AgentState:     "thinking",
		Model:          &ModelInfo{ID: "gemini-pro-orchestrator"},
		ContextWindow: &ContextInfo{
			ContextWindowSize: 200_000,
			UsedPercentage:    f64Ptr(10),
			CurrentUsage:      &CurrentUsageInfo{InputTokens: 20_000},
		},
		Quota: map[string]QuotaBucket{
			"gemini-5h":     {RemainingFraction: f64Ptr(0.09), ResetInSeconds: i64Ptr(7400)},
			"gemini-weekly": {RemainingFraction: f64Ptr(0.47), ResetInSeconds: i64Ptr(500000)},
		},
		Subagents: []SubagentInfo{{Name: "sub-1", Status: "running"}},
	}

	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"TERM":                     "xterm-256color",
	})

	r0 := Render(data, t0, env)
	r0Later := Render(data, t0.Add(300*time.Millisecond), env)
	if r0 != r0Later {
		t.Fatalf("expected steady deterministic output when payload is unchanged (no frozen frame-stepped shimmer)")
	}
	plain0 := stripANSI(r0)
	if !strings.Contains(plain0, "◆") || !strings.Contains(plain0, "THINKING") {
		t.Fatalf("expected active beacon ◆ and THINKING label, got %q", plain0)
	}
	if !strings.Contains(plain0, "◈1") || strings.ContainsAny(plain0, "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏▁▃▅▇") {
		t.Fatalf("expected compact ◈1 badge without frozen Braille/equalizer glyphs, got %q", plain0)
	}
	if !strings.Contains(r0, ";5;") {
		t.Fatalf("expected SGR 5 hardware pulse on active ◆ beacon and ◈ subagent badge, got %q", r0)
	}

	t1 := t0.Add(300 * time.Millisecond)
	data.ContextWindow.UsedPercentage = f64Ptr(18)
	data.ContextWindow.CurrentUsage.InputTokens = 35_000
	r1 := Render(data, t1, env)

	if r0 == r1 {
		t.Fatalf("expected output to reflect token jump")
	}
	if !strings.Contains(stripANSI(r1), "+15k") {
		t.Fatalf("expected +15k live token delta badge, got %q", stripANSI(r1))
	}

	noBlinkEnv := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"TERM":                     "xterm-256color",
		"AGY_STATUSLINE_NO_BLINK":  "1",
	})
	noBlinkWorking := Render(data, t1, noBlinkEnv)
	if strings.Contains(noBlinkWorking, ";5;") || strings.Contains(noBlinkWorking, "\x1b[5m") {
		t.Fatalf("expected no SGR 5 pulse while working when AGY_STATUSLINE_NO_BLINK=1, got %q", noBlinkWorking)
	}

	data.AgentState = "idle"
	idle := Render(data, t1, env)
	if !strings.Contains(idle, ";5;") && !strings.Contains(idle, "\x1b[5m") {
		t.Fatalf("expected SGR 5 pulse on critical 9%% quota / top swap target, got %q", idle)
	}

	noBlink := Render(data, t1, noBlinkEnv)
	if strings.Contains(noBlink, ";5;") || strings.Contains(noBlink, "\x1b[5m") {
		t.Fatalf("expected no SGR 5 pulse when AGY_STATUSLINE_NO_BLINK=1, got %q", noBlink)
	}
}

func TestResponsiveWidthSweepWithThaiAndCJK(t *testing.T) {
	now := time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC)
	swapDir := writeMockAgySwap(t, now)
	stateDir := t.TempDir()

	if got := DisplayWidth("ก้าวหน้า"); got != 6 {
		t.Fatalf("expected Thai combining marks = 0 width (total 6), got %d", got)
	}

	data := &StatusLineData{
		ConversationID:    "conv-sweep",
		ConversationTitle: "ทดสอบระบบภาษาไทย",
		Email:             "alex@example.com",
		Model:             &ModelInfo{ID: "gemini-pro-orchestrator"},
		Workspace:         &WorkspaceInfo{CurrentDir: "/tmp/โครงการทดสอบ", ProjectDir: "/tmp/โครงการทดสอบ"},
		VCS:               &VCSInfo{Type: "git", Branch: "feat/ภาษาไทย-日本語-branch", Dirty: true},
		ContextWindow:     &ContextInfo{ContextWindowSize: 200_000, UsedPercentage: f64Ptr(62)},
		Quota: map[string]QuotaBucket{
			"gemini-5h":     {RemainingFraction: f64Ptr(0.18), ResetInSeconds: i64Ptr(2700)},
			"gemini-weekly": {RemainingFraction: f64Ptr(0.50), ResetInSeconds: i64Ptr(3 * 86400)},
			"3p-5h":         {RemainingFraction: f64Ptr(1.0)},
		},
		Cost: &CostInfo{TotalUSD: 1.25},
	}

	for _, cols := range []int{180, 142, 115, 90, 72, 56, 44, 28} {
		data.TerminalWidth = cols
		rendered := Render(data, now, envMap(map[string]string{
			"AGY_SWAP_DIR":             swapDir,
			"AGY_STATUSLINE_STATE_DIR": stateDir,
			"TERM":                     "xterm-256color",
		}))
		lines := strings.Split(rendered, "\n")
		if cols < 58 && len(lines) != 1 {
			t.Fatalf("width %d should collapse to 1 line, got %d", cols, len(lines))
		}
		if cols >= 58 && len(lines) != 2 {
			t.Fatalf("width %d should render 2 lines, got %d", cols, len(lines))
		}
		for idx, ln := range lines {
			plain := stripANSI(ln)
			w := DisplayWidth(plain)
			if w > cols {
				t.Fatalf("width %d line %d overflowed: got %d > %d (%q)", cols, idx+1, w, cols, plain)
			}
			if strings.Count(ln, "\x1b[") != 2*strings.Count(ln, "\x1b[0m") {
				t.Fatalf("width %d line %d has unbalanced ANSI escapes: %q", cols, idx+1, ln)
			}
		}
	}
}

func TestPrivacyAndLiveFleetQuotaMemory(t *testing.T) {
	now := time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC)
	swapDir := writeMockAgySwap(t, now)
	stateDir := t.TempDir()

	d1 := &StatusLineData{
		Email:         "alex@example.com",
		TerminalWidth: 142,
		Model:         &ModelInfo{ID: "gemini-pro-orchestrator"},
		ContextWindow: &ContextInfo{ContextWindowSize: 200_000, UsedPercentage: f64Ptr(15)},
		Quota: map[string]QuotaBucket{
			"gemini-5h":     {RemainingFraction: f64Ptr(0.09), ResetInSeconds: i64Ptr(7200)},
			"gemini-weekly": {RemainingFraction: f64Ptr(0.47), ResetInSeconds: i64Ptr(500000)},
			"3p-5h":         {RemainingFraction: f64Ptr(1.0)},
		},
	}
	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"NO_COLOR":                 "1",
	})
	_ = Render(d1, now, env)

	d2 := &StatusLineData{
		Email:         "sam@example.com",
		TerminalWidth: 142,
		Model:         &ModelInfo{ID: "gemini-pro-orchestrator"},
		ContextWindow: &ContextInfo{ContextWindowSize: 200_000, UsedPercentage: f64Ptr(5)},
		Quota: map[string]QuotaBucket{
			"gemini-5h":     {RemainingFraction: f64Ptr(1.0), ResetInSeconds: i64Ptr(18000)},
			"gemini-weekly": {RemainingFraction: f64Ptr(1.0), ResetInSeconds: i64Ptr(604800)},
			"3p-5h":         {RemainingFraction: f64Ptr(1.0)},
		},
	}
	switched := Render(d2, now.Add(time.Minute), env)
	lines := strings.Split(switched, "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], "Studio U") || !strings.Contains(lines[1], "9%") {
		t.Fatalf("expected fleet cache memory of Studio Ultra at 9%% on row 2, got %q", switched)
	}

	privEnv := envMap(map[string]string{
		"AGY_SWAP_DIR":              swapDir,
		"AGY_STATUSLINE_STATE_DIR":  stateDir,
		"AGY_CLI_HIDE_ACCOUNT_INFO": "1",
		"NO_COLOR":                  "1",
	})
	priv := Render(d1, now, privEnv)
	for _, forbidden := range []string{"Studio", "Dev Pro", "Ship Pro", "Build Pro", "Lab Ultra", "⬢", "⇄", "FLEET"} {
		if strings.Contains(priv, forbidden) {
			t.Fatalf("privacy mode leaked %q in %q", forbidden, priv)
		}
	}
}

func TestThemesAndSingleLineOption(t *testing.T) {
	now := time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC)
	swapDir := writeMockAgySwap(t, now)
	stateDir := t.TempDir()

	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"colorScheme":"catppuccin"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ResolveThemeName("", envMap(map[string]string{"AGY_SETTINGS_PATH": settingsPath})); got != "catppuccin" {
		t.Fatalf("expected catppuccin from settings colorScheme, got %q", got)
	}
	if got := ResolveThemeName("", envMap(map[string]string{
		"AGY_SETTINGS_PATH":    settingsPath,
		"AGY_STATUSLINE_THEME": "nord",
	})); got != "nord" {
		t.Fatalf("expected AGY_STATUSLINE_THEME to override settings, got %q", got)
	}

	data := &StatusLineData{
		Email:         "alex@example.com",
		TerminalWidth: 142,
		Model:         &ModelInfo{ID: "gemini-pro-orchestrator"},
		ContextWindow: &ContextInfo{ContextWindowSize: 200_000, UsedPercentage: f64Ptr(25)},
		Quota: map[string]QuotaBucket{
			"gemini-5h":     {RemainingFraction: f64Ptr(0.09), ResetInSeconds: i64Ptr(3600)},
			"gemini-weekly": {RemainingFraction: f64Ptr(0.47), ResetInSeconds: i64Ptr(86400)},
		},
	}

	catOut := Render(data, now, envMap(map[string]string{
		"AGY_SWAP_DIR":               swapDir,
		"AGY_STATUSLINE_STATE_DIR":   stateDir,
		"AGY_STATUSLINE_THEME":       "catppuccin",
		"AGY_STATUSLINE_SINGLE_LINE": "1",
		"TERM":                       "xterm-256color",
	}))
	if strings.Contains(catOut, "\n") {
		t.Fatalf("AGY_STATUSLINE_SINGLE_LINE=1 should output single line, got %q", catOut)
	}
	if !strings.Contains(stripANSI(catOut), "⇄3") {
		t.Fatalf("single-line mode with low quota should include inline ⇄3 badge, got %q", stripANSI(catOut))
	}
	// Catppuccin orange #fab387 -> (250, 179, 135)
	if !strings.Contains(catOut, "250;179;135") {
		t.Fatalf("expected Catppuccin RGB palette in output, got %q", catOut)
	}
}

func TestGitPorcelainProbe(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	_ = os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\n"), 0o644)
	runGit("add", "a.txt")
	runGit("commit", "-m", "init")
	_ = os.WriteFile(filepath.Join(repo, "a.txt"), []byte("two\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "b.txt"), []byte("staged\n"), 0o644)
	runGit("add", "b.txt")
	_ = os.WriteFile(filepath.Join(repo, "c.txt"), []byte("untracked\n"), 0o644)

	detail, ok := ProbeGitPorcelain(repo)
	if !ok {
		t.Fatal("expected ProbeGitPorcelain to succeed")
	}
	if detail.Branch != "main" || detail.Staged != 1 || detail.Modified != 1 || detail.Untracked != 1 || detail.IsWorktree {
		t.Fatalf("unexpected git detail: %+v", detail)
	}
}

func TestFleetCountdownTicksLiveFromResetTime(t *testing.T) {
	t0 := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	swapDir := writeMockAgySwap(t, t0)
	stateDir := t.TempDir()
	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"NO_COLOR":                 "1",
	})

	// Account alex hits low quota with a 2h reset window; saved to fleet.json.
	d1 := &StatusLineData{
		Email:         "alex@example.com",
		TerminalWidth: 142,
		Model:         &ModelInfo{ID: "gemini-pro-orchestrator"},
		ContextWindow: &ContextInfo{ContextWindowSize: 200_000, UsedPercentage: f64Ptr(15)},
		Quota: map[string]QuotaBucket{
			"gemini-5h":     {RemainingFraction: f64Ptr(0.05), ResetInSeconds: i64Ptr(2 * 3600)},
			"gemini-weekly": {RemainingFraction: f64Ptr(0.50), ResetInSeconds: i64Ptr(5 * 86400)},
			"3p-5h":         {RemainingFraction: f64Ptr(1.0)},
		},
	}
	_ = Render(d1, t0, env)

	// Verify persisted fleet.json clears frozen ResetInSeconds when ResetTime is stored.
	raw, err := os.ReadFile(filepath.Join(stateDir, "fleet.json"))
	if err != nil {
		t.Fatalf("expected fleet.json to exist: %v", err)
	}
	var persisted map[string]fleetCacheEntry
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatalf("invalid fleet.json: %v", err)
	}
	b5 := persisted["alex@example.com"].Quota["gemini-5h"]
	if b5.ResetTime == nil || b5.ResetInSeconds != nil {
		t.Fatalf("fleet.json should store ResetTime without frozen ResetInSeconds, got %+v", b5)
	}

	// Simulate legacy fleet.json with a stale frozen ResetInSeconds alongside ResetTime.
	frozen := int64(2 * 3600)
	b5.ResetInSeconds = &frozen
	persisted["alex@example.com"].Quota["gemini-5h"] = b5
	legacyBytes, _ := json.Marshal(persisted)
	if err := os.WriteFile(filepath.Join(stateDir, "fleet.json"), legacyBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// 40 minutes later, switch to sam: alex's countdown must show 1h20m, NOT frozen 2h00m.
	tLater := t0.Add(40 * time.Minute)
	d2 := &StatusLineData{
		Email:         "sam@example.com",
		TerminalWidth: 142,
		Model:         &ModelInfo{ID: "gemini-pro-orchestrator"},
		ContextWindow: &ContextInfo{ContextWindowSize: 200_000, UsedPercentage: f64Ptr(5)},
		Quota: map[string]QuotaBucket{
			"gemini-5h":     {RemainingFraction: f64Ptr(1.0), ResetInSeconds: i64Ptr(18000)},
			"gemini-weekly": {RemainingFraction: f64Ptr(1.0), ResetInSeconds: i64Ptr(604800)},
		},
	}
	rendered := Render(d2, tLater, env)
	if !strings.Contains(rendered, "◷1h20m") {
		t.Fatalf("expected live countdown ◷1h20m for cached reserve account, got:\n%s", rendered)
	}
	if strings.Contains(rendered, "◷2h00m") {
		t.Fatalf("countdown stayed frozen at 2h00m:\n%s", rendered)
	}
}

func TestPreObservationResetTimeNotFalselyResetToFull(t *testing.T) {
	obs := time.Date(2026, 11, 19, 12, 42, 9, 0, time.UTC)
	now := time.Date(2026, 11, 19, 15, 0, 3, 0, time.UTC)

	preObsReset := time.Date(2026, 11, 19, 11, 8, 23, 0, time.UTC).Format(time.RFC3339)
	postObsReset := time.Date(2026, 11, 19, 14, 0, 0, 0, time.UTC).Format(time.RFC3339)

	raw := map[string]QuotaBucket{
		"gemini-5h": {RemainingFraction: f64Ptr(0.08), ResetTime: &preObsReset},
		"3p-5h":     {RemainingFraction: f64Ptr(0.08), ResetTime: &postObsReset},
	}
	norm := normalizeCachedBuckets(raw, obs, true, now)

	if got := bucketRemainingPct(norm["gemini-5h"]); got > 9.0 {
		t.Fatalf("bucket with reset_time before observed_at must NOT reset to 100%%, got %.1f%%", got)
	}
	if got := bucketRemainingPct(norm["3p-5h"]); got < 99.9 {
		t.Fatalf("bucket with reset_time between observed_at and now should reset to 100%%, got %.1f%%", got)
	}
}

func TestFleetStaleIndicator(t *testing.T) {
	now := time.Date(2026, 11, 19, 15, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	stateDir := t.TempDir()

	freshObs := now.Add(-2 * time.Minute).Format(time.RFC3339)
	staleObs := now.Add(-2 * time.Hour).Format(time.RFC3339)
	futureReset := now.Add(3 * time.Hour).Format(time.RFC3339)

	_ = os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"policy":{"min_remaining_pct":10}}`), 0o600)
	accounts := map[string]any{
		"active@example.com": map[string]any{
			"email": "active@example.com", "name": "Active", "secret_ref": "v1",
		},
		"fresh@example.com": map[string]any{
			"email": "fresh@example.com", "name": "Fresh Pro", "secret_ref": "v2",
			"quota_snapshot": map[string]any{
				"observed_at": freshObs,
				"groups": []map[string]any{{
					"id": "gemini", "buckets": []map[string]any{
						{"id": "gemini-5h", "remaining_fraction": 1.0, "reset_at": futureReset, "window": "5h"},
					},
				}},
			},
		},
		"stale@example.com": map[string]any{
			"email": "stale@example.com", "name": "Stale Pro", "secret_ref": "v3",
			"quota_snapshot": map[string]any{
				"observed_at": staleObs,
				"groups": []map[string]any{{
					"id": "gemini", "buckets": []map[string]any{
						{"id": "gemini-5h", "remaining_fraction": 0.85, "reset_at": futureReset, "window": "5h"},
					},
				}},
			},
		},
	}
	b, _ := json.Marshal(accounts)
	_ = os.WriteFile(filepath.Join(dir, "accounts.json"), b, 0o600)

	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             dir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"NO_COLOR":                 "1",
	})
	data := &StatusLineData{
		Email:         "active@example.com",
		TerminalWidth: 142,
		Model:         &ModelInfo{ID: "gemini-pro-orchestrator"},
		ContextWindow: &ContextInfo{ContextWindowSize: 200_000, UsedPercentage: f64Ptr(10)},
		Quota: map[string]QuotaBucket{
			"gemini-5h": {RemainingFraction: f64Ptr(0.80), ResetInSeconds: i64Ptr(3600)},
		},
	}
	rendered := Render(data, now, env)
	lines := strings.Split(rendered, "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d: %q", len(lines), rendered)
	}
	if DisplayWidth(lines[1]) != 142 {
		t.Fatalf("row 2 width mismatch: got %d want 142 (%q)", DisplayWidth(lines[1]), lines[1])
	}
	if !strings.Contains(lines[1], "~85%") {
		t.Fatalf("expected stale indicator ~85%% on stale reserve, got %q", lines[1])
	}
	if strings.Contains(lines[1], "~100%") {
		t.Fatalf("fresh reserve should not carry ~ stale marker, got %q", lines[1])
	}
}

func TestSessionIsolationWriteOnChangeAndTempCleanup(t *testing.T) {
	t0 := time.Date(2026, 11, 19, 15, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	env := envMap(map[string]string{
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"AGY_SWAP_DIR":             filepath.Join(stateDir, "missing-swap"),
		"NO_COLOR":                 "1",
	})

	// Seed an old orphaned legacy tmp-* file and a fresh .tmp. file.
	oldTmp := filepath.Join(stateDir, "tmp-9999999")
	freshTmp := filepath.Join(stateDir, "fleet.json.tmp.99999.1")
	_ = os.WriteFile(oldTmp, []byte(""), 0o600)
	_ = os.WriteFile(freshTmp, []byte(""), 0o600)
	past := time.Now().Add(-5 * time.Minute)
	_ = os.Chtimes(oldTmp, past, past)

	dA := &StatusLineData{
		ConversationID: "conv-a",
		Email:          "alex@example.com",
		TerminalWidth:  120,
		Model:          &ModelInfo{ID: "gemini-pro-orchestrator"},
		ContextWindow:  &ContextInfo{ContextWindowSize: 200_000, CurrentUsage: &CurrentUsageInfo{InputTokens: 10_000}},
		Quota:          map[string]QuotaBucket{"gemini-5h": {RemainingFraction: f64Ptr(0.5), ResetInSeconds: i64Ptr(3600)}},
	}
	dB := &StatusLineData{
		ConversationID: "conv-b",
		Email:          "alex@example.com",
		TerminalWidth:  120,
		Model:          &ModelInfo{ID: "gemini-pro-orchestrator"},
		ContextWindow:  &ContextInfo{ContextWindowSize: 200_000, CurrentUsage: &CurrentUsageInfo{InputTokens: 25_000}},
		Quota:          map[string]QuotaBucket{"gemini-5h": {RemainingFraction: f64Ptr(0.5), ResetInSeconds: i64Ptr(3600)}},
	}

	_ = Render(dA, t0, env)
	_ = Render(dB, t0, env)

	// Old orphaned temp must be swept while fresh temp remains untouched.
	if _, err := os.Stat(oldTmp); !os.IsNotExist(err) {
		t.Fatalf("expected old orphaned tmp file to be swept, err=%v", err)
	}
	if _, err := os.Stat(freshTmp); err != nil {
		t.Fatalf("fresh tmp file should not be removed prematurely: %v", err)
	}

	sessAPath := filepath.Join(stateDir, "sessions", shortHash("conv-a")+".json")
	sessBPath := filepath.Join(stateDir, "sessions", shortHash("conv-b")+".json")
	fleetPath := filepath.Join(stateDir, "fleet.json")

	stA1, err := os.Stat(sessAPath)
	if err != nil {
		t.Fatalf("missing per-session file for conv-a: %v", err)
	}
	if _, statErr := os.Stat(sessBPath); statErr != nil {
		t.Fatalf("missing per-session file for conv-b: %v", statErr)
	}
	stF1, err := os.Stat(fleetPath)
	if err != nil {
		t.Fatalf("missing fleet.json: %v", err)
	}

	// Render again 2 seconds later with unchanged tokens & quota -> ZERO disk rewrites.
	time.Sleep(15 * time.Millisecond)
	_ = Render(dA, t0.Add(2*time.Second), env)

	stA2, _ := os.Stat(sessAPath)
	stF2, _ := os.Stat(fleetPath)
	if !stA2.ModTime().Equal(stA1.ModTime()) {
		t.Fatalf("expected unchanged session render to skip disk write")
	}
	if !stF2.ModTime().Equal(stF1.ModTime()) {
		t.Fatalf("expected unchanged quota render to skip fleet.json rewrite")
	}
}

func TestGitFingerprintInvalidationAndSWR(t *testing.T) {
	repo := t.TempDir()
	stateDir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	_ = os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\n"), 0o644)
	runGit("add", "a.txt")
	runGit("commit", "-m", "init")

	var asyncTriggered []string
	origRefresher := gitAsyncRefresher
	gitAsyncRefresher = func(sd, d string) {
		asyncTriggered = append(asyncTriggered, d)
	}
	defer func() { gitAsyncRefresher = origRefresher }()

	t0 := time.Date(2026, 11, 19, 15, 0, 0, 0, time.UTC)
	data := &StatusLineData{
		Workspace: &WorkspaceInfo{CurrentDir: repo, ProjectDir: repo},
	}

	// Cold probe caches "main".
	g1 := loadGitStatus(data, stateDir, t0, nil)
	if !g1.Probed || g1.Branch != "main" {
		t.Fatalf("expected initial probe on main, got %+v", g1)
	}
	if len(asyncTriggered) != 0 {
		t.Fatalf("cold probe succeeded synchronously; expected 0 async calls, got %d", len(asyncTriggered))
	}

	// Fresh cache hit within 8s idle-clean TTL and matching fingerprint -> 0 async calls (even past 2s).
	g2 := loadGitStatus(data, stateDir, t0.Add(3*time.Second), nil)
	if g2.Branch != "main" || len(asyncTriggered) != 0 {
		t.Fatalf("expected fresh idle-clean cache hit at +3s, got detail=%+v async=%d", g2, len(asyncTriggered))
	}

	// Working agent state lowers TTL to 1s -> +3s triggers SWR immediately.
	data.AgentState = "thinking"
	_ = loadGitStatus(data, stateDir, t0.Add(3*time.Second), nil)
	if len(asyncTriggered) != 1 {
		t.Fatalf("expected active-state 1s TTL to trigger SWR, got async=%d", len(asyncTriggered))
	}
	data.AgentState = "idle"

	// Switch branch -> HEAD fingerprint changes immediately (still well within TTL!).
	runGit("checkout", "-b", "feat/realtime")
	g3 := loadGitStatus(data, stateDir, t0.Add(3100*time.Millisecond), nil)
	if g3.Branch != "feat/realtime" {
		t.Fatalf("expected instant HEAD branch update on frame 0, got %+v", g3)
	}
	if len(asyncTriggered) != 2 {
		t.Fatalf("expected background SWR refresh trigger on fingerprint mismatch, got %d", len(asyncTriggered))
	}

	// Execute locked refresh helper -> subsequent call is fresh with 0 new triggers.
	tRef := t0.Add(3200 * time.Millisecond)
	if ok := RefreshGitCacheLocked(stateDir, repo, tRef); !ok {
		t.Fatal("RefreshGitCacheLocked failed")
	}
	g4 := loadGitStatus(data, stateDir, tRef.Add(200*time.Millisecond), nil)
	if g4.Branch != "feat/realtime" || len(asyncTriggered) != 2 {
		t.Fatalf("expected fresh cache after RefreshGitCacheLocked, got %+v async=%d", g4, len(asyncTriggered))
	}

	// Idle-clean TTL expiry (>8s) returns cached immediately and queues async refresh without blocking.
	g5 := loadGitStatus(data, stateDir, tRef.Add(9*time.Second), nil)
	if g5.Branch != "feat/realtime" || len(asyncTriggered) != 3 {
		t.Fatalf("expected SWR trigger after 8s idle-clean TTL expiry, got %+v async=%d", g5, len(asyncTriggered))
	}

	// Creating a new untracked file in repo root updates dir mtime -> instant fingerprint invalidation within TTL.
	if ok := RefreshGitCacheLocked(stateDir, repo, tRef.Add(10*time.Second)); !ok {
		t.Fatal("RefreshGitCacheLocked clean failed")
	}
	tDir := tRef.Add(10 * time.Second)
	time.Sleep(15 * time.Millisecond)
	_ = os.WriteFile(filepath.Join(repo, "untracked.txt"), []byte("new\n"), 0o644)
	_ = loadGitStatus(data, stateDir, tDir.Add(200*time.Millisecond), nil)
	if len(asyncTriggered) != 4 {
		t.Fatalf("expected repo dir mtime invalidation on new file creation, got async=%d", len(asyncTriggered))
	}

	// Bidirectional VCS.Dirty signal: false -> true and true -> false both invalidate immediately.
	if ok := RefreshGitCacheLocked(stateDir, repo, tDir.Add(300*time.Millisecond)); !ok {
		t.Fatal("RefreshGitCacheLocked dirty failed")
	}
	tDirty := tDir.Add(300 * time.Millisecond)
	// Cached is now Dirty=true; dirty TTL is 1.5s -> +2s triggers SWR, +500ms with VCS.Dirty=false also triggers SWR.
	data.VCS = &VCSInfo{Type: "git", Branch: "feat/realtime", Dirty: false}
	_ = loadGitStatus(data, stateDir, tDirty.Add(500*time.Millisecond), nil)
	if len(asyncTriggered) != 5 {
		t.Fatalf("expected VCS.Dirty true->false mismatch to trigger SWR, got async=%d", len(asyncTriggered))
	}
	data.VCS = nil
	_ = loadGitStatus(data, stateDir, tDirty.Add(2*time.Second), nil)
	if len(asyncTriggered) != 6 {
		t.Fatalf("expected dirty 1.5s TTL expiry to trigger SWR, got async=%d", len(asyncTriggered))
	}

	// Detached HEAD resolves short SHA via # branch.oid without secondary git process.
	runGit("checkout", "--detach")
	det, ok := ProbeGitPorcelain(repo)
	if !ok || !strings.HasPrefix(det.Branch, "@") || len(det.Branch) < 8 {
		t.Fatalf("expected detached HEAD short SHA @xxxxxxx, got ok=%v detail=%+v", ok, det)
	}
}

func TestAllBuiltinThemesWidthAndANSIBalance(t *testing.T) {
	names := BuiltinThemeNames()
	infos := BuiltinThemes()
	if len(names) != 22 || len(infos) != 22 {
		t.Fatalf("expected 22 built-in themes, got names=%d infos=%d", len(names), len(infos))
	}

	now := time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC)
	env := envMap(map[string]string{"TERM": "xterm-256color"})
	for _, name := range names {
		for _, state := range []string{"idle", "thinking"} {
			for _, cols := range []int{142, 96, 52} {
				out := RenderDemo(cols, state, name, false, now, env)
				lines := strings.Split(out, "\n")
				for idx, ln := range lines {
					if w := DisplayWidth(stripANSI(ln)); w > cols {
						t.Fatalf("theme %s (%s @ %d cols) line %d overflowed: %d > %d", name, state, cols, idx+1, w, cols)
					}
					if strings.Count(ln, "\x1b[") != 2*strings.Count(ln, "\x1b[0m") {
						t.Fatalf("theme %s (%s @ %d cols) line %d unbalanced ANSI: %q", name, state, cols, idx+1, ln)
					}
					if name == "terminal" {
						if strings.Contains(ln, "48;2;") || strings.Contains(ln, "38;2;") {
							t.Fatalf("terminal ANSI-16 theme emitted TrueColor sequence: %q", ln)
						}
					}
				}
			}
		}
	}
}

func TestAgyColorSchemeAutoMatchingAndPrecedence(t *testing.T) {
	cases := map[string]string{
		"terminal":                  "terminal",
		"light":                     "github-light",
		"dark":                      "tokyo-night",
		"tokyo night":               "tokyo-night",
		"solarized dark":            "solarized-dark",
		"solarized light":           "solarized-light",
		"colorblind-friendly dark":  "colorblind-dark",
		"colorblind-friendly light": "colorblind-light",
	}
	dir := t.TempDir()
	for scheme, want := range cases {
		p := filepath.Join(dir, "settings.json")
		raw, _ := json.Marshal(map[string]any{
			"nested":      map[string]any{"colorScheme": "dracula"},
			"colorScheme": scheme,
		})
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		got, src := ResolveTheme("", envMap(map[string]string{"AGY_SETTINGS_PATH": p}))
		if got != want || src != "settings.json" {
			t.Fatalf("colorScheme=%q: got (%q, %q), want (%q, %q)", scheme, got, src, want, "settings.json")
		}
	}

	// Precedence: env > saved config > settings.json.
	cfgDir := filepath.Join(dir, "cfg")
	settingsPath := filepath.Join(dir, "settings.json")
	_ = os.WriteFile(settingsPath, []byte(`{"colorScheme":"nord"}`), 0o600)
	env := envMap(map[string]string{
		"AGY_SETTINGS_PATH":         settingsPath,
		"AGY_STATUSLINE_CONFIG_DIR": cfgDir,
	})
	if _, _, err := SaveThemePreference("rose-pine-dawn", env); err != nil {
		t.Fatal(err)
	}
	if got, src := ResolveTheme("", env); got != "rose-pine-dawn" || src != "config" {
		t.Fatalf("expected saved config override, got (%q, %q)", got, src)
	}
	envWithOverride := envMap(map[string]string{
		"AGY_SETTINGS_PATH":         settingsPath,
		"AGY_STATUSLINE_CONFIG_DIR": cfgDir,
		"AGY_STATUSLINE_THEME":      "cyberpunk",
	})
	if got, src := ResolveTheme("", envWithOverride); got != "cyberpunk" || src != "env" {
		t.Fatalf("expected env override, got (%q, %q)", got, src)
	}
}

func TestCompiledSwapCacheHitInvalidationAndCorruptFallback(t *testing.T) {
	now := time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC)
	swapDir := writeMockAgySwap(t, now)
	stateDir := t.TempDir()
	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
	})
	data := &StatusLineData{Email: "alex@example.com"}

	first := LoadAgySwapInfo(data, "gemini", nil, now, env)
	if first.Alias != "Studio Ultra" || first.ReadyReserves != 3 || len(first.Fleet) != 4 {
		t.Fatalf("unexpected initial LoadAgySwapInfo: %+v", first)
	}

	cachePath := filepath.Join(stateDir, "swap-cache.bin")
	binBytes, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("expected swap-cache.bin to be created: %v", err)
	}
	if strings.Contains(string(binBytes), "vault:1") {
		t.Fatalf("swap-cache.bin must never persist raw secret_ref strings")
	}

	// Second call hits binary cache cleanly.
	second := LoadAgySwapInfo(data, "gemini", nil, now, env)
	if second.Alias != first.Alias || second.ReadyReserves != first.ReadyReserves || len(second.Fleet) != len(first.Fleet) {
		t.Fatalf("cache hit mismatch: got %+v want %+v", second, first)
	}

	// Corrupt cache bytes -> falls back cleanly and rewrites valid binary cache.
	if err := os.WriteFile(cachePath, []byte("AGYS\x01\x00corrupted"), 0o600); err != nil {
		t.Fatal(err)
	}
	recovered := LoadAgySwapInfo(data, "gemini", nil, now, env)
	if recovered.Alias != "Studio Ultra" || recovered.ReadyReserves != 3 {
		t.Fatalf("corrupt cache fallback failed: %+v", recovered)
	}

	// Mutating accounts.json (e.g. changing Dev Pro primary quota below min_remaining_pct) invalidates immediately.
	rawAcc, _ := os.ReadFile(filepath.Join(swapDir, "accounts.json"))
	mutated := strings.Replace(string(rawAcc), `"Dev Pro"`, `"Dev Pro Updated"`, 1)
	time.Sleep(15 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(swapDir, "accounts.json"), []byte(mutated), 0o600); err != nil {
		t.Fatal(err)
	}
	updated := LoadAgySwapInfo(data, "gemini", nil, now, env)
	foundUpdated := false
	for _, fv := range updated.Fleet {
		if fv.Alias == "Dev Pro Updated" {
			foundUpdated = true
			break
		}
	}
	if !foundUpdated {
		t.Fatalf("expected accounts.json mutation to invalidate swap-cache.bin, got %+v", updated.Fleet)
	}
}

func TestCompiledSwapCacheMergesQuotaCacheAndBackoff(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	swapDir := t.TempDir()
	stateDir := t.TempDir()
	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
	})

	staleObs := now.Add(-30 * time.Minute).Format(time.RFC3339)
	freshObs := now.Add(-1 * time.Minute).Format(time.RFC3339)
	reset5h := now.Add(3 * time.Hour).Format(time.RFC3339)
	reset7d := now.Add(5 * 24 * time.Hour).Format(time.RFC3339)
	backoffUntil := now.Add(15 * time.Minute).Format(time.RFC3339)

	accounts := map[string]any{
		"active@example.com": map[string]any{"email": "active@example.com", "name": "Active", "secret_ref": "v1"},
		"dev@example.com": map[string]any{
			"email":      "dev@example.com",
			"name":       "Dev",
			"secret_ref": "v2",
			"quota_snapshot": map[string]any{
				"observed_at": staleObs,
				"tier":        "PRO",
				"groups": []map[string]any{{
					"id": "gemini",
					"buckets": []map[string]any{
						{"id": "gemini-5h", "remaining_fraction": 0.25, "reset_at": reset5h, "window": "5h"},
					},
				}},
			},
		},
		"cool@example.com": map[string]any{
			"email":      "cool@example.com",
			"name":       "Cool",
			"secret_ref": "v3",
			"quota_snapshot": map[string]any{
				"observed_at": freshObs,
				"tier":        "ULTRA",
				"groups": []map[string]any{{
					"id": "gemini",
					"buckets": []map[string]any{
						{"id": "gemini-5h", "remaining_fraction": 0.90, "reset_at": reset5h, "window": "5h"},
						{"id": "gemini-weekly", "remaining_fraction": 0.95, "reset_at": reset7d, "window": "weekly"},
					},
				}},
			},
		},
	}
	accBytes, _ := json.Marshal(accounts)
	if err := os.WriteFile(filepath.Join(swapDir, "accounts.json"), accBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	qc := map[string]any{
		"schema": 1,
		"accounts": map[string]any{
			"dev@example.com": map[string]any{
				"observed_at": freshObs,
				"quota_snapshot": map[string]any{
					"observed_at": freshObs,
					"tier":        "ULTRA",
					"groups": []map[string]any{{
						"id": "gemini",
						"buckets": []map[string]any{
							{"id": "gemini-5h", "remaining_fraction": 0.88, "reset_at": reset5h, "window": "5h"},
							{"id": "gemini-weekly", "remaining_fraction": 0.92, "reset_at": reset7d, "window": "weekly"},
						},
					}},
				},
			},
			"cool@example.com": map[string]any{
				"backoff_until": backoffUntil,
			},
		},
	}
	qcBytes, _ := json.Marshal(qc)
	if err := os.WriteFile(filepath.Join(swapDir, "quota-cache.json"), qcBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	info := LoadAgySwapInfo(&StatusLineData{Email: "active@example.com"}, "gemini", nil, now, env)
	if len(info.Fleet) != 2 {
		t.Fatalf("expected 2 reserve accounts, got %+v", info.Fleet)
	}
	var dev, cool FleetAccountView
	for _, fv := range info.Fleet {
		switch fv.Email {
		case "dev@example.com":
			dev = fv
		case "cool@example.com":
			cool = fv
		}
	}
	if dev.Status != "ready" || dev.Tier != "ULTRA" || int(dev.PrimaryPct+0.5) != 88 || dev.Stale {
		t.Fatalf("expected fresher quota-cache.json snapshot for dev (ULTRA 88%% ready fresh), got %+v", dev)
	}
	if cool.Status != "cooldown" || cool.WaitSeconds <= 0 {
		t.Fatalf("expected backoff_until in quota-cache.json to mark cool as cooldown, got %+v", cool)
	}
}

func TestStreamingTokenDeltaAccumulation(t *testing.T) {
	t0 := time.Date(2026, 11, 19, 15, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	env := envMap(map[string]string{
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"AGY_SWAP_DIR":             filepath.Join(stateDir, "no-swap"),
		"NO_COLOR":                 "1",
	})
	makePayload := func(tokens int) *StatusLineData {
		return &StatusLineData{
			ConversationID: "conv-stream",
			TerminalWidth:  142,
			Model:          &ModelInfo{ID: "gemini-pro-orchestrator"},
			ContextWindow: &ContextInfo{
				ContextWindowSize: 200_000,
				CurrentUsage:      &CurrentUsageInfo{InputTokens: tokens},
			},
			Quota: map[string]QuotaBucket{"gemini-5h": {RemainingFraction: f64Ptr(0.8), ResetInSeconds: i64Ptr(3600)}},
		}
	}

	_ = Render(makePayload(10_000), t0, env)
	sessPath := filepath.Join(stateDir, "sessions", shortHash("conv-stream")+".json")
	st0, err := os.Stat(sessPath)
	if err != nil {
		t.Fatal(err)
	}

	// Small increments (+200, then +250 = +450 < 500) must NOT write to disk yet.
	time.Sleep(15 * time.Millisecond)
	r1 := Render(makePayload(10_200), t0.Add(1*time.Second), env)
	st1, _ := os.Stat(sessPath)
	if !st1.ModTime().Equal(st0.ModTime()) || strings.Contains(r1, "+") {
		t.Fatalf("expected 0 disk writes and no delta badge below +500, got out=%q", r1)
	}

	time.Sleep(15 * time.Millisecond)
	r2 := Render(makePayload(10_450), t0.Add(2*time.Second), env)
	st2, _ := os.Stat(sessPath)
	if !st2.ModTime().Equal(st0.ModTime()) || strings.Contains(r2, "+") {
		t.Fatalf("expected 0 disk writes at +450 cumulative, got out=%q", r2)
	}

	// +300 pushes cumulative delta to +750 (>= 500) -> writes once and shows +750.
	r3 := Render(makePayload(10_750), t0.Add(3*time.Second), env)
	if !strings.Contains(r3, "+750") {
		t.Fatalf("expected accumulated +750 delta badge, got %q", r3)
	}

	// Another +550 during active burst accumulates to +1300 (+1k).
	r4 := Render(makePayload(11_300), t0.Add(4*time.Second), env)
	if !strings.Contains(r4, "+1k") {
		t.Fatalf("expected accumulated +1k delta badge during active burst, got %q", r4)
	}

	// Compaction drop clears delta cleanly.
	r5 := Render(makePayload(4_000), t0.Add(5*time.Second), env)
	if strings.Contains(r5, "+1k") || strings.Contains(r5, "+750") {
		t.Fatalf("expected compaction reset to clear delta badge, got %q", r5)
	}
}

func TestSubMinuteLiveCountdown(t *testing.T) {
	now := time.Date(2026, 11, 19, 15, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	env := envMap(map[string]string{
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"AGY_SWAP_DIR":             filepath.Join(stateDir, "no-swap"),
		"NO_COLOR":                 "1",
	})
	data := &StatusLineData{
		ConversationID: "conv-sec",
		TerminalWidth:  120,
		Model:          &ModelInfo{ID: "gemini-pro-orchestrator"},
		ContextWindow:  &ContextInfo{ContextWindowSize: 200_000, UsedPercentage: f64Ptr(10)},
		Quota: map[string]QuotaBucket{
			"gemini-5h": {RemainingFraction: f64Ptr(0.50), ResetInSeconds: i64Ptr(42)},
		},
	}
	out := Render(data, now, env)
	if !strings.Contains(out, "↻42s") {
		t.Fatalf("expected live sub-minute countdown ↻42s, got %q", out)
	}
	if strings.Contains(out, "<1m") {
		t.Fatalf("did not expect static <1m fallback, got %q", out)
	}
}

func BenchmarkRender(b *testing.B) {
	now := time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC)
	dir := b.TempDir()
	stateDir := b.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"schema":1,"policy":{"min_remaining_pct":10}}`), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "accounts.json"), []byte(`{
		"alex@example.com":{"email":"alex@example.com","name":"Studio Ultra","secret_ref":"v1"},
		"sam@example.com":{"email":"sam@example.com","name":"Dev Pro","secret_ref":"v2","quota_snapshot":{"groups":[{"id":"gemini","buckets":[{"id":"gemini-5h","remaining_fraction":1.0,"window":"5h"}]}]}}
	}`), 0o600)

	data := &StatusLineData{
		ConversationID: "bench",
		Email:          "alex@example.com",
		TerminalWidth:  142,
		AgentState:     "thinking",
		Model:          &ModelInfo{ID: "gemini-pro-orchestrator", DisplayName: "Orchestrator (Carbon)"},
		VCS:            &VCSInfo{Type: "git", Branch: "main", Dirty: false},
		ContextWindow:  &ContextInfo{ContextWindowSize: 1_000_000, UsedPercentage: f64Ptr(28)},
		Quota: map[string]QuotaBucket{
			"gemini-5h":     {RemainingFraction: f64Ptr(0.09), ResetInSeconds: i64Ptr(7440)},
			"gemini-weekly": {RemainingFraction: f64Ptr(0.47), ResetInSeconds: i64Ptr(558000)},
			"3p-5h":         {RemainingFraction: f64Ptr(1.0)},
		},
	}
	env := envMap(map[string]string{"AGY_SWAP_DIR": dir, "AGY_STATUSLINE_STATE_DIR": stateDir, "TERM": "xterm-256color"})

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Render(data, now, env)
	}
}

func BenchmarkRenderWarmFull(b *testing.B) {
	now := time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC)
	swapDir := b.TempDir()
	stateDir := b.TempDir()
	settingsDir := b.TempDir()
	settingsPath := filepath.Join(settingsDir, "settings.json")
	_ = os.WriteFile(settingsPath, []byte(`{"colorScheme":"tokyo night"}`), 0o600)

	_ = os.WriteFile(filepath.Join(swapDir, "config.json"), []byte(`{"schema":1,"policy":{"min_remaining_pct":10}}`), 0o600)
	obs := now.Add(-1 * time.Minute).Format(time.RFC3339)
	rst5 := now.Add(2 * time.Hour).Format(time.RFC3339)
	rst7 := now.Add(5 * 24 * time.Hour).Format(time.RFC3339)
	accounts := map[string]any{
		"alex@example.com":   map[string]any{"email": "alex@example.com", "name": "Studio Ultra", "secret_ref": "v1"},
		"sam@example.com":    map[string]any{"email": "sam@example.com", "name": "Dev Pro", "secret_ref": "v2", "quota_snapshot": map[string]any{"observed_at": obs, "tier": "PRO", "groups": []map[string]any{{"id": "gemini", "buckets": []map[string]any{{"id": "gemini-5h", "remaining_fraction": 1.0, "reset_at": rst5}, {"id": "gemini-weekly", "remaining_fraction": 1.0, "reset_at": rst7}}}}}},
		"riley@example.com":  map[string]any{"email": "riley@example.com", "name": "Ship Pro", "secret_ref": "v3", "quota_snapshot": map[string]any{"observed_at": obs, "tier": "PRO", "groups": []map[string]any{{"id": "gemini", "buckets": []map[string]any{{"id": "gemini-5h", "remaining_fraction": 0.9, "reset_at": rst5}}}}}},
		"morgan@example.com": map[string]any{"email": "morgan@example.com", "name": "Build Pro", "secret_ref": "v4", "quota_snapshot": map[string]any{"observed_at": obs, "tier": "PRO", "groups": []map[string]any{{"id": "gemini", "buckets": []map[string]any{{"id": "gemini-5h", "remaining_fraction": 0.8, "reset_at": rst5}}}}}},
		"jordan@example.com": map[string]any{"email": "jordan@example.com", "name": "Lab Ultra", "secret_ref": "v5", "quota_snapshot": map[string]any{"observed_at": obs, "tier": "ULTRA", "groups": []map[string]any{{"id": "gemini", "buckets": []map[string]any{{"id": "gemini-5h", "remaining_fraction": 0.05, "reset_at": rst5}}}}}},
	}
	accRaw, _ := json.Marshal(accounts)
	_ = os.WriteFile(filepath.Join(swapDir, "accounts.json"), accRaw, 0o600)

	data := &StatusLineData{
		ConversationID:    "bench-full",
		ConversationTitle: "Full Cockpit",
		Email:             "alex@example.com",
		TerminalWidth:     142,
		AgentState:        "thinking",
		Model:             &ModelInfo{ID: "gemini-pro-orchestrator", DisplayName: "Orchestrator (Carbon)"},
		VCS:               &VCSInfo{Type: "git", Branch: "main", Dirty: false},
		ContextWindow: &ContextInfo{
			ContextWindowSize: 1_000_000,
			UsedPercentage:    f64Ptr(28),
			CurrentUsage:      &CurrentUsageInfo{InputTokens: 40_000, CacheReadInputTokens: 214_000},
		},
		Quota: map[string]QuotaBucket{
			"gemini-5h":     {RemainingFraction: f64Ptr(0.09), ResetInSeconds: i64Ptr(7440)},
			"gemini-weekly": {RemainingFraction: f64Ptr(0.47), ResetInSeconds: i64Ptr(558000)},
			"3p-5h":         {RemainingFraction: f64Ptr(1.0)},
		},
		Cost: &CostInfo{TotalUSD: 0.42},
	}
	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"AGY_SETTINGS_PATH":        settingsPath,
		"TERM":                     "xterm-256color",
	})
	// Warm up swap-cache.bin, fleet.json, and sessions/ cache once.
	_ = Render(data, now, env)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Render(data, now, env)
	}
}

func TestHUDSwapCacheSupersedesStaleAuto429Limits(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 49, 0, 0, time.UTC)
	swapDir := t.TempDir()
	stateDir := t.TempDir()

	writeJSON := func(path string, v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeJSON(filepath.Join(swapDir, "config.json"), map[string]any{
		"policy": map[string]any{"min_remaining_pct": 10},
	})
	// tase10 has a 48h-old auto429:gemini limit while quota-cache.json shows 100% Gemini.
	// tase09 is active; fresh429 has a 5m-old auto429:gemini limit (must stay on cooldown).
	writeJSON(filepath.Join(swapDir, "accounts.json"), map[string]any{
		"tase09@example.com": map[string]any{
			"email":      "tase09@example.com",
			"name":       "Active",
			"secret_ref": "vault:1",
		},
		"tase10@example.com": map[string]any{
			"email":      "tase10@example.com",
			"name":       "Tase 10",
			"secret_ref": "vault:2",
			"quota_limits": map[string]any{
				"auto429:gemini": map[string]any{
					"family":      "gemini",
					"model":       "rate limit (429)",
					"observed_at": now.Add(-48 * time.Hour).Format(time.RFC3339),
					"reset_at":    now.Add(71 * time.Hour).Format(time.RFC3339),
					"source":      "auto_429",
				},
				"auto429:claude": map[string]any{
					"family":      "claude",
					"model":       "Claude Sonnet",
					"observed_at": now.Add(-48 * time.Hour).Format(time.RFC3339),
					"reset_at":    now.Add(71 * time.Hour).Format(time.RFC3339),
					"source":      "auto_429",
				},
			},
		},
		"fresh429@example.com": map[string]any{
			"email":      "fresh429@example.com",
			"name":       "Fresh 429",
			"secret_ref": "vault:3",
			"quota_limits": map[string]any{
				"auto429:gemini": map[string]any{
					"family":      "gemini",
					"model":       "rate limit (429)",
					"observed_at": now.Add(-5 * time.Minute).Format(time.RFC3339),
					"reset_at":    now.Add(15 * time.Minute).Format(time.RFC3339),
					"source":      "auto_429",
				},
			},
		},
	})
	snap100 := func(obs time.Time, thirdPartyFrac float64) map[string]any {
		return map[string]any{
			"observed_at": obs.Format(time.RFC3339),
			"tier":        map[string]any{"id": "g1-ultra-tier", "name": "Google AI Ultra"},
			"groups": []any{
				map[string]any{
					"id": "gemini",
					"buckets": []any{
						map[string]any{"id": "gemini-5h", "remaining_fraction": 1.0, "window": "5h", "reset_at": obs.Add(5 * time.Hour).Format(time.RFC3339)},
						map[string]any{"id": "gemini-weekly", "remaining_fraction": 1.0, "window": "weekly", "reset_at": obs.Add(7 * 24 * time.Hour).Format(time.RFC3339)},
					},
				},
				map[string]any{
					"id": "third_party",
					"buckets": []any{
						map[string]any{"id": "3p-weekly", "remaining_fraction": thirdPartyFrac, "window": "weekly", "reset_at": obs.Add(3 * 24 * time.Hour).Format(time.RFC3339)},
					},
				},
			},
		}
	}
	writeJSON(filepath.Join(swapDir, "quota-cache.json"), map[string]any{
		"schema": 1,
		"accounts": map[string]any{
			"tase10@example.com":   map[string]any{"quota_snapshot": snap100(now.Add(-10*time.Minute), 0.0)},
			"fresh429@example.com": map[string]any{"quota_snapshot": snap100(now.Add(-1*time.Minute), 0.0)},
		},
	})

	// Seed an obsolete swapCacheVersion=2 cache file to ensure v3 invalidates it.
	_ = os.WriteFile(filepath.Join(stateDir, "swap-cache.bin"), []byte("AGYS\x02\x00stale"), 0o600)

	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
	})
	info := LoadAgySwapInfo(&StatusLineData{Email: "tase09@example.com"}, "gemini", nil, now, env)
	byEmail := make(map[string]FleetAccountView, len(info.Fleet))
	for _, fv := range info.Fleet {
		byEmail[fv.Email] = fv
	}
	if got := byEmail["tase10@example.com"].Status; got != "ready" {
		t.Fatalf("expected stale gemini auto_429 on tase10 to be superseded in HUD (status=ready), got %+v", byEmail["tase10@example.com"])
	}
	if got := byEmail["fresh429@example.com"]; got.Status != "cooldown" || got.WaitSeconds != 900 {
		t.Fatalf("expected fresh (<15m) auto_429 on fresh429 to remain cooldown with 900s wait in HUD, got %+v", got)
	}
	info3p := LoadAgySwapInfo(&StatusLineData{Email: "tase09@example.com"}, "3p", nil, now, env)
	for _, fv := range info3p.Fleet {
		if fv.Email == "tase10@example.com" && (fv.Status != "partial" || fv.WaitSeconds <= 0) {
			t.Fatalf("expected exhausted 3p auto_429 on tase10 to block 3p with WaitSeconds>0 while gemini is ready (partial), got %+v", fv)
		}
	}
}

func TestHUDTrialTierAndModelCatalogCompatibility(t *testing.T) {
	now := time.Date(2026, 12, 9, 2, 15, 0, 0, time.UTC)

	if got := parseTierLabel("Google AI Pro · Trial"); got != "PRO·TRIAL" {
		t.Fatalf("parseTierLabel(Google AI Pro · Trial) = %q, want PRO·TRIAL", got)
	}
	if got := parseTierLabel(map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro · Trial", "paid": false, "trial": true}); got != "PRO·TRIAL" {
		t.Fatalf("parseTierLabel(trial map) = %q, want PRO·TRIAL", got)
	}

	// Paid tiers (ULTRA 60%, PRO 80%) must sort ahead of PRO·TRIAL 100% among ready reserves.
	fleet := []FleetAccountView{
		{Email: "trial@example.com", Alias: "Tase 05", Tier: "PRO·TRIAL", Status: "ready", PrimaryPct: 100},
		{Email: "ultra@example.com", Alias: "TasKy FLow", Tier: "ULTRA", Status: "ready", PrimaryPct: 60},
		{Email: "pro@example.com", Alias: "Akalak", Tier: "PRO", Status: "ready", PrimaryPct: 80},
	}
	sortFleetAccounts(fleet)
	if fleet[0].Email != "pro@example.com" || fleet[1].Email != "ultra@example.com" || fleet[2].Email != "trial@example.com" {
		t.Fatalf("sortFleetAccounts allowed PRO·TRIAL to outrank paid Pro/Ultra: %+v", fleet)
	}

	swapDir := t.TempDir()
	stateDir := t.TempDir()
	writeJSON := func(path string, v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	obs := now.Add(-2 * time.Minute).Format(time.RFC3339)
	reset5h := now.Add(4 * time.Hour).Format(time.RFC3339)
	reset7d := now.Add(6 * 24 * time.Hour).Format(time.RFC3339)

	writeJSON(filepath.Join(swapDir, "config.json"), map[string]any{
		"policy": map[string]any{"min_remaining_pct": 10},
	})
	writeJSON(filepath.Join(swapDir, "accounts.json"), map[string]any{
		"ultra@example.com": map[string]any{
			"email":      "ultra@example.com",
			"name":       "Active Ultra",
			"secret_ref": "v1",
		},
		"tase05@example.com": map[string]any{
			"email":      "tase05@example.com",
			"name":       "Tase 05",
			"secret_ref": "v2",
			"quota_snapshot": map[string]any{
				"observed_at": obs,
				"tier": map[string]any{
					"id":    "g1-pro-tier",
					"name":  "Google AI Pro · Trial",
					"paid":  false,
					"trial": true,
				},
				"models": map[string]any{
					"observed_at": obs,
					"available":   []string{"gemini-4-hydrogen-high", "gemini-3-flash"},
					"disabled":    []string{"gemini-4-neon", "gemini-4-carbon", "claude-opus-5-5"},
				},
				"groups": []map[string]any{{
					"id": "gemini",
					"buckets": []map[string]any{
						{"id": "gemini-5h", "remaining_fraction": 1.0, "reset_at": reset5h, "window": "5h"},
						{"id": "gemini-weekly", "remaining_fraction": 1.0, "reset_at": reset7d, "window": "weekly"},
					},
				}},
			},
		},
	})

	// Seed an obsolete swapCacheVersion=3 cache file to ensure v4 invalidates it.
	if err := os.WriteFile(filepath.Join(stateDir, "swap-cache.bin"), []byte("AGYS\x03\x00stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
	})

	// Running Orchestrator (Neon): Tase 05 does not support Neon/Orchestrator, so it must be partial (not ready).
	info := LoadAgySwapInfo(&StatusLineData{
		Email: "ultra@example.com",
		Model: &ModelInfo{ID: "gemini-pro-orchestrator-neon", DisplayName: "Orchestrator (Neon)"},
	}, "gemini", nil, now, env)
	if info.ReadyReserves != 0 || bestReadyAccount(info) != nil {
		t.Fatalf("incompatible Trial account counted as ready reserve: info=%+v", info)
	}
	if len(info.Fleet) != 1 || info.Fleet[0].Status != "partial" || info.Fleet[0].Tier != "PRO·TRIAL" {
		t.Fatalf("Tase 05 fleet view on Neon = %+v, want status=partial tier=PRO·TRIAL", info.Fleet)
	}

	// Second load hits encoded v4 swap-cache.bin and must preserve AvailableModels/DisabledModels cleanly.
	infoCached := LoadAgySwapInfo(&StatusLineData{
		Email: "ultra@example.com",
		Model: &ModelInfo{ID: "gemini-pro-orchestrator-neon", DisplayName: "Orchestrator (Neon)"},
	}, "gemini", nil, now, env)
	if len(infoCached.Fleet) != 1 || infoCached.Fleet[0].Status != "partial" || infoCached.ReadyReserves != 0 {
		t.Fatalf("v4 swap-cache.bin did not preserve model catalog incompatibility: %+v", infoCached)
	}

	// Running on 3p family: Tase 05 lacks 3p bucket but has 100% Gemini, so Status should be partial (clickable), not unavailable.
	info3p := LoadAgySwapInfo(&StatusLineData{
		Email: "ultra@example.com",
		Model: &ModelInfo{ID: "claude-opus-5-5-high", DisplayName: "Claude Opus 5.5"},
	}, "3p", nil, now, env)
	if len(info3p.Fleet) != 1 || info3p.Fleet[0].Status != "partial" {
		t.Fatalf("Tase 05 fleet view on 3p = %+v, want status=partial", info3p.Fleet)
	}
}

package app

import (
	"reflect"
	"strings"
	"testing"
)

func TestHandoffModesAndLanguageCarryOver(t *testing.T) {
	t.Run("detectSlashCommandToken parses real commands and ignores synthetic or non-prefix tokens", func(t *testing.T) {
		cases := []struct {
			name string
			in   string
			want []string
		}{
			{
				name: "single goal",
				in:   "/goal finish v3 continuity",
				want: []string{"/goal"},
			},
			{
				name: "multiple stacked leading modes deduplicated",
				in:   "/PLAN /goal /boost /goal ship everything",
				want: []string{"/plan", "/goal", "/boost"},
			},
			{
				name: "planning and teamwork",
				in:   "/planning /teamwork refactor auth",
				want: []string{"/planning", "/teamwork"},
			},
			{
				name: "fast mode toggle",
				in:   "/fast implement now",
				want: []string{"/fast"},
			},
			{
				name: "near-miss slash tokens rejected",
				in:   "/faster /planner /goals /swarming",
				want: nil,
			},
			{
				name: "leading unix path stops scan",
				in:   "/Users/dev/project/main.go /goal fix bug",
				want: nil,
			},
			{
				name: "synthetic auto-swap prompt ignored even with leading slash",
				in:   "/swarm Session auto-swapped due to quota. Read /tmp/h.md immediately and continue the in-progress task.",
				want: nil,
			},
			{
				name: "synthetic same-account restart prompt ignored",
				in:   "Session restarted on the same account. (1) Call swarm{action:\"status\"}.",
				want: nil,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := detectSlashCommandToken(tc.in)
				if !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("detectSlashCommandToken(%q) = %v, want %v", tc.in, got, tc.want)
				}
			})
		}
	})

	t.Run("updateModeStateFromText tracks sticky plan/fast toggles and deduplicated modes", func(t *testing.T) {
		var st handoffModeState
		updateModeStateFromText(&st, "/planning /goal build phase 2B")
		if !st.PlanModeActive {
			t.Fatal("expected PlanModeActive=true after /planning")
		}
		if !reflect.DeepEqual(st.ActiveSlashModes, []string{"/goal"}) {
			t.Fatalf("ActiveSlashModes = %v, want [/goal]", st.ActiveSlashModes)
		}
		if st.LastRealUserPrompt != "/planning /goal build phase 2B" {
			t.Fatalf("LastRealUserPrompt = %q", st.LastRealUserPrompt)
		}

		// Bare /fast turns plan mode off without clobbering LastRealUserPrompt.
		updateModeStateFromText(&st, "/fast")
		if st.PlanModeActive {
			t.Fatal("expected PlanModeActive=false after /fast")
		}
		if st.LastRealUserPrompt != "/planning /goal build phase 2B" {
			t.Fatalf("bare /fast clobbered LastRealUserPrompt: %q", st.LastRealUserPrompt)
		}

		// /plan turns plan mode back on, /swarm & /boost recorded once, synthetic ignored.
		updateModeStateFromText(&st, "/plan /swarm /boost /goal coordinate workers")
		updateModeStateFromText(&st, "/fast Session auto-swapped due to quota. Read /tmp/h.md immediately.")
		if !st.PlanModeActive {
			t.Fatal("synthetic /fast must not flip PlanModeActive off")
		}
		wantModes := []string{"/goal", "/swarm", "/boost"}
		if !reflect.DeepEqual(st.ActiveSlashModes, wantModes) {
			t.Fatalf("ActiveSlashModes = %v, want %v", st.ActiveSlashModes, wantModes)
		}
		if st.LastRealUserPrompt != "/plan /swarm /boost /goal coordinate workers" {
			t.Fatalf("unexpected LastRealUserPrompt: %q", st.LastRealUserPrompt)
		}
	})

	t.Run("detectUserLanguage detects Thai and other scripts while stripping code, backticks, URLs, and synthetic turns", func(t *testing.T) {
		thaiTurns := []handoffTurn{
			{role: "user", text: "ช่วยแก้ `internal/app/handoff_brief.go` ให้รองรับ v3.0 ด้วยครับ"},
			{role: "assistant", text: "Working on it."},
			{role: "user", text: "Session auto-swapped due to quota. Read /tmp/h.md immediately."},
		}
		gotThai := detectUserLanguage(thaiTurns)
		const wantThai = "Thai (ภาษาไทย) — keep code/technical terms in English"
		if gotThai != wantThai {
			t.Fatalf("detectUserLanguage(thai) = %q, want %q", gotThai, wantThai)
		}

		// Thai inside fenced code block, inline backticks, or URLs must NOT trigger Thai detection.
		englishWithThaiCode := []handoffTurn{
			{role: "user", text: "Fix parser for `ภาษาไทยทดสอบ` and https://example.com/ภาษาไทย\n```go\nconst sample = \"ทดสอบภาษาไทยในโค้ด\"\n```\nKeep tests green."},
		}
		if got := detectUserLanguage(englishWithThaiCode); got != "" {
			t.Fatalf("expected empty language for English prompt with Thai only in code/backticks/URL, got %q", got)
		}

		// Only the last 3 real user turns are inspected.
		shiftedToEnglish := []handoffTurn{
			{role: "user", text: "สวัสดีครับ ช่วยดูโค้ดให้หน่อย"},
			{role: "user", text: "Please switch to English now."},
			{role: "user", text: "Update the unit tests in handoff_chain_test.go."},
			{role: "user", text: "Verify gofmt and static review."},
		}
		if got := detectUserLanguage(shiftedToEnglish); got != "" {
			t.Fatalf("expected empty language when last 3 real user turns are English, got %q", got)
		}

		// Japanese (Kana + Kanji), Korean, Chinese detection.
		if got := detectUserLanguage([]handoffTurn{{role: "user", text: "テストを修正してください"}}); !strings.HasPrefix(got, "Japanese") {
			t.Fatalf("expected Japanese detection, got %q", got)
		}
		if got := detectUserLanguage([]handoffTurn{{role: "user", text: "핸드오프 버그를 수정해 주세요"}}); !strings.HasPrefix(got, "Korean") {
			t.Fatalf("expected Korean detection, got %q", got)
		}
		if got := detectUserLanguage([]handoffTurn{{role: "user", text: "请修复交接链路中的测试问题"}}); !strings.HasPrefix(got, "Chinese") {
			t.Fatalf("expected Chinese detection, got %q", got)
		}
	})

	t.Run("selectRelaunchSlashPrefix enforces activeWork, priority, and paid-tier gating", func(t *testing.T) {
		allModes := handoffModeState{ActiveSlashModes: []string{"/goal", "/boost", "/teamwork", "/swarm"}}

		// Idle session must NEVER get a slash prefix.
		if got := selectRelaunchSlashPrefix(allModes, 3, false, true); got != "" {
			t.Fatalf("idle session got slash prefix %q, want empty", got)
		}

		// Paid target priority: /swarm (unfinished >= 1) > /teamwork > /boost > /goal.
		if got := selectRelaunchSlashPrefix(allModes, 2, true, true); got != "/swarm " {
			t.Fatalf("got %q, want /swarm ", got)
		}
		if got := selectRelaunchSlashPrefix(allModes, 0, true, true); got != "/teamwork " {
			t.Fatalf("unfinishedWorkers=0 should fall through to /teamwork, got %q", got)
		}
		if got := selectRelaunchSlashPrefix(handoffModeState{ActiveSlashModes: []string{"/goal", "/boost"}}, 0, true, true); got != "/boost " {
			t.Fatalf("got %q, want /boost ", got)
		}
		if got := selectRelaunchSlashPrefix(handoffModeState{ActiveSlashModes: []string{"/goal"}}, 0, true, true); got != "/goal " {
			t.Fatalf("got %q, want /goal ", got)
		}

		// Non-paid target downgrades /swarm, /teamwork, /boost -> falls back to /goal if active, else "".
		if got := selectRelaunchSlashPrefix(allModes, 2, true, false); got != "/goal " {
			t.Fatalf("non-paid target with /goal fallback got %q, want /goal ", got)
		}
		paidOnly := handoffModeState{ActiveSlashModes: []string{"/swarm", "/teamwork", "/boost"}}
		if got := selectRelaunchSlashPrefix(paidOnly, 2, true, false); got != "" {
			t.Fatalf("non-paid target without /goal got %q, want empty", got)
		}
	})

	t.Run("renderSessionModeHeader lists primary, secondary, plan mode, language, and paid downgrade note", func(t *testing.T) {
		state := handoffModeState{
			PlanModeActive:   true,
			ActiveSlashModes: []string{"/swarm", "/boost", "/goal"},
			UserLanguage:     "Thai (ภาษาไทย) — keep code/technical terms in English",
		}
		paidHdr := renderSessionModeHeader(state, "/swarm ", true)
		for _, want := range []string{
			"## Session Mode & Language",
			"Primary Slash Mode: `/swarm`",
			"Secondary Active Modes: `/boost`, `/goal`",
			"Plan Mode: active (`--mode plan`)",
			"Thai (ภาษาไทย)",
		} {
			if !strings.Contains(paidHdr, want) {
				t.Fatalf("paid mode header missing %q:\n%s", want, paidHdr)
			}
		}
		if strings.Contains(paidHdr, "Paid-Tier Downgrade") {
			t.Fatalf("paid target should not emit Paid-Tier Downgrade:\n%s", paidHdr)
		}

		freeHdr := renderSessionModeHeader(state, "/goal ", false)
		for _, want := range []string{
			"Primary Slash Mode: `/goal`",
			"Paid-Tier Downgrade:",
			"`/swarm`",
			"`/boost`",
		} {
			if !strings.Contains(freeHdr, want) {
				t.Fatalf("non-paid mode header missing %q:\n%s", want, freeHdr)
			}
		}
	})

	t.Run("withModeFlag and buildHandoffRelaunchArgsForHints inject --mode plan, slashPrefix, and language cleanly", func(t *testing.T) {
		gotMode := withModeFlag([]string{"--model", "gemini-4-neon-xhigh", "--mode", "auto", "--", "pos"}, "plan")
		wantMode := []string{"--model", "gemini-4-neon-xhigh", "--mode", "plan", "--", "pos"}
		if !reflect.DeepEqual(gotMode, wantMode) {
			t.Fatalf("withModeFlag = %v, want %v", gotMode, wantMode)
		}
		if extracted := extractModeFlagFromArgs([]string{"--mode=plan", "--", "--mode", "fast"}); extracted != "plan" {
			t.Fatalf("extractModeFlagFromArgs = %q, want plan", extracted)
		}

		modeState := handoffModeState{
			PlanModeActive:   true,
			ActiveSlashModes: []string{"/goal"},
			UserLanguage:     "Thai (ภาษาไทย) — keep code/technical terms in English",
		}

		// Clean-summary + active work: injects --mode plan, leading /goal, and Respond in Thai.
		activeClean := buildHandoffRelaunchArgsForHints(
			[]string{"--model", "gemini-4-neon-xhigh", "--mode=auto"},
			"clean-summary",
			"/tmp/handoff.md",
			"conv-1",
			"Session auto-swapped due to quota. Read /tmp/handoff.md immediately and continue the in-progress task.",
			false,
			modeState,
			"/goal ",
		)
		joined := strings.Join(activeClean, " ")
		for _, want := range []string{
			"--mode plan",
			"-i /goal Session auto-swapped due to quota.",
			"Respond in Thai (ภาษาไทย) — keep code/technical terms in English.",
		} {
			if !strings.Contains(joined, want) {
				t.Fatalf("active clean relaunch missing %q: %v", want, activeClean)
			}
		}

		// Clean-summary + idle readiness prompt: NEVER prepends slashPrefix.
		idleClean := buildHandoffRelaunchArgsForHints(
			[]string{"--model", "gemini-4-neon-xhigh"},
			"clean-summary",
			"/tmp/handoff.md",
			"conv-1",
			"Session auto-swapped due to quota. Read /tmp/handoff.md to load context; otherwise confirm readiness in one line and wait.",
			false,
			modeState,
			"/goal ",
		)
		if strings.Contains(strings.Join(idleClean, " "), "-i /goal ") {
			t.Fatalf("idle clean relaunch must not prepend slashPrefix: %v", idleClean)
		}

		// Resume mode: NEVER prepends slashPrefix even if passed.
		resumeArgs := buildHandoffRelaunchArgsForHints(
			[]string{"--model", "gemini-4-neon-xhigh"},
			"resume",
			"/tmp/handoff.md",
			"conv-1",
			"Session restarted. Continue.",
			false,
			modeState,
			"/swarm ",
		)
		joinedResume := strings.Join(resumeArgs, " ")
		if strings.Contains(joinedResume, "/swarm") {
			t.Fatalf("resume relaunch must not prepend slashPrefix: %v", resumeArgs)
		}
		if !strings.Contains(joinedResume, "--resume conv-1") || !strings.Contains(joinedResume, "Respond in Thai") {
			t.Fatalf("resume relaunch missing --resume or language directive: %v", resumeArgs)
		}
	})
}

func TestSameAccountResumeSwarmRevivePrompt(t *testing.T) {
	hints := sessionResumeReviveHints{
		SwarmActive:           true,
		CoordLastReadSeq:      37,
		MonitorName:           "monitor",
		UnfinishedWorkers:     []string{"modes-chain", "swarm-worktree"},
		AliveSubagents:        2,
		InterruptedTasks:      1,
		DirtyWorktreeBranches: []string{"swarm-worker-a-1234", "swarm-worker-b-5678"},
		UndeliveredCount:      4,
	}
	lang := "Thai (ภาษาไทย) — keep code/technical terms in English"

	prompt := buildSameAccountResumeRevivePrompt(hints, lang)
	for _, want := range []string{
		`swarm{action:"status"}`,
		`read_board{since:37}`,
		`@monitor resume`,
		`@modes-chain`,
		`@swarm-worktree`,
		`without calling kill or re-adding`,
		`2 previously active subagent(s)`,
		`1 interrupted background task(s)`,
		`swarm-worker-a-1234`,
		`swarm-worker-b-5678`,
		`4 undelivered message(s)`,
		`Respond in ` + lang + `.`,
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("revive prompt missing %q:\n%s", want, prompt)
		}
	}

	// Revive prompt must be recognized as synthetic so swap #N+1 does not treat it as a user goal.
	if !isSyntheticAutoSwapPrompt(prompt) {
		t.Fatalf("same-account revive prompt must be classified as synthetic: %q", prompt)
	}

	// Empty hints produce an empty revive prompt so idle same-account resume stays bare --resume.
	if got := buildSameAccountResumeRevivePrompt(sessionResumeReviveHints{}, lang); got != "" {
		t.Fatalf("empty hints should yield empty revive prompt, got %q", got)
	}

	// Recovery wrapper uses revive prompt on --resume with active orchestration hints without duplicating language.
	args := buildHandoffRelaunchArgsForRecoveryWithHints(
		[]string{"--model", "gemini-4-neon-xhigh"},
		"resume",
		"/tmp/handoff.md",
		"conv-same-1",
		true,
		"Session restarted.",
		false,
		handoffModeState{PlanModeActive: true, UserLanguage: lang},
		"/swarm ",
		hints,
	)
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--resume conv-same-1") || !strings.Contains(joined, "--mode plan") || !strings.Contains(joined, "@monitor resume") {
		t.Fatalf("unexpected recovery-with-hints resume args: %v", args)
	}
	if strings.Count(joined, "Respond in Thai") != 1 {
		t.Fatalf("language directive should appear exactly once, got %d in: %s", strings.Count(joined, "Respond in Thai"), joined)
	}
}

func TestUpdateModeStateFromScanRespectsPlanModeExplicitClears(t *testing.T) {
	// 1. exit_plan_mode with empty args (latestPlan=="") clears PlanModeActive.
	scanExit := newHandoffTranscriptScan("")
	scanExit.consumeEntry(map[string]any{
		"type":       "PLANNER_RESPONSE",
		"tool_calls": []any{map[string]any{"id": "1", "name": "exit_plan_mode", "args": map[string]any{}}},
	})
	st := handoffModeState{PlanModeActive: true}
	updateModeStateFromScan(&st, scanExit)
	if st.PlanModeActive {
		t.Fatal("updateModeStateFromScan must clear PlanModeActive after exit_plan_mode without args")
	}

	// 2. enter_plan_mode followed by /fast clears PlanModeActive (scan.planModeActive must not override /fast).
	scanFast := newHandoffTranscriptScan("")
	scanFast.consumeEntry(map[string]any{
		"type":       "PLANNER_RESPONSE",
		"tool_calls": []any{map[string]any{"id": "1", "name": "enter_plan_mode", "args": map[string]any{}}},
	})
	scanFast.consumeEntry(map[string]any{
		"type":    "USER_INPUT",
		"source":  "USER_EXPLICIT",
		"content": "/fast ship now",
	})
	st2 := handoffModeState{PlanModeActive: true}
	updateModeStateFromScan(&st2, scanFast)
	if st2.PlanModeActive {
		t.Fatal("updateModeStateFromScan must clear PlanModeActive after /fast following enter_plan_mode")
	}
}

func TestBuildHandoffRelaunchArgsBareResumeDoesNotEatNextFlag(t *testing.T) {
	cases := [][]string{
		{"--resume", "--model", "gemini-4-neon-xhigh", "--dangerously-skip-permissions"},
		{"-r", "--model", "gemini-4-neon-xhigh", "--dangerously-skip-permissions"},
		{"--resume", "conv-123", "--model", "gemini-4-neon-xhigh", "--dangerously-skip-permissions"},
	}
	for _, orig := range cases {
		got := buildHandoffRelaunchArgsWithOptions(orig, "clean-summary", "/tmp/h.md", "", "Read /tmp/h.md and continue.", false)
		joined := strings.Join(got, " ")
		if !strings.Contains(joined, "--model gemini-4-neon-xhigh") || !strings.Contains(joined, "--dangerously-skip-permissions") {
			t.Fatalf("orig=%v lost flags after stripping bare/valued resume: got=%v", orig, got)
		}
		if strings.Contains(joined, "conv-123") || strings.Contains(joined, "--resume") || strings.Contains(joined, "-r ") {
			t.Fatalf("orig=%v did not strip resume flag/value cleanly: got=%v", orig, got)
		}
	}
}

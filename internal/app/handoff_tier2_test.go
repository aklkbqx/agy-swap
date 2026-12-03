package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestHandoffTier2DefaultBudgetAndRuneTruncation(t *testing.T) {
	if defaultHandoffMaxBytes != 48*1024 {
		t.Fatalf("defaultHandoffMaxBytes = %d, want %d", defaultHandoffMaxBytes, 48*1024)
	}

	thai2500 := strings.Repeat("ก", 2500) // 7,500 UTF-8 bytes, 2,500 runes
	if got := truncateRunes(thai2500, 4000); got != thai2500 {
		t.Fatalf("truncateRunes should preserve 2500 Thai runes intact, got %d runes", utf8.RuneCountInString(got))
	}
	thai5000 := strings.Repeat("ข", 5000) // 15,000 UTF-8 bytes, 5,000 runes
	got4000 := truncateRunes(thai5000, 4000)
	if !utf8.ValidString(got4000) || utf8.RuneCountInString(got4000) != 4000 {
		t.Fatalf("truncateRunes(5000, 4000) = %d runes (valid=%v), want 4000", utf8.RuneCountInString(got4000), utf8.ValidString(got4000))
	}

	// Turn window should retain 10-12 turns (previously capped at 6).
	turns := make([]handoffTurn, 0, 14)
	for i := 1; i <= 7; i++ {
		turns = append(turns,
			handoffTurn{role: "user", text: fmt.Sprintf("user-turn-%02d", i)},
			handoffTurn{role: "assistant", text: fmt.Sprintf("assistant-turn-%02d", i)},
		)
	}
	sec := renderExchangeSection(turns, nil, 12*1024)
	for _, want := range []string{"user-turn-02", "assistant-turn-02", "user-turn-07", "assistant-turn-07"} {
		if !strings.Contains(sec, want) {
			t.Fatalf("renderExchangeSection should keep at least 12 recent turns, missing %q:\n%s", want, sec)
		}
	}
	if strings.Contains(sec, "user-turn-01") {
		t.Fatalf("renderExchangeSection should drop turn beyond 12-turn window:\n%s", sec)
	}

	// Regression for renderExchangeSection break bug: latest User prompt must NEVER be dropped
	// even when newest Assistant reply fits and User prompt exceeds remaining budget.
	longThaiPrompt := "ความต้องการสำคัญที่สุด: " + strings.Repeat("ทดสอบภาษาไทย ", 220)
	tightTurns := []handoffTurn{
		{role: "user", text: longThaiPrompt},
		{role: "assistant", text: "Understood, starting analysis now."},
	}
	tight := renderExchangeSection(tightTurns, nil, 1000)
	if !strings.Contains(tight, "ความต้องการสำคัญที่สุด") {
		t.Fatalf("latest User prompt was dropped when Assistant fit:\n%s", tight)
	}
	if len(tight) > 1000 {
		t.Fatalf("renderExchangeSection exceeded budget 1000: got %d", len(tight))
	}

	// Even when Assistant reply is huge too, latest User prompt must still be preserved.
	hugeBoth := []handoffTurn{
		{role: "user", text: "CRITICAL_USER_REQUIREMENT " + strings.Repeat("u", 2500)},
		{role: "assistant", text: "LONG_ASSISTANT_DRAFT " + strings.Repeat("a", 2500)},
	}
	tightBoth := renderExchangeSection(hugeBoth, nil, 1000)
	if !strings.Contains(tightBoth, "CRITICAL_USER_REQUIREMENT") {
		t.Fatalf("latest User prompt dropped when both turns exceed budget:\n%s", tightBoth)
	}
	if len(tightBoth) > 1000 {
		t.Fatalf("renderExchangeSection(hugeBoth) exceeded budget 1000: got %d", len(tightBoth))
	}
}

func TestHandoffTier2PreservesFallbackPromptWhenTranscriptHasZeroUserTurns(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "fallback-repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	convID := "33333333-1234-1234-1234-1234567890ab"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{
		`{"type":"SYSTEM_MESSAGE","step_index":1,"content":"sys"}`,
	})

	if got := extractInitialPromptFromArgs([]string{"--model", "gemini-2.5-pro", "-i", "Implement feature X"}); got != "Implement feature X" {
		t.Fatalf("extractInitialPromptFromArgs(-i) = %q", got)
	}
	if got := extractInitialPromptFromArgs([]string{"--print=Check status now"}); got != "Check status now" {
		t.Fatalf("extractInitialPromptFromArgs(--print=) = %q", got)
	}

	res, err := buildCleanHandoffBriefWithOptions(home, convID, workspace, handoffBriefOptions{
		MaxBytes:       defaultHandoffMaxBytes,
		FallbackPrompt: "Implement feature X with zero regressions",
	})
	if err != nil {
		t.Fatalf("buildCleanHandoffBriefWithOptions failed: %v", err)
	}
	if !strings.Contains(res.Markdown, "Implement feature X with zero regressions") {
		t.Fatalf("expected fallback prompt in brief when transcript has 0 user turns:\n%s", res.Markdown)
	}
	if !res.ActiveWork {
		t.Fatal("expected ActiveWork=true when fallback prompt has no assistant reply yet")
	}
}

func TestHandoffTier2CheckpointBlocklistPriorityAndPathStripping(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "cp-repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	convID := "44444444-1234-1234-1234-1234567890ab"
	brainDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID)
	if err := os.MkdirAll(brainDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stagedPlan := filepath.Join(brainDir, "implementation_plan.md")
	if err := os.WriteFile(stagedPlan, []byte("# Plan\nKeep safe\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	unstagedLog := filepath.Join(brainDir, ".system_generated", "logs", "transcript.jsonl")
	convDB := filepath.Join(home, ".gemini", "antigravity-cli", "conversations", convID+".db")

	checkpoint := strings.Join([]string{
		"# Resuming from a compaction",
		"Boilerplate compaction intro to drop.",
		"",
		"## Architecture",
		"- Layered 2-tier handoff pipeline.",
		"",
		"## Decisions",
		"- Keep same-account resume always.",
		"",
		"## Root Cause",
		"- Tail truncation chopped Next Steps.",
		"",
		"## Verification",
		"- Run fleet exec go test -race.",
		"",
		"## Code Map",
		"- `" + stagedPlan + "` — staged plan",
		"- `" + unstagedLog + "` — unstaged brain log",
		"- `" + convDB + "` — raw sqlite db",
		strings.Repeat("- `internal/app/pad.go`: large code map entry to trigger overflow.\n", 300),
		"## Files Already Read",
		"- `internal/app/handoff.go` (L1-L52)",
		"- `" + unstagedLog + "`",
		"",
		"## Active Context",
		"- Working on Milestone 4 handoff builder.",
		"",
		"## Next Steps",
		"1. Wire Tier-2 context bundle TOC.",
		"",
		"## Commitments & Constraints",
		"- Never leak raw brain paths or convID.",
		"",
		"# Subagents",
		"- Subagent boilerplate to drop.",
		"",
		"# Conversation Logs",
		"- Logs boilerplate to drop.",
	}, "\n")

	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{
		fmt.Sprintf(`{"type":"CHECKPOINT","step_index":1,"content":%q}`, checkpoint),
	})

	// Tight budget forces checkpoint truncation: Code Map must shrink BEFORE tail Next Steps / Active Context / Commitments!
	res, err := buildCleanHandoffBrief(home, convID, workspace, 6*1024)
	if err != nil {
		t.Fatalf("buildCleanHandoffBrief failed: %v", err)
	}
	for _, want := range []string{
		"## Architecture",
		"Layered 2-tier handoff pipeline.",
		"## Decisions",
		"Keep same-account resume always.",
		"## Root Cause",
		"Tail truncation chopped Next Steps.",
		"## Verification",
		"## Active Context",
		"Working on Milestone 4 handoff builder.",
		"## Next Steps",
		"Wire Tier-2 context bundle TOC.",
		"## Commitments & Constraints",
		"Never leak raw brain paths or convID.",
		"implementation_plan.md",
	} {
		if !strings.Contains(res.Markdown, want) {
			t.Fatalf("priority-truncated brief missing %q:\n%s", want, res.Markdown)
		}
	}
	for _, forbidden := range []string{
		"Boilerplate compaction intro to drop.",
		"Subagent boilerplate to drop.",
		"Logs boilerplate to drop.",
		convID,
		"brain/[redacted-session]",
		"antigravity-cli/brain/",
		"/conversations/",
		".db",
	} {
		if strings.Contains(res.Markdown, forbidden) {
			t.Fatalf("brief leaked forbidden %q:\n%s", forbidden, res.Markdown)
		}
	}

	// Generous budget preserves Code Map and Files Already Read with staged path remapped.
	resFull, err := buildCleanHandoffBrief(home, convID, workspace, defaultHandoffMaxBytes)
	if err != nil {
		t.Fatalf("buildCleanHandoffBrief(full) failed: %v", err)
	}
	for _, want := range []string{"## Code Map", "## Files Already Read", "handoffs/media/", "internal/app/handoff.go"} {
		if !strings.Contains(resFull.Markdown, want) {
			t.Fatalf("full brief missing %q:\n%s", want, resFull.Markdown)
		}
	}
	for _, forbidden := range []string{"brain/[redacted-session]", "antigravity-cli/brain/", "/conversations/", convID} {
		if strings.Contains(resFull.Markdown, forbidden) {
			t.Fatalf("full brief leaked %q:\n%s", forbidden, resFull.Markdown)
		}
	}
}

func TestHandoffTier2CheckpointResetSecondSeedAndNoCrossRepoLeak(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "repo-a")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	convID := "55555555-1234-1234-1234-1234567890ab"

	// 1. consumeCheckpoint must reset lastTurnInterrupted so a cleanly compacted session is idle.
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"content":"Inspect files"}`,
		`{"type":"PLANNER_RESPONSE","step_index":2,"tool_calls":[{"name":"read_file","args":{"Path":"a.go"}}]}`,
		`{"type":"CHECKPOINT","step_index":3,"content":"## Next Steps\n- Wait for user."}`,
	})
	resIdle, err := buildCleanHandoffBrief(home, convID, workspace, defaultHandoffMaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	if resIdle.ActiveWork {
		t.Fatalf("consumeCheckpoint must reset lastTurnInterrupted (got ActiveWork=true):\n%s", resIdle.Markdown)
	}

	// 2. Second checkpoint delivered via seedCheckpoint must clear stale pre-2nd-checkpoint steps/plan/edits/cmds.
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{
		`{"type":"CHECKPOINT","step_index":1,"content":"## Next Steps\n- Old CP1 step"}`,
		`{"type":"PLANNER_RESPONSE","step_index":2,"tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"in_progress","title":"Stale between CP1 and CP2"}]}},{"name":"exit_plan_mode","args":{"plan":"Stale plan between CP1 and CP2"}},{"name":"edit_file","args":{"Path":"stale_mid.go"}},{"name":"run_command","args":{"CommandLine":"echo stale-cmd-between-cp1-cp2"}}]}`,
	})
	resSeed2, err := buildCleanHandoffBriefWithCheckpoint(home, convID, workspace, defaultHandoffMaxBytes, "## Next Steps\n- Fresh CP2 work")
	if err != nil {
		t.Fatal(err)
	}
	if resSeed2.StepCount != 0 || resSeed2.ActiveStepCount != 0 || !resSeed2.ActiveWork {
		t.Fatalf("second seedCheckpoint unexpected state: steps=%d active=%d activeWork=%v (want 0, 0, true under v3.0 post-compact non-stall)", resSeed2.StepCount, resSeed2.ActiveStepCount, resSeed2.ActiveWork)
	}
	if !strings.Contains(resSeed2.Markdown, "Fresh CP2 work") {
		t.Fatalf("missing second seedCheckpoint content:\n%s", resSeed2.Markdown)
	}
	for _, stale := range []string{"Stale between CP1 and CP2", "Stale plan between CP1 and CP2", "echo stale-cmd-between-cp1-cp2"} {
		if strings.Contains(resSeed2.Markdown, stale) {
			t.Fatalf("second seedCheckpoint leaked stale %q:\n%s", stale, resSeed2.Markdown)
		}
	}

	// 3. scanHistoryConversationID must NOT fall back to another repo's conversation when cwd is non-empty and unmatched.
	histDir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(histDir, 0o700); err != nil {
		t.Fatal(err)
	}
	otherRepo := filepath.Join(t.TempDir(), "other-repo")
	histLine := fmt.Sprintf(`{"conversation_id":"99999999-1111-2222-3333-444444444444","cwd":%q}`+"\n", filepath.ToSlash(otherRepo))
	if err := os.WriteFile(filepath.Join(histDir, "history.jsonl"), []byte(histLine), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := findLatestConversationID(home, workspace); got != "" {
		t.Fatalf("findLatestConversationID leaked cross-repo convID %q for unmatched cwd %q", got, workspace)
	}
	if got := findLatestConversationID(home, ""); got != "99999999-1111-2222-3333-444444444444" {
		t.Fatalf("findLatestConversationID with empty cwd should still return latestAny, got %q", got)
	}
}

func TestHandoffTier2ExecutionGroundTruthToolsQACmdPairingGitAndAssets(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "ground-truth-repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}

	// Initialize a real git repo to verify scoped diff -U2, --cached --stat, and git log -n 3.
	if gitBin, lookErr := exec.LookPath("git"); lookErr == nil && gitBin != "" {
		runGit := func(args ...string) {
			t.Helper()
			cmd := exec.Command(gitBin, append([]string{"-C", workspace}, args...)...)
			cmd.Env = append(os.Environ(),
				"GIT_AUTHOR_NAME=Tester",
				"GIT_AUTHOR_EMAIL=tester@example.com",
				"GIT_COMMITTER_NAME=Tester",
				"GIT_COMMITTER_EMAIL=tester@example.com",
			)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
			}
		}
		runGit("init")
		if err := os.WriteFile(filepath.Join(workspace, "edited.go"), []byte("package demo\nfunc A() int { return 1 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workspace, "unrelated.go"), []byte("package demo\nfunc U() int { return 1 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workspace, "staged.go"), []byte("package demo\nfunc S() int { return 1 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit("add", ".")
		runGit("commit", "-m", "feat: commit one")
		if err := os.WriteFile(filepath.Join(workspace, "staged.go"), []byte("package demo\nfunc S() int { return 2 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit("add", "staged.go")
		runGit("commit", "-m", "feat: commit two")
		// Stage a change for --cached --stat
		if err := os.WriteFile(filepath.Join(workspace, "staged.go"), []byte("package demo\nfunc S() int { return 3 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit("add", "staged.go")
		// Modify edited.go (session-edited) and unrelated.go (not edited in session)
		if err := os.WriteFile(filepath.Join(workspace, "edited.go"), []byte("package demo\nfunc A() int { return 42 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workspace, "unrelated.go"), []byte("package demo\nfunc U() int { return 999 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Add .task-brain/feature-list.json pointer in cwd.
	tbDir := filepath.Join(workspace, ".task-brain")
	if err := os.MkdirAll(tbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tbDir, "feature-list.json"), []byte(`{"project":"demo","features":[{"id":"F-100","title":"Ship 2-tier handoff","status":"in_progress"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	convID := "66666666-1234-1234-1234-1234567890ab"
	brainDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID)
	uploadDir := filepath.Join(brainDir, ".user_uploaded")
	scratchDir := filepath.Join(brainDir, "scratch")
	for _, d := range []string{uploadDir, scratchDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Multiple brain artifacts + referenced scratch file + unreferenced scratch file.
	for name, body := range map[string]string{
		"implementation_plan.md": "# Impl Plan\nMain plan",
		"design_spec.md":         "# Design Spec\nCustom artifact " + convID,
		"audit_notes.md":         "# Audit\nExtra artifact",
	} {
		if err := os.WriteFile(filepath.Join(brainDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	refScratch := filepath.Join(scratchDir, "referenced_analysis.md")
	if err := os.WriteFile(refScratch, []byte("# Analysis\nCritical scratch note"), 0o600); err != nil {
		t.Fatal(err)
	}
	unrefScratch := filepath.Join(scratchDir, "unreferenced_junk.md")
	if err := os.WriteFile(unrefScratch, []byte("ignore me"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Upload on user turn #1 of 6 (must be staged now that window is 6 user turns!).
	earlyUpload := filepath.Join(uploadDir, "early_mockup.png")
	if err := os.WriteFile(earlyUpload, []byte("\x89PNG\r\n\x1a\nMOCK"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Detailed failed command output (Go assertion + TS error + Python traceback).
	failedOut := strings.Join([]string{
		"Created At: 2026-12-03T01:00:00Z",
		"Command exited with code 1.",
		"",
		"Command output:",
		"--- FAIL: TestParser (0.01s)",
		"    parser_test.go:42: got 1, want 2",
		"src/app.ts(18,5): error TS2345: Argument of type 'string' is not assignable to parameter of type 'number'.",
		"Traceback (most recent call last):",
		`  File "worker.py", line 99, in run`,
		"ValueError: invalid handoff budget",
	}, "\n")

	lines := []string{
		fmt.Sprintf(`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":%q}`, "<USER_REQUEST>\nSee mockup and "+refScratch+"\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\n- "+earlyUpload+"\n</ADDITIONAL_METADATA>"),
		`{"type":"PLANNER_RESPONSE","content":"Got mockup."}`,
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Turn 2"}`,
		`{"type":"PLANNER_RESPONSE","content":"Ack 2"}`,
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Turn 3"}`,
		`{"type":"PLANNER_RESPONSE","content":"Ack 3"}`,
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Turn 4"}`,
		`{"type":"PLANNER_RESPONSE","content":"Ack 4"}`,
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Turn 5"}`,
		`{"type":"PLANNER_RESPONSE","content":"Ack 5"}`,
		// ask_question + GENERIC answer
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"id":"call-ask-1","name":"ask_question","args":{"questions":[{"question":"Which handoff architecture?","options":["Tiered Hybrid","Raw Resume"]}]}}]}`,
		`{"type":"GENERIC","tool_call_id":"call-ask-1","content":"User answered:\nQ: Which handoff architecture?\nA: Tiered Hybrid"}`,
		// read_file with line range
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"id":"call-read-1","name":"read_file","args":{"Path":` + strconv.Quote(filepath.Join(workspace, "edited.go")) + `,"StartLine":1,"EndLine":25}}]}`,
		`{"type":"GENERIC","tool_call_id":"call-read-1","content":"Showing lines 1-25 of 25\n1: package demo"}`,
		// Failed edit_file (must NOT be recorded as edited!) + successful edit_file
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"id":"call-edit-bad","name":"edit_file","args":{"Path":` + strconv.Quote(filepath.Join(workspace, "never_edited.go")) + `}},{"id":"call-edit-ok","name":"edit_file","args":{"Path":` + strconv.Quote(filepath.Join(workspace, "edited.go")) + `}}]}`,
		`{"type":"GENERIC","tool_call_id":"call-edit-bad","error":"Target not found in file"}`,
		`{"type":"GENERIC","tool_call_id":"call-edit-ok","content":"Made 1 replacement."}`,
		// Parallel commands across turns + out-of-order call-ID completion (cmd B finishes before cmd A!)
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"id":"cmd-a","name":"run_command","args":{"CommandLine":"go vet ./..."}}]}`,
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"id":"cmd-b","name":"run_command","args":{"CommandLine":"go test ./internal/app"}}]}`,
		fmt.Sprintf(`{"type":"GENERIC","tool_call_id":"cmd-b","content":%q}`, failedOut),
		`{"type":"GENERIC","tool_call_id":"cmd-a","content":"Command exited with code 0.\n\nCommand output:\nvet ok"}`,
		// Final turn #6 interrupted mid-flight with 2 tool calls
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Turn 6: fix the parser failure"}`,
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"id":"inflight-1","name":"read_file","args":{"Path":"internal/app/parser.go","StartLine":10,"EndLine":60}},{"id":"inflight-2","name":"run_command","args":{"CommandLine":"go test -run TestParser ./..."}}]}`,
	}
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", lines)

	res, err := buildCleanHandoffBrief(home, convID, workspace, defaultHandoffMaxBytes)
	if err != nil {
		t.Fatalf("buildCleanHandoffBrief failed: %v", err)
	}
	if !res.ActiveWork {
		t.Fatal("expected ActiveWork=true due to interrupted in-flight tool calls")
	}

	for _, want := range []string{
		// In-flight interrupted tool calls
		"read_file",
		"internal/app/parser.go",
		"go test -run TestParser ./...",
		// ask_question Q&A decision
		"Which handoff architecture?",
		"Tiered Hybrid",
		// Failed command output details (Go assertion, TS error, Python traceback)
		"parser_test.go:42: got 1, want 2",
		"error TS2345",
		"ValueError: invalid handoff budget",
		// Files Read index with line range
		"edited.go",
		"L1-L25",
		// .task-brain pointer
		".task-brain",
		"F-100",
		"Ship 2-tier handoff",
		// All staged artifacts + referenced scratch + early upload
		"design_spec.md",
		"audit_notes.md",
		"referenced_analysis.md",
		"early_mockup.png",
	} {
		if !strings.Contains(res.Markdown, want) {
			t.Fatalf("ground-truth brief missing %q:\n%s", want, res.Markdown)
		}
	}

	// Failed edit_file must NOT be listed in modified files; unreferenced scratch must NOT be staged.
	if strings.Contains(res.Markdown, "never_edited.go") && strings.Contains(res.Markdown, "- `never_edited.go`") {
		t.Fatalf("failed edit_file was recorded as an edited file:\n%s", res.Markdown)
	}
	if res.EditedFileCount != 1 {
		t.Fatalf("EditedFileCount = %d, want 1 (failed edit must not count)", res.EditedFileCount)
	}
	for _, p := range res.StagedFiles {
		if strings.Contains(p, "unreferenced_junk.md") {
			t.Fatalf("unreferenced scratch file must not be staged: %v", res.StagedFiles)
		}
	}

	// Verify call-ID pairing: cmd-a ("go vet ./...") must NOT get cmd-b's failure!
	for _, line := range strings.Split(res.Markdown, "\n") {
		if strings.Contains(line, "`go vet ./...`") && strings.Contains(line, "TestParser") {
			t.Fatalf("cmd-a was mis-paired with cmd-b failure: %s", line)
		}
	}

	// Verify git ground truth (if git is installed).
	if _, lookErr := exec.LookPath("git"); lookErr == nil {
		for _, want := range []string{
			"feat: commit two",
			"staged.go",
			"return 42",
		} {
			if !strings.Contains(res.Markdown, want) {
				t.Fatalf("git ground truth missing %q:\n%s", want, res.Markdown)
			}
		}
		if strings.Contains(res.Markdown, "return 999") {
			t.Fatalf("scoped diff leaked unrelated file diff:\n%s", res.Markdown)
		}
	}
}

func TestHandoffTier2NoFalsePositiveInterruptedOnFinalUpdateSteps(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "clean-finish-repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	convID := "77777777-1234-1234-1234-1234567890ab"

	// Case 1: Final assistant reply accompanied by update_steps(all done).
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Finish task"}`,
		`{"type":"PLANNER_RESPONSE","content":"All done and verified.","tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"done","title":"Step 1"}]}}]}`,
	})
	res1, err := buildCleanHandoffBrief(home, convID, workspace, defaultHandoffMaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	if res1.ActiveWork {
		t.Fatalf("final reply + update_steps(done) must NOT false-positive ActiveWork=true")
	}

	// Case 2: Assistant text followed by standalone update_steps(all done).
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Finish task"}`,
		`{"type":"PLANNER_RESPONSE","content":"All done and verified."}`,
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"done","title":"Step 1"}]}}]}`,
	})
	res2, err := buildCleanHandoffBrief(home, convID, workspace, defaultHandoffMaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	if res2.ActiveWork {
		t.Fatalf("standalone final update_steps(done) after reply must NOT false-positive ActiveWork=true")
	}
}

func TestHandoffTier2ContextBundleWriteTOCAndPruning(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "ctx-repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	convID := "88888888-1234-1234-1234-1234567890ab"

	bigCheckpoint := "## Code Map\n" + strings.Repeat("- `internal/app/file.go`: detailed symbol notes.\n", 120) + "\n## Next Steps\n1. Verify TOC.\n"
	longTurn := "Long untruncated post-checkpoint explanation " + strings.Repeat("detail ", 800) + " END_MARKER_TURN"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{
		fmt.Sprintf(`{"type":"CHECKPOINT","step_index":1,"content":%q}`, bigCheckpoint),
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":2,"content":"Show details"}`,
		fmt.Sprintf(`{"type":"PLANNER_RESPONSE","step_index":3,"thinking":"SECRET_THINKING_BLOCK","content":%q}`, longTurn),
		`{"type":"PLANNER_RESPONSE","step_index":4,"tool_calls":[{"id":"c-cmd","name":"run_command","args":{"CommandLine":"go test ./..."}}]}`,
		`{"type":"GENERIC","tool_call_id":"c-cmd","content":"Command exited with code 1.\n\nCommand output:\nFAIL pkg/x\n    x_test.go:11: FULL_TRACE_MARKER"}`,
		`{"type":"PLANNER_RESPONSE","step_index":5,"tool_calls":[{"id":"c-mcp","name":"mcp_search","args":{"query":"handoff"}}]}`,
		`{"type":"GENERIC","tool_call_id":"c-mcp","content":"MCP search returned 3 matching docs: DOC_ALPHA, DOC_BETA"}`,
	})

	res, err := buildCleanHandoffBrief(home, convID, workspace, defaultHandoffMaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	if res.ContextMarkdown == "" {
		t.Fatal("expected non-empty ContextMarkdown")
	}
	if len(res.ContextMarkdown) > defaultHandoffContextMaxBytes {
		t.Fatalf("ContextMarkdown exceeded %d bytes: got %d", defaultHandoffContextMaxBytes, len(res.ContextMarkdown))
	}
	for _, want := range []string{"END_MARKER_TURN", "FULL_TRACE_MARKER", "DOC_ALPHA", "detailed symbol notes"} {
		if !strings.Contains(res.ContextMarkdown, want) {
			t.Fatalf("ContextMarkdown missing %q:\n%s", want, res.ContextMarkdown)
		}
	}
	for _, forbidden := range []string{convID, "SECRET_THINKING_BLOCK"} {
		if strings.Contains(res.ContextMarkdown, forbidden) {
			t.Fatalf("ContextMarkdown leaked %q", forbidden)
		}
	}

	briefPath, contextPath, err := writeHandoffBriefWithContext(home, workspace, res.Markdown, res.ContextMarkdown)
	if err != nil {
		t.Fatalf("writeHandoffBriefWithContext failed: %v", err)
	}
	if !strings.HasSuffix(contextPath, "-context.md") {
		t.Fatalf("contextPath = %q, want -context.md suffix", contextPath)
	}
	for _, p := range []string{briefPath, contextPath} {
		info, statErr := os.Stat(p)
		if statErr != nil {
			t.Fatalf("file %q missing: %v", p, statErr)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Fatalf("file %q mode = %04o, want 0600", p, info.Mode().Perm())
		}
	}

	writtenBriefBytes, err := os.ReadFile(briefPath)
	if err != nil {
		t.Fatal(err)
	}
	writtenBrief := string(writtenBriefBytes)
	if !strings.Contains(writtenBrief, contextPath) || !strings.Contains(writtenBrief, ": L") {
		t.Fatalf("written Tier-1 brief missing Context Bundle TOC pointer + line ranges:\n%s", writtenBrief)
	}

	// Verify TOC line ranges actually point to the declared headings in -context.md!
	ctxLines := strings.Split(res.ContextMarkdown, "\n")
	for _, line := range strings.Split(writtenBrief, "\n") {
		if strings.HasPrefix(line, "- `") && strings.Contains(line, "`: L") {
			parts := strings.SplitN(line, "`: L", 2)
			title := strings.TrimPrefix(parts[0], "- `")
			rangeParts := strings.SplitN(strings.TrimSpace(parts[1]), "-", 2)
			startL, err1 := strconv.Atoi(rangeParts[0])
			endL, err2 := strconv.Atoi(rangeParts[1])
			if err1 != nil || err2 != nil || startL < 1 || endL < startL || endL > len(ctxLines) {
				t.Fatalf("invalid TOC line range in %q (ctxLines=%d)", line, len(ctxLines))
			}
			if !strings.Contains(ctxLines[startL-1], "## "+title) {
				t.Fatalf("TOC start line %d = %q, want heading %q", startL, ctxLines[startL-1], "## "+title)
			}
		}
	}

	// Verify paired pruning retains maxRetainedHandoffs pairs (no dangling context files).
	handoffDir := filepath.Dir(briefPath)
	for i := 0; i < maxRetainedHandoffs+5; i++ {
		if _, _, wErr := writeHandoffBriefWithContext(home, workspace, "# Brief", "## Section\nBody"); wErr != nil {
			t.Fatal(wErr)
		}
	}
	entries, err := os.ReadDir(handoffDir)
	if err != nil {
		t.Fatal(err)
	}
	briefCount, ctxCount := 0, 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(e.Name(), "-context.md") {
			ctxCount++
		} else if strings.HasSuffix(e.Name(), ".md") {
			briefCount++
		}
	}
	if briefCount != maxRetainedHandoffs || ctxCount != maxRetainedHandoffs {
		t.Fatalf("paired pruning retained brief=%d ctx=%d, want %d each", briefCount, ctxCount, maxRetainedHandoffs)
	}
}

func TestHandoffTier2NativeResumeArgsAndVerifyDirective(t *testing.T) {
	// 1. Relaunch directive must NOT tell the model "without re-asking" and MUST instruct verifying from context/workspace.
	cleanActive := buildHandoffRelaunchArgsForRecovery([]string{"--model", "gemini-2.5-pro"}, "clean-summary", "/tmp/h.md", "conv-1", true, "", false)
	joinedClean := strings.Join(cleanActive, " ")
	if strings.Contains(joinedClean, "without re-asking") {
		t.Fatalf("relaunch directive must not contain 'without re-asking': %q", joinedClean)
	}
	if !strings.Contains(joinedClean, "verify") || !strings.Contains(joinedClean, "instead of guessing") {
		t.Fatalf("relaunch directive should instruct verifying truncated details instead of guessing: %q", joinedClean)
	}

	// 2. Native --resume <convID> -i <prompt> when activeWork == true (interactive).
	resumeActive := buildHandoffRelaunchArgsForRecovery([]string{"--model", "claude-sonnet", "-i", "old"}, "resume", "/tmp/h.md", "conv-1", true, "Session restarted.", false)
	joinedResumeActive := strings.Join(resumeActive, " ")
	if !strings.Contains(joinedResumeActive, "--resume conv-1 -i Session restarted.") {
		t.Fatalf("active resume should pass --resume <convID> -i <prompt>, got: %v", resumeActive)
	}

	// 3. Native --resume <convID> -p <prompt> when activeWork == true and original used -p/--print.
	resumePrint := buildHandoffRelaunchArgsForRecovery([]string{"--model", "claude-sonnet", "-p", "run check"}, "resume", "/tmp/h.md", "conv-1", true, "Session restarted.", false)
	joinedResumePrint := strings.Join(resumePrint, " ")
	if !strings.Contains(joinedResumePrint, "--resume conv-1 -p Session restarted.") {
		t.Fatalf("active print-mode resume should pass --resume <convID> -p <prompt>, got: %v", resumePrint)
	}

	// 4. Bare --resume <convID> when activeWork == false (idle).
	resumeIdle := buildHandoffRelaunchArgsForRecovery([]string{"--model", "claude-sonnet", "-i", "old"}, "resume", "/tmp/h.md", "conv-1", false, "Session restarted.", false)
	if strings.Join(resumeIdle, " ") != "--model claude-sonnet --resume conv-1" {
		t.Fatalf("idle resume must be bare --resume <convID>, got: %v", resumeIdle)
	}
}

func TestHandoffTier2BroadenedRedactionAndSmartEmails(t *testing.T) {
	raw := strings.Join([]string{
		`{"cascade_id": "11111111-2222-3333-4444-555555555555", "cascadeId": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}`,
		`{"trajectory_id": "22222222-3333-4444-5555-666666666666", "trajectoryId": "traj_secret_987654321"}`,
		`{"installation_id": "33333333-4444-5555-6666-777777777777", "installation_uuid": "44444444-5555-6666-7777-888888888888"}`,
		`{"thoughtSignature": "QWxhZGRpbjpvcGVuIHNlc2FtZSwgYmFzZTY0X3NpZ25hdHVyZQ==", "thought_signature": "ZXlKaGJHY2lPaUpJVXpJMU5pSXNJblI1Y0NJZ0=="}`,
		`{"prompt_cache_key": "pcache_live_0123456789abcdef"}`,
		`Consumer emails: personal@gmail.com, alias@googlemail.com, staff@google.com`,
		`Saved active fixture: active@example.com`,
		`Preserved fixture emails: dev@example.com, docs@example.org, qa@example.net, root@localhost, ci@test.local, 135732879+aklkbqx@users.noreply.github.com`,
	}, "\n")

	redacted := redactHandoffTextWithEmails(raw, "99999999-aaaa-bbbb-cccc-dddddddddddd", []string{"active@example.com"})
	for _, forbidden := range []string{
		"11111111-2222-3333-4444-555555555555",
		"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		"22222222-3333-4444-5555-666666666666",
		"traj_secret_987654321",
		"33333333-4444-5555-6666-777777777777",
		"44444444-5555-6666-7777-888888888888",
		"QWxhZGRpbjpvcGVuIHNlc2FtZSwgYmFzZTY0X3NpZ25hdHVyZQ==",
		"ZXlKaGJHY2lPaUpJVXpJMU5pSXNJblI1Y0NJZ0==",
		"pcache_live_0123456789abcdef",
		"personal@gmail.com",
		"alias@googlemail.com",
		"staff@google.com",
		"active@example.com",
	} {
		if strings.Contains(redacted, forbidden) {
			t.Fatalf("redactor leaked %q:\n%s", forbidden, redacted)
		}
	}
	for _, preserved := range []string{
		"dev@example.com",
		"docs@example.org",
		"qa@example.net",
		"root@localhost",
		"ci@test.local",
		"135732879+aklkbqx@users.noreply.github.com",
	} {
		if !strings.Contains(redacted, preserved) {
			t.Fatalf("smart email redactor should preserve %q:\n%s", preserved, redacted)
		}
	}
}

func TestHandoffTier2SkipsBrainArtifactEditsFromModifiedFiles(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "brain-edit-repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	convID := "99999999-1234-1234-1234-1234567890ab"
	brainDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID)
	if err := os.MkdirAll(brainDir, 0o700); err != nil {
		t.Fatal(err)
	}
	planArtifact := filepath.Join(brainDir, "implementation_plan.md")
	if err := os.WriteFile(planArtifact, []byte("# Plan\nBody\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wsFile := filepath.Join(workspace, "app.go")
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{
		fmt.Sprintf(`{"type":"PLANNER_RESPONSE","tool_calls":[{"id":"e1","name":"write_file","args":{"Path":%q}},{"id":"e2","name":"edit_file","args":{"Path":%q}}]}`, planArtifact, wsFile),
		`{"type":"GENERIC","tool_call_id":"e1","content":"Created file."}`,
		`{"type":"GENERIC","tool_call_id":"e2","content":"Made 1 replacement."}`,
	})

	res, err := buildCleanHandoffBrief(home, convID, workspace, defaultHandoffMaxBytes)
	if err != nil {
		t.Fatalf("buildCleanHandoffBrief failed: %v", err)
	}
	if res.EditedFileCount != 1 {
		t.Fatalf("EditedFileCount = %d, want 1 (brain artifact edits must not inflate count):\n%s", res.EditedFileCount, res.Markdown)
	}
	if strings.Contains(res.Markdown, "[omitted-session-path]") {
		t.Fatalf("Modified Files should not emit [omitted-session-path] for brain artifact edits:\n%s", res.Markdown)
	}
	if !strings.Contains(res.Markdown, "- `app.go`") {
		t.Fatalf("workspace edit missing from Modified Files:\n%s", res.Markdown)
	}
}

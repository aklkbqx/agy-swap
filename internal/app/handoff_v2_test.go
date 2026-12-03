package app

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestHandoffV2PrefersFullTranscriptAndPreservesAllCriticalSections(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "my-work-repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	convID := "12345678-1234-1234-1234-1234567890ab"
	subagentUUID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

	brainDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID)
	uploadDir := filepath.Join(brainDir, ".user_uploaded")
	logsDir := filepath.Join(brainDir, ".system_generated", "logs")
	scratchDir := filepath.Join(brainDir, "scratch")
	for _, d := range []string{uploadDir, logsDir, scratchDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	uploadedPNG := filepath.Join(uploadDir, "uploaded_media_123.png")
	if err := os.WriteFile(uploadedPNG, []byte("\x89PNG\r\n\x1a\nFAKEPNG"), 0o600); err != nil {
		t.Fatal(err)
	}
	planArtifact := filepath.Join(brainDir, "implementation_plan.md")
	if err := os.WriteFile(planArtifact, []byte("# Implementation Plan\nRefactor handoff for "+convID+" owner@example.invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Compact transcript.jsonl simulates truncated checkpoints and double-quoted paths.
	compactLines := []string{
		`{"type":"SYSTEM_MESSAGE","step_index":1,"content":"SECRET_SYSTEM_PROMPT"}`,
		`{"type":"CHECKPOINT","step_index":2,"truncated_fields":["content"],"content":"Compact summary <truncated 25067 bytes>"}`,
		`{"type":"PLANNER_RESPONSE","step_index":3,"content":"compact msg","tool_calls":[{"name":"edit_file","args":"{\"Path\":\"\\\"/repo/a.go\\\"\"}"}]}`,
	}
	if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte(strings.Join(compactLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Full transcript_full.jsonl has the complete 24KB checkpoint, plan, steps, post-checkpoint edits, command result, and latest request.
	fullCheckpoint := strings.Join([]string{
		"# Resuming from a compaction",
		"You are continuing work on the task described above, but you have lost access to the full conversation history.",
		"",
		"# User Requests",
		"1. Initial request",
		"2. Latest pre-compaction goal",
		"",
		"## 1. Task Overview",
		"- Build Auto-Swap v2 reliably for " + convID + " owner@example.invalid.",
		"",
		"## 2. Progress",
		"- Completed initial triage.",
		"",
		"## 3. Code Map",
		strings.Repeat("- `internal/app/dummy.go`: helper note padding.\n", 450),
		"## 4. Errors & Fixes",
		"- Fixed timeout bug.",
		"",
		"## 6. Next Steps",
		"1. Finish Handoff v2 parser.",
		"2. Run race tests.",
		"",
		"# Subagents",
		`{"conversationId": "` + subagentUUID + `"}`,
		"",
		"# Conversation Logs",
		"Note to self: never leak this reminder",
	}, "\n")

	var fullLines []string
	fullLines = append(fullLines, `{"type":"SYSTEM_MESSAGE","step_index":1,"content":"SECRET_SYSTEM_PROMPT"}`)
	fullLines = append(fullLines, fmt.Sprintf(`{"type":"CHECKPOINT","step_index":2,"content":%q}`, fullCheckpoint))

	for i := 1; i <= 43; i++ {
		target := filepath.Join(workspace, fmt.Sprintf("pkg/file_%02d.go", i))
		fullLines = append(fullLines, fmt.Sprintf(`{"type":"PLANNER_RESPONSE","step_index":%d,"tool_calls":[{"name":"edit_file","args":{"Path":%q}}]}`, 10+i, target))
	}
	// Scratch noise edits must not pollute Recently Modified Files.
	scratchNoise := filepath.Join(scratchDir, "tmp.md")
	fullLines = append(fullLines, fmt.Sprintf(`{"type":"PLANNER_RESPONSE","step_index":60,"tool_calls":[{"name":"write_file","args":{"Path":%q}}]}`, scratchNoise))

	// exit_plan_mode + update_steps
	fullLines = append(fullLines, `{"type":"PLANNER_RESPONSE","step_index":61,"tool_calls":[{"name":"exit_plan_mode","args":{"plan":"# Active Plan\n1. Stage media cleanly\n2. Run fleet tests"}}]}`)
	fullLines = append(fullLines, `{"type":"PLANNER_RESPONSE","step_index":62,"tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"done","title":"Inspect transcript schema"},{"status":"in_progress","title":"Implement Handoff v2 builder"},{"status":"pending","title":"Verify race tests"}]}}]}`)

	// Post-checkpoint command execution + failure output
	fullLines = append(fullLines, `{"type":"PLANNER_RESPONSE","step_index":63,"tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./..."}}]}`)
	fullLines = append(fullLines, `{"type":"GENERIC","step_index":64,"content":"Command exited with code 1\nFAIL internal/app/handoff_v2_test.go"}`)

	// Latest user request wrapped in USER_REQUEST / ADDITIONAL_METADATA with uploaded image
	userContent := "<USER_REQUEST>\nช่วยทำ Handoff v2 และดูรูปที่แนบนี้ด้วย\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nThe user has uploaded 1 image(s):\n- " + uploadedPNG + "\n</ADDITIONAL_METADATA>"
	fullLines = append(fullLines, fmt.Sprintf(`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":65,"content":%q}`, userContent))

	// Interrupted mid-turn tool call after latest USER_INPUT (ActiveWork should be true)
	fullLines = append(fullLines, `{"type":"PLANNER_RESPONSE","step_index":66,"thinking":"PRIVATE_CHAIN_OF_THOUGHT","tool_calls":[{"name":"read_file","args":{"Path":"internal/app/handoff.go"}}]}`)

	if err := os.WriteFile(filepath.Join(logsDir, "transcript_full.jsonl"), []byte(strings.Join(fullLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := buildCleanHandoffBrief(home, convID, workspace, defaultHandoffMaxBytes)
	if err != nil {
		t.Fatalf("buildCleanHandoffBrief failed: %v", err)
	}
	if len(res.Markdown) > defaultHandoffMaxBytes {
		t.Fatalf("handoff brief exceeded %d bytes: got %d", defaultHandoffMaxBytes, len(res.Markdown))
	}
	if !res.ActiveWork {
		t.Fatal("expected ActiveWork=true for in-progress steps and mid-turn interruption")
	}
	if res.StepCount != 3 || res.ActiveStepCount != 1 {
		t.Fatalf("unexpected step counts: got %d total, %d active", res.StepCount, res.ActiveStepCount)
	}

	for _, want := range []string{
		"ช่วยทำ Handoff v2 และดูรูปที่แนบนี้ด้วย",
		"[x] Inspect transcript schema",
		"[>] Implement Handoff v2 builder",
		"[ ] Verify race tests",
		"Stage media cleanly",
		"Finish Handoff v2 parser.",
		"pkg/file_43.go",
		"go test ./...",
		"FAIL internal/app/handoff_v2_test.go",
	} {
		if !strings.Contains(res.Markdown, want) {
			t.Fatalf("handoff brief missing expected %q:\n%s", want, res.Markdown)
		}
	}

	for _, forbidden := range []string{
		convID,
		subagentUUID,
		"owner@example.invalid",
		"SECRET_SYSTEM_PROMPT",
		"PRIVATE_CHAIN_OF_THOUGHT",
		"<truncated 25067 bytes>",
		"Note to self:",
		"<USER_REQUEST>",
		"<ADDITIONAL_METADATA>",
		"scratch/tmp.md",
		"`\"/",
	} {
		if strings.Contains(res.Markdown, forbidden) {
			t.Fatalf("handoff brief leaked/included forbidden %q:\n%s", forbidden, res.Markdown)
		}
	}

	if len(res.StagedFiles) < 2 {
		t.Fatalf("expected staged PNG and implementation_plan.md, got %v", res.StagedFiles)
	}
	var sawPNG, sawPlan bool
	for _, p := range res.StagedFiles {
		info, statErr := os.Stat(p)
		if statErr != nil {
			t.Fatalf("staged file %q missing: %v", p, statErr)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Fatalf("expected staged file %q mode 0600, got %04o", p, info.Mode().Perm())
		}
		if !strings.Contains(res.Markdown, p) {
			t.Fatalf("expected staged path %q referenced in brief", p)
		}
		if strings.HasSuffix(p, ".png") {
			sawPNG = true
		}
		if strings.HasSuffix(p, "implementation_plan.md") {
			sawPlan = true
			rawPlan, _ := os.ReadFile(p)
			if strings.Contains(string(rawPlan), convID) || strings.Contains(string(rawPlan), "owner@example.invalid") {
				t.Fatalf("staged artifact leaked sensitive metadata:\n%s", string(rawPlan))
			}
		}
	}
	if !sawPNG || !sawPlan {
		t.Fatalf("missing staged PNG (%v) or plan (%v): %v", sawPNG, sawPlan, res.StagedFiles)
	}
}

func TestHandoffV2ExtractConversationIDFromProcessLog(t *testing.T) {
	dir := t.TempDir()

	// Coordinator user-message dispatch must take strict priority over later
	// subagent / swarm-worker stream exit lines in the same process log.
	logPath := filepath.Join(dir, "cli-swap-123-0-1.log")
	content := strings.Join([]string{
		"I1128 19:50:00.000000 1 conversation_manager.go:1081] Forwarding user message to conversation 11111111-1111-1111-1111-111111111111 (items=1, media=0)",
		"I1128 19:50:00.000010 1 server.go:1887] Sending user message to conversation 11111111-1111-1111-1111-111111111111 (items=1, media=0)",
		"I1128 19:55:01.000000 6178 server.go:1337] Stream goroutine exited for 22222222-2222-2222-2222-222222222222, sending completion signal",
		"I1128 19:56:02.000000 7062 server.go:1337] Stream completed for 33333333-3333-3333-3333-333333333333",
		"I1128 19:57:05.000000 8410 server.go:1337] Stream goroutine exited for 44444444-4444-4444-4444-444444444444, sending completion signal",
	}, "\n") + "\n"
	if err := os.WriteFile(logPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := extractConversationIDFromLog(logPath); got != "11111111-1111-1111-1111-111111111111" {
		t.Fatalf("extractConversationIDFromLog = %q, want coordinator 11111111-1111-1111-1111-111111111111", got)
	}

	// A newer coordinator user-message dispatch (e.g. /new) updates the result
	// while still ignoring trailing subagent stream exits.
	multiUserLog := filepath.Join(dir, "cli-swap-123-0-2.log")
	multiContent := strings.Join([]string{
		"I1128 19:50:00.000000 1 server.go:1887] Sending user message to conversation 11111111-1111-1111-1111-111111111111 (items=1)",
		"I1128 19:52:00.000000 1 conversation_manager.go:1081] Forwarding user message to conversation 55555555-5555-5555-5555-555555555555 (items=1)",
		"I1128 19:57:05.000000 9 server.go:1337] Stream goroutine exited for 66666666-6666-6666-6666-666666666666, sending completion signal",
	}, "\n") + "\n"
	if err := os.WriteFile(multiUserLog, []byte(multiContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := extractConversationIDFromLog(multiUserLog); got != "55555555-5555-5555-5555-555555555555" {
		t.Fatalf("extractConversationIDFromLog(multi-user) = %q, want 55555555-5555-5555-5555-555555555555", got)
	}

	// Stream-only logs (no user-message lines) still fall back to stream-exit IDs.
	streamOnlyLog := filepath.Join(dir, "cli-swap-123-0-3.log")
	if err := os.WriteFile(streamOnlyLog, []byte("I1128 19:57:05.000000 1 server.go:1351] Stream goroutine exited for 22222222-2222-2222-2222-222222222222, sending completion signal\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := extractConversationIDFromLog(streamOnlyLog); got != "22222222-2222-2222-2222-222222222222" {
		t.Fatalf("extractConversationIDFromLog(stream-only) = %q, want 22222222-2222-2222-2222-222222222222", got)
	}

	// When a stream-only log tail only contains a known subagent/worker ID,
	// sessionConversationID resolves back to the coordinator ID.
	home := t.TempDir()
	coordID := "aaaaaaaa-1111-2222-3333-444444444444"
	childID := "22222222-2222-2222-2222-222222222222"
	subDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", coordID, ".system_generated", "subagents")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, childID+".json"), []byte(`{"conversationId":"`+childID+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := sessionConversationID(streamOnlyLog, []string{"--resume", coordID}, home, dir); got != coordID {
		t.Fatalf("sessionConversationID(stream-only child) = %q, want coordinator %q", got, coordID)
	}

	if got := extractConversationIDFromLog(filepath.Join(dir, "missing.log")); got != "" {
		t.Fatalf("missing log should return empty convID, got %q", got)
	}
}

func TestHandoffV2RelaunchArgsForResumeState(t *testing.T) {
	orig := []string{"--model", "gemini-4-neon-xhigh", "--effort", "xhigh", "--mode", "auto", "--dangerously-skip-permissions", "-c", "--conversation", "uuid-1", "-i", "old"}
	activeArgs := buildHandoffRelaunchArgsForState(orig, "clean-summary", "/tmp/h.md", "uuid-1", true, "")
	joinedActive := strings.Join(activeArgs, " ")
	for _, want := range []string{"--model gemini-4-neon-xhigh", "--effort xhigh", "--mode auto", "--dangerously-skip-permissions", "-i ", "/tmp/h.md", "in-progress task"} {
		if !strings.Contains(joinedActive, want) {
			t.Fatalf("active relaunch args missing %q: %v", want, activeArgs)
		}
	}
	for _, stripped := range []string{" -c", "--conversation", "uuid-1", " old"} {
		if strings.Contains(joinedActive, stripped) {
			t.Fatalf("active relaunch args should strip %q: %v", stripped, activeArgs)
		}
	}

	idleArgs := buildHandoffRelaunchArgsForState([]string{"--model", "gemini-4-neon-xhigh"}, "clean-summary", "/tmp/h.md", "uuid-1", false, "")
	joinedIdle := strings.Join(idleArgs, " ")
	if strings.Contains(joinedIdle, "--dangerously-skip-permissions") {
		t.Fatalf("relaunch must never inject --dangerously-skip-permissions: %v", idleArgs)
	}
	if !strings.Contains(joinedIdle, "confirm readiness") {
		t.Fatalf("idle relaunch args should instruct to confirm readiness and wait: %v", idleArgs)
	}

	// Preserve legacy buildHandoffRelaunchArgs exact output.
	legacy := buildHandoffRelaunchArgs([]string{"--model", "gemini-2.5-pro", "-p", "old prompt"}, "clean-summary", "/tmp/h.md", "conv-1")
	if strings.Join(legacy, " ") != "--model gemini-2.5-pro -p Read /tmp/h.md and continue." {
		t.Fatalf("legacy buildHandoffRelaunchArgs changed unexpectedly: %v", legacy)
	}
}

func TestHandoffV2StartupErrorFilter(t *testing.T) {
	startup1 := `E1128 19:57:14.488396      67 errorreport.go:282] Failed to poll ListExperiments: error getting token source: You are not logged into Antigravity.`
	startup2 := `E1128 19:57:14.488396      67 errorreport.go:282] Singleflight refresh failed: error getting token source: You are not logged into Antigravity.`
	if isRealAgyLogErrorLine(startup1) || isRealAgyLogErrorLine(startup2) {
		t.Fatal("startup ListExperiments / Singleflight noise must not trigger auto-swap")
	}
	real429 := `E1128 19:57:05.754196  224042 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached.`
	real401 := `E1128 19:57:05.754196  224042 errorreport.go:282] agent executor error: transport error (Unauthenticated, HTTP 401): invalid_grant`
	if !isRealAgyLogErrorLine(real429) || !isRealAgyLogErrorLine(real401) {
		t.Fatal("real agent executor 429/401 errors must still be detected")
	}
}

func TestCompactCheckpointDigestPreservesSubheadingsAndCodeComments(t *testing.T) {
	checkpoint := strings.Join([]string{
		"# Resuming from a compaction",
		"You are continuing work on the task described above.",
		"",
		"## 2. Progress",
		"### Stage 2 Implementation",
		"- Wired sessions table",
		"```bash",
		"# shell comment",
		"echo ok",
		"```",
		"",
		"## 3. Code Map",
		"### Internal Helpers",
		"- Keep code map entries under blocklist",
		"",
		"## 6. Next Steps",
		"### Verification",
		"1. Run race tests",
		"",
		"# Subagents",
		"- Drop subagents dump",
		"",
		"# Conversation Logs",
		"- Drop logs dump",
	}, "\n")

	digest := compactCheckpointDigest(checkpoint)
	for _, want := range []string{
		"### Stage 2 Implementation",
		"Wired sessions table",
		"# shell comment",
		"echo ok",
		"## 3. Code Map",
		"### Internal Helpers",
		"Keep code map entries under blocklist",
		"### Verification",
		"1. Run race tests",
	} {
		if !strings.Contains(digest, want) {
			t.Fatalf("compactCheckpointDigest missing %q:\n%s", want, digest)
		}
	}
	for _, forbidden := range []string{
		"Resuming from a compaction",
		"Drop subagents dump",
		"Drop logs dump",
	} {
		if strings.Contains(digest, forbidden) {
			t.Fatalf("compactCheckpointDigest should drop %q:\n%s", forbidden, digest)
		}
	}
}

func TestHandoffV2PreservesCommandsWithoutCheckpointAndIgnoresParallelReadFile(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "no-cp-repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	convID := "22345678-1234-1234-1234-1234567890ab"
	logsDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}

	readFileGeneric := "Created At: 2026-11-28T23:00:00+07:00\nCompleted At: 2026-11-28T23:00:00+07:00\nShowing lines 420-450 of 1421\n435: if strings.Contains(lower, \"command exited with code\") {\n"
	cmd1Generic := "Created At: 2026-11-28T23:00:01+07:00\nCompleted At: 2026-11-28T23:00:02+07:00\nCommand exited with code 1.\n\nCommand output:\n-> Created At: ignored-stdout-preview\nFAIL internal/app/run_test.go\n"
	cmd2Generic := "Created At: 2026-11-28T23:00:03+07:00\nTool is running as a background task with task id: conv/task-1\nTask Description: set -e\necho error: ignore-script-body\n"

	lines := []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"content":"Fix race test"}`,
		`{"type":"PLANNER_RESPONSE","step_index":2,"tool_calls":[{"name":"exit_plan_mode","args":{"plan":"### Step A\nDo work"}},{"name":"read_file","args":{"Path":"handoff.go"}},{"name":"run_command","args":{"CommandLine":"set -e\ngo test ./internal/app"}}]}`,
		fmt.Sprintf(`{"type":"GENERIC","step_index":3,"content":%q}`, "Plan mode is off."),
		fmt.Sprintf(`{"type":"GENERIC","step_index":4,"content":%q}`, readFileGeneric),
		fmt.Sprintf(`{"type":"GENERIC","step_index":5,"content":%q}`, cmd1Generic),
		`{"type":"PLANNER_RESPONSE","step_index":6,"tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 60"}}]}`,
		fmt.Sprintf(`{"type":"GENERIC","step_index":7,"content":%q}`, cmd2Generic),
	}
	if err := os.WriteFile(filepath.Join(logsDir, "transcript_full.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := buildCleanHandoffBrief(home, convID, workspace, defaultHandoffMaxBytes)
	if err != nil {
		t.Fatalf("buildCleanHandoffBrief failed: %v", err)
	}
	for _, want := range []string{
		"### Step A\nDo work",
		"set -e go test ./internal/app",
		"Command exited with code 1.",
		"FAIL internal/app/run_test.go",
		"sleep 60",
		"Tool is running as a background task",
	} {
		if !strings.Contains(res.Markdown, want) {
			t.Fatalf("handoff brief missing %q:\n%s", want, res.Markdown)
		}
	}
	for _, forbidden := range []string{
		"Showing lines 420-450",
		"Created At:",
		"set -ego",
		"ignore-script-body",
	} {
		if strings.Contains(res.Markdown, forbidden) {
			t.Fatalf("handoff brief leaked/mis-paired %q:\n%s", forbidden, res.Markdown)
		}
	}
}

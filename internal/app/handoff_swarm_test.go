package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHandoffV3SwarmSubagentZeroLeakage(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatalf("mkdir cwd: %v", err)
	}

	coordID := "11111111-aaaa-bbbb-cccc-000000000001"
	swarmID := "22222222-aaaa-bbbb-cccc-000000000002"
	doneWorkerID := "33333333-aaaa-bbbb-cccc-000000000003"
	activeWorkerID := "44444444-aaaa-bbbb-cccc-000000000004"
	unreadWorkerID := "55555555-aaaa-bbbb-cccc-000000000005"
	monitorID := "66666666-aaaa-bbbb-cccc-000000000006"
	narratorID := "77777777-aaaa-bbbb-cccc-000000000007"
	subagentID := "88888888-aaaa-bbbb-cccc-000000000008"
	reqID1 := "99999999-aaaa-bbbb-cccc-000000000009"
	reqID2 := "aaaaaaaa-1111-2222-3333-000000000010"
	undelivMsgUUID := "bbbbbbbb-1111-2222-3333-000000000011"
	undelivSenderUUID := "cccccccc-1111-2222-3333-000000000012"
	undelivRecipUUID := "dddddddd-1111-2222-3333-000000000013"
	undelivReqUUID := "eeeeeeee-1111-2222-3333-000000000014"
	taskFileUUID := "ffffffff-1111-2222-3333-000000000015"
	worktreeUUID := "12345678-1111-2222-3333-000000000016"

	secretYa29 := "ya29.a0AfH6SMC_super_secret_oauth_token_12345"
	secretRefresh := "1//0gSuperSecretRefreshTokenValue987654"
	secretAPIKey := "AIzaSyD1234567890abcdefghijklmnopqrs"
	secretGH := "ghp_1234567890abcdef1234567890abcdef"
	secretPEM := "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAsecretkeydata\n-----END RSA PRIVATE KEY-----"
	secretEmail := "private-owner@gmail.com"
	thoughtSig := "ThoughtSigBase64SecretValue9876543210abcdef=="

	sysDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", coordID, ".system_generated")
	swarmDir := filepath.Join(sysDir, "swarm")
	subDir := filepath.Join(sysDir, "subagents")
	msgDir := filepath.Join(sysDir, "messages")
	undelivDir := filepath.Join(msgDir, "undelivered")
	tasksDir := filepath.Join(sysDir, "tasks")
	for _, d := range []string{swarmDir, subDir, undelivDir, tasksDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	writeFileTest(t, filepath.Join(swarmDir, "swarm.json"), fmt.Sprintf(`{
		"swarm_id": %q,
		"title": "Seamless Continuity Phase 3",
		"coordinator_conversation_id": %q,
		"head": 45
	}`, swarmID, coordID))

	writeFileTest(t, filepath.Join(swarmDir, "plan.json"), fmt.Sprintf(`{
		"goal": "Implement Phase 3 orchestration harvester without leaking %s",
		"request_id": %q,
		"items": [
			{"title": "Build swarm blueprint renderer", "status": "in_progress"},
			{"title": "Add fail-closed worktree patch staging", "status": "pending"}
		]
	}`, secretEmail, reqID1))

	writeFileTest(t, filepath.Join(swarmDir, "members.json"), fmt.Sprintf(`{
		"swarm_id": %q,
		"members": [
			{"name":"coordinator","role":"coordinator","status":"working","wake_mode":"working","last_read_seq":45,"conversation_id":%q},
			{"name":"monitor","role":"monitor","status":"waiting","wake_mode":"waiting","last_read_seq":10,"conversation_id":%q},
			{"name":"narrator","role":"narrator","status":"waiting","wake_mode":"waiting","last_read_seq":10,"conversation_id":%q},
			{"name":"worker-done","role":"worker","status":"waiting","wake_mode":"waiting","last_read_seq":45,"workspace_mode":"inherit","conversation_id":%q},
			{"name":"worker-active","role":"worker","status":"working","wake_mode":"working","last_read_seq":44,"workspace_mode":"share","conversation_id":%q},
			{"name":"worker-unread","role":"worker","status":"waiting","wake_mode":"waiting","last_read_seq":20,"workspace_mode":"branch","conversation_id":%q}
		]
	}`, swarmID, coordID, monitorID, narratorID, doneWorkerID, activeWorkerID, unreadWorkerID))

	// Write 45 board posts to verify newest-40 cap and zero UUID/request_id/secret leakage.
	var boardLines []string
	boardLines = append(boardLines, mustJSONLine(t, map[string]any{
		"seq": 1, "agent": "coordinator", "kind": "brief", "request_id": reqID1, "swarm_id": swarmID,
		"text": "@worker-done Implement initial schema",
	}))
	boardLines = append(boardLines, mustJSONLine(t, map[string]any{
		"seq": 2, "agent": "worker-done", "request_id": reqID2, "swarm_id": swarmID,
		"text": "@coordinator [done] Initial schema landed cleanly (ref " + doneWorkerID + ")",
	}))
	boardLines = append(boardLines, mustJSONLine(t, map[string]any{
		"seq": 3, "agent": "coordinator", "kind": "brief", "request_id": reqID1, "swarm_id": swarmID,
		"text": "@worker-active Build parser and avoid leaking " + secretYa29,
	}))
	boardLines = append(boardLines, mustJSONLine(t, map[string]any{
		"seq": 4, "agent": "coordinator", "kind": "brief", "request_id": reqID1,
		"text": "@worker-unread Audit edge cases for " + secretEmail,
	}))
	for seq := 5; seq <= 44; seq++ {
		boardLines = append(boardLines, mustJSONLine(t, map[string]any{
			"seq":        seq,
			"agent":      "worker-active",
			"request_id": reqID2,
			"swarm_id":   swarmID,
			"text":       fmt.Sprintf("Progress post #%d touching internal/app/parser.go (conv %s)", seq, activeWorkerID),
		}))
	}
	boardLines = append(boardLines, mustJSONLine(t, map[string]any{
		"seq": 45, "agent": "worker-active", "request_id": reqID2, "swarm_id": swarmID,
		"text": "Blocked on redaction test assertion; need verification pass",
	}))
	writeFileTest(t, filepath.Join(swarmDir, "board.jsonl"), strings.Join(boardLines, "\n")+"\n")

	// Subagents: one duplicates worker-active (enriching workspaceUris), one is standalone alive.
	writeFileTest(t, filepath.Join(subDir, "worker-active.json"), fmt.Sprintf(`{
		"conversationId": %q,
		"subagentDescriptor": {"typeName": "swarm_worker", "role": "worker-active"},
		"state": "SUBAGENT_STATE_ALIVE",
		"spawnStepIndex": 4,
		"workspaceUris": ["file:///Users/me/.gemini/antigravity-cli/worktrees/%s/worker-active"]
	}`, activeWorkerID, worktreeUUID))
	writeFileTest(t, filepath.Join(subDir, "investigator.json"), fmt.Sprintf(`{
		"conversationId": %q,
		"subagentDescriptor": {"typeName": "investigator", "role": "flaky-test-investigator"},
		"state": "SUBAGENT_STATE_ALIVE",
		"spawnStepIndex": 7,
		"workspaceUris": []
	}`, subagentID))

	// Child transcript for worker-active with nested thoughtSignature, thinking blocks,
	// SYSTEM_MESSAGE, ERROR_MESSAGE, steps, edits, 4 commands, interrupted tool, and secret text.
	workerTranscriptPath := filepath.Join(home, ".gemini", "antigravity-cli", "brain", activeWorkerID, ".system_generated", "logs", "transcript_full.jsonl")
	workerLines := []string{
		mustJSONLine(t, map[string]any{"type": "SYSTEM_MESSAGE", "content": "SECRET_SYSTEM_MESSAGE_SHOULD_DROP " + secretYa29}),
		mustJSONLine(t, map[string]any{"type": "ERROR_MESSAGE", "content": "SECRET_ERROR_MESSAGE_SHOULD_DROP " + secretRefresh}),
		mustJSONLine(t, map[string]any{
			"type": "PLANNER_RESPONSE",
			"tool_calls": []any{
				map[string]any{
					"id": "call-steps", "name": "update_steps",
					"arguments": map[string]any{
						"steps": []any{
							map[string]any{"title": "Implement core parser", "status": "done"},
							map[string]any{"title": "Verify zero leaks", "status": "in_progress"},
						},
					},
				},
				map[string]any{
					"id": "call-edit-1", "name": "edit_file",
					"arguments": map[string]any{"Path": filepath.Join(cwd, "internal", "app", "parser.go")},
				},
			},
		}),
		mustJSONLine(t, map[string]any{"type": "GENERIC", "tool_call_id": "call-edit-1", "content": "Applied 1 edit"}),
		mustJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "tool_calls": []any{map[string]any{"id": "c1", "name": "run_command", "arguments": map[string]any{"CommandLine": "echo cmd-one"}}}}),
		mustJSONLine(t, map[string]any{"type": "GENERIC", "tool_call_id": "c1", "content": "Command exited with code 0.\ncmd-one"}),
		mustJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "tool_calls": []any{map[string]any{"id": "c2", "name": "run_command", "arguments": map[string]any{"CommandLine": "echo cmd-two"}}}}),
		mustJSONLine(t, map[string]any{"type": "GENERIC", "tool_call_id": "c2", "content": "Command exited with code 0.\ncmd-two"}),
		mustJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "tool_calls": []any{map[string]any{"id": "c3", "name": "run_command", "arguments": map[string]any{"CommandLine": "echo cmd-three"}}}}),
		mustJSONLine(t, map[string]any{"type": "GENERIC", "tool_call_id": "c3", "content": "Command exited with code 0.\ncmd-three"}),
		mustJSONLine(t, map[string]any{"type": "PLANNER_RESPONSE", "tool_calls": []any{map[string]any{"id": "c4", "name": "run_command", "arguments": map[string]any{"CommandLine": "go test ./internal/app -run TestParser"}}}}),
		mustJSONLine(t, map[string]any{"type": "GENERIC", "tool_call_id": "c4", "content": "Command exited with code 1.\nFAIL: assertion mismatch"}),
		mustJSONLine(t, map[string]any{
			"type": "PLANNER_RESPONSE",
			"parts": []any{
				map[string]any{"thought": true, "text": "PRIVATE_NESTED_THINKING_SCRATCHPAD", "thoughtSignature": thoughtSig},
				map[string]any{"text": "Finished parser edit; debugging TestParser failure for " + secretEmail + " ref " + activeWorkerID, "thoughtSignature": thoughtSig},
			},
			"tool_calls": []any{
				map[string]any{"id": "call-inflight", "name": "read_file", "arguments": map[string]any{"Path": filepath.Join(cwd, "internal", "app", "parser_test.go")}},
			},
		}),
	}
	writeFileTest(t, workerTranscriptPath, strings.Join(workerLines, "\n")+"\n")

	// Undelivered messages: 1 hidden (skip), 1 swarm board ping (skip), 1 real message (keep + scrub).
	writeFileTest(t, filepath.Join(msgDir, "hidden-msg.json"), `{"hideFromUser":true,"content":"HIDDEN_INTERNAL_CONTROL_MSG"}`)
	writeFileTest(t, filepath.Join(undelivDir, "hidden-msg"), "")
	writeFileTest(t, filepath.Join(msgDir, "ping-msg.json"), `{"hideFromUser":false,"content":"[swarm] new board message #45"}`)
	writeFileTest(t, filepath.Join(undelivDir, "ping-msg"), "")
	writeFileTest(t, filepath.Join(msgDir, undelivMsgUUID+".json"), fmt.Sprintf(`{
		"id": %q,
		"sender": %q,
		"recipient": %q,
		"request_id": %q,
		"hideFromUser": false,
		"content": "Background build finished with warning; do not expose %s or %s"
	}`, undelivMsgUUID, undelivSenderUUID, undelivRecipUUID, undelivReqUUID, secretAPIKey, secretEmail))
	writeFileTest(t, filepath.Join(undelivDir, undelivMsgUUID), "")

	// Interrupted task logs: write 7 files (newest 6 harvested, each tailed to 2 KB, secrets scrubbed).
	baseMod := time.Now().Add(-10 * time.Minute)
	for i := 1; i <= 7; i++ {
		name := fmt.Sprintf("task-%d.log", i)
		if i == 7 {
			name = fmt.Sprintf("task-%s.log", taskFileUUID)
		}
		p := filepath.Join(tasksDir, name)
		prefix := strings.Repeat("A", 3000) + "\n"
		tail := fmt.Sprintf("task-%d final line oauth=%s refresh=%s gh=%s\n%s\n", i, secretYa29, secretRefresh, secretGH, secretPEM)
		writeFileTest(t, p, prefix+tail)
		mt := baseMod.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatalf("chtimes task %d: %v", i, err)
		}
	}

	set := HandoffRedactionSet{Emails: []string{secretEmail}}
	res := HarvestSessionOrchestration(home, coordID, cwd, "", &set)

	if !res.Active {
		t.Fatal("expected res.Active == true")
	}
	if !res.Hints.SwarmActive {
		t.Fatal("expected Hints.SwarmActive == true")
	}
	if res.Hints.CoordLastReadSeq != 45 {
		t.Fatalf("CoordLastReadSeq = %d, want 45", res.Hints.CoordLastReadSeq)
	}
	if res.Hints.MonitorName != "monitor" {
		t.Fatalf("MonitorName = %q, want monitor", res.Hints.MonitorName)
	}
	if len(res.Hints.UnfinishedWorkers) != 2 || res.Hints.UnfinishedWorkers[0] != "worker-active" || res.Hints.UnfinishedWorkers[1] != "worker-unread" {
		t.Fatalf("UnfinishedWorkers = %v, want [worker-active worker-unread]", res.Hints.UnfinishedWorkers)
	}
	if res.Hints.AliveSubagents != 1 {
		t.Fatalf("AliveSubagents = %d, want 1 (deduped against members.json)", res.Hints.AliveSubagents)
	}
	if res.Hints.UndeliveredCount != 1 {
		t.Fatalf("UndeliveredCount = %d, want 1", res.Hints.UndeliveredCount)
	}
	if res.Hints.InterruptedTasks != 6 {
		t.Fatalf("InterruptedTasks = %d, want 6 (capped at newest 6)", res.Hints.InterruptedTasks)
	}

	// Verify Tier-1 blueprint sections & expected safe content.
	for _, want := range []string{
		"## Swarm Rehydration Blueprint",
		"### Goal",
		"### Roster",
		"Completed `[done]` Items (Do Not Redo)",
		"Initial schema landed cleanly",
		"Unfinished Workers to Re-`add`",
		"worker-active",
		"worker-unread",
		"Verify zero leaks",
		"internal/app/parser.go",
		"go test ./internal/app -run TestParser",
		"flaky-test-investigator",
		"Background build finished with warning",
		"Interrupted Background Tasks (6)",
	} {
		if !strings.Contains(res.Tier1Markdown, want) {
			t.Errorf("Tier1Markdown missing expected %q\n---\n%s", want, res.Tier1Markdown)
		}
	}

	// Verify cmd-one (4th oldest command) was trimmed to last 3 commands.
	if strings.Contains(res.Tier1Markdown, "echo cmd-one") || strings.Contains(res.Tier2Markdown, "echo cmd-one") {
		t.Error("expected child commands to keep only last 3, but found oldest cmd-one")
	}

	// Verify Tier-2 board tail kept newest 40 (post #45 present, post #1 dropped because 45 > 40).
	if !strings.Contains(res.Tier2Markdown, "### #45 — worker-active") {
		t.Errorf("Tier2Markdown missing newest board post #45")
	}
	if strings.Contains(res.Tier2Markdown, "### #1 —") {
		t.Errorf("Tier2Markdown should drop post #1 when >40 posts exist")
	}
	// Verify oldest task-1.log was dropped (only newest 6: task-2..task-7).
	if strings.Contains(res.Tier2Markdown, "task-1 final line") {
		t.Error("expected oldest task-1.log to be excluded by newest-6 cap")
	}
	if !strings.Contains(res.Tier2Markdown, "task-7 final line") {
		t.Error("expected newest task-7 tail to be present")
	}

	// STRICT ZERO-LEAKAGE ASSERTIONS across BOTH Tier-1 and Tier-2!
	combined := res.Tier1Markdown + "\n" + res.Tier2Markdown
	forbidden := []string{
		coordID,
		swarmID,
		doneWorkerID,
		activeWorkerID,
		unreadWorkerID,
		monitorID,
		narratorID,
		subagentID,
		reqID1,
		reqID2,
		undelivMsgUUID,
		undelivSenderUUID,
		undelivRecipUUID,
		undelivReqUUID,
		taskFileUUID,
		worktreeUUID,
		secretYa29,
		"ya29.",
		secretRefresh,
		"1//0gSuperSecret",
		secretAPIKey,
		"AIzaSyD",
		secretGH,
		"ghp_1234",
		"BEGIN RSA PRIVATE KEY",
		"MIIEowIBAAKCAQEA",
		secretEmail,
		thoughtSig,
		"PRIVATE_NESTED_THINKING_SCRATCHPAD",
		"SECRET_SYSTEM_MESSAGE_SHOULD_DROP",
		"SECRET_ERROR_MESSAGE_SHOULD_DROP",
		"HIDDEN_INTERNAL_CONTROL_MSG",
		"[swarm] new board message #45",
		"antigravity-cli/worktrees/",
		"antigravity-cli/brain/",
	}
	for _, needle := range forbidden {
		if strings.Contains(combined, needle) {
			t.Errorf("ZERO-LEAKAGE VIOLATION: found forbidden token %q in rendered orchestration output", needle)
		}
	}

	// Verify DetectSessionOrchestrationHints returns matching lightweight hints.
	hints := DetectSessionOrchestrationHints(home, coordID, cwd)
	if !hints.SwarmActive || hints.CoordLastReadSeq != 45 || hints.MonitorName != "monitor" ||
		hints.AliveSubagents != 1 || hints.UndeliveredCount != 1 || hints.InterruptedTasks != 7 {
		t.Fatalf("unexpected lightweight hints: %+v", hints)
	}
}

func TestSwarmActiveFalseWhenAllWorkersDoneAndCaughtUp(t *testing.T) {
	home := t.TempDir()
	convID := "11111111-2222-3333-4444-555555555555"
	swarmDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "swarm")
	if err := os.MkdirAll(swarmDir, 0o700); err != nil {
		t.Fatalf("mkdir swarm: %v", err)
	}
	writeFileTest(t, filepath.Join(swarmDir, "swarm.json"), `{"swarm_id":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee","head":2}`)
	writeFileTest(t, filepath.Join(swarmDir, "members.json"), `[
		{"name":"coordinator","role":"coordinator","status":"working","last_read_seq":2},
		{"name":"monitor","role":"monitor","status":"working","wake_mode":"working","last_read_seq":1},
		{"name":"narrator","role":"narrator","status":"working","wake_mode":"working","last_read_seq":1},
		{"name":"worker-a","role":"worker","status":"waiting","wake_mode":"waiting","last_read_seq":2},
		{"name":"worker-killed","role":"worker","status":"killed","wake_mode":"working","killed":true,"last_read_seq":1}
	]`)
	writeFileTest(t, filepath.Join(swarmDir, "board.jsonl"), strings.Join([]string{
		`{"seq":1,"agent":"coordinator","kind":"brief","text":"@worker-a finish task"}`,
		`{"seq":2,"agent":"worker-a","text":"@coordinator [done] finished task"}`,
	}, "\n")+"\n")

	hints := DetectSessionOrchestrationHints(home, convID, "")
	if hints.SwarmActive {
		t.Fatalf("expected SwarmActive == false when only monitor/narrator/killed remain active, got %+v", hints)
	}
	if len(hints.UnfinishedWorkers) != 0 {
		t.Fatalf("expected 0 UnfinishedWorkers, got %v", hints.UnfinishedWorkers)
	}
}

func TestSwarmActiveFalseWhenDoneWorkersParkBeforeLaterSiblingPosts(t *testing.T) {
	home := t.TempDir()
	convID := "22222222-3333-4444-5555-666666666666"
	swarmDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "swarm")
	if err := os.MkdirAll(swarmDir, 0o700); err != nil {
		t.Fatalf("mkdir swarm: %v", err)
	}
	// worker-a posted [done] at #3 and parked with mentions_only:true (last_read_seq=3).
	// worker-b finished later at #4 and casually referenced @worker-a in its [done] summary.
	writeFileTest(t, filepath.Join(swarmDir, "swarm.json"), `{"swarm_id":"bbbbbbbb-cccc-dddd-eeee-ffffffffffff","head":4}`)
	writeFileTest(t, filepath.Join(swarmDir, "members.json"), `[
		{"name":"coordinator","role":"coordinator","status":"working","last_read_seq":4},
		{"name":"worker-a","role":"worker","status":"waiting","wake_mode":"waiting","last_read_seq":3},
		{"name":"worker-b","role":"worker","status":"waiting","wake_mode":"waiting","last_read_seq":4}
	]`)
	writeFileTest(t, filepath.Join(swarmDir, "board.jsonl"), strings.Join([]string{
		`{"seq":1,"agent":"coordinator","kind":"brief","text":"@worker-a analyze module A"}`,
		`{"seq":2,"agent":"coordinator","kind":"brief","text":"@worker-b analyze module B"}`,
		`{"seq":3,"agent":"worker-a","text":"@coordinator [done] module A analysis complete"}`,
		`{"seq":4,"agent":"worker-b","text":"@coordinator [done] module B done (corroborating @worker-a findings in #3)"}`,
	}, "\n")+"\n")

	hints := DetectSessionOrchestrationHints(home, convID, "")
	if hints.SwarmActive {
		t.Fatalf("completed swarm with parked [done] worker-a must have SwarmActive == false, got %+v", hints)
	}
	if len(hints.UnfinishedWorkers) != 0 {
		t.Fatalf("expected 0 UnfinishedWorkers, got %v", hints.UnfinishedWorkers)
	}

	// If coordinator subsequently assigns new work to @worker-a at #5, worker-a
	// MUST become unfinished again until it posts a newer [done].
	writeFileTest(t, filepath.Join(swarmDir, "swarm.json"), `{"swarm_id":"bbbbbbbb-cccc-dddd-eeee-ffffffffffff","head":5}`)
	writeFileTest(t, filepath.Join(swarmDir, "board.jsonl"), strings.Join([]string{
		`{"seq":1,"agent":"coordinator","kind":"brief","text":"@worker-a analyze module A"}`,
		`{"seq":2,"agent":"coordinator","kind":"brief","text":"@worker-b analyze module B"}`,
		`{"seq":3,"agent":"worker-a","text":"@coordinator [done] module A analysis complete"}`,
		`{"seq":4,"agent":"worker-b","text":"@coordinator [done] module B done (corroborating @worker-a findings in #3)"}`,
		`{"seq":5,"agent":"coordinator","text":"@worker-a Wave 2 follow-up: patch module A"}`,
	}, "\n")+"\n")

	hints2 := DetectSessionOrchestrationHints(home, convID, "")
	if !hints2.SwarmActive || len(hints2.UnfinishedWorkers) != 1 || hints2.UnfinishedWorkers[0] != "worker-a" {
		t.Fatalf("expected worker-a unfinished after new coordinator assignment, got %+v", hints2)
	}
}

func TestRenderSwarmTier2BoardEnforcesPostAndTotalCaps(t *testing.T) {
	posts := make([]SwarmBoardPost, 0, 50)
	bigBody := strings.Repeat("x", 6000)
	for i := 1; i <= 50; i++ {
		posts = append(posts, SwarmBoardPost{
			Seq:       i,
			Agent:     "worker-a",
			Text:      fmt.Sprintf("post-%02d %s", i, bigBody),
			RequestID: fmt.Sprintf("00000000-0000-0000-0000-%012d", i),
		})
	}
	out := RenderSwarmTier2Board(posts, HandoffRedactionSet{})
	if len(out) > maxSwarmBoardTotalBytes {
		t.Fatalf("RenderSwarmTier2Board length = %d, exceeds cap %d", len(out), maxSwarmBoardTotalBytes)
	}
	if !strings.Contains(out, "### #50 — worker-a") {
		t.Fatal("expected newest post #50 to be retained under 48 KB cap")
	}
	if strings.Contains(out, "### #10 —") {
		t.Fatal("expected oldest post #10 to be dropped")
	}
}

func mustJSONLine(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return string(b)
}

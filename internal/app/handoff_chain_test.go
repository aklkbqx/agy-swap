package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/aklkbqx/agy-swap/v3/internal/config"
)

func TestPostCompactActiveWorkNoStall(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "post-compact-repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Pre-checkpoint in_progress/pending steps followed by CHECKPOINT must NOT stall (ActiveWork=true),
	// while still clearing stale step titles from latestSteps and rendered markdown.
	convActive := "10101010-1234-1234-1234-1234567890ab"
	writeTranscriptFixture(t, home, convActive, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"content":"Finish the migration"}`,
		`{"type":"PLANNER_RESPONSE","step_index":2,"tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"done","title":"Step 1 done"},{"status":"in_progress","title":"Step 2 active pre-cp"},{"status":"pending","title":"Step 3 remaining"}]}}]}`,
		`{"type":"CHECKPOINT","step_index":3,"content":"## Next Steps\n- Complete Step 2 and Step 3."}`,
	})
	res, err := buildCleanHandoffBrief(home, convActive, workspace, defaultHandoffMaxBytes)
	if err != nil {
		t.Fatalf("buildCleanHandoffBrief failed: %v", err)
	}
	if !res.ActiveWork {
		t.Fatalf("post-compact incomplete steps must set ActiveWork=true to prevent stall:\n%s", res.Markdown)
	}
	if res.StepCount != 0 || res.ActiveStepCount != 0 {
		t.Fatalf("latestSteps should still be reset after checkpoint, got steps=%d active=%d", res.StepCount, res.ActiveStepCount)
	}
	if strings.Contains(res.Markdown, "Step 2 active pre-cp") {
		t.Fatalf("stale pre-checkpoint step title should not be rendered into post-checkpoint brief:\n%s", res.Markdown)
	}

	// 2. Pre-checkpoint steps ALL done followed by CHECKPOINT stays idle (ActiveWork=false).
	convDone := "20202020-1234-1234-1234-1234567890ab"
	writeTranscriptFixture(t, home, convDone, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"content":"Finish small task"}`,
		`{"type":"PLANNER_RESPONSE","step_index":2,"tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"done","title":"Only step"}]}}]}`,
		`{"type":"CHECKPOINT","step_index":3,"content":"## Next Steps\n- All done."}`,
	})
	resDone, err := buildCleanHandoffBrief(home, convDone, workspace, defaultHandoffMaxBytes)
	if err != nil {
		t.Fatalf("buildCleanHandoffBrief(done) failed: %v", err)
	}
	if resDone.ActiveWork {
		t.Fatalf("all-done pre-checkpoint steps must remain idle (ActiveWork=false)")
	}

	// 3. ForceActiveWork (e.g. hints.SwarmActive) overrides idle post-checkpoint state.
	resForced, err := buildCleanHandoffBriefWithChain(home, convDone, workspace, handoffBriefOptions{}, handoffBriefExtra{
		ForceActiveWork: true,
	})
	if err != nil {
		t.Fatalf("buildCleanHandoffBriefWithChain(ForceActiveWork) failed: %v", err)
	}
	if !resForced.ActiveWork {
		t.Fatal("ForceActiveWork=true must yield ActiveWork=true")
	}

	// 4. Chain with unattended /goal mode forces ActiveWork=true even after clean compaction.
	goalChain := &HandoffChain{
		ChainID: "chain-goal-test",
		GoalAnchor: HandoffGoalAnchor{
			InitialRequest: "/goal run overnight migration",
			ModeState:      handoffModeState{ActiveSlashModes: []string{"/goal"}},
		},
	}
	if !goalChain.HasUnattendedMode() {
		t.Fatal("HasUnattendedMode() must be true for /goal")
	}
	resGoal, err := buildCleanHandoffBriefWithChain(home, convDone, workspace, handoffBriefOptions{}, handoffBriefExtra{
		Chain: goalChain,
	})
	if err != nil {
		t.Fatalf("buildCleanHandoffBriefWithChain(goalChain) failed: %v", err)
	}
	if !resGoal.ActiveWork {
		t.Fatal("unattended /goal chain must yield ActiveWork=true after compaction")
	}
}

func TestOvernightChainedHandoff10SwapsNoStallOrGoalDecay(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "overnight-repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	paths := config.Paths{
		Home:      home,
		ConfigDir: filepath.Join(home, ".gemini", "agy-swap"),
	}

	gitBin, gitLookErr := exec.LookPath("git")
	hasGit := gitLookErr == nil && gitBin != ""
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
	if hasGit {
		runGit("init")
		if err := os.WriteFile(filepath.Join(workspace, "base.go"), []byte("package demo\nfunc Base() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit("add", ".")
		runGit("commit", "-m", "chore: initial base commit")
	}

	// Seed deep .task-brain and .beads trackers in workspace.
	tbDir := filepath.Join(workspace, ".task-brain")
	beadsDir := filepath.Join(workspace, ".beads")
	if err := os.MkdirAll(tbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(beadsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	featureJSON := `{
		"features": [
			{"id":"F-001","title":"Done feature","status":"verified"},
			{"id":"F-002","title":"Seamless 10-swap continuity","status":"in_progress","acceptance_criteria":["Zero goal decay across 10 swaps","Thai language preserved","Zero secret leakage"]},
			{"id":"F-003","title":"Release docs","status":"pending"}
		]
	}`
	if err := os.WriteFile(filepath.Join(tbDir, "feature-list.json"), []byte(featureJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	var progLines []string
	for i := 1; i <= 55; i++ {
		progLines = append(progLines, fmt.Sprintf("progress-entry-%02d: checkpoint log line", i))
	}
	if err := os.WriteFile(filepath.Join(tbDir, "progress.md"), []byte(strings.Join(progLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	beadsLines := []string{
		`{"id":"agyswa-1","title":"Active chain continuity","status":"in_progress"}`,
		`{"id":"agyswa-2","title":"Ready task one","status":"ready"}`,
		`{"id":"agyswa-3","title":"Ready task two","status":"ready"}`,
		`{"id":"agyswa-4","title":"Ready task three","status":"ready"}`,
		`{"id":"agyswa-5","title":"Ready task four","status":"ready"}`,
		`{"id":"agyswa-6","title":"Ready task five","status":"ready"}`,
		`{"id":"agyswa-7","title":"Ready task six overflow","status":"ready"}`,
	}
	if err := os.WriteFile(filepath.Join(beadsDir, "issues.jsonl"), []byte(strings.Join(beadsLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	chain, err := LoadOrCreateHandoffChain(paths, "", workspace, os.Getpid())
	if err != nil {
		t.Fatalf("LoadOrCreateHandoffChain failed: %v", err)
	}
	if !strings.HasPrefix(chain.ChainID, "chain-") {
		t.Fatalf("unexpected ChainID format: %q", chain.ChainID)
	}

	const originalGoal = "/plan /goal ช่วยสร้างระบบ Seamless Continuity v3.0 ให้ครบทุก Milestone ห้ามลืมข้อกำหนดหลัก"
	secretToken := "ya29" + ".a0ARrdaM_SECRET_SHOULD_NEVER_PERSIST_1234567890"
	const leakEmail = "owner.private@gmail.com"
	const leakInstallID = "inst_secret_identifier_998877"

	var lastBrief handoffBriefResult
	var lastBriefPath string
	var firstBriefPath string
	var firstMediaPath string

	for swap := 1; swap <= 10; swap++ {
		convID := fmt.Sprintf("%08x-1234-1234-1234-1234567890ab", swap)
		redactionSet := HandoffRedactionSet{
			UUIDs:    []string{convID},
			Emails:   []string{leakEmail},
			Literals: []string{leakInstallID},
		}

		var lines []string
		switch swap {
		case 1:
			// Swap 1: real Thai user request with /plan /goal, Q&A decision, and a brain artifact to stage.
			brainDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID)
			if mkErr := os.MkdirAll(brainDir, 0o700); mkErr != nil {
				t.Fatal(mkErr)
			}
			if wErr := os.WriteFile(filepath.Join(brainDir, "implementation_plan.md"), []byte("# Plan\nMilestone 5 notes\n"), 0o600); wErr != nil {
				t.Fatal(wErr)
			}
			lines = []string{
				fmt.Sprintf(`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"content":%q}`, originalGoal+" token="+secretToken+" "+leakEmail+" "+leakInstallID),
				`{"type":"PLANNER_RESPONSE","step_index":2,"tool_calls":[{"id":"qa-1","name":"ask_question","args":{"question":"Keep fail-closed redaction?"}}]}`,
				`{"type":"GENERIC","tool_call_id":"qa-1","content":"User answered:\nStrictest fail-closed always."}`,
				`{"type":"PLANNER_RESPONSE","step_index":3,"tool_calls":[{"id":"cmd-1","name":"run_command","args":{"CommandLine":"go test ./internal/app"}}]}`,
				fmt.Sprintf(`{"type":"GENERIC","tool_call_id":"cmd-1","content":%q}`, "Command exited with code 1\nFAIL attempt-01 token="+secretToken),
				`{"type":"CHECKPOINT","step_index":4,"content":"## Next Steps\n- Continue Milestone 5."}`,
			}
		case 5:
			// Swap 5: human adds a refinement mid-chain.
			lines = []string{
				fmt.Sprintf(`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"content":%q}`, "/goal Session auto-swapped due to quota. Read "+lastBriefPath+" immediately and continue the in-progress task."),
				`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":2,"content":"เพิ่มเติม: ต้องรองรับ ring buffer 8 รายการด้วย"}`,
				`{"type":"PLANNER_RESPONSE","step_index":3,"tool_calls":[{"id":"cmd-5","name":"run_command","args":{"CommandLine":"go test -race ./internal/app"}}]}`,
				`{"type":"GENERIC","tool_call_id":"cmd-5","content":"Command exited with code 1\nFAIL attempt-05"}`,
				`{"type":"CHECKPOINT","step_index":4,"content":"## Next Steps\n- Implement ring buffer cap."}`,
			}
		default:
			// Swaps 2..4, 6..10: ONLY synthetic auto-swap prompts + failed command + verification on swap 10.
			cmdLine := fmt.Sprintf("go test ./internal/app -run TestStep%02d", swap)
			cmdResult := fmt.Sprintf("Command exited with code 1\nFAIL attempt-%02d", swap)
			if swap == 10 {
				cmdLine = "go test -race ./internal/app"
				cmdResult = "Command exited with code 0\nPASS ok internal/app"
			}
			lines = []string{
				fmt.Sprintf(`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"content":%q}`, "/goal Session auto-swapped due to quota. Read "+lastBriefPath+" immediately and continue the in-progress task."),
				fmt.Sprintf(`{"type":"PLANNER_RESPONSE","step_index":2,"tool_calls":[{"id":"cmd-%d","name":"run_command","args":{"CommandLine":%q}}]}`, swap, cmdLine),
				fmt.Sprintf(`{"type":"GENERIC","tool_call_id":"cmd-%d","content":%q}`, swap, cmdResult),
				fmt.Sprintf(`{"type":"CHECKPOINT","step_index":3,"content":"## Next Steps\n- Continue swap %d work."}`, swap),
			}
		}
		writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", lines)

		if hasGit {
			fileName := fmt.Sprintf("step_%02d.go", swap)
			if wErr := os.WriteFile(filepath.Join(workspace, fileName), []byte(fmt.Sprintf("package demo\nfunc Step%02d() {}\n", swap)), 0o644); wErr != nil {
				t.Fatal(wErr)
			}
			runGit("add", fileName)
			runGit("commit", "-m", fmt.Sprintf("feat: complete step %02d", swap))
		}

		// Reload chain from disk on every swap to verify persistence & zero corruption.
		reloaded, reloadErr := LoadOrCreateHandoffChain(paths, chain.ChainID, workspace, os.Getpid())
		if reloadErr != nil {
			t.Fatalf("swap %d LoadOrCreateHandoffChain failed: %v", swap, reloadErr)
		}
		chain = reloaded

		scan := newHandoffTranscriptScan(workspace)
		scan.readTranscript(home, convID)
		if updErr := UpdateHandoffChain(paths, chain, HandoffChainUpdate{
			Scan:         scan,
			IncrementGen: true,
		}, redactionSet); updErr != nil {
			t.Fatalf("swap %d UpdateHandoffChain failed: %v", swap, updErr)
		}

		built, buildErr := buildCleanHandoffBriefWithChain(home, convID, workspace, handoffBriefOptions{
			MaxBytes:        defaultHandoffMaxBytes,
			ContextMaxBytes: defaultHandoffContextMaxBytes,
			RedactEmails:    []string{leakEmail},
		}, handoffBriefExtra{
			RedactionSet:        redactionSet,
			Chain:               chain,
			OrchestrationTier1:  "## Swarm Rehydration Blueprint\n- Worker `modes-chain`: active\n",
			OrchestrationTier2:  "## Swarm Board Tail\n- #36 modes-chain started\n",
			TargetConfirmedPaid: true,
		})
		if buildErr != nil {
			t.Fatalf("swap %d buildCleanHandoffBriefWithChain failed: %v", swap, buildErr)
		}
		if !built.ActiveWork {
			t.Fatalf("swap %d stalled (ActiveWork=false) during /goal chain!", swap)
		}

		briefPath, ctxPath, writeErr := writeHandoffBriefWithContextAndSet(home, workspace, built.Markdown, built.ContextMarkdown, redactionSet)
		if writeErr != nil {
			t.Fatalf("swap %d writeHandoffBriefWithContextAndSet failed: %v", swap, writeErr)
		}
		if pinErr := UpdateHandoffChain(paths, chain, HandoffChainUpdate{
			BriefPath:   briefPath,
			ContextPath: ctxPath,
			StagedMedia: built.StagedFiles,
		}, redactionSet); pinErr != nil {
			t.Fatalf("swap %d pin update failed: %v", swap, pinErr)
		}
		if swap == 1 {
			firstBriefPath = briefPath
			if len(built.StagedFiles) > 0 {
				firstMediaPath = built.StagedFiles[0]
			}
		}
		lastBrief = built
		lastBriefPath = briefPath
	}

	// Verify 10-swap invariants on chain state and final rendered brief.
	if chain.Generation != 10 {
		t.Fatalf("chain.Generation = %d, want 10", chain.Generation)
	}
	if !strings.Contains(chain.GoalAnchor.InitialRequest, "ช่วยสร้างระบบ Seamless Continuity v3.0") {
		t.Fatalf("InitialRequest decayed after 10 swaps: %q", chain.GoalAnchor.InitialRequest)
	}
	if !chain.GoalAnchor.ModeState.PlanModeActive {
		t.Fatal("sticky PlanModeActive lost across 10 swaps")
	}
	if !chain.GoalAnchor.ModeState.hasSlashMode("/goal") {
		t.Fatalf("sticky /goal lost across 10 swaps: %v", chain.GoalAnchor.ModeState.ActiveSlashModes)
	}
	if !strings.HasPrefix(chain.GoalAnchor.ModeState.UserLanguage, "Thai") {
		t.Fatalf("sticky UserLanguage lost across 10 swaps: %q", chain.GoalAnchor.ModeState.UserLanguage)
	}
	if len(chain.FailedApproaches) != maxChainFailedApproaches {
		t.Fatalf("FailedApproaches ring buffer len = %d, want %d: %v", len(chain.FailedApproaches), maxChainFailedApproaches, chain.FailedApproaches)
	}
	joinedFailed := strings.Join(chain.FailedApproaches, "\n")
	if strings.Contains(joinedFailed, "attempt-01") {
		t.Fatalf("oldest failed approach should have been evicted from ring buffer of 8: %v", chain.FailedApproaches)
	}
	if !strings.Contains(joinedFailed, "attempt-02") || !strings.Contains(joinedFailed, "attempt-09") {
		t.Fatalf("expected newest 8 failed approaches (attempt-02..attempt-09), got: %v", chain.FailedApproaches)
	}
	if !strings.Contains(chain.LastVerification, "go test -race ./internal/app") || !strings.Contains(chain.LastVerification, "(ok)") {
		t.Fatalf("unexpected LastVerification: %q", chain.LastVerification)
	}

	// Verify final brief preserves original verbatim goal, human refinement, Q&A decision,
	// mode/language header, ground-truth ledger, deep task tracker, and orchestration sections.
	for _, want := range []string{
		"## Session Mode & Language",
		"Primary Slash Mode: `/goal`",
		"Plan Mode: active (`--mode plan`)",
		"Thai (ภาษาไทย)",
		"## Canonical Goal Anchor",
		"ช่วยสร้างระบบ Seamless Continuity v3.0",
		"เพิ่มเติม: ต้องรองรับ ring buffer 8 รายการด้วย",
		"Keep fail-closed redaction?",
		"Strictest fail-closed always.",
		"## Ground-Truth Execution Ledger",
		"### Last Verification",
		"### Failed Approaches (Do Not Repeat)",
		"verified=1, in_progress=1, pending=1",
		"AC: Zero goal decay across 10 swaps",
		"progress-entry-55",
		"`agyswa-1` [in_progress]",
		"`agyswa-6` [ready] Ready task five",
		"## Swarm Rehydration Blueprint",
	} {
		if !strings.Contains(lastBrief.Markdown, want) {
			t.Fatalf("swap 10 Tier-1 brief missing %q:\n%s", want, lastBrief.Markdown)
		}
	}
	if strings.Contains(lastBrief.Markdown, "progress-entry-10:") {
		t.Fatalf("progress.md tail-40 included line older than last 40:\n%s", lastBrief.Markdown)
	}
	if strings.Contains(lastBrief.Markdown, "Ready task six overflow") {
		t.Fatalf("beads ready list exceeded top 5 cap:\n%s", lastBrief.Markdown)
	}
	if hasGit && !strings.Contains(lastBrief.Markdown, "feat: complete step 10") {
		t.Fatalf("GroundTruthLedger missing commits since BaseGitHead:\n%s", lastBrief.Markdown)
	}
	if !strings.Contains(lastBrief.ContextMarkdown, "## Swarm Board Tail") {
		t.Fatalf("Tier-2 ContextMarkdown missing OrchestrationTier2 section:\n%s", lastBrief.ContextMarkdown)
	}

	// Security & privacy invariants: ChainID NEVER emitted in prompts; zero secrets/emails/literals in brief or chain JSON.
	chainFile, err := handoffChainFilePath(paths, chain.ChainID)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(chainFile)
	if err != nil {
		t.Fatalf("chain file missing: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("chain file mode = %04o, want 0600", info.Mode().Perm())
	}
	chainRawBytes, err := os.ReadFile(chainFile)
	if err != nil {
		t.Fatal(err)
	}
	chainRaw := string(chainRawBytes)

	for _, forbidden := range []string{secretToken, leakEmail, leakInstallID} {
		if strings.Contains(chainRaw, forbidden) {
			t.Fatalf("chain JSON leaked forbidden value %q:\n%s", forbidden, chainRaw)
		}
		if strings.Contains(lastBrief.Markdown, forbidden) {
			t.Fatalf("Tier-1 brief leaked forbidden value %q:\n%s", forbidden, lastBrief.Markdown)
		}
		if strings.Contains(lastBrief.ContextMarkdown, forbidden) {
			t.Fatalf("Tier-2 context leaked forbidden value %q:\n%s", forbidden, lastBrief.ContextMarkdown)
		}
	}
	if strings.Contains(lastBrief.Markdown, chain.ChainID) || strings.Contains(lastBrief.ContextMarkdown, chain.ChainID) {
		t.Fatalf("ChainID %q must NEVER be emitted into rendered prompts", chain.ChainID)
	}

	// Verify pruneOldHandoffs pins briefs & staged media referenced by our live chain JSON.
	handoffDir := filepath.Join(paths.ConfigDir, "handoffs")
	for i := 0; i < maxRetainedHandoffs+5; i++ {
		if _, _, wErr := writeHandoffBriefWithContext(home, workspace, "# Unrelated brief", "## Body\ncontent"); wErr != nil {
			t.Fatal(wErr)
		}
	}
	pruneOldHandoffs(handoffDir, 2)
	if _, statErr := os.Stat(firstBriefPath); statErr != nil {
		t.Fatalf("live chain-pinned brief %q was wrongly pruned: %v", firstBriefPath, statErr)
	}
	if firstMediaPath != "" {
		if _, statErr := os.Stat(firstMediaPath); statErr != nil {
			t.Fatalf("live chain-pinned media %q was wrongly pruned: %v", firstMediaPath, statErr)
		}
	}
}

func TestStartAndCollectHandoffBriefSwap1HasGoalAnchorAndNoEmptyMediaLeak(t *testing.T) {
	app, _, _ := newPhaseTestApp(t)
	home := app.paths.Home
	workspace := filepath.Join(t.TempDir(), "swap1-repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	convID := "abababab-1111-2222-3333-444444444444"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"content":"/goal Ship Swap 1 GoalAnchor without lag"}`,
		`{"type":"PLANNER_RESPONSE","step_index":2,"tool_calls":[{"id":"c1","name":"run_command","args":{"CommandLine":"go test ./internal/app -run TestBroken"}}]}`,
		`{"type":"GENERIC","tool_call_id":"c1","content":"Command exited with code 1\nFAIL TestBroken"}`,
		`{"type":"PLANNER_RESPONSE","step_index":3,"tool_calls":[{"id":"c2","name":"run_command","args":{"CommandLine":"go test ./internal/app -run TestFixed"}}]}`,
		`{"type":"GENERIC","tool_call_id":"c2","content":"Command exited with code 0\nPASS ok internal/app"}`,
	})

	chain, err := LoadOrCreateHandoffChain(app.paths, "", workspace, os.Getpid())
	if err != nil {
		t.Fatalf("LoadOrCreateHandoffChain failed: %v", err)
	}
	sess := &runNowSession{
		settings: defaultSettings(),
		cwd:      workspace,
		chain:    chain,
	}

	briefCh := app.startHandoffBriefWithSet(sess, convID, "", HandoffRedactionSet{UUIDs: []string{convID}}, true)
	briefFile, res, _ := app.collectHandoffBriefFull(sess, "clean-summary", false, true, "target@example.invalid", briefCh)
	if briefFile == "" {
		t.Fatal("expected briefFile to be written on swap 1")
	}
	raw, readErr := os.ReadFile(briefFile)
	if readErr != nil {
		t.Fatalf("read swap 1 brief failed: %v", readErr)
	}
	md := string(raw)
	for _, want := range []string{
		"## Canonical Goal Anchor",
		"Ship Swap 1 GoalAnchor without lag",
		"### Last Verification",
		"TestFixed",
		"### Failed Approaches (Do Not Repeat)",
		"TestBroken",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("swap 1 brief missing %q (1-swap lag):\n%s", want, md)
		}
	}
	if !res.ActiveWork {
		t.Fatal("expected ActiveWork=true for /goal session on swap 1")
	}

	// No empty handoffs/media/<slug>-<ts> directory should be leaked when there
	// are no uploads, artifacts, or rescued worktree patches.
	mediaDir := filepath.Join(home, ".gemini", "agy-swap", "handoffs", handoffMediaDirName)
	if entries, readErr := os.ReadDir(mediaDir); readErr == nil && len(entries) > 0 {
		t.Fatalf("expected 0 leaked empty media dirs on non-media swap, found %d", len(entries))
	}

	// PreScanned reuse must not depend on re-reading the transcript file and must
	// not mutate the caller's scan snapshot.
	preScan := newHandoffTranscriptScan(workspace)
	preScan.readTranscript(home, convID)
	origTurnText := preScan.turns[0].text
	if rmErr := os.Remove(conversationTranscriptPath(home, convID)); rmErr != nil {
		t.Fatal(rmErr)
	}
	reused, err := buildCleanHandoffBriefWithChain(home, convID, workspace, handoffBriefOptions{
		MaxBytes: defaultHandoffMaxBytes,
	}, handoffBriefExtra{
		PreScanned: preScan,
	})
	if err != nil {
		t.Fatalf("buildCleanHandoffBriefWithChain(PreScanned) failed: %v", err)
	}
	if !strings.Contains(reused.Markdown, "Ship Swap 1 GoalAnchor without lag") {
		t.Fatalf("PreScanned brief lost user turn:\n%s", reused.Markdown)
	}
	if preScan.turns[0].text != origTurnText {
		t.Fatalf("PreScanned was mutated in place: got %q, want %q", preScan.turns[0].text, origTurnText)
	}
}

func TestWriteHandoffBriefSurvivesWhenActiveChainsPinOverRetentionCap(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "pinned-cap-repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	paths := config.Paths{
		Home:      home,
		ConfigDir: filepath.Join(home, ".gemini", "agy-swap"),
	}
	handoffsDir := filepath.Join(paths.ConfigDir, "handoffs")
	mediaRoot := filepath.Join(handoffsDir, handoffMediaDirName)
	if err := os.MkdirAll(mediaRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	// Pin maxRetainedHandoffs + 4 briefs & media dirs across 2 active chains
	// owned by this live PID so unpinnedBudget == 0 during pruning.
	for c := 0; c < 2; c++ {
		chain, err := LoadOrCreateHandoffChain(paths, "", workspace, os.Getpid())
		if err != nil {
			t.Fatal(err)
		}
		perChain := maxRetainedHandoffs/2 + 2
		for i := 0; i < perChain; i++ {
			stem := fmt.Sprintf("handoff-pinned-c%d-%02d", c, i)
			bp := filepath.Join(handoffsDir, stem+".md")
			if err := os.WriteFile(bp, []byte("# Pinned brief\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			mdir := filepath.Join(mediaRoot, fmt.Sprintf("pinned-c%d-%02d", c, i))
			if err := os.MkdirAll(mdir, 0o700); err != nil {
				t.Fatal(err)
			}
			mf := filepath.Join(mdir, "asset.txt")
			if err := os.WriteFile(mf, []byte("pinned"), 0o600); err != nil {
				t.Fatal(err)
			}
			chain.ReferencedBriefs = append(chain.ReferencedBriefs, bp)
			chain.ReferencedMedia = append(chain.ReferencedMedia, mf)
		}
		if err := SaveHandoffChain(paths, chain, HandoffRedactionSet{}); err != nil {
			t.Fatal(err)
		}
	}

	// Stage a brand-new patch and write a brand-new brief BEFORE pinning them in a chain.
	newStagingDir, err := EnsureHandoffStagingDir(home, workspace)
	if err != nil {
		t.Fatal(err)
	}
	patchPath, err := StageRedactedPatchFile(newStagingDir, "worker-a", "diff --git a/a.go b/a.go\n+ok\n", HandoffRedactionSet{})
	if err != nil {
		t.Fatal(err)
	}
	briefPath, ctxPath, err := writeHandoffBriefWithContextAndProtectedMedia(
		home,
		workspace,
		"# Clean Session Handoff\n\n## Latest Request & Exchange\nFresh brief\n",
		"# Redacted Handoff Context Bundle\n\n## Conversation Turns\nFresh context\n",
		HandoffRedactionSet{},
		[]string{patchPath},
	)
	if err != nil {
		t.Fatalf("writeHandoffBriefWithContextAndProtectedMedia failed: %v", err)
	}
	for _, p := range []string{briefPath, ctxPath, patchPath} {
		if _, statErr := os.Stat(p); statErr != nil {
			t.Fatalf("newly written handoff artifact %q was deleted by write-time pruning: %v", p, statErr)
		}
	}
}

func TestCollectTaskTrackerSummaryCentralizedFallbackAndSafety(t *testing.T) {
	fakeHome := t.TempDir()
	origHomeFn := taskBrainHomeDirFunc
	t.Cleanup(func() { taskBrainHomeDirFunc = origHomeFn })
	taskBrainHomeDirFunc = func() (string, error) { return fakeHome, nil }

	repoDir := filepath.Join(t.TempDir(), "my-central-repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	centralDir := filepath.Join(fakeHome, ".agents", "task-brain", "projects", "my-central-repo")
	centralBeads := filepath.Join(centralDir, ".beads")
	if err := os.MkdirAll(centralBeads, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(centralDir, "feature-list.json"), []byte(`{"features":[{"id":"F-009","title":"Central tracker pickup","status":"in_progress","acceptance_criteria":["Reads centralized project dir"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(centralDir, "progress.md"), []byte("line-1\ncentral-progress-marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(centralBeads, "issues.jsonl"), []byte(`{"id":"cent-1","title":"Active central bead","status":"in_progress"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	pointer := collectTaskTrackerPointer(repoDir)
	for _, want := range []string{
		"`~/.agents/task-brain/projects/my-central-repo/feature-list.json`",
		"`F-009` [in_progress] Central tracker pickup",
		"`~/.agents/task-brain/projects/my-central-repo/.beads/`",
		"`cent-1` [in_progress] Active central bead",
	} {
		if !strings.Contains(pointer, want) {
			t.Fatalf("centralized pointer missing %q:\n%s", want, pointer)
		}
	}
	if strings.Contains(pointer, fakeHome) {
		t.Fatalf("centralized summary must not expose raw home path %q:\n%s", fakeHome, pointer)
	}

	deep := collectDeepTaskTrackerSummary(repoDir)
	if !strings.Contains(deep, "AC: Reads centralized project dir") || !strings.Contains(deep, "central-progress-marker") {
		t.Fatalf("centralized deep summary missing AC or progress tail:\n%s", deep)
	}

	// Repo-local .task-brain takes precedence when present.
	localTB := filepath.Join(repoDir, ".task-brain")
	if err := os.MkdirAll(localTB, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localTB, "feature-list.json"), []byte(`{"features":[{"id":"L-001","title":"Local overrides central","status":"in_progress"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	localOut := collectTaskTrackerPointer(repoDir)
	if !strings.Contains(localOut, "`L-001` [in_progress] Local overrides central") || strings.Contains(localOut, "F-009") {
		t.Fatalf("expected repo-local .task-brain to override centralized tracker:\n%s", localOut)
	}

	// Symlinked centralized project directory must be refused fail-closed.
	if runtime.GOOS != "windows" {
		symRepo := filepath.Join(t.TempDir(), "sym-escape-repo")
		if err := os.MkdirAll(symRepo, 0o755); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "feature-list.json"), []byte(`{"features":[{"id":"BAD","title":"Escaped","status":"in_progress"}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(fakeHome, ".agents", "task-brain", "projects", "sym-escape-repo")); err != nil {
			t.Fatal(err)
		}
		if got := collectTaskTrackerPointer(symRepo); got != "" {
			t.Fatalf("symlinked central task-brain project must be ignored, got:\n%s", got)
		}
	}
}

func TestHandoffChainPlanModeClearsOnExitPlanModeAndFast(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "plan-clear-repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	paths := config.Paths{
		Home:      home,
		ConfigDir: filepath.Join(home, ".gemini", "agy-swap"),
	}
	chain, err := LoadOrCreateHandoffChain(paths, "", workspace, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}

	// 1. Enter Plan Mode on swap 1.
	conv1 := "1111aaaa-1234-1234-1234-1234567890ab"
	writeTranscriptFixture(t, home, conv1, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"content":"/plan Design the feature"}`,
		`{"type":"PLANNER_RESPONSE","step_index":2,"tool_calls":[{"id":"e1","name":"enter_plan_mode","args":{}}]}`,
	})
	scan1 := newHandoffTranscriptScan(workspace)
	scan1.readTranscript(home, conv1)
	if err := UpdateHandoffChain(paths, chain, HandoffChainUpdate{Scan: scan1, IncrementGen: true}, HandoffRedactionSet{}); err != nil {
		t.Fatal(err)
	}
	if !chain.GoalAnchor.ModeState.PlanModeActive {
		t.Fatal("expected PlanModeActive=true after swap 1 /plan")
	}

	// 2. Exit Plan Mode via exit_plan_mode with empty args {} (no plan/reason field),
	// even if caller passes a stale ModeState with PlanModeActive=true.
	conv2 := "2222bbbb-1234-1234-1234-1234567890ab"
	writeTranscriptFixture(t, home, conv2, "transcript_full.jsonl", []string{
		`{"type":"PLANNER_RESPONSE","step_index":1,"tool_calls":[{"id":"x1","name":"exit_plan_mode","args":{}}]}`,
	})
	scan2 := newHandoffTranscriptScan(workspace)
	scan2.readTranscript(home, conv2)
	staleMode := handoffModeState{PlanModeActive: true}
	if err := UpdateHandoffChain(paths, chain, HandoffChainUpdate{Scan: scan2, ModeState: &staleMode, IncrementGen: true}, HandoffRedactionSet{}); err != nil {
		t.Fatal(err)
	}
	if chain.GoalAnchor.ModeState.PlanModeActive {
		t.Fatal("exit_plan_mode with empty args must clear PlanModeActive in HandoffChain")
	}
	if hdr := resolveBriefModeHeader(handoffBriefExtra{Chain: chain}, scan2, true, HandoffRedactionSet{}); strings.Contains(hdr, "Plan Mode: active") {
		t.Fatalf("mode header must not show Plan Mode active after exit_plan_mode:\n%s", hdr)
	}

	// 3. Re-enter via /plan, then clear via /fast even when stale ModeState is true.
	conv3 := "3333cccc-1234-1234-1234-1234567890ab"
	writeTranscriptFixture(t, home, conv3, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"content":"/plan Re-plan phase 2"}`,
	})
	scan3 := newHandoffTranscriptScan(workspace)
	scan3.readTranscript(home, conv3)
	if err := UpdateHandoffChain(paths, chain, HandoffChainUpdate{Scan: scan3, IncrementGen: true}, HandoffRedactionSet{}); err != nil {
		t.Fatal(err)
	}
	if !chain.GoalAnchor.ModeState.PlanModeActive {
		t.Fatal("expected PlanModeActive=true after /plan")
	}

	conv4 := "4444dddd-1234-1234-1234-1234567890ab"
	writeTranscriptFixture(t, home, conv4, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"content":"/fast Execute directly now"}`,
	})
	scan4 := newHandoffTranscriptScan(workspace)
	scan4.readTranscript(home, conv4)
	if err := UpdateHandoffChain(paths, chain, HandoffChainUpdate{Scan: scan4, ModeState: &staleMode, IncrementGen: true}, HandoffRedactionSet{}); err != nil {
		t.Fatal(err)
	}
	if chain.GoalAnchor.ModeState.PlanModeActive {
		t.Fatal("/fast must clear PlanModeActive in HandoffChain")
	}

	// 4. Authoritative ModeState{PlanModeActive: false} (without Scan) also clears.
	chain.GoalAnchor.ModeState.PlanModeActive = true
	cleared := handoffModeState{PlanModeActive: false}
	if err := UpdateHandoffChain(paths, chain, HandoffChainUpdate{ModeState: &cleared}, HandoffRedactionSet{}); err != nil {
		t.Fatal(err)
	}
	if chain.GoalAnchor.ModeState.PlanModeActive {
		t.Fatal("authoritative ModeState{PlanModeActive:false} must clear PlanModeActive")
	}
}

func TestCollectHandoffBriefFullCleansUpDiscardedSpeculativeStagingDir(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	home := a.paths.Home
	workspace := filepath.Join(t.TempDir(), "spec-cleanup-repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}

	convID := "5555eeee-1234-1234-1234-1234567890ab"
	brainDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID)
	if err := os.MkdirAll(brainDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brainDir, "plan.md"), []byte("# Plan\nImplement feature cleanly.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"content":"/boost Build the feature according to plan.md"}`,
		`{"type":"PLANNER_RESPONSE","step_index":2,"content":"Working through plan.md now."}`,
	})

	// Simulate an orphaned speculative paid staging dir plus a shared worktree patch dir.
	specDir, err := EnsureHandoffStagingDir(home, workspace)
	if err != nil {
		t.Fatal(err)
	}
	specAsset := filepath.Join(specDir, "plan.md")
	if err := os.WriteFile(specAsset, []byte("speculative paid artifact"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Sleep 2ms via unique dir name so worktree patch staging dir is distinct.
	patchDir := filepath.Join(home, ".gemini", "agy-swap", "handoffs", handoffMediaDirName, "worktree-patches-keep")
	if err := os.MkdirAll(patchDir, 0o700); err != nil {
		t.Fatal(err)
	}
	patchFile := filepath.Join(patchDir, "worker.patch")
	if err := os.WriteFile(patchFile, []byte("diff --git a/a.go b/a.go\n+ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Unrelated path outside handoffs/media/ must NEVER be touched.
	outsideDir := filepath.Join(t.TempDir(), "outside-keep")
	if err := os.MkdirAll(outsideDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outsideDir, "important.txt")
	if err := os.WriteFile(outsideFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	scan := newHandoffTranscriptScan(workspace)
	scan.readTranscript(home, convID)
	modeState := handoffModeState{ActiveSlashModes: []string{"/boost"}}
	briefCh := make(chan handoffBriefMsg, 1)
	briefCh <- handoffBriefMsg{
		res: handoffBriefResult{
			Markdown:    "# Paid Speculative Brief\n",
			StagedFiles: []string{specAsset, patchFile, outsideFile},
			ActiveWork:  true,
		},
		modeState: modeState,
		scan:      scan,
		opts:      handoffBriefOptions{MaxBytes: defaultHandoffMaxBytes},
		extra: handoffBriefExtra{
			PreScanned:          scan,
			ExtraStagedFiles:    []string{patchFile},
			TargetConfirmedPaid: true,
		},
		convID:          convID,
		speculativePaid: true,
	}

	sess := &runNowSession{cwd: workspace, settings: defaultSettings()}
	_, rebuilt, _ := a.collectHandoffBriefFull(sess, "clean-summary", true, false, "free@example.invalid", briefCh)

	// Rebuilt brief must exist and its staged files (including patchFile) must remain on disk.
	if len(rebuilt.StagedFiles) == 0 {
		t.Fatal("expected rebuilt brief to stage artifacts and retain worktree patch")
	}
	for _, kept := range rebuilt.StagedFiles {
		if _, statErr := os.Stat(kept); statErr != nil {
			t.Fatalf("rebuilt staged file %q missing after cleanup: %v", kept, statErr)
		}
	}
	// Orphaned speculative paid staging directory must be removed.
	if _, statErr := os.Stat(specDir); !os.IsNotExist(statErr) {
		t.Fatalf("discarded speculative staging dir %q was not cleaned up (statErr=%v)", specDir, statErr)
	}
	// Shared worktree patch file and unrelated outside directory must stay intact.
	if _, statErr := os.Stat(patchFile); statErr != nil {
		t.Fatalf("retained worktree patch %q was erroneously removed: %v", patchFile, statErr)
	}
	if _, statErr := os.Stat(outsideFile); statErr != nil {
		t.Fatalf("outside path %q was erroneously touched: %v", outsideFile, statErr)
	}

	// Coarse-clock shared staging dir case: prevStaged has <dir>/upload.png and
	// nextStaged has nested <dir>/patches/w.patch -> <dir> MUST be preserved!
	sharedDir := filepath.Join(home, ".gemini", "agy-swap", "handoffs", handoffMediaDirName, "shared-coarse-clock")
	sharedPatchesDir := filepath.Join(sharedDir, "patches")
	if err := os.MkdirAll(sharedPatchesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sharedUpload := filepath.Join(sharedDir, "upload.png")
	sharedPatch := filepath.Join(sharedPatchesDir, "w.patch")
	if err := os.WriteFile(sharedUpload, []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sharedPatch, []byte("diff --git a/w.go b/w.go\n+ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cleanupOrphanedSpeculativeStagingDirs(home, []string{sharedUpload}, []string{sharedPatch})
	if _, statErr := os.Stat(sharedPatch); statErr != nil {
		t.Fatalf("shared staging dir with nested nextStaged patch %q was erroneously deleted: %v", sharedPatch, statErr)
	}
	if _, statErr := os.Stat(sharedDir); statErr != nil {
		t.Fatalf("shared staging dir %q was erroneously deleted: %v", sharedDir, statErr)
	}
}

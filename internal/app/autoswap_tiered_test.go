package app

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func seedTieredAccounts(t *testing.T, a *Application, now time.Time) *Accounts {
	t.Helper()
	accs := NewAccounts()
	accA := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now)
	accA["token_data"] = sampleTokenWithRefresh("at-a", "rt-a", now.Add(time.Hour))
	accA["installation_id"] = "inst-a-1111"
	accA["installation_uuid"] = "uuid-a-1111"
	accB := seedFamilyQuotaAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, now)
	accB["token_data"] = sampleTokenWithRefresh("at-b", "rt-b", now.Add(time.Hour))
	accB["installation_id"] = "inst-b-2222"
	accB["installation_uuid"] = "uuid-b-2222"
	accFree := seedFamilyQuotaAccount("free@example.invalid", "free-tier", "Free", 95, 95, now)
	accFree["token_data"] = sampleTokenWithRefresh("at-free", "rt-free", now.Add(time.Hour))
	accFree["installation_id"] = "inst-free-3333"
	accFree["installation_uuid"] = "uuid-free-3333"
	accs.Set("a@example.invalid", accA)
	accs.Set("b@example.invalid", accB)
	accs.Set("free@example.invalid", accFree)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accA, "token_data"), "a@example.invalid")
	return accs
}

func TestTieredSameAccountResumeUnderCleanSummaryModeActiveAndIdle(t *testing.T) {
	origPace, origWait, origNow := autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow
	t.Cleanup(func() { autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow = origPace, origWait, origNow })

	var paceCalls atomic.Int32
	autoSwapPaceSleep = func(context.Context, time.Duration) { paceCalls.Add(1) }
	autoSwapWaitSleep = func(context.Context, time.Duration) {}
	now := time.Now().UTC().Truncate(time.Second)
	autoSwapNow = func() time.Time { return now }

	cases := []struct {
		name           string
		transcript     []string
		runArgs        []string
		wantPromptFlag string
		wantContinue   bool
	}{
		{
			name: "active work emits --resume with -i continue",
			transcript: []string{
				`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Implement feature alpha"}`,
				`{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"in_progress","title":"Implement feature alpha"}]}}]}`,
			},
			runArgs:        []string{"--resume", "11111111-1111-1111-1111-111111111111", "--model", "gemini-4-neon"},
			wantPromptFlag: "-i",
			wantContinue:   true,
		},
		{
			name: "active work in print mode emits --resume with -p continue",
			transcript: []string{
				`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Run checks"}`,
			},
			runArgs:        []string{"--resume", "11111111-1111-1111-1111-111111111111", "-p", "Run checks"},
			wantPromptFlag: "-p",
			wantContinue:   true,
		},
		{
			name: "idle session emits bare --resume without prompt",
			transcript: []string{
				`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Say hi"}`,
				`{"type":"PLANNER_RESPONSE","content":"Hi! Ready when you are."}`,
			},
			runArgs:        []string{"--resume", "11111111-1111-1111-1111-111111111111", "-i", "Say hi"},
			wantPromptFlag: "",
			wantContinue:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			paceCalls.Store(0)
			a, _, _ := newPhaseTestApp(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
					_, _ = w.Write([]byte(`{"cloudaicompanionProject":"p","paidTier":{"id":"g1-ultra-tier"}}`))
				case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
					_, _ = w.Write([]byte(`{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.9,"resetTime":"` + isoTime(now.Add(4*time.Hour)) + `"}]}]}`))
				case strings.HasSuffix(r.URL.Path, "fetchAvailableModels"):
					_, _ = w.Write([]byte(`{"models":{"gemini-4-neon":{}}}`))
				case strings.HasSuffix(r.URL.Path, "oauth"):
					_, _ = w.Write([]byte(`{"access_token":"at-a","expires_in":3600}`))
				default:
					_, _ = w.Write([]byte(`{}`))
				}
			}))
			defer srv.Close()
			a.http.cloudAPI = srv.URL + "/"
			a.http.oauthURL = srv.URL + "/oauth"
			seedTieredAccounts(t, a, now)
			convID := "11111111-1111-1111-1111-111111111111"
			writeTranscriptFixture(t, a.paths.Home, convID, "transcript_full.jsonl", tc.transcript)
			a.recordConversationOwner(convID, "a@example.invalid", now)

			settings, _ := a.loadSettings()
			settings.AutoSwap.Enabled = true
			settings.AutoSwap.HandoffMode = "clean-summary"
			if err := a.store.SaveSettings(settings); err != nil {
				t.Fatal(err)
			}

			var uiBuf bytes.Buffer
			s := &runNowSession{
				opts:           extendedOptions{RunArgs: tc.runArgs},
				settings:       settings,
				command:        "agy",
				handoffMode:    "clean-summary",
				cwd:            a.paths.Home,
				autoSwapActive: true,
				interactiveTTY: true,
				isAgyTarget:    true,
				ui:             newAutoSwapTransitionUI(&uiBuf, false),
			}
			child := runChildOutcome{Class: agyErrClassAuth, Trigger: "auth"}
			next, code, relaunch := a.recoverRunNow(context.Background(), s, child, recoveryHistory{}, 0, "a@example.invalid", "", tc.runArgs)
			if !relaunch || code != 0 {
				t.Fatalf("recoverRunNow = (code=%d, relaunch=%v), want (0, true)", code, relaunch)
			}
			if paceCalls.Load() != 0 {
				t.Fatalf("same-account recovery must have 0s pacing jitter, got %d pace sleeps", paceCalls.Load())
			}
			joined := strings.Join(next.Args, " ")
			if !strings.Contains(joined, "--resume "+convID) {
				t.Fatalf("same-account recovery under clean-summary must still --resume %s, got %q", convID, next.Args)
			}
			if tc.wantContinue {
				if !strings.Contains(joined, " "+tc.wantPromptFlag+" ") || !strings.Contains(joined, "Continue the in-progress task") {
					t.Fatalf("active-work resume must pass %s continue prompt, got %q", tc.wantPromptFlag, next.Args)
				}
			} else {
				if strings.Contains(joined, " -i ") || strings.Contains(joined, " -p ") {
					t.Fatalf("idle resume must emit bare --resume without prompt, got %q", next.Args)
				}
			}
			// Verify no wasted clean-summary brief was written for same-account resume.
			handoffDir := filepath.Join(a.paths.Home, ".gemini", "handoffs")
			if entries, err := os.ReadDir(handoffDir); err == nil && len(entries) > 0 {
				t.Fatalf("same-account resume must skip writing handoff brief, found %d files", len(entries))
			}
		})
	}
}

func TestTieredRefreshSessionAccountSkipsIDEReloadAndSyncsIdentity(t *testing.T) {
	origCheck := ideRunningCheck
	origAllow := allowIDEHubReloadInTests
	t.Cleanup(func() {
		ideRunningCheck = origCheck
		allowIDEHubReloadInTests = origAllow
	})
	var ideChecks atomic.Int32
	ideRunningCheck = func() bool {
		ideChecks.Add(1)
		return true
	}
	allowIDEHubReloadInTests = true

	reset := isoTime(time.Now().UTC().Add(4 * time.Hour))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			_, _ = w.Write([]byte(`{"cloudaicompanionProject":"p","paidTier":{"id":"g1-ultra-tier"}}`))
		case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
			_, _ = w.Write([]byte(`{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.9,"resetTime":"` + reset + `"}]}]}`))
		case strings.HasSuffix(r.URL.Path, "fetchAvailableModels"):
			_, _ = w.Write([]byte(`{"models":{"gemini-4-neon":{}}}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	a, _, _ := newPhaseTestApp(t)
	a.http.cloudAPI = srv.URL + "/"
	a.http.oauthURL = srv.URL + "/oauth"
	now := time.Now().UTC().Truncate(time.Second)
	accs := seedTieredAccounts(t, a, now)

	// Poison local installation_id file before refresh so we verify syncAccountLocalIdentity runs.
	idPath := filepath.Join(a.paths.Home, ".gemini", "antigravity-cli", "installation_id")
	if err := os.MkdirAll(filepath.Dir(idPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(idPath, []byte("wrong-id"), 0o600); err != nil {
		t.Fatal(err)
	}

	if !a.refreshSessionAccount(context.Background(), accs, "a@example.invalid") {
		t.Fatal("refreshSessionAccount failed unexpectedly")
	}
	if ideChecks.Load() != 0 {
		t.Fatalf("refreshSessionAccount must skip IDE reload, saw %d IDE checks", ideChecks.Load())
	}
	gotID, _ := os.ReadFile(idPath)
	if strings.TrimSpace(string(gotID)) != "inst-a-1111" {
		t.Fatalf("installation_id = %q, want inst-a-1111", strings.TrimSpace(string(gotID)))
	}
}

func TestTieredConversationOwnerRecordedAtLaunchAndFromLog(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake agy harness runs on Unix")
	}
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC().Truncate(time.Second)
	seedTieredAccounts(t, a, now)

	// 1. Launch with --resume records owner immediately even when child exits 0 without recovery.
	fakeAgy := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(fakeAgy, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.Targets["agy"] = TargetConfig{Command: fakeAgy, Enabled: true}
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	launchConv := "22222222-2222-2222-2222-222222222222"
	if code := a.Run(context.Background(), []string{"run", "now", "--auto-swap", "--", "--resume", launchConv}); code != 0 {
		t.Fatalf("run exited %d", code)
	}
	if got := a.conversationOwner(launchConv); got != "a@example.invalid" {
		t.Fatalf("owner(%s) = %q, want a@example.invalid recorded at launch", launchConv, got)
	}

	// 2. Launch without --resume records owner as soon as child log emits a conversation UUID.
	logConv := "33333333-3333-3333-3333-333333333333"
	origPoll := autoSwapPollInterval
	t.Cleanup(func() { autoSwapPollInterval = origPoll })
	autoSwapPollInterval = 15 * time.Millisecond

	logWriterAgy := filepath.Join(t.TempDir(), "agy")
	script := `#!/bin/sh
log=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--log-file" ]; then log="$2"; shift 2; continue; fi
  shift
done
if [ -n "$log" ]; then
  echo 'I1202 10:00:00.000000 1 server.go:1883] Sending user message to conversation ` + logConv + ` (items=1, media=0)' >> "$log"
fi
sleep 0.08
exit 0
`
	if err := os.WriteFile(logWriterAgy, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	settings, _ = a.loadSettings()
	settings.Targets["agy"] = TargetConfig{Command: logWriterAgy, Enabled: true}
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if code := a.Run(context.Background(), []string{"run", "now", "--auto-swap", "--", "-p", "hello"}); code != 0 {
		t.Fatalf("log-based run exited %d", code)
	}
	if got := a.conversationOwner(logConv); got != "a@example.invalid" {
		t.Fatalf("owner(%s) = %q, want a@example.invalid recorded from child log", logConv, got)
	}
}

func TestTieredCrossAccountCleanHandoffWritesTier2ContextAndRedactsEmails(t *testing.T) {
	origPace, origNow := autoSwapPaceSleep, autoSwapNow
	t.Cleanup(func() { autoSwapPaceSleep, autoSwapNow = origPace, origNow })
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	now := time.Now().UTC().Truncate(time.Second)
	autoSwapNow = func() time.Time { return now }

	a, _, _ := newPhaseTestApp(t)
	accs := seedTieredAccounts(t, a, now)
	// Also save a custom-domain account email (example.com is ordinarily preserved unless in RedactEmails).
	savedCustom := seedFamilyQuotaAccount("owner@example.com", "g1-pro-tier", "Google AI Pro", 50, 50, now)
	accs.Set("owner@example.com", savedCustom)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}

	convID := "44444444-4444-4444-4444-444444444444"
	// 0-user-turn transcript (only assistant/tool/command output) to verify FallbackPrompt + Tier-2 context bundle.
	writeTranscriptFixture(t, a.paths.Home, convID, "transcript_full.jsonl", []string{
		`{"type":"PLANNER_RESPONSE","content":"Checked account owner@example.com and a@example.invalid; running tests now.","tool_calls":[{"id":"call-1","name":"run_command","args":{"CommandLine":"go test ./internal/app"}}]}`,
		`{"type":"GENERIC","tool_call_id":"call-1","output":"Command exited with code 1\n--- FAIL: TestAlpha (owner@example.com)\nFAIL\tgithub.com/aklkbqx/agy-swap/v3/internal/app"}`,
	})
	a.recordConversationOwner(convID, "a@example.invalid", now)

	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.MinDwellSeconds = 0
	settings.AutoSwap.HandoffMode = "clean-summary"
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	s := &runNowSession{
		opts:           extendedOptions{RunArgs: []string{"-i", "Fix failing TestAlpha for owner@example.com"}},
		settings:       settings,
		command:        "agy",
		handoffMode:    "clean-summary",
		cwd:            a.paths.Home,
		autoSwapActive: true,
		interactiveTTY: true,
		isAgyTarget:    true,
		ui:             newAutoSwapTransitionUI(&bytes.Buffer{}, false),
	}
	child := runChildOutcome{Class: agyErrClassQuota, Trigger: "quota", Family: "gemini"}
	next, code, relaunch := a.recoverRunNow(context.Background(), s, child, recoveryHistory{}, 0, "a@example.invalid", "", []string{"--resume", convID})
	if !relaunch || code != 0 {
		t.Fatalf("recoverRunNow = (code=%d, relaunch=%v), want (0, true)", code, relaunch)
	}
	joined := strings.Join(next.Args, " ")
	idx := strings.Index(joined, "Read ")
	if idx < 0 {
		t.Fatalf("missing handoff brief path in relaunch args: %q", next.Args)
	}
	briefPath := strings.Fields(joined[idx+len("Read "):])[0]
	contextPath := strings.TrimSuffix(briefPath, ".md") + "-context.md"

	briefRaw, err := os.ReadFile(briefPath)
	if err != nil {
		t.Fatalf("read tier-1 brief: %v", err)
	}
	ctxInfo, err := os.Stat(contextPath)
	if err != nil {
		t.Fatalf("expected tier-2 context bundle at %s: %v", contextPath, err)
	}
	if runtime.GOOS != "windows" && ctxInfo.Mode().Perm() != 0o600 {
		t.Fatalf("tier-2 context mode = %v, want 0600", ctxInfo.Mode().Perm())
	}
	ctxRaw, err := os.ReadFile(contextPath)
	if err != nil {
		t.Fatalf("read tier-2 context: %v", err)
	}

	briefStr, ctxStr := string(briefRaw), string(ctxRaw)
	if !strings.Contains(briefStr, "## On-Demand Context Bundle") || !strings.Contains(briefStr, contextPath) {
		t.Fatalf("tier-1 brief missing context bundle TOC pointing to %s:\n%s", contextPath, briefStr)
	}
	if !strings.Contains(briefStr, "Fix failing TestAlpha") {
		t.Fatalf("tier-1 brief missing FallbackPrompt from -i args:\n%s", briefStr)
	}
	for _, leaked := range []string{"owner@example.com", "a@example.invalid", convID} {
		if strings.Contains(briefStr, leaked) {
			t.Fatalf("tier-1 brief leaked %q:\n%s", leaked, briefStr)
		}
		if strings.Contains(ctxStr, leaked) {
			t.Fatalf("tier-2 context leaked %q:\n%s", leaked, ctxStr)
		}
	}
}

func TestTieredFailClosedTOSAndVerifyHaltWithoutSwapping(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake agy harness runs on Unix")
	}
	origPoll, origSettle, origGrace, origCap := autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap
	origPace, origWait, origNow := autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow
	t.Cleanup(func() {
		autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap = origPoll, origSettle, origGrace, origCap
		autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow = origPace, origWait, origNow
	})
	autoSwapPollInterval = 15 * time.Millisecond
	autoSwapSettleDelay = 15 * time.Millisecond
	autoSwapFlushGrace = 40 * time.Millisecond
	autoSwapDrainHardCap = 300 * time.Millisecond
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	autoSwapWaitSleep = func(context.Context, time.Duration) {}
	now := time.Now().UTC().Truncate(time.Second)
	autoSwapNow = func() time.Time { return now }

	cases := []struct {
		name        string
		line        string
		viaLogFile  bool
		wantCircuit bool
		wantVerify  bool
	}{
		{
			name:        "TOS_VIOLATION via child log trips circuit and halts",
			line:        `E1202 10:00:00.000000 1 errorreport.go:282] failed to get load code assist response: TOS_VIOLATION: account suspended`,
			viaLogFile:  true,
			wantCircuit: true,
		},
		{
			name:        "TOS_VIOLATION via piped stderr trips circuit and halts",
			line:        `E1202 10:00:00.000000 1 errorreport.go:282] agent executor error: TOS_VIOLATION: violating the terms of service`,
			viaLogFile:  false,
			wantCircuit: true,
		},
		{
			name:       "VALIDATION_REQUIRED via child log marks verify_required and halts",
			line:       `E1202 10:00:00.000000 1 errorreport.go:282] failed to get load code assist response: HTTP 403 VALIDATION_REQUIRED: verify your account`,
			viaLogFile: true,
			wantVerify: true,
		},
		{
			name:       "VALIDATION_REQUIRED via piped stderr marks verify_required and halts",
			line:       `E1202 10:00:00.000000 1 errorreport.go:282] agent executor error: HTTP 403 VALIDATION_REQUIRED: account verification required`,
			viaLogFile: false,
			wantVerify: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, _, errOut := newPhaseTestApp(t)
			seedTieredAccounts(t, a, now)

			dir := t.TempDir()
			launchLog := filepath.Join(dir, "launches")
			binName := "fake-agy"
			if tc.viaLogFile {
				binName = "agy"
			}
			binPath := filepath.Join(dir, binName)
			var script string
			if tc.viaLogFile {
				script = `#!/bin/sh
echo "LAUNCH $*" >> ` + shellQuoteDouble(launchLog) + `
log=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--log-file" ]; then log="$2"; shift 2; continue; fi
  shift
done
if [ -n "$log" ]; then
  echo '` + tc.line + `' >> "$log"
fi
sleep 5
exit 0
`
			} else {
				script = `#!/bin/sh
echo "LAUNCH $*" >> ` + shellQuoteDouble(launchLog) + `
echo '` + tc.line + `' >&2
exit 1
`
			}
			if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			settings, _ := a.loadSettings()
			settings.AutoSwap.Enabled = true
			settings.AutoSwap.MinDwellSeconds = 0
			settings.Quota.CandidateStaleSeconds = 3600
			settings.Targets["agy"] = TargetConfig{Command: binPath, Enabled: true}
			if err := a.store.SaveSettings(settings); err != nil {
				t.Fatal(err)
			}

			code := a.Run(context.Background(), []string{"run", "now", "--auto-swap", "--", "-p", "run check"})
			if code == 0 {
				t.Fatalf("fatal halt must exit non-zero, err=%q", errOut.String())
			}
			rawLaunches, _ := os.ReadFile(launchLog)
			launches := strings.Split(strings.TrimSpace(string(rawLaunches)), "\n")
			if len(launches) != 1 {
				t.Fatalf("must halt after 1 launch without swapping to B, got %d launches: %q", len(launches), launches)
			}
			if tc.wantCircuit {
				st := a.loadAutoSwapState()
				if !st.CircuitOpen {
					t.Fatalf("TOS_VIOLATION must persist CircuitOpen=true, got %+v", st)
				}
			}
			if tc.wantVerify {
				accs, err := a.store.Load(false)
				if err != nil {
					t.Fatal(err)
				}
				elig, inelig := accountEligibility(accs.ByEmail["a@example.invalid"])
				rawElig := getMap(accs.ByEmail["a@example.invalid"]["eligibility"])
				if !inelig || elig == nil || elig.Suspended || elig.Reason != "VALIDATION_REQUIRED" || getString(rawElig, "state") != "verify_required" {
					t.Fatalf("VALIDATION_REQUIRED must mark account verify_required, got elig=%+v raw=%+v inelig=%v", elig, rawElig, inelig)
				}
				// Active disk account must NOT have rotated to B.
				if got := a.credentials.StoredActiveEmail(); !strings.EqualFold(got, "a@example.invalid") {
					t.Fatalf("VALIDATION_REQUIRED must not cascade to another account, active=%q", got)
				}
			}
		})
	}
}

func TestTieredOptInCrossAccountResumePaidProactiveAndFreeTierFallback(t *testing.T) {
	origPace, origNow := autoSwapPaceSleep, autoSwapNow
	t.Cleanup(func() { autoSwapPaceSleep, autoSwapNow = origPace, origNow })
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	now := time.Now().UTC().Truncate(time.Second)
	autoSwapNow = func() time.Time { return now }

	convID := "55555555-5555-5555-5555-555555555555"

	t.Run("opt-in resume + Paid target preserves --resume after proactive /compact and pre-builds 2-tier fallback", func(t *testing.T) {
		a, _, errOut := newPhaseTestApp(t)
		seedTieredAccounts(t, a, now)
		writeTranscriptFixture(t, a.paths.Home, convID, "transcript_full.jsonl", []string{
			`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Implement phase 6A"}`,
			`{"type":"CHECKPOINT","content":"## Task Overview\nCompacted on A cleanly\n## Next Steps\n- Continue on B"}`,
		})
		a.recordConversationOwner(convID, "a@example.invalid", now)

		settings, _ := a.loadSettings()
		settings.AutoSwap.Enabled = true
		settings.AutoSwap.MinDwellSeconds = 0
		settings.AutoSwap.HandoffMode = "resume"
		settings.AutoSwap.AllowCrossAccountResume = true
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}

		comp := a.newProactiveCompactor(&runNowSession{cwd: a.paths.Home, settings: settings})
		comp.recordCheckpoint(compactCheckpointResult{
			Email:      "a@example.invalid",
			ConvID:     convID,
			Checkpoint: transcriptCheckpoint{StepIndex: 5, CreatedAt: now, Status: "DONE", Content: "## Task Overview\nCompacted on A cleanly"},
		})
		s := &runNowSession{
			opts:           extendedOptions{RunArgs: []string{"--resume", convID, "--model", "gemini"}},
			settings:       settings,
			command:        "agy",
			handoffMode:    "resume",
			cwd:            a.paths.Home,
			autoSwapActive: true,
			interactiveTTY: true,
			isAgyTarget:    true,
			ui:             newAutoSwapTransitionUI(&bytes.Buffer{}, false),
			compactor:      comp,
		}
		child := runChildOutcome{Class: agyErrClassProactive, Trigger: "proactive", Family: "gemini"}
		next, code, relaunch := a.recoverRunNow(context.Background(), s, child, recoveryHistory{}, 0, "a@example.invalid", "", s.opts.RunArgs)
		if !relaunch || code != 0 {
			t.Fatalf("recoverRunNow = (code=%d, relaunch=%v), want (0, true)", code, relaunch)
		}
		joined := strings.Join(next.Args, " ")
		if !strings.Contains(joined, "--resume "+convID) {
			t.Fatalf("Paid opt-in cross-account proactive swap must preserve --resume %s, got %q", convID, next.Args)
		}
		if strings.Contains(joined, "/compact") {
			t.Fatalf("must never run /compact on Account B: %q", next.Args)
		}
		if !comp.wasAttempted("b@example.invalid") {
			t.Fatal("Account B must be marked attempted on proactiveCompactor after cross-account --resume so B is never compacted")
		}
		bBridge, _ := newTestBridge(false)
		bModel := &sessionModel{}
		bModel.set("Orchestrator (Neon)", "gemini")
		comp.quotaPct = func(string, string) (float64, bool) { return 5, true }
		comp.contextSize = func(string) (int, bool) { return 200000, true }
		comp.swapPossible = func(string, autoSwapNeed) bool { return true }
		comp.timing.Idle = 0
		if plan, ok := comp.eligible(&monitorSession{bridge: bBridge, model: bModel, email: "b@example.invalid", args: next.Args}); ok {
			t.Fatalf("proactiveCompactor must NEVER allow /compact on Account B after cross-account --resume, got plan=%+v", plan)
		}
		if !next.ResumeFallback.active || next.ResumeFallback.briefFile == "" {
			t.Fatalf("expected 1-shot clean fallback armed with pre-built brief, got %+v", next.ResumeFallback)
		}
		if _, err := os.Stat(next.ResumeFallback.briefFile); err != nil {
			t.Fatalf("pre-built fallback brief missing on disk: %v", err)
		}
		if !strings.Contains(errOut.String(), "reuses conversation trajectory across accounts") {
			t.Fatalf("expected cross-account resume warning on stderr, got %q", errOut.String())
		}
	})

	t.Run("opt-in resume + Free-tier target auto-falls back to 2-tier clean+checkpoint with notice", func(t *testing.T) {
		a, _, errOut := newPhaseTestApp(t)
		accs := NewAccounts()
		accA := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 8, 50, now)
		accA["token_data"] = sampleTokenWithRefresh("at-a", "rt-a", now.Add(time.Hour))
		accFree := seedFamilyQuotaAccount("free@example.invalid", "free-tier", "Free", 95, 95, now)
		accFree["token_data"] = sampleTokenWithRefresh("at-free", "rt-free", now.Add(time.Hour))
		accs.Set("a@example.invalid", accA)
		accs.Set("free@example.invalid", accFree)
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accA, "token_data"), "a@example.invalid")
		writeTranscriptFixture(t, a.paths.Home, convID, "transcript_full.jsonl", []string{
			`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Work on task"}`,
		})
		a.recordConversationOwner(convID, "a@example.invalid", now)

		settings, _ := a.loadSettings()
		settings.AutoSwap.Enabled = true
		settings.AutoSwap.MinDwellSeconds = 0
		settings.AutoSwap.HandoffMode = "resume"
		settings.AutoSwap.AllowCrossAccountResume = true
		settings.AutoSwap.ExcludeFreeTier = false
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}

		var uiBuf bytes.Buffer
		comp := a.newProactiveCompactor(&runNowSession{cwd: a.paths.Home, settings: settings})
		comp.recordCheckpoint(compactCheckpointResult{
			Email:      "a@example.invalid",
			ConvID:     convID,
			Checkpoint: transcriptCheckpoint{StepIndex: 5, CreatedAt: now, Status: "DONE", Content: "## Task Overview\nFree fallback checkpoint"},
		})
		s := &runNowSession{
			opts:           extendedOptions{RunArgs: []string{"--resume", convID}},
			settings:       settings,
			command:        "agy",
			handoffMode:    "resume",
			cwd:            a.paths.Home,
			autoSwapActive: true,
			interactiveTTY: true,
			isAgyTarget:    true,
			ui:             newAutoSwapTransitionUI(&uiBuf, false),
			compactor:      comp,
		}
		child := runChildOutcome{Class: agyErrClassProactive, Trigger: "proactive", Family: "gemini"}
		next, code, relaunch := a.recoverRunNow(context.Background(), s, child, recoveryHistory{}, 0, "a@example.invalid", "", s.opts.RunArgs)
		if !relaunch || code != 0 {
			t.Fatalf("recoverRunNow = (code=%d, relaunch=%v), want (0, true)", code, relaunch)
		}
		joined := strings.Join(next.Args, " ")
		if strings.Contains(joined, "--resume") || strings.Contains(joined, convID) {
			t.Fatalf("Free-tier target must auto-fall back to clean-summary (no --resume), got %q", next.Args)
		}
		if !strings.Contains(uiBuf.String(), "clean+checkpoint") {
			t.Fatalf("expected clean+checkpoint UI label on Free-tier proactive fallback, got %q", uiBuf.String())
		}
		if !strings.Contains(strings.ToLower(errOut.String()), "free-tier") {
			t.Fatalf("expected Free-tier auto-fallback notice on stderr, got %q", errOut.String())
		}
	})
}

func TestTieredOneShotCleanFallbackLadder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake agy harness runs on Unix")
	}
	origPoll, origSettle, origGrace, origCap := autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap
	origPace, origWait, origNow := autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow
	t.Cleanup(func() {
		autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap = origPoll, origSettle, origGrace, origCap
		autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow = origPace, origWait, origNow
	})
	autoSwapPollInterval = 15 * time.Millisecond
	autoSwapSettleDelay = 15 * time.Millisecond
	autoSwapFlushGrace = 40 * time.Millisecond
	autoSwapDrainHardCap = 300 * time.Millisecond
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	autoSwapWaitSleep = func(context.Context, time.Duration) {
		t.Fatal("1-shot clean fallback must not wait for dwell or budget")
	}
	now := time.Now().UTC().Truncate(time.Second)
	autoSwapNow = func() time.Time { return now }

	convID := "66666666-6666-6666-6666-666666666666"

	runLadder := func(t *testing.T, bBehavior string) (code int, launches []string, outStr, errStr string, state AutoSwapState) {
		t.Helper()
		a, out, errOut := newPhaseTestApp(t)
		seedTieredAccounts(t, a, now)
		writeTranscriptFixture(t, a.paths.Home, convID, "transcript_full.jsonl", []string{
			`{"type":"USER_INPUT","source":"USER_EXPLICIT","content":"Finish tiered fallback ladder"}`,
		})
		a.recordConversationOwner(convID, "a@example.invalid", now)

		dir := t.TempDir()
		launchLog := filepath.Join(dir, "launches")
		counterPath := filepath.Join(dir, "b-count")
		agyBin := filepath.Join(dir, "agy")
		script := `#!/bin/sh
acct="$(cat ` + shellQuoteDouble(a.paths.GoogleAccounts) + ` 2>/dev/null || true)"
who=b
if echo "$acct" | grep -q "a@example.invalid"; then who=a; fi
echo "$who $*" >> ` + shellQuoteDouble(launchLog) + `
log=""
args="$*"
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--log-file" ]; then log="$2"; shift 2; continue; fi
  shift
done
if [ "$who" = "a" ]; then
  if [ -n "$log" ]; then
    echo 'E1202 10:00:00.000000 1 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached.: RESOURCE_EXHAUSTED' >> "$log"
  fi
  sleep 2
  exit 1
fi
cnt=0
if [ -f ` + shellQuoteDouble(counterPath) + ` ]; then cnt=$(cat ` + shellQuoteDouble(counterPath) + `); fi
cnt=$((cnt + 1))
echo "$cnt" > ` + shellQuoteDouble(counterPath) + `
` + bBehavior + `
`
		if err := os.WriteFile(agyBin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.Enabled = true
		settings.AutoSwap.HandoffMode = "resume"
		settings.AutoSwap.AllowCrossAccountResume = true
		settings.AutoSwap.MinDwellSeconds = 900
		settings.AutoSwap.MaxSwapsPerHour = 1
		settings.Quota.CandidateStaleSeconds = 3600
		settings.Targets["agy"] = TargetConfig{Command: agyBin, Enabled: true}
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}

		code = a.Run(context.Background(), []string{"run", "now", "--auto-swap", "--", "--resume", convID})
		raw, _ := os.ReadFile(launchLog)
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		return code, lines, out.String(), errOut.String(), a.loadAutoSwapState()
	}

	t.Run("400 INVALID_ARGUMENT before first turn triggers 1-shot clean fallback on B without burning budget", func(t *testing.T) {
		bBehavior := `
if [ "$cnt" -eq 1 ]; then
  if [ -n "$log" ]; then
    echo 'E1202 10:00:01.000000 1 errorreport.go:282] agent executor error: HTTP 400 INVALID_ARGUMENT: foreign trajectory' >> "$log"
  fi
  sleep 2
  exit 1
fi
echo "FALLBACK_RECOVERED"
exit 0
`
		code, launches, outStr, errStr, st := runLadder(t, bBehavior)
		if code != 0 || !strings.Contains(outStr, "FALLBACK_RECOVERED") {
			t.Fatalf("expected clean fallback recovery, code=%d out=%q err=%q launches=%q", code, outStr, errStr, launches)
		}
		if len(launches) != 3 {
			t.Fatalf("expected 3 launches (A -> B --resume -> B clean brief), got %d: %q", len(launches), launches)
		}
		if !strings.HasPrefix(launches[1], "b ") || !strings.Contains(launches[1], "--resume "+convID) {
			t.Fatalf("launch 2 must be B with --resume %s, got %q", convID, launches[1])
		}
		if !strings.HasPrefix(launches[2], "b ") || strings.Contains(launches[2], "--resume") || !strings.Contains(launches[2], "handoff-") {
			t.Fatalf("launch 3 must be B with clean handoff brief (no --resume), got %q", launches[2])
		}
		if st.CircuitOpen || len(st.SwapTimestamps) != 1 {
			t.Fatalf("1-shot fallback must not burn swap budget or trip circuit: %+v", st)
		}
		if !strings.Contains(strings.ToLower(errStr), "fallback") {
			t.Fatalf("expected concise clean fallback notice on stderr, got %q", errStr)
		}
	})

	t.Run("early non-zero exit before first turn triggers 1-shot clean fallback once", func(t *testing.T) {
		bBehavior := `
if [ "$cnt" -eq 1 ]; then
  exit 2
fi
echo "FALLBACK_AFTER_EARLY_EXIT"
exit 0
`
		code, launches, outStr, errStr, st := runLadder(t, bBehavior)
		if code != 0 || !strings.Contains(outStr, "FALLBACK_AFTER_EARLY_EXIT") {
			t.Fatalf("expected early-exit fallback recovery, code=%d out=%q err=%q launches=%q", code, outStr, errStr, launches)
		}
		if len(launches) != 3 || !strings.HasPrefix(launches[2], "b ") || !strings.Contains(launches[2], "handoff-") {
			t.Fatalf("expected launch 3 clean fallback on B, got %q", launches)
		}
		if st.CircuitOpen || len(st.SwapTimestamps) != 1 {
			t.Fatalf("early-exit fallback must not burn swap budget or trip circuit: %+v", st)
		}
	})

	t.Run("first turn completed clears fallback so later non-zero exit does not relaunch", func(t *testing.T) {
		bBehavior := `
if [ -n "$log" ]; then
  echo 'I1202 10:00:01.000000 1 server.go:1351] Stream completed for ` + convID + `' >> "$log"
fi
sleep 0.08
exit 2
`
		code, launches, _, errStr, _ := runLadder(t, bBehavior)
		if code != 2 {
			t.Fatalf("expected exit 2 after firstTurnCompleted, got code=%d err=%q launches=%q", code, errStr, launches)
		}
		if len(launches) != 2 {
			t.Fatalf("must NOT trigger clean fallback after firstTurnCompleted, got %d launches: %q", len(launches), launches)
		}
	})

	t.Run("early non-zero exit triggers 1-shot clean fallback only once (never loops)", func(t *testing.T) {
		bBehavior := `exit 3`
		code, launches, _, _, st := runLadder(t, bBehavior)
		if code != 3 {
			t.Fatalf("second failure on B must exit 3 without looping, got code=%d launches=%q", code, launches)
		}
		if len(launches) != 3 {
			t.Fatalf("expected exactly 3 launches (A -> B resume -> B 1-shot clean fallback), got %d: %q", len(launches), launches)
		}
		if st.CircuitOpen || len(st.SwapTimestamps) != 1 {
			t.Fatalf("1-shot fallback must not burn swap budget or trip circuit: %+v", st)
		}
	})

	t.Run("TOS_VIOLATION before first turn halts immediately and never triggers fallback", func(t *testing.T) {
		bBehavior := `
if [ -n "$log" ]; then
  echo 'E1202 10:00:01.000000 1 errorreport.go:282] agent executor error: TOS_VIOLATION: account suspended' >> "$log"
fi
sleep 2
exit 1
`
		code, launches, _, errStr, st := runLadder(t, bBehavior)
		if code == 0 {
			t.Fatalf("TOS_VIOLATION on resumed B must exit non-zero, err=%q", errStr)
		}
		if len(launches) != 2 {
			t.Fatalf("TOS_VIOLATION must never trigger 1-shot fallback, got %d launches: %q", len(launches), launches)
		}
		if !st.CircuitOpen {
			t.Fatalf("TOS_VIOLATION must open persistent circuit breaker: %+v", st)
		}
	})

	t.Run("VALIDATION_REQUIRED before first turn halts immediately and never triggers fallback", func(t *testing.T) {
		bBehavior := `
if [ -n "$log" ]; then
  echo 'E1202 10:00:01.000000 1 errorreport.go:282] agent executor error: HTTP 403 VALIDATION_REQUIRED: verify your account' >> "$log"
fi
sleep 2
exit 1
`
		code, launches, _, errStr, _ := runLadder(t, bBehavior)
		if code == 0 {
			t.Fatalf("VALIDATION_REQUIRED on resumed B must exit non-zero, err=%q", errStr)
		}
		if len(launches) != 2 {
			t.Fatalf("VALIDATION_REQUIRED must never trigger 1-shot fallback, got %d launches: %q", len(launches), launches)
		}
	})
}

func TestTieredCleanSummaryPreservesInteractiveModelSwitch(t *testing.T) {
	origPace, origNow := autoSwapPaceSleep, autoSwapNow
	t.Cleanup(func() { autoSwapPaceSleep, autoSwapNow = origPace, origNow })
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	now := time.Now().UTC().Truncate(time.Second)
	autoSwapNow = func() time.Time { return now }

	runSwitch := func(t *testing.T, origArgs []string, child runChildOutcome, fallback bool) []string {
		t.Helper()
		a, _, _ := newPhaseTestApp(t)
		accs := seedTieredAccounts(t, a, now)
		if fallback {
			// Give B a catalog that lacks the model so allow-fallback triggers Fallback=true.
			accs.ByEmail["a@example.invalid"]["quota_snapshot"].(map[string]any)["models"] = map[string]any{
				"observed_at": isoTime(now),
				"available":   []any{"claude-sonnet-4"},
			}
			accs.ByEmail["b@example.invalid"]["quota_snapshot"].(map[string]any)["models"] = map[string]any{
				"observed_at": isoTime(now),
				"available":   []any{"gemini-2.5-pro"},
				"disabled":    []any{"claude-sonnet-4"},
			}
			if err := a.store.Save(accs); err != nil {
				t.Fatal(err)
			}
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.Enabled = true
		settings.AutoSwap.MinDwellSeconds = 0
		settings.AutoSwap.HandoffMode = "clean-summary"
		if fallback {
			settings.AutoSwap.ModelPolicy = "allow-fallback"
		}
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		s := &runNowSession{
			opts:           extendedOptions{RunArgs: origArgs},
			settings:       settings,
			command:        "agy",
			handoffMode:    "clean-summary",
			cwd:            a.paths.Home,
			autoSwapActive: true,
			interactiveTTY: true,
			isAgyTarget:    true,
			ui:             newAutoSwapTransitionUI(&bytes.Buffer{}, false),
		}
		next, code, relaunch := a.recoverRunNow(context.Background(), s, child, recoveryHistory{}, 0, "a@example.invalid", "", origArgs)
		if !relaunch || code != 0 {
			t.Fatalf("recoverRunNow = (code=%d, relaunch=%v), want (0, true)", code, relaunch)
		}
		return next.Args
	}

	t.Run("mid-session /model switch without initial --model injects new --model", func(t *testing.T) {
		args := runSwitch(t, []string{"-c"}, runChildOutcome{
			Class:              agyErrClassQuota,
			Trigger:            "quota",
			Family:             "claude",
			Label:              "Claude Sonnet 4",
			ActiveModelLabel:   "Claude Sonnet 4",
			ActiveModelSlug:    "claude-sonnet-4",
			ActiveModelChanged: true,
		}, false)
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "--model claude-sonnet-4") {
			t.Fatalf("expected --model claude-sonnet-4 preserved across clean-summary relaunch, got %q", args)
		}
	})

	t.Run("explicit user --model without mid-session switch stays intact", func(t *testing.T) {
		args := runSwitch(t, []string{"--model", "gemini-4-neon-xhigh"}, runChildOutcome{
			Class:              agyErrClassQuota,
			Trigger:            "quota",
			Family:             "gemini",
			Label:              "Orchestrator (Neon)",
			ActiveModelLabel:   "Orchestrator (Neon)",
			ActiveModelSlug:    "gemini-4-neon-xhigh",
			ActiveModelChanged: false,
		}, false)
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "--model gemini-4-neon-xhigh") {
			t.Fatalf("explicit --model must stay intact, got %q", args)
		}
	})

	t.Run("explicit user --model replaced when user switched /model mid-session", func(t *testing.T) {
		args := runSwitch(t, []string{"--model", "gemini-4-neon-xhigh"}, runChildOutcome{
			Class:              agyErrClassQuota,
			Trigger:            "quota",
			Family:             "claude",
			Label:              "Claude Sonnet 4",
			ActiveModelLabel:   "Claude Sonnet 4",
			ActiveModelSlug:    "claude-sonnet-4",
			ActiveModelChanged: true,
		}, false)
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "gemini-4-neon-xhigh") || !strings.Contains(joined, "--model claude-sonnet-4") {
			t.Fatalf("expected mid-session /model switch to replace --model with claude-sonnet-4, got %q", args)
		}
	})

	t.Run("fallback swap still strips --model and never re-injects previous model", func(t *testing.T) {
		args := runSwitch(t, []string{"--model", "claude-sonnet-4"}, runChildOutcome{
			Class:              agyErrClassQuota,
			Trigger:            "quota",
			Family:             "claude",
			Label:              "Claude Sonnet 4",
			ActiveModelLabel:   "Claude Sonnet 4",
			ActiveModelSlug:    "claude-sonnet-4",
			ActiveModelChanged: true,
		}, true)
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "--model") || strings.Contains(joined, "claude-sonnet-4") {
			t.Fatalf("fallback swap must strip --model flag, got %q", args)
		}
	})
}

func TestTieredNonTTYCreatesSessionLogAndWatchesForDrain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake agy harness runs on Unix")
	}
	origPoll, origSettle, origGrace, origCap := autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap
	origPace, origNow := autoSwapPaceSleep, autoSwapNow
	t.Cleanup(func() {
		autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap = origPoll, origSettle, origGrace, origCap
		autoSwapPaceSleep, autoSwapNow = origPace, origNow
	})
	autoSwapPollInterval = 15 * time.Millisecond
	autoSwapSettleDelay = 15 * time.Millisecond
	autoSwapFlushGrace = 40 * time.Millisecond
	autoSwapDrainHardCap = 300 * time.Millisecond
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	now := time.Now().UTC().Truncate(time.Second)
	autoSwapNow = func() time.Time { return now }

	a, out, errOut := newPhaseTestApp(t)
	a.stdinTTY, a.stdoutTTY = false, false // non-TTY!
	seedTieredAccounts(t, a, now)

	// Executable named "agy" so isRealAgyBinary returns true, simulating real agy -p in non-TTY mode.
	agyBin := filepath.Join(t.TempDir(), "agy")
	script := `#!/bin/sh
acct="$(cat ` + shellQuoteDouble(a.paths.GoogleAccounts) + ` 2>/dev/null || true)"
log=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--log-file" ]; then log="$2"; shift 2; continue; fi
  shift
done
if [ -z "$log" ]; then
  echo "NO_LOG_FILE_PASSED" >&2
  exit 9
fi
if echo "$acct" | grep -q "a@example.invalid"; then
  # Write error ONLY to --log-file (silent on stdout/stderr) and hang until supervisor drains us!
  echo 'E1202 10:00:00.000000 1 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached.: RESOURCE_EXHAUSTED' >> "$log"
  sleep 5
  exit 1
fi
echo "NON_TTY_LOG_DRAIN_OK"
exit 0
`
	if err := os.WriteFile(agyBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.MinDwellSeconds = 0
	settings.Quota.CandidateStaleSeconds = 3600
	settings.Targets["agy"] = TargetConfig{Command: agyBin, Enabled: true}
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	code := a.Run(context.Background(), []string{"run", "now", "--auto-swap", "--", "-p", "print mode job"})
	if code != 0 || !strings.Contains(out.String(), "NON_TTY_LOG_DRAIN_OK") {
		t.Fatalf("non-TTY --log-file drain & swap failed: code=%d out=%q err=%q", code, out.String(), errOut.String())
	}
}

func TestTieredRecoverAuthMismatchAdoptsPeerSwapAndSyncsIdentity(t *testing.T) {
	origNow := autoSwapNow
	t.Cleanup(func() { autoSwapNow = origNow })
	now := time.Now().UTC().Truncate(time.Second)
	autoSwapNow = func() time.Time { return now }

	t.Run("adopts healthy saved peer-swapped account without clobbering disk", func(t *testing.T) {
		a, _, errOut := newPhaseTestApp(t)
		accs := seedTieredAccounts(t, a, now)
		// Another terminal already swapped disk to healthy b@example.invalid.
		tokB := getString(accs.ByEmail["b@example.invalid"], "token_data")
		if !a.credentials.ApplyWithoutReload(context.Background(), tokB, "b@example.invalid") {
			t.Fatal("failed to seed peer swap to b")
		}
		settings, _ := a.loadSettings()
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}

		// Poison local installation_id to confirm adoption syncs b's identity.
		idPath := filepath.Join(a.paths.Home, ".gemini", "antigravity-cli", "installation_id")
		_ = os.MkdirAll(filepath.Dir(idPath), 0o700)
		_ = os.WriteFile(idPath, []byte("stale-id"), 0o600)

		var uiBuf bytes.Buffer
		s := &runNowSession{
			opts:           extendedOptions{RunArgs: []string{"-p", "keep working"}},
			settings:       settings,
			command:        "agy",
			handoffMode:    "clean-summary",
			cwd:            a.paths.Home,
			autoSwapActive: true,
			ui:             newAutoSwapTransitionUI(&uiBuf, false),
		}
		child := runChildOutcome{
			Class:       agyErrClassAuthMismatch,
			Trigger:     string(agyErrClassAuthMismatch),
			ActualEmail: "b@example.invalid",
		}
		next, code, relaunch := a.recoverAuthMismatch(context.Background(), s, child, 0, "a@example.invalid", []string{"-p", "keep working"}, time.Now())
		if !relaunch || code != 0 {
			t.Fatalf("recoverAuthMismatch adopt = (code=%d, relaunch=%v), want (0, true); err=%q ui=%q", code, relaunch, errOut.String(), uiBuf.String())
		}
		// Disk must STILL hold b@example.invalid (NOT clobbered back to a!).
		if got := a.credentials.StoredActiveEmail(); !strings.EqualFold(got, "b@example.invalid") {
			t.Fatalf("StoredActiveEmail = %q, want b@example.invalid (must not clobber peer swap)", got)
		}
		if gotTok := a.credentials.Current(context.Background()); !tokensMatchCredential(gotTok, tokB) {
			t.Fatalf("disk token was clobbered away from b: %q", gotTok)
		}
		gotID, _ := os.ReadFile(idPath)
		if strings.TrimSpace(string(gotID)) != "inst-b-2222" {
			t.Fatalf("adoption must sync b's installation_id, got %q", strings.TrimSpace(string(gotID)))
		}
		if !strings.Contains(uiBuf.String(), "adopted b@example.invalid") {
			t.Fatalf("UI must report adopted b@example.invalid, got %q", uiBuf.String())
		}
		if len(next.Args) == 0 {
			t.Fatalf("expected relaunch args, got %q", next.Args)
		}
	})

	t.Run("restores expected account and syncs identity when disk account is unadoptable", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		accs := seedTieredAccounts(t, a, now)
		// Mark b suspended so it is NOT adoptable.
		accs.ByEmail["b@example.invalid"]["eligibility"] = map[string]any{"state": "suspended", "reason": "TOS_VIOLATION"}
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		tokA := getString(accs.ByEmail["a@example.invalid"], "token_data")
		tokB := getString(accs.ByEmail["b@example.invalid"], "token_data")
		_ = a.credentials.ApplyWithoutReload(context.Background(), tokB, "b@example.invalid")

		idPath := filepath.Join(a.paths.Home, ".gemini", "antigravity-cli", "installation_id")
		_ = os.MkdirAll(filepath.Dir(idPath), 0o700)
		_ = os.WriteFile(idPath, []byte("inst-b-2222"), 0o600)

		settings, _ := a.loadSettings()
		settings.Quota.CandidateStaleSeconds = 3600
		s := &runNowSession{
			settings:       settings,
			command:        "agy",
			handoffMode:    "clean-summary",
			cwd:            a.paths.Home,
			autoSwapActive: true,
			ui:             newAutoSwapTransitionUI(&bytes.Buffer{}, false),
		}
		child := runChildOutcome{
			Class:       agyErrClassAuthMismatch,
			Trigger:     string(agyErrClassAuthMismatch),
			ActualEmail: "b@example.invalid",
		}
		_, code, relaunch := a.recoverAuthMismatch(context.Background(), s, child, 0, "a@example.invalid", []string{"-p", "work"}, time.Now())
		if !relaunch || code != 0 {
			t.Fatalf("recoverAuthMismatch restore = (code=%d, relaunch=%v), want (0, true)", code, relaunch)
		}
		if gotTok := a.credentials.Current(context.Background()); !tokensMatchCredential(gotTok, tokA) {
			t.Fatalf("expected disk restored to a's token, got %q", gotTok)
		}
		gotID, _ := os.ReadFile(idPath)
		if strings.TrimSpace(string(gotID)) != "inst-a-1111" {
			t.Fatalf("restore must sync a's installation_id, got %q", strings.TrimSpace(string(gotID)))
		}
	})

	t.Run("repairRunSessionToken syncs local identity before applying repaired token", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		seedTieredAccounts(t, a, now)
		// Poison oauth token + installation_id so repairRunSessionToken must repair both.
		if err := os.MkdirAll(filepath.Dir(a.paths.OAuthToken), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(a.paths.OAuthToken, sampleRawDiskTokenWithRefresh("at-poison", "rt-poison", now.Add(time.Hour)), 0o600); err != nil {
			t.Fatal(err)
		}
		idPath := filepath.Join(a.paths.Home, ".gemini", "antigravity-cli", "installation_id")
		_ = os.MkdirAll(filepath.Dir(idPath), 0o700)
		_ = os.WriteFile(idPath, []byte("poison-id"), 0o600)

		a.repairRunSessionToken(context.Background())

		gotID, _ := os.ReadFile(idPath)
		if strings.TrimSpace(string(gotID)) != "inst-a-1111" {
			t.Fatalf("repairRunSessionToken must sync installation_id to inst-a-1111, got %q", strings.TrimSpace(string(gotID)))
		}
	})
}

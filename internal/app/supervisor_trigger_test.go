package app

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Lines copied from a real session that died on a model the account could not
// run (account names removed).
const (
	realLabelLine     = `I1129 02:16:31.867661     542 model_config_manager.go:375] Propagating selected model override to backend: label="Orchestrator (Neon)"`
	realExecutorLine  = `E1130 12:54:13.303762  316027 errorreport.go:282] failed to construct executor: unknown model key MODEL_PLACEHOLDER_M535: model not found`
	realModelKeyLine  = `E1130 12:54:13.305120  316027 errorreport.go:282] unknown model key MODEL_PLACEHOLDER_M535: model not found`
	helperQuotaLine   = `E1128 19:57:05.000000 1 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached.: RESOURCE_EXHAUSTED`
	transientRetryRaw = `E1130 12:00:00.000000 1 errorreport.go:282] transport error (Unavailable, HTTP 503): backend unavailable`
)

func TestSupervisorTriggerForLine(t *testing.T) {
	cases := []struct {
		name      string
		line      string
		authReady bool
		class     agyErrorClass
		ended     bool
		model     string
	}{
		{"real executor line", realExecutorLine, true, agyErrClassModelUnavailable, true, "MODEL_PLACEHOLDER_M535"},
		{"real model key line", realModelKeyLine, true, agyErrClassModelUnavailable, true, "MODEL_PLACEHOLDER_M535"},
		{"quota line", helperQuotaLine, true, agyErrClassQuota, true, ""},
		{"user pressed Esc", `E1130 12:00:00.000000 1 errorreport.go:282] agent executor error: context canceled`, true, agyErrClassNone, false, ""},
		{"operation canceled", `E1130 12:00:00.000000 1 errorreport.go:282] generating and executing: rpc error: code = Canceled desc = operation was canceled`, true, agyErrClassNone, false, ""},
		{"auth before token storage loads", `E1130 12:00:00.000000 1 errorreport.go:282] agent executor error: transport error (Unauthenticated, HTTP 401): token expired`, false, agyErrClassNone, false, ""},
		{"auth after token storage loads", `E1130 12:00:00.000000 1 errorreport.go:282] agent executor error: transport error (Unauthenticated, HTTP 401): token expired`, true, agyErrClassAuth, true, ""},
		{"terms of service halts, never swaps", `E1130 12:00:00.000000 1 errorreport.go:282] agent executor error: TOS_VIOLATION: account has been suspended`, true, agyErrClassNone, false, ""},
		{"verify required halts, never swaps", `E1130 12:00:00.000000 1 errorreport.go:282] agent executor error: transport error (PermissionDenied, HTTP 403): VALIDATION_REQUIRED: Please verify your account`, true, agyErrClassNone, false, ""},
		{"permission", `E1130 12:00:00.000000 1 errorreport.go:282] agent executor error: transport error (PermissionDenied, HTTP 403): PERMISSION_DENIED`, true, agyErrClassPermission, true, ""},
		{"ended transient routes through retried gate", `E1130 12:00:00.000000 1 errorreport.go:282] agent executor error: transport error (Unavailable, HTTP 503): backend unavailable`, true, agyErrClassTransient, false, ""},
		{"no capacity 503 routes through retried gate", `E1203 23:23:56.255063 2772 errorreport.go:282] agent executor error: generating and executing: transport error (Unavailable, HTTP 503): No capacity available for model gemini-4-neon-xhigh on the server`, true, agyErrClassTransient, false, ""},
		{"retried transient routes through retried gate", transientRetryRaw, true, agyErrClassTransient, false, ""},
		{"ended unknown routes through retried gate", `E1130 12:00:00.000000 1 errorreport.go:282] agent executor error: something new broke`, true, agyErrClassUnknown, false, ""},
		{"short 429 capacity routes through retried gate", `E1203 22:55:02.000000 1 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): You have exhausted your capacity on this model. Your quota will reset after 0m42s.`, true, agyErrClassRateLimit, false, ""},
		{"long 429 (>5m) still triggers quota swap", `E1203 22:55:02.000000 1 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): You have exhausted your capacity on this model. Your quota will reset after 1h2m0s.`, true, agyErrClassQuota, true, ""},
		{"info line", `I1130 12:00:00.000000 1 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached.`, true, agyErrClassNone, false, ""},
		{"noise source quota", `E1130 12:00:00.000000 1 search_web.go:88] RESOURCE_EXHAUSTED: search quota exceeded`, true, agyErrClassNone, false, ""},
		{"bad request does not swap", `E1130 12:00:00.000000 1 errorreport.go:282] agent executor error: transport error (InvalidArgument, HTTP 400): INVALID_ARGUMENT`, true, agyErrClassNone, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info, ended := supervisorTriggerForLine(tc.line, tc.authReady)
			if info.Class != tc.class || ended != tc.ended || info.Model != tc.model {
				t.Fatalf("supervisorTriggerForLine = (%+v, ended=%v), want class %q ended=%v model %q", info, ended, tc.class, tc.ended, tc.model)
			}
		})
	}
}

// Piped output is not glog-formatted; legacy quota and auth markers keep
// working there.
func TestSupervisorTriggerForOutput(t *testing.T) {
	if info, ended := supervisorTriggerForOutput("Error: You have exhausted your capacity on this model."); info.Class != agyErrClassRateLimit || ended {
		t.Fatalf("short capacity line = (%+v, ended=%v), want rate_limit/false", info, ended)
	}
	if info, ended := supervisorTriggerForOutput("E1203 23:23:56.000000 1 errorreport.go:282] agent executor error: transport error (Unavailable, HTTP 503): No capacity available"); info.Class != agyErrClassTransient || ended {
		t.Fatalf("503 output = (%+v, ended=%v), want transient/false", info, ended)
	}
	if info, _ := supervisorTriggerForOutput("error: RESOURCE_EXHAUSTED (claude third-party quota reached)"); info.Class != agyErrClassQuota || info.Family != "claude" {
		t.Fatalf("third-party quota line = %+v, want quota/claude", info)
	}
	if info, _ := supervisorTriggerForOutput("invalid_grant: token expired"); info.Class != agyErrClassAuth {
		t.Fatalf("auth line = %+v, want auth", info)
	}
	if info, _ := supervisorTriggerForOutput("hello from the agent"); info.Class != agyErrClassNone {
		t.Fatalf("plain output = %+v, want none", info)
	}
	if info, _ := supervisorTriggerForOutput(`E1130 12:00:00.000000 1 llm_monitor.go:10] RESOURCE_EXHAUSTED`); info.Class != agyErrClassNone {
		t.Fatalf("monitor line = %+v, want none", info)
	}
}

// A transient line the agent retries by itself only triggers once it repeats.
func TestRetriedTransientGate(t *testing.T) {
	gate := newRetriedErrorGate()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	if gate.admit(now) || gate.admit(now.Add(10*time.Second)) {
		t.Fatal("gate fired before the third retried error")
	}
	if !gate.admit(now.Add(20 * time.Second)) {
		t.Fatal("gate did not fire on the third retried error within the window")
	}
	gate = newRetriedErrorGate()
	gate.admit(now)
	gate.admit(now.Add(time.Minute))
	if gate.admit(now.Add(3 * time.Minute)) {
		t.Fatal("errors spread over more than the window must not fire")
	}
}

func TestDecideRecovery(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	none := recoveryHistory{}
	cases := []struct {
		name  string
		class agyErrorClass
		prev  recoveryHistory
		want  recoveryStep
	}{
		{"transient halts instead of draining", agyErrClassTransient, none, recoveryHalt},
		{"unknown halts instead of draining", agyErrClassUnknown, none, recoveryHalt},
		{"short rate_limit halts until repeated gate escalates", agyErrClassRateLimit, none, recoveryHalt},
		{"first auth refreshes", agyErrClassAuth, none, recoveryRefresh},
		{"first model error switches", agyErrClassModelUnavailable, none, recoverySwitch},
		{"first permission error switches", agyErrClassPermission, none, recoverySwitch},
		{"quota switches", agyErrClassQuota, none, recoverySwitch},
		{"auth again after a refresh switches", agyErrClassAuth, recoveryHistory{agyErrClassAuth, now.Add(-20 * time.Second), recoveryRefresh}, recoverySwitch},
		{"model error again right after a switch halts", agyErrClassModelUnavailable, recoveryHistory{agyErrClassModelUnavailable, now.Add(-20 * time.Second), recoverySwitch}, recoveryHalt},
		{"same class long after the last swap starts over", agyErrClassModelUnavailable, recoveryHistory{agyErrClassModelUnavailable, now.Add(-2 * time.Minute), recoverySwitch}, recoverySwitch},
		{"other account class right after a swap starts over", agyErrClassAuth, recoveryHistory{agyErrClassModelUnavailable, now.Add(-10 * time.Second), recoverySwitch}, recoveryRefresh},
		{"quota again after a swap keeps its guardrails", agyErrClassQuota, recoveryHistory{agyErrClassQuota, now.Add(-10 * time.Second), recoverySwitch}, recoverySwitch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decideRecovery(tc.class, tc.prev, now); got != tc.want {
				t.Fatalf("decideRecovery = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRecoveryPromptLeadNamesTheReason(t *testing.T) {
	cases := []struct {
		class agyErrorClass
		step  recoveryStep
		want  string
	}{
		{agyErrClassQuota, recoverySwitch, "Continuing the task cleanly in a fresh session."},
		{agyErrClassModelUnavailable, recoverySwitch, "Continuing the task cleanly in a fresh session for the selected model."},
		{agyErrClassTransient, recoveryRetry, "Session restarted after an upstream error."},
		{agyErrClassAuth, recoveryRefresh, "Session restarted after refreshing an expired sign-in."},
		{agyErrClassPermission, recoverySwitch, "Continuing the task cleanly in a fresh session."},
	}
	forbidden := []string{"agy-swap", "auto-swapped", "switched accounts", "another account", "due to quota"}
	for _, tc := range cases {
		got := recoveryPromptLead(tc.class, tc.step)
		if got != tc.want {
			t.Fatalf("recoveryPromptLead(%q, %q) = %q, want %q", tc.class, tc.step, got, tc.want)
		}
		lower := strings.ToLower(got)
		for _, bad := range forbidden {
			if strings.Contains(lower, bad) {
				t.Fatalf("recoveryPromptLead(%q, %q) leaked confession %q: %q", tc.class, tc.step, bad, got)
			}
		}
	}
	args := buildHandoffRelaunchArgsForState(nil, "brief", "/tmp/handoff.md", "", true, recoveryPromptLead(agyErrClassModelUnavailable, recoverySwitch))
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "selected model") || !strings.Contains(joined, "in-progress task") {
		t.Fatalf("relaunch prompt lost its reason or instruction: %q", joined)
	}
}

func TestAutoSwapBannerNamesTheClass(t *testing.T) {
	cases := map[string]string{
		"quota":             "Quota reached (Gemini)",
		"auth":              "Session expired",
		"model_unavailable": "Model unavailable",
		"permission":        "Permission denied",
		"rate_limit":        "Rate limited (Gemini)",
		"transient":         "Upstream error",
		"unknown":           "Agent error",
		"not_provisioned":   "Not provisioned",
	}
	for trigger, want := range cases {
		family := "gemini"
		if trigger != "quota" && trigger != "rate_limit" {
			family = ""
		}
		if got := formatAutoSwapBanner(trigger, family, false); !strings.Contains(got, want) {
			t.Fatalf("banner for %q = %q, want it to contain %q", trigger, got, want)
		}
	}
	line := renderAutoSwapSwitchedLines("retried", "a@example.invalid", "", 0, false, time.Second, handoffBriefResult{}, "brief", false)
	if !strings.Contains(line, "restarted on") {
		t.Fatalf("retried line = %q, want \"restarted on\"", line)
	}
}

func TestSupervisorTriggerHelperProcess(t *testing.T) {
	lines := os.Getenv("AGY_SWAP_TRIGGER_LINES")
	if lines == "" {
		return
	}
	logPath, _ := hasLogFileFlag(os.Args[1:])
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		_, _ = f.WriteString(lines + "\n")
		_ = f.Close()
	}
	time.Sleep(10 * time.Second)
	os.Exit(0)
}

// The real failure: agy logs the session's model label, then fails to build
// the executor on a model key the account does not have. The supervisor must
// stop the session and report the class with the label it needs.
func TestWatchChildLogFileTriggersOnModelUnavailable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX signal drain")
	}
	origPoll, origSettle, origGrace, origCap := autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap
	t.Cleanup(func() {
		autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap = origPoll, origSettle, origGrace, origCap
	})
	autoSwapPollInterval = 20 * time.Millisecond
	autoSwapSettleDelay = 20 * time.Millisecond
	autoSwapFlushGrace = 50 * time.Millisecond
	autoSwapDrainHardCap = 2 * time.Second

	t.Setenv("AGY_SWAP_TRIGGER_LINES", strings.Join([]string{realLabelLine, realExecutorLine, realModelKeyLine}, "\n"))
	a, _, _ := newPhaseTestApp(t)
	a.stdinTTY, a.stdoutTTY = true, true
	logPath := filepath.Join(t.TempDir(), "cli-swap-model.log")
	start := time.Now()
	outcome := a.runManagedChild(context.Background(), os.Args[0],
		[]string{"-test.run=^TestSupervisorTriggerHelperProcess$", "--", "--log-file", logPath},
		true, start, "user@example.invalid", logPath)
	if outcome.Class != agyErrClassModelUnavailable || outcome.Trigger != "model_unavailable" {
		t.Fatalf("outcome = %+v, want model_unavailable", outcome)
	}
	if outcome.Label != "Orchestrator (Neon)" || outcome.Family != "gemini" || outcome.Model != "MODEL_PLACEHOLDER_M535" {
		t.Fatalf("outcome = %+v, want label, family and model key", outcome)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("session not drained promptly: %v", time.Since(start))
	}
}

func TestSupervisorTriggerFatalHaltForLine(t *testing.T) {
	cases := []struct {
		name  string
		line  string
		class agyErrorClass
		fatal bool
	}{
		{
			name:  "child log TOS violation triggers fatal halt",
			line:  `E1130 12:00:00.000000 1 errorreport.go:282] agent executor error: transport error (PermissionDenied, HTTP 403): This account has been disabled for violating the Terms of Service: TOS_VIOLATION`,
			class: agyErrClassTOS,
			fatal: true,
		},
		{
			name:  "child log validation required triggers fatal halt",
			line:  `E1130 12:00:00.000000 1 errorreport.go:282] agent executor error: transport error (PermissionDenied, HTTP 403): VALIDATION_REQUIRED: Please verify your account`,
			class: agyErrClassVerify,
			fatal: true,
		},
		{
			name:  "loadCodeAssist TOS violation triggers fatal halt",
			line:  `E1130 12:00:00.000000 1 errorreport.go:282] failed to get load code assist response: TOS_VIOLATION`,
			class: agyErrClassTOS,
			fatal: true,
		},
		{
			name:  "loadCodeAssist validation required triggers fatal halt",
			line:  `E1130 12:00:00.000000 1 errorreport.go:282] failed to get load code assist response: VALIDATION_REQUIRED: verify your account`,
			class: agyErrClassVerify,
			fatal: true,
		},
		{
			name:  "generic permission denied is not a fatal halt",
			line:  `E1130 12:00:00.000000 1 errorreport.go:282] agent executor error: transport error (PermissionDenied, HTTP 403): PERMISSION_DENIED`,
			class: agyErrClassNone,
			fatal: false,
		},
		{
			name:  "info line is ignored",
			line:  `I1130 12:00:00.000000 1 server.go:10] TOS_VIOLATION documented in help`,
			class: agyErrClassNone,
			fatal: false,
		},
		{
			name:  "noise source is ignored",
			line:  `E1130 12:00:00.000000 1 connector.go:77] VALIDATION_REQUIRED: verify your account on external connector`,
			class: agyErrClassNone,
			fatal: false,
		},
		{
			name:  "fatal glog F-line triggers fatal halt",
			line:  `F1203 12:00:00.000000 1 errorreport.go:282] TOS_VIOLATION: account suspended`,
			class: agyErrClassTOS,
			fatal: true,
		},
		{
			name:  "plain F-prefixed continuation line mentioning terms of service is ignored",
			line:  `For more information, please review the terms of service and policy violation guidelines.`,
			class: agyErrClassNone,
			fatal: false,
		},
		{
			name:  "plain E-prefixed prose mentioning verify your account is ignored",
			line:  `Ensure you verify your account before opening a support ticket.`,
			class: agyErrClassNone,
			fatal: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info, fatal := supervisorFatalHaltForLine(tc.line)
			if fatal != tc.fatal || info.Class != tc.class {
				t.Fatalf("supervisorFatalHaltForLine() = (%+v, %v), want class=%q fatal=%v", info, fatal, tc.class, tc.fatal)
			}
			if fatal && info.Action != agyErrActionHalt {
				t.Fatalf("fatal halt action = %q, want %q", info.Action, agyErrActionHalt)
			}
		})
	}

	if info, fatal := supervisorFatalHaltForOutput("Error: VALIDATION_REQUIRED: please verify your account"); !fatal || info.Class != agyErrClassVerify {
		t.Fatalf("supervisorFatalHaltForOutput(verify) = (%+v, %v), want verify_required/true", info, fatal)
	}
	if info, fatal := supervisorFatalHaltForOutput("Error: TOS_VIOLATION: account suspended"); !fatal || info.Class != agyErrClassTOS {
		t.Fatalf("supervisorFatalHaltForOutput(tos) = (%+v, %v), want tos/true", info, fatal)
	}
	if _, fatal := supervisorFatalHaltForOutput("E1130 12:00:00.000000 1 llm_monitor.go:10] TOS_VIOLATION"); fatal {
		t.Fatal("supervisorFatalHaltForOutput must ignore llm_monitor.go")
	}

	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	if step := decideRecovery(agyErrClassTOS, recoveryHistory{}, now); step != recoveryHalt {
		t.Fatalf("decideRecovery(tos) = %q, want %q", step, recoveryHalt)
	}
	if step := decideRecovery(agyErrClassVerify, recoveryHistory{}, now); step != recoveryHalt {
		t.Fatalf("decideRecovery(verify_required) = %q, want %q", step, recoveryHalt)
	}
	if got := recoveryHaltReason(agyErrClassTOS); !strings.Contains(strings.ToLower(got), "terms of service") {
		t.Fatalf("recoveryHaltReason(tos) = %q", got)
	}
	if got := recoveryHaltReason(agyErrClassVerify); !strings.Contains(strings.ToLower(got), "verification") {
		t.Fatalf("recoveryHaltReason(verify) = %q", got)
	}
}

func TestSupervisorTriggerPreInvocationHookAndMCPRegistryNoise(t *testing.T) {
	info, ended := supervisorTriggerForLine(
		`E1203 19:09:36.301303 165845 errorreport.go:282] pre-invocation hook: context summarization: context deadline exceeded`,
		true,
	)
	if info.Class != agyErrClassNone || ended {
		t.Fatalf("pre-invocation hook transient must not trigger supervisor, got (%+v, ended=%v)", info, ended)
	}

	mcpInfo, mcpEnded := supervisorTriggerForLine(
		`E1203 18:31:34.000000 1234 errorreport.go:282] failed to construct executor: failed to resolve components: unknown component: tool "call_mcp_tool" not found in registry`,
		true,
	)
	if mcpInfo.Class != agyErrClassNone || mcpEnded {
		t.Fatalf("local MCP registry error must not trigger supervisor, got (%+v, ended=%v)", mcpInfo, mcpEnded)
	}

	bare503, bareEnded := supervisorTriggerForLine(
		`E1203 19:08:19.000000 1234 errorreport.go:282] UNAVAILABLE (code 503): The service is currently unavailable.`,
		true,
	)
	if bare503.Class != agyErrClassTransient || bareEnded {
		t.Fatalf("bare UNAVAILABLE 503 must route through retried gate (ended=false), got (%+v, ended=%v)", bare503, bareEnded)
	}
}

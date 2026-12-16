package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// recoveryRunHarness runs `run now --auto-swap` against a fake agy that prints
// errLine on every launch whose signed-in account matches failFor, and records
// each launch's account and arguments.
func recoveryRunHarness(t *testing.T, errLine, failFor string) (code int, launches []string, errOut string) {
	t.Helper()
	return recoveryRunHarnessWith(t, errLine, failFor, nil, "-p", "continue work")
}

// recoveryRunHarnessWith is recoveryRunHarness with extra settings and the
// agy arguments of the first launch.
func recoveryRunHarnessWith(t *testing.T, errLine, failFor string, configure func(*AppSettings), runArgs ...string) (code int, launches []string, errOut string) {
	t.Helper()
	return recoveryRunHarnessSeeded(t, errLine, failFor, nil, configure, runArgs...)
}

// recoveryRunHarnessSeeded is recoveryRunHarnessWith with a hook that can
// seed the test app (such as writing a conversation transcript under its home)
// before the run.
func recoveryRunHarnessSeeded(t *testing.T, errLine, failFor string, seed func(*Application), configure func(*AppSettings), runArgs ...string) (code int, launches []string, errOut string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake agy harness runs on Unix")
	}
	origPace, origWait, origNow := autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow
	t.Cleanup(func() {
		autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow = origPace, origWait, origNow
	})
	var fakeNow atomic.Int64
	// Anchor the fake clock at the real time: Store.Load(true) expires limits
	// against the real clock, so a fixed date would drop fresh cooldowns.
	baseNow := time.Now().UTC().Truncate(time.Second)
	fakeNow.Store(baseNow.UnixNano())
	autoSwapNow = func() time.Time { return time.Unix(0, fakeNow.Load()).UTC() }
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	autoSwapWaitSleep = func(ctx context.Context, d time.Duration) {
		if ctx.Err() == nil {
			fakeNow.Add(int64(d))
		}
	}

	a, _, stderr := newPhaseTestApp(t)
	accs := NewAccounts()
	accs.Set("a@example.invalid", seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, baseNow))
	accs.Set("b@example.invalid", seedFamilyQuotaAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, baseNow))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")

	dir := t.TempDir()
	launchLog := filepath.Join(dir, "launches")
	fakeAgy := filepath.Join(dir, "fake-agy")
	script := `#!/bin/sh
acct="$(cat ` + shellQuoteDouble(a.paths.GoogleAccounts) + ` 2>/dev/null || true)"
who=b
if echo "$acct" | grep -q "a@example.invalid"; then who=a; fi
echo "$who $*" >> ` + shellQuoteDouble(launchLog) + `
case "` + failFor + `" in *"$who"*)
  echo '` + errLine + `' >&2
  exit 1;;
esac
echo "CONTINUED"
exit 0
`
	if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.MinDwellSeconds = 0
	settings.Quota.CandidateStaleSeconds = 3600
	settings.Targets["agy"] = TargetConfig{Command: fakeAgy, Enabled: true}
	if configure != nil {
		configure(&settings)
	}
	if seed != nil {
		seed(a)
	}
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	code = a.Run(context.Background(), append([]string{"run", "now", "--auto-swap", "--"}, runArgs...))
	raw, _ := os.ReadFile(launchLog)
	return code, strings.Split(strings.TrimSpace(string(raw)), "\n"), stderr.String()
}

func TestRunRecoveryModelUnavailableSwitchesThenHalts(t *testing.T) {
	line := `E1130 13:13:33.581824 1 errorreport.go:282] failed to construct executor: unknown model key MODEL_PLACEHOLDER_M535: model not found`
	code, launches, errOut := recoveryRunHarness(t, line, "ab")
	if code == 0 {
		t.Fatalf("halted run must exit non-zero; err=%q", errOut)
	}
	if len(launches) != 2 || !strings.HasPrefix(launches[0], "a ") || !strings.HasPrefix(launches[1], "b ") {
		t.Fatalf("want one launch on a, then one on b, then a halt; got %q", launches)
	}
	if !strings.Contains(launches[1], "for the selected model") {
		t.Fatalf("relaunch prompt must name the real reason, got %q", launches[1])
	}
	for _, want := range []string{"Model unavailable", "stopping auto-swap"} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("stderr missing %q: %q", want, errOut)
		}
	}
}

func TestRunRecoveryUpstreamErrorDoesNotKillOrRestart(t *testing.T) {
	line := `E1130 13:13:33.581824 1 errorreport.go:282] agent executor error: generating and executing: transport error (Unavailable, HTTP 503): No capacity available for model gemini-4-neon-xhigh on the server`
	// Even when the child exits non-zero after an upstream 503, the supervisor
	// must NOT kill or relaunch the session.
	code, launches, errOut := recoveryRunHarnessOnce(t, line)
	if code == 0 {
		t.Fatalf("transient 503 must not relaunch; want child exit code preserved, got 0 err=%q", errOut)
	}
	if len(launches) != 1 || !strings.HasPrefix(launches[0], "a ") {
		t.Fatalf("want exactly 1 launch with zero auto-restarts on 503, got %q", launches)
	}
	if strings.Contains(errOut, "restarted on") || strings.Contains(errOut, "auto-swap") {
		t.Fatalf("503 must stay silent without supervisor restart banner; err=%q", errOut)
	}
}

func TestRunRecoveryUnknownErrorDoesNotKillOrRestart(t *testing.T) {
	line := `E1203 21:00:00.000000 1 errorreport.go:282] agent executor error: generating and executing: some unrecognized internal failure`
	code, launches, errOut := recoveryRunHarnessOnce(t, line)
	if code == 0 {
		t.Fatalf("unknown executor error must not relaunch; got 0 err=%q", errOut)
	}
	if len(launches) != 1 || !strings.HasPrefix(launches[0], "a ") {
		t.Fatalf("want exactly 1 launch with zero auto-restarts on unknown error, got %q", launches)
	}
	if strings.Contains(errOut, "restarted on") || strings.Contains(errOut, "auto-swap") {
		t.Fatalf("unknown error must stay silent without supervisor restart banner; err=%q", errOut)
	}
}

func TestRunRecoveryShort429DoesNotKillOrRestart(t *testing.T) {
	line := `E1203 22:55:02.000000 1 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): You have exhausted your capacity on this model. Your quota will reset after 0m42s.`
	code, launches, errOut := recoveryRunHarnessOnce(t, line)
	if code == 0 {
		t.Fatalf("short 429 (<5m) must not relaunch; got 0 err=%q", errOut)
	}
	if len(launches) != 1 || !strings.HasPrefix(launches[0], "a ") {
		t.Fatalf("want exactly 1 launch with zero auto-restarts on short 429, got %q", launches)
	}
	if strings.Contains(errOut, "restarted on") || strings.Contains(errOut, "auto-swap") {
		t.Fatalf("short 429 must stay silent without supervisor restart banner; err=%q", errOut)
	}
}

// recoveryRunHarnessOnce fails only the first launch.
func recoveryRunHarnessOnce(t *testing.T, errLine string) (int, []string, string) {
	t.Helper()
	marker := filepath.Join(t.TempDir(), "failed-once")
	guarded := `'; [ -e ` + shellQuoteDouble(marker) + ` ] && { echo CONTINUED; exit 0; }; touch ` + shellQuoteDouble(marker) + `; echo '` + errLine
	return recoveryRunHarness(t, guarded, "ab")
}

func TestRunRecoveryHaltExitsNonZeroWhenAgyExitsCleanly(t *testing.T) {
	line := `E1130 13:13:33.581824 1 errorreport.go:282] failed to construct executor: unknown model key MODEL_PLACEHOLDER_M535: model not found`
	// The failing launches print the error and then exit 0, as agy can after
	// a graceful stop.
	code, launches, errOut := recoveryRunHarness(t, line+`' >&2; exit 0; echo '`, "ab")
	if len(launches) != 2 {
		t.Fatalf("want a switch then a halt, got %q", launches)
	}
	if code == 0 {
		t.Fatalf("a halted auto-swap must exit non-zero even when agy exits 0; err=%q", errOut)
	}
}

func TestRecoverAuthMismatchRespectsUnusableManualSwitchOnDisk(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	a, _, _ := newPhaseTestApp(t)
	a.quota = nil
	accs := NewAccounts()

	sessAcc := seedFamilyQuotaAccount("session@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now)
	seedModelCatalog(sessAcc, []string{"gemini-4-neon"}, nil, now)
	accs.Set("session@example.invalid", sessAcc)

	manualAcc := seedFamilyQuotaAccount("manual@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 80, now)
	seedModelCatalog(manualAcc, []string{"gemini-4-neon"}, nil, now)
	accs.Set("manual@example.invalid", manualAcc)

	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if !a.applyAccountWithMode(context.Background(), getString(manualAcc, "token_data"), "manual@example.invalid", "manual") {
		t.Fatal("manual switch failed")
	}

	var uiBuf bytes.Buffer
	s := &runNowSession{
		settings: settings,
		command:  "agy",
		ui:       newAutoSwapTransitionUI(&uiBuf, false),
	}
	child := runChildOutcome{
		Class:       agyErrClassAuthMismatch,
		Trigger:     string(agyErrClassAuthMismatch),
		Family:      "gemini",
		Label:       "Gemini 4 Neon",
		ActualEmail: "manual@example.invalid",
		WaitErr:     errors.New("exit 1"),
	}
	_, code, relaunch := a.recoverAuthMismatch(context.Background(), s, child, 0, "session@example.invalid", []string{"-p", "hi"}, now)
	if relaunch || code == 0 {
		t.Fatalf("recoverAuthMismatch on unusable manual switch must stop non-zero without relaunch, got code=%d relaunch=%v", code, relaunch)
	}
	if !strings.Contains(uiBuf.String(), "manual_switch_pause") {
		t.Fatalf("expected manual_switch_pause UI output, got %q", uiBuf.String())
	}
	if got := a.credentials.StoredActiveEmail(); !strings.EqualFold(got, "manual@example.invalid") {
		t.Fatalf("manual switch on disk was overwritten: got %q, want manual@example.invalid", got)
	}
}

func TestReconcileBootGateTargetDriftStripsUnauthorizedResume(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	a, _, _ := newPhaseTestApp(t)
	accs := NewAccounts()
	accA := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now)
	accB := seedFamilyQuotaAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now)
	accs.Set("a@example.invalid", accA)
	accs.Set("b@example.invalid", accB)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	a.recordConversationOwner("conv-owned-a", "a@example.invalid", now)
	a.recordConversationOwner("conv-owned-b", "b@example.invalid", now)

	settings := defaultSettings()
	settings.AutoSwap.HandoffMode = "resume"
	settings.AutoSwap.AllowCrossAccountResume = false
	s := &runNowSession{settings: settings, handoffMode: "resume"}

	args := []string{"--resume", "conv-owned-a", "-r=conv-2", "--conversation", "conv-3", "--model", "gemini-4-neon", "-i", "keep-me"}
	gotArgs, driftFrom := a.reconcileBootGateTargetDrift(s, args, "a@example.invalid", "b@example.invalid", now)
	if driftFrom != "a@example.invalid" {
		t.Fatalf("driftFrom = %q, want a@example.invalid", driftFrom)
	}
	if slices.Contains(gotArgs, "--resume") || slices.Contains(gotArgs, "conv-owned-a") ||
		slices.Contains(gotArgs, "-r=conv-2") || slices.Contains(gotArgs, "--conversation") {
		t.Fatalf("expected unauthorized resume/conversation flags stripped, got %v", gotArgs)
	}
	if !slices.Contains(gotArgs, "-i") || !slices.Contains(gotArgs, "keep-me") {
		t.Fatalf("expected non-resume flags preserved, got %v", gotArgs)
	}

	ownArgs := []string{"--resume", "conv-owned-b", "-i", "keep-me"}
	keptArgs, _ := a.reconcileBootGateTargetDrift(s, ownArgs, "a@example.invalid", "b@example.invalid", now)
	if !slices.Contains(keptArgs, "--resume") || !slices.Contains(keptArgs, "conv-owned-b") {
		t.Fatalf("expected owned conversation resume preserved on drift, got %v", keptArgs)
	}
}

func TestApplyRecovery429CooldownAnchorsToChildExitedAt(t *testing.T) {
	origNow := autoSwapNow
	exitedAt := time.Now().UTC().Truncate(time.Second)
	now := exitedAt.Add(5 * time.Minute)
	autoSwapNow = func() time.Time { return now }
	t.Cleanup(func() { autoSwapNow = origNow })

	a, _, _ := newPhaseTestApp(t)
	accs := NewAccounts()
	accs.Set("a@example.invalid", seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 50, 90, exitedAt))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	s := &runNowSession{settings: settings}
	child := runChildOutcome{
		Class:             agyErrClassQuota,
		Family:            "gemini",
		ActiveModelFamily: "gemini",
		Label:             "Gemini 4 Neon",
		ResetIn:           time.Hour,
		ExitedAt:          exitedAt,
	}
	a.applyRecovery429Cooldown(s, child, "a@example.invalid")

	reloaded, err := a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	waitAtExit, ok := accountCooldown(reloaded.ByEmail["a@example.invalid"], exitedAt, "gemini")
	if !ok || waitAtExit < 59*time.Minute || waitAtExit > 61*time.Minute {
		t.Fatalf("cooldown relative to ExitedAt = %v (ok=%v), want ~1h", waitAtExit, ok)
	}
}

func TestStartHandoffBriefWithSetCancelledContextReturnsEarly(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	s := &runNowSession{
		settings: defaultSettings(),
		cwd:      t.TempDir(),
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	briefCh := a.startHandoffBriefWithSet(ctx, s, "conv-cancel", "", HandoffRedactionSet{}, false)
	select {
	case msg := <-briefCh:
		if !errors.Is(msg.err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got err=%v", msg.err)
		}
	case <-time.After(time.Second):
		t.Fatal("startHandoffBriefWithSet with cancelled ctx hung")
	}
}

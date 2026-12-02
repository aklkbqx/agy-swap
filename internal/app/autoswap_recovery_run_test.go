package app

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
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
	if !strings.Contains(launches[1], "could not run the selected model") {
		t.Fatalf("relaunch prompt must name the real reason, got %q", launches[1])
	}
	for _, want := range []string{"Model unavailable", "stopping auto-swap"} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("stderr missing %q: %q", want, errOut)
		}
	}
}

func TestRunRecoveryUpstreamErrorRetriesSameAccount(t *testing.T) {
	line := `E1130 13:13:33.581824 1 errorreport.go:282] agent executor error: generating and executing: transport error (Unavailable, HTTP 503): upstream connect error`
	// Only the first launch fails: the marker file flips after one failure.
	code, launches, errOut := recoveryRunHarnessOnce(t, line)
	if code != 0 {
		t.Fatalf("retry must recover, code=%d err=%q", code, errOut)
	}
	if len(launches) != 2 || !strings.HasPrefix(launches[0], "a ") || !strings.HasPrefix(launches[1], "a ") {
		t.Fatalf("want two launches on the same account, got %q", launches)
	}
	if !strings.Contains(errOut, "restarted on") || !strings.Contains(launches[1], "after an upstream error") {
		t.Fatalf("retry must be reported and named; err=%q relaunch=%q", errOut, launches[1])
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

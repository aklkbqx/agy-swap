package app

import (
	"strings"
	"testing"
	"time"
)

func TestApply429CooldownAddsAccountLimit(t *testing.T) {
	now := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)
	acc := Account{"email": "a@example.invalid"}
	if !apply429Cooldown(acc, "claude", "Claude Opus", 15*time.Minute, now) {
		t.Fatal("a fresh account must take the cooldown")
	}
	wait, known := accountCooldown(acc, now, "claude")
	if !known || wait != 15*time.Minute {
		t.Fatalf("cooldown = %v known=%v, want 15m", wait, known)
	}
	limit := getMap(getMap(acc["quota_limits"])[cooldown429Key("claude")])
	if getString(limit, "source") != cooldown429Source || getString(limit, "model") != "Claude Opus" {
		t.Fatalf("limit = %v", limit)
	}
}

func TestApply429CooldownKeepsLongerKnownWait(t *testing.T) {
	now := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)
	acc := Account{"email": "a@example.invalid", "quota_limits": map[string]any{
		"log:claude": map[string]any{"family": "claude", "reset_at": isoTime(now.Add(3 * time.Hour)), "observed_at": isoTime(now), "source": "log"},
	}}
	if apply429Cooldown(acc, "claude", "", 15*time.Minute, now) {
		t.Fatal("a longer known reset must not be shortened or duplicated")
	}
	if wait, _ := accountCooldown(acc, now, "claude"); wait != 3*time.Hour {
		t.Fatalf("cooldown = %v, want the 3h reset", wait)
	}
}

func TestApply429CooldownWithoutFamilyCoversEveryFamily(t *testing.T) {
	now := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)
	acc := Account{"email": "a@example.invalid"}
	apply429Cooldown(acc, "", "", 10*time.Minute, now)
	for _, family := range quotaFamilies {
		if wait, known := accountCooldown(acc, now, family); !known || wait != 10*time.Minute {
			t.Fatalf("%s cooldown = %v known=%v", family, wait, known)
		}
	}
}

// The store validates every limit on save, so a cooldown it rejects would be
// silently lost.
func TestApply429CooldownSurvivesStoreValidation(t *testing.T) {
	now := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)
	for _, family := range []string{"claude", ""} {
		acc := Account{"email": "a@example.invalid"}
		apply429Cooldown(acc, family, "", 10*time.Minute, now)
		if err := normalizeQuotaLimits(acc, "a@example.invalid"); err != nil {
			t.Fatalf("family %q: store rejects the cooldown: %v", family, err)
		}
		if wait, known := accountCooldown(acc, now, "claude"); !known || wait != 10*time.Minute {
			t.Fatalf("family %q: cooldown lost in normalization: %v known=%v", family, wait, known)
		}
		limit := getMap(getMap(acc["quota_limits"])[cooldown429Key("claude")])
		if getString(limit, "source") != cooldown429Source {
			t.Fatalf("family %q: source lost in normalization: %v", family, limit)
		}
	}
}

func TestRunRecoveryRateLimitCoolsDownFailingAccount(t *testing.T) {
	line := `E1130 13:13:33.581824 1 errorreport.go:282] agent executor error: You have exhausted your capacity on this model. Your quota will reset after 20m0s.`
	var app *Application
	code, launches, errOut := recoveryRunHarnessSeeded(t, line, "a", func(a *Application) { app = a }, func(s *AppSettings) {
		s.AutoSwap.AccountCooldownAfter429Seconds = 1200
	}, "-p", "continue work")
	if code != 0 {
		t.Fatalf("switch to b must recover, code=%d err=%q", code, errOut)
	}
	if len(launches) != 2 || !strings.HasPrefix(launches[1], "b ") {
		t.Fatalf("want a then b, got %q", launches)
	}
	accs, err := app.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	a := accs.ByEmail["a@example.invalid"]
	for _, family := range quotaFamilies {
		wait, known := accountCooldown(a, now, family)
		if !known || wait < 19*time.Minute || wait > 21*time.Minute {
			t.Fatalf("a must cool down ~20m for %s after the 429, got %v known=%v limits=%v", family, wait, known, a["quota_limits"])
		}
	}
	if limits := getMap(accs.ByEmail["b@example.invalid"]["quota_limits"]); len(limits) > 0 {
		t.Fatalf("b must not be cooled, got %v", limits)
	}
}

func TestRunRecoveryShortCapacity429DoesNotKillOrSwap(t *testing.T) {
	line := `E1130 13:13:33.581824 1 errorreport.go:282] agent executor error: You have exhausted your capacity on this model.`
	var app *Application
	code, launches, errOut := recoveryRunHarnessSeeded(t, line, "a", func(a *Application) { app = a }, func(s *AppSettings) {
		s.AutoSwap.AccountCooldownAfter429Seconds = 1200
	}, "-p", "continue work")
	if code == 0 {
		t.Fatalf("short capacity 429 must not swap; want non-zero child exit preserved, got 0 err=%q", errOut)
	}
	if len(launches) != 1 || !strings.HasPrefix(launches[0], "a ") {
		t.Fatalf("want single launch on a with zero swaps, got %q", launches)
	}
	accs, err := app.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	if limits := getMap(accs.ByEmail["a@example.invalid"]["quota_limits"]); len(limits) > 0 {
		t.Fatalf("a must not be cooled on short capacity 429, got %v", limits)
	}
}

// The exact line agy 1.5.20 logged in a live run when an account ran out of
// quota (pid and timestamp kept, account details removed). agy exits on its
// own after this line, so the supervisor must treat it as a finished turn
// that needs a different account.
func TestLive429LineEndsTurnAndAsksForSwitch(t *testing.T) {
	line := `E1130 18:41:12.334187  71622 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 161h33m55s.: RESOURCE_EXHAUSTED (code 429)`
	if !isRealAgyLogErrorLine(line) {
		t.Fatal("live 429 line must count as a real agy error line")
	}
	info, ended := supervisorTriggerForLine(line, true)
	if !ended {
		t.Fatalf("live 429 line must end the turn, got %+v", info)
	}
	if info.Class != agyErrClassQuota || info.Action != agyErrActionSwitch {
		t.Fatalf("live 429 line classified as %+v, want quota/switch", info)
	}
	if _, ended := supervisorTriggerForLine(line, false); !ended {
		t.Fatal("quota errors must not wait for auth readiness")
	}
}

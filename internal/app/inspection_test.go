package app

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func inspectFixture(t *testing.T) *Application {
	t.Helper()
	now := time.Now().UTC()
	accounts := map[string]Account{}
	for email, pct := range map[string]float64{"good@example.invalid": 85, "protected@example.invalid": 99, "low@example.invalid": 12} {
		accounts[email] = seedQuotaAccount(email, "g1-pro-tier", "Google AI Pro", pct, now)
	}
	accounts["protected@example.invalid"]["protected"] = true
	a := seedProactiveApp(t, now, accounts, AutoSwapState{})
	s, err := a.store.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	s.AutoSwap.Enabled = true
	if err := a.store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(a.paths.GoogleAccounts), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.paths.GoogleAccounts, []byte(`{"active":"active@example.invalid"}`), 0600); err != nil {
		t.Fatal(err)
	}
	return a
}

func inspectRun(t *testing.T, a *Application, ok bool, args ...string) string {
	t.Helper()
	var out, errOut bytes.Buffer
	a.Out, a.Err = &out, &errOut
	code := a.Run(context.Background(), args)
	if (code == 0) != ok {
		t.Fatalf("%v code %v %s %s", args, code, out.String(), errOut.String())
	}
	if strings.Contains(out.String(), "tok-") || strings.Contains(out.String(), "rt-good@") {
		t.Fatal("credential in output")
	}
	return out.String()
}

func TestInspectReadOnly(t *testing.T) {
	a := inspectFixture(t)
	snapshot := func() string {
		var b strings.Builder
		err := filepath.Walk(a.paths.ConfigDir, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return err
			}
			data, err := os.ReadFile(path)
			b.WriteString(path + info.ModTime().String() + contentRevision(data))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	before := snapshot()
	a.credentials.backend = nil
	a.quota = nil
	for _, args := range [][]string{{"quota", "explain"}, {"config", "check"}, {"auto-swap", "simulate"}} {
		output := inspectRun(t, a, true, append(args, "--json")...)
		if !json.Valid([]byte(output)) {
			t.Fatal(output)
		}
		for _, arg := range []string{"--apply", "--refresh", "extra", "--force"} {
			inspectRun(t, a, false, append(args, arg)...)
		}
	}
	if before != snapshot() {
		t.Fatal("read-only commands changed stored data")
	}
}
func TestInspectSimulation(t *testing.T) {
	a := inspectFixture(t)
	result := inspectRun(t, a, true, "auto-swap", "simulate", "--family", "claude", "--json")
	for _, want := range []string{`"decision":"switch"`, `"target":"good@example.invalid"`, `"reason":"protected"`, `"reason":"below_threshold"`} {
		if !strings.Contains(result, want) {
			t.Errorf("missing %s in %s", want, result)
		}
	}
	for _, tc := range []struct{ key, value, reason string }{{"auto_swap.switch_out_pct", "2", "above_threshold"}, {"auto_swap.switch_out_pct", "0", "reactive_only"}, {"auto_swap.enabled", "false", "disabled"}} {
		inspectRun(t, a, true, "config", "set", tc.key, tc.value)
		output := inspectRun(t, a, true, "auto-swap", "simulate", "--json")
		if !strings.Contains(output, `"reason":"`+tc.reason+`"`) || strings.Contains(output, `"target":`) {
			t.Fatal(output)
		}
	}
}
func TestInspectForecastAndExplain(t *testing.T) {
	a := inspectFixture(t)
	report := inspectRun(t, a, true, "quota", "explain", "--json")
	for _, want := range []string{`"email":"active@example.invalid"`, `"remaining_pct":3`, `"limiting_window":"5h"`, `"windows":[`, `"confidence":"observed"`} {
		if !strings.Contains(report, want) {
			t.Errorf("missing %s in %s", want, report)
		}
	}
	forecast := inspectRun(t, a, true, "forecast", "good@example.invalid", "--json")
	if !strings.Contains(forecast, `"pools":[`) || !strings.Contains(forecast, `"remaining_pct":85`) || strings.Contains(forecast, "active@example.invalid") {
		t.Fatal(forecast)
	}
	if output := inspectRun(t, a, true, "quota", "explain", "--family=gemini"); !strings.Contains(strings.ToLower(output), "unknown") {
		t.Fatal(output)
	}
}
func TestInspectPoolWindows(t *testing.T) {
	acc := poolAccount(poolGroup("gemini", "Gemini", poolBucket("weekly", .36, 96*time.Hour), poolBucket("5h", .82, 3*time.Hour)), poolGroup("third_party", "Claude/GPT", poolBucket("daily", 0, 6*time.Hour), poolBucket("weekly", .8, 24*time.Hour)), poolGroup("argon", "Argon", poolBucket("weekly", .7, 40*time.Hour)))
	rows := quotaReports(acc, defaultSettings(), "", poolNow)
	if len(rows) != 3 || rows[0].LimitingWindow != "weekly" || rows[0].NextResetAt != isoTime(poolNow.Add(3*time.Hour)) || rows[0].ResetAt != isoTime(poolNow.Add(96*time.Hour)) || rows[1].LimitingWindow != "daily" || rows[1].Remaining == nil || *rows[1].Remaining != 0 {
		t.Fatalf("pools: %+v", rows)
	}
	if rows := quotaReports(acc, defaultSettings(), "gpt", poolNow); len(rows) != 1 || rows[0].ID != poolThirdParty {
		t.Fatalf("family: %+v", rows)
	}
	if rows := quotaReports(acc, defaultSettings(), "gemini", poolNow.Add(97*time.Hour)); len(rows) != 1 || rows[0].Remaining != nil || rows[0].NextResetAt != "" {
		t.Fatalf("expired: %+v", rows)
	}
}
func TestInspectSimulationGuards(t *testing.T) {
	a := inspectFixture(t)
	now := time.Now().UTC()
	for _, tc := range []struct {
		state  AutoSwapState
		reason string
	}{
		{AutoSwapState{CircuitOpen: true, CircuitReason: "secret@example.invalid"}, "circuit_open"},
		{AutoSwapState{LastSwapAt: isoTime(now.Add(-time.Minute))}, "dwell_wait"},
		{AutoSwapState{SwapTimestamps: []string{isoTime(now.Add(-time.Minute)), isoTime(now.Add(-30 * time.Minute))}}, "hourly_budget_exceeded"},
		{AutoSwapState{SwapTimestamps: []string{isoTime(now.Add(-2 * time.Hour)), isoTime(now.Add(-3 * time.Hour)), isoTime(now.Add(-4 * time.Hour)), isoTime(now.Add(-5 * time.Hour)), isoTime(now.Add(-6 * time.Hour)), isoTime(now.Add(-7 * time.Hour))}}, "daily_budget_exceeded"},
	} {
		a.saveAutoSwapState(tc.state)
		output := inspectRun(t, a, true, "auto-swap", "simulate", "--json")
		if !strings.Contains(output, tc.reason) || strings.Contains(output, "secret@") || strings.Contains(output, `"target":`) {
			t.Fatal(output)
		}
	}
	a.saveAutoSwapState(AutoSwapState{})
	s, _ := a.loadSettings()
	s.Profiles["work"] = Profile{Account: "active@example.invalid", ReserveAccounts: []string{"low@example.invalid"}}
	if err := a.store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	result := inspectRun(t, a, true, "auto-swap", "simulate", "--profile=work", "--json")
	if strings.Contains(result, "good@") || !strings.Contains(result, "no_candidate") {
		t.Fatal(result)
	}
	inspectRun(t, a, false, "auto-swap", "simulate", "--profile=missing")
	result = inspectRun(t, a, true, "auto-swap", "simulate", "--model", "Unknown", "--json")
	if !strings.Contains(result, `"decision":"verify"`) {
		t.Fatal(result)
	}
	a.renderClock = func() time.Time { return now.Add(12 * time.Minute) }
	result = inspectRun(t, a, true, "auto-swap", "simulate", "--json")
	if strings.Contains(result, `"target":`) || !strings.Contains(result, `"decision":"verify"`) {
		t.Fatal(result)
	}
}
func TestInspectHelpAndCompletion(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	help := inspectRun(t, a, true, "--help")
	for _, s := range []string{"config check", "quota explain", "auto-swap simulate", "forecast"} {
		if !strings.Contains(help, s) {
			t.Errorf("missing %s", s)
		}
	}
	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		if output := inspectRun(t, a, true, "completion", shell); !strings.Contains(output, "quota") {
			t.Errorf("%s missing quota", shell)
		}
	}
}

func TestInspectSmallAndWide(t *testing.T) {
	acc := poolAccount(poolGroup("gemini", "Gemini", poolBucket("weekly", .8, 4*24*time.Hour), poolBucket("5h", .04, 3*time.Hour)), poolGroup("third_party", "Claude/GPT", poolBucket("weekly", .92, 5*24*time.Hour)))
	for _, cols := range []int{28, 40, 100} {
		var buf bytes.Buffer
		printQuotaReport(&buf, quotaReports(acc, defaultSettings(), "", poolNow), false, cols)
		for _, part := range []string{"4%", "92%", "Gemini", "Claude/GPT"} {
			if !strings.Contains(buf.String(), part) {
				t.Errorf("missing %s in %s", part, buf.String())
			}
		}
		for _, line := range strings.Split(buf.String(), "\n") {
			if visibleWidth(line) > cols {
				t.Errorf("%d overflow %q", cols, line)
			}
		}
	}
}

func TestInspectForecastHistoryOff(t *testing.T) {
	a := inspectFixture(t)
	s, err := a.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	s.History.Enabled = false
	if err := a.store.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	a.inTUISuspend = true
	var out bytes.Buffer
	a.Out = &out
	if code := a.cmdForecast(context.Background(), extendedOptions{}, nil); code != 0 || !strings.Contains(out.String(), "Claude/GPT") {
		t.Fatal(out.String())
	}
	if _, err := os.Stat(a.paths.History); !os.IsNotExist(err) {
		t.Fatal("unexpected history")
	}
}

func TestInspectSimulationBoundary(t *testing.T) {
	a := inspectFixture(t)
	now := time.Now().UTC()
	s, _ := a.loadSettings()
	s.AutoSwap.SwitchOutPct = 3
	accounts, err := a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	need := autoSwapNeed{Family: "claude", Class: string(agyErrClassProactive)}
	active := "active@example.invalid"
	candidate := "good@example.invalid"
	run := func() swapPreview { return a.simulateSwap(accounts, s, AutoSwapState{}, active, "", need, now) }
	if result := run(); result.Target != candidate {
		t.Fatalf("at threshold %+v", result)
	}
	pool := a.collectAutoSwapCandidates(s.AutoSwap, accounts, s, active, "", "", need, now)
	target, halt := a.pickVerifiedAutoSwapCandidate(context.Background(), s.AutoSwap, s, accounts, &AutoSwapState{}, &pool, need, now)
	if halt != nil || target != run().Target {
		t.Fatal("preview does not match selection")
	}
	acc := accounts.ByEmail[candidate]
	acc["token_status"] = tokenStatusReauthRequired
	if result := run(); result.Target != "" {
		t.Fatalf("reauth %+v", result)
	}
	delete(acc, "token_status")
	getMap(acc["quota_snapshot"])["observed_at"] = isoTime(now.Add(-30 * time.Minute))
	if result := run(); result.Target != "" || result.Decision != "verify" {
		t.Fatalf("stale candidate %+v", result)
	}
}
func TestInspectTransitionAndFallback(t *testing.T) {
	a := inspectFixture(t)
	now := time.Now().UTC()
	s, _ := a.loadSettings()
	active, target := "active@example.invalid", "good@example.invalid"
	accounts, _ := a.store.Load(false)
	state := AutoSwapState{RecentTransitions: []AutoSwapTransition{{From: target, To: active, At: isoTime(now.Add(-17 * time.Minute))}}}
	need := autoSwapNeed{Family: "claude", Class: string(agyErrClassProactive)}
	result := a.simulateSwap(accounts, s, state, active, "", need, now)
	if result.Reason != "circuit_open" || result.Target != "" {
		t.Errorf("loop: %+v", result)
	}
	state = AutoSwapState{}
	accounts.Delete("low@example.invalid")
	s.AutoSwap.ModelPolicy = "allow-fallback"
	need.Model = "Claude Sonnet 4.6"
	withModelCatalog(accounts.ByEmail[active], []any{"claude-sonnet-4-6"}, nil)
	withModelCatalog(accounts.ByEmail[target], []any{"gemini-4-neon"}, []any{"claude-sonnet-4-6"})
	result = a.simulateSwap(accounts, s, state, active, "", need, now)
	if result.Decision != "verify" || result.Target != "" || result.Reason != "model_fallback" {
		t.Errorf("fallback: %+v", result)
	}
}
func TestInspectProactiveFreshnessAndCooldown(t *testing.T) {
	a := inspectFixture(t)
	now := time.Now().UTC()
	s, _ := a.loadSettings()
	accounts, _ := a.store.Load(false)
	getMap(accounts.ByEmail["good@example.invalid"]["quota_snapshot"])["observed_at"] = isoTime(now.Add(-7 * time.Minute))
	result := a.simulateSwap(accounts, s, AutoSwapState{}, "active@example.invalid", "", autoSwapNeed{Family: "claude", Class: string(agyErrClassProactive)}, now)
	if result.Decision != "verify" || result.Target != "" {
		t.Errorf("stale preview: %+v", result)
	}
	acc := poolAccount(poolGroup(poolGemini, "Gemini", poolBucket("weekly", .8, 96*time.Hour)))
	acc["quota_limits"] = map[string]any{"gemini": map[string]any{"family": "gemini", "model": "Gemini", "source": "manual", "observed_at": isoTime(poolNow), "reset_at": isoTime(poolNow.Add(30 * time.Minute))}}
	r := quotaReports(acc, s, "", poolNow)[0]
	if r.Remaining == nil || *r.Remaining != 0 || r.LimitingWindow != "weekly" || r.ResetAt != isoTime(poolNow.Add(96*time.Hour)) || r.CooldownUntil != isoTime(poolNow.Add(30*time.Minute)) {
		t.Errorf("cooldown: %+v", r)
	}
}

func TestInspectUnverifiedQuota(t *testing.T) {
	acc := poolAccount(poolGroup(poolGemini, "Gemini", poolBucket("plan", 1, time.Hour)))
	snap := getMap(acc["quota_snapshot"])
	snap["tier"] = map[string]any{"id": "standard-tier", "name": "Antigravity", "unified": true, "source": "fallback"}
	rows := quotaReports(acc, defaultSettings(), "", poolNow)
	if len(rows) != 1 || rows[0].Confidence != "unverified" || rows[0].Remaining != nil {
		t.Fatalf("unexpected confidence %+v", rows)
	}
	var out bytes.Buffer
	printQuotaReport(&out, rows, true, 80)
	if strings.Contains(out.String(), "100%") {
		t.Errorf("unverified quota displayed as available: %s", out.String())
	}
	item := forecastItem(acc, "test@example.invalid", defaultSettings(), poolNow)
	if item["known"] != false || item["confidence"] != "unverified" {
		t.Errorf("unexpected forecast %+v", item)
	}
}

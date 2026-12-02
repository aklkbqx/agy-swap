package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestEvaluateLocalSessionBudgetThresholds(t *testing.T) {
	ok := evaluateLocalSessionBudget(3, 2, 2048, 512, 6, 3072)
	if ok.OverBudget || len(ok.Reasons) != 0 || ok.TotalSessions != 5 {
		t.Fatalf("expected healthy budget, got %+v", ok)
	}

	overSess := evaluateLocalSessionBudget(4, 2, 1024, 256, 6, 3072)
	if !overSess.OverBudget || len(overSess.Reasons) != 1 || !strings.Contains(overSess.Reasons[0], "sessions=6>=6") {
		t.Fatalf("expected session threshold breach, got %+v", overSess)
	}

	overComp := evaluateLocalSessionBudget(1, 0, 3072, 128, 6, 3072)
	if !overComp.OverBudget || len(overComp.Reasons) != 1 || !strings.Contains(overComp.Reasons[0], "compressor=3072MB>=3072MB") {
		t.Fatalf("expected compressor threshold breach, got %+v", overComp)
	}

	disabledSess := evaluateLocalSessionBudget(10, 5, 1024, 128, 0, 3072)
	if disabledSess.OverBudget {
		t.Fatalf("expected maxSessions=0 to disable session threshold, got %+v", disabledSess)
	}
}

func TestParseMaxLocalSessionsEnv(t *testing.T) {
	t.Setenv("AGY_SWAP_MAX_LOCAL_SESSIONS", "")
	if got := parseMaxLocalSessionsEnv(); got != defaultMaxLocalSessions {
		t.Fatalf("default max = %d, want %d", got, defaultMaxLocalSessions)
	}
	t.Setenv("AGY_SWAP_MAX_LOCAL_SESSIONS", "4")
	if got := parseMaxLocalSessionsEnv(); got != 4 {
		t.Fatalf("env max = %d, want 4", got)
	}
	t.Setenv("AGY_SWAP_MAX_LOCAL_SESSIONS", "0")
	if got := parseMaxLocalSessionsEnv(); got != 0 {
		t.Fatalf("env max 0 = %d, want 0", got)
	}
	t.Setenv("AGY_SWAP_MAX_LOCAL_SESSIONS", "invalid")
	if got := parseMaxLocalSessionsEnv(); got != defaultMaxLocalSessions {
		t.Fatalf("invalid env max = %d, want %d", got, defaultMaxLocalSessions)
	}
}

func TestFormatLocalSessionBudgetWarning(t *testing.T) {
	t.Setenv("AGY_SWAP_OVERFLOW_HINT", "")
	if got := formatLocalSessionBudgetWarning(LocalSessionBudget{Supported: false, OverBudget: true}, false); got != "" {
		t.Fatalf("unsupported budget must not warn, got %q", got)
	}
	if got := formatLocalSessionBudgetWarning(evaluateLocalSessionBudget(2, 1, 1024, 0, 6, 3072), false); got != "" {
		t.Fatalf("healthy budget must not warn, got %q", got)
	}
	b := evaluateLocalSessionBudget(12, 4, 3900, 1210, 6, 3072)
	msg := formatLocalSessionBudgetWarning(b, false)
	for _, want := range []string{"16 local AI sessions", "12 agy + 4 claude", "compressor 3900 MB", "swap 1210 MB", "close idle sessions", "remote machine"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("warning missing %q:\n%s", want, msg)
		}
	}

	t.Setenv("AGY_SWAP_OVERFLOW_HINT", "offload to your remote workstation")
	customMsg := formatLocalSessionBudgetWarning(b, false)
	if !strings.Contains(customMsg, "offload to your remote workstation") {
		t.Fatalf("expected custom overflow hint in warning:\n%s", customMsg)
	}
}

func TestParseLocalSessionInfosActiveIdleHub(t *testing.T) {
	psOut := strings.Join([]string{
		"100 1 ttys001 S+   0.0 Tue Dec 01 10:00:00 2026 /usr/local/bin/agy-swap run --auto-swap",
		"101 100 ttys001 R+  18.4 Tue Dec 01 10:00:01 2026 /usr/local/libexec/agy --log-file /tmp/cli-swap-100-2-1.log",
		"102 1 ttys002 S+   0.1 Tue Dec 01 10:05:00 2026 /usr/local/libexec/agy",
		"103 1 ??      Ss   0.3 Tue Dec 01 09:00:00 2026 /usr/local/libexec/agy --hub",
		"104 1 ttys003 S+   0.0 Tue Dec 01 10:10:00 2026 /bin/zsh",
	}, "\n")
	cwds := map[int]string{
		101: "/work/alpha",
		102: "/work/beta",
	}
	sessions := parseLocalSessionInfos(psOut, cwds)
	if len(sessions) != 3 {
		t.Fatalf("expected 3 agy sessions, got %d: %+v", len(sessions), sessions)
	}

	byPID := map[int]LocalSessionInfo{}
	for _, s := range sessions {
		byPID[s.PID] = s
	}
	if byPID[101].State != "active" || !byPID[101].AutoSwap || byPID[101].Project != "alpha" || byPID[101].SwapCount != 2 {
		t.Fatalf("unexpected active session 101: %+v", byPID[101])
	}
	if byPID[102].State != "idle" || byPID[102].AutoSwap || byPID[102].Project != "beta" {
		t.Fatalf("unexpected idle session 102: %+v", byPID[102])
	}
	if byPID[103].State != "hub" || !byPID[103].IsHub {
		t.Fatalf("unexpected hub session 103: %+v", byPID[103])
	}
}

func TestCmdSessionsJSONAndText(t *testing.T) {
	t.Setenv("AGY_SWAP_OVERFLOW_HINT", "")
	origProbe := probeLocalSessionBudgetFunc
	origDisc := discoverLocalSessionsFunc
	t.Cleanup(func() {
		probeLocalSessionBudgetFunc = origProbe
		discoverLocalSessionsFunc = origDisc
	})

	probeLocalSessionBudgetFunc = func(maxSessions int, maxCompMB int64) LocalSessionBudget {
		return evaluateLocalSessionBudget(4, 3, 3200, 1100, maxSessions, maxCompMB)
	}
	discoverLocalSessionsFunc = func(_ string) ([]LocalSessionInfo, error) {
		return []LocalSessionInfo{
			{SupervisedSession: SupervisedSession{PID: 201, TTY: "ttys001", Project: "fleet", AutoSwap: true}, State: "active", CPUPct: 14.2},
			{SupervisedSession: SupervisedSession{PID: 202, TTY: "ttys002", Project: "agy-swap"}, State: "idle", CPUPct: 0.0},
			{SupervisedSession: SupervisedSession{PID: 203, TTY: "??", IsHub: true}, State: "hub", CPUPct: 0.2},
		}, nil
	}

	a, out, errOut := newPhaseTestApp(t)
	if code := a.Run(context.Background(), []string{"sessions", "--json"}); code != 0 {
		t.Fatalf("sessions --json failed: code=%d err=%s", code, errOut.String())
	}
	var env struct {
		OK   bool           `json:"ok"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal sessions JSON failed: %v\nraw=%s", err, out.String())
	}
	if !env.OK {
		t.Fatalf("expected ok=true, raw=%s", out.String())
	}
	for _, key := range []string{"sessions", "count", "active_count", "idle_count", "hub_count", "auto_count", "local_budget"} {
		if _, exists := env.Data[key]; !exists {
			t.Fatalf("sessions JSON missing %q: %+v", key, env.Data)
		}
	}
	if env.Data["active_count"].(float64) != 1 || env.Data["idle_count"].(float64) != 1 || env.Data["hub_count"].(float64) != 1 {
		t.Fatalf("unexpected counts: %+v", env.Data)
	}

	out.Reset()
	errOut.Reset()
	if code := a.Run(context.Background(), []string{"sessions"}); code != 0 {
		t.Fatalf("sessions text failed: code=%d err=%s", code, errOut.String())
	}
	txt := out.String()
	for _, want := range []string{"Local agy sessions", "ACTIVE", "IDLE", "HUB", "Local AI budget: 7/6", "close idle sessions"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("sessions text missing %q:\n%s", want, txt)
		}
	}
}

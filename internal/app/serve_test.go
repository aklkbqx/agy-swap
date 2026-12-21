package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/daemon/providers"
)

func TestServeParseArgsAndPlist(t *testing.T) {
	t.Setenv("AGY_SWAPD_PORT", "38123")
	opts, err := parseServeArgs([]string{"--dry-run", "--poll-interval", "10s"})
	if err != nil {
		t.Fatalf("parseServeArgs: %v", err)
	}
	if opts.Port != 38123 || !opts.DryRun || opts.PollInterval != 10*time.Second {
		t.Fatalf("unexpected opts: %+v", opts)
	}
	if _, err := parseServeArgs([]string{"--port", "99999"}); err == nil {
		t.Fatalf("expected invalid port error")
	}

	app, out, errOut := newTestCoreJSONApp(t)
	code := app.Run(context.Background(), []string{"serve", "plist", "--port", "37919"})
	if code != 0 {
		t.Fatalf("serve plist failed: code=%d stderr=%q", code, errOut.String())
	}
	xml := out.String()
	if !strings.Contains(xml, "<string>com.aklkbqx.agy-swapd</string>") || !strings.Contains(xml, "<string>37919</string>") {
		t.Fatalf("unexpected plist output: %s", xml)
	}

	// Non-loopback host is rejected cleanly.
	out.Reset()
	errOut.Reset()
	if code := app.Run(context.Background(), []string{"serve", "--host", "0.0.0.0", "--port", "0"}); code == 0 {
		t.Fatalf("expected non-loopback serve to fail")
	}
}

func TestAppAgyBridgeAndDaemonRoundTrip(t *testing.T) {
	app, _, _ := newTestCoreJSONApp(t)
	srv, err := app.newDaemonServer(serveOptions{
		Host:         "127.0.0.1",
		Port:         0,
		PollInterval: time.Hour,
		DryRun:       false,
	})
	if err != nil {
		t.Fatalf("newDaemonServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	info, err := srv.Start(ctx)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
	}()

	req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s:%d/v1/snapshot", info.Host, info.Port), nil)
	req.Header.Set("X-Swap-Token", srv.Token())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /v1/snapshot: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Providers []struct {
				ID            string   `json:"id"`
				ActiveAccount string   `json:"active_account"`
				RemainingPct  *float64 `json:"remaining_pct"`
			} `json:"providers"`
		} `json:"data"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if !env.OK {
		t.Fatalf("expected ok=true snapshot")
	}
	foundAgy := false
	for _, p := range env.Data.Providers {
		if p.ID == "agy" && p.ActiveAccount == "alpha@example.test" && p.RemainingPct != nil && *p.RemainingPct == 75 {
			foundAgy = true
		}
	}
	if !foundAgy {
		t.Fatalf("expected agy bridge snapshot with alpha@example.test @ 75%%, got %+v", env.Data.Providers)
	}

	// Verify /v1/history includes provider="agy" on forecast entries and both events & history keys.
	hReq, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s:%d/v1/history", info.Host, info.Port), nil)
	hReq.Header.Set("X-Swap-Token", srv.Token())
	hResp, err := http.DefaultClient.Do(hReq)
	if err != nil {
		t.Fatalf("GET /v1/history: %v", err)
	}
	defer func() { _ = hResp.Body.Close() }()
	var hEnv struct {
		OK   bool `json:"ok"`
		Data struct {
			Events   []any `json:"events"`
			History  []any `json:"history"`
			Forecast []struct {
				Provider     string  `json:"provider"`
				Email        string  `json:"email"`
				RemainingPct float64 `json:"remaining_pct"`
			} `json:"forecast"`
		} `json:"data"`
	}
	if err := json.NewDecoder(hResp.Body).Decode(&hEnv); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	if !hEnv.OK || len(hEnv.Data.Forecast) == 0 {
		t.Fatalf("expected ok=true with forecast entries, got %+v", hEnv)
	}
	for _, f := range hEnv.Data.Forecast {
		if f.Provider != "agy" {
			t.Fatalf("expected forecast provider=agy, got %+v", f)
		}
	}
}

func TestAppAgyBridgeSwitchResetAndQuotaLimits(t *testing.T) {
	app, _, _ := newTestCoreJSONApp(t)
	now := time.Now().UTC()
	app.renderClock = func() time.Time { return now }

	// Seed active auto_429 quota limit + cooldowns + zero progress state.
	accs, err := app.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	accs.ByEmail["alpha@example.test"]["quota_limits"] = map[string]any{
		"auto_429:gemini": map[string]any{
			"model":       cooldown429Model,
			"family":      "gemini",
			"source":      cooldown429Source,
			"observed_at": isoTime(now.Add(5 * time.Second)),
			"reset_at":    isoTime(now.Add(15 * time.Minute)),
		},
	}
	if saveErr := app.store.Save(accs); saveErr != nil {
		t.Fatal(saveErr)
	}
	st := AutoSwapState{
		CircuitOpen:               true,
		CircuitReason:             "test",
		AccountCooldowns:          map[string]string{"alpha@example.test": isoTime(now.Add(time.Minute))},
		AccountZeroProgress:       map[string]int{"alpha@example.test": 2},
		AccountLastZeroProgressAt: map[string]string{"alpha@example.test": isoTime(now)},
	}
	app.saveAutoSwapState(st)

	bridge := &appAgyBridge{app: app}
	snap, err := bridge.Snapshot(context.Background(), false)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	alphaIdx := -1
	for i, acc := range snap.Accounts {
		if acc.ID == "alpha@example.test" {
			alphaIdx = i
			break
		}
	}
	if alphaIdx < 0 {
		t.Fatalf("alpha@example.test missing from snapshot: %+v", snap.Accounts)
	}
	if snap.RemainingPct == nil || *snap.RemainingPct != 0 || snap.Accounts[alphaIdx].Health != "limited" {
		remVal := -1.0
		if snap.RemainingPct != nil {
			remVal = *snap.RemainingPct
		}
		t.Fatalf("expected active quota_limits -> 0%% limited in bridge snapshot, got rem=%.1f health=%q", remVal, snap.Accounts[alphaIdx].Health)
	}
	if err := bridge.ResetBreaker(context.Background()); err != nil {
		t.Fatalf("ResetBreaker: %v", err)
	}
	reloaded := app.loadAutoSwapState()
	if reloaded.CircuitOpen || len(reloaded.AccountCooldowns) != 0 || len(reloaded.AccountZeroProgress) != 0 || len(reloaded.AccountLastZeroProgressAt) != 0 {
		t.Fatalf("expected ResetBreaker to clear per-account cooldowns and zero progress: %+v", reloaded)
	}
	swRes, swErr := bridge.Switch(context.Background(), providers.SwapRequest{
		Provider:     "agy",
		Account:      "beta@example.test",
		Automated:    true,
		NoRestartIDE: true,
	})
	if swErr != nil || !swRes.Switched || swRes.To != "beta@example.test" {
		t.Fatalf("bridge.Switch failed: err=%v res=%+v", swErr, swRes)
	}
	afterSwitch := app.loadAutoSwapState()
	if afterSwitch.LastSwapEmail != "beta@example.test" || afterSwitch.LastSwapAt == "" || len(afterSwitch.SwapTimestamps) != 1 {
		t.Fatalf("expected automated bridge.Switch to update LastSwap* & SwapTimestamps, got %+v", afterSwitch)
	}
}

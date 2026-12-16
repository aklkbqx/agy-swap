package app

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

func TestStatuslineSwitchListSupervisedDiskInteractiveAndCancel(t *testing.T) {
	t.Setenv("AGY_SWAP_CLICK_DEBUG", "1")
	origAlive := sessionProcessAliveFunc
	origNow := autoSwapNow
	now := time.Date(2026, 12, 7, 11, 30, 0, 0, time.UTC)
	autoSwapNow = func() time.Time { return now }
	t.Cleanup(func() {
		sessionProcessAliveFunc = origAlive
		autoSwapNow = origNow
	})

	a, stdout, stderr := setupManualSwitchTestAppWithBuffers(t, now)

	// 1. --list --json returns entries sorted in Order with AccountKey + Alias.
	stdout.Reset()
	stderr.Reset()
	if code := a.Run(context.Background(), []string{"statusline", "switch", "--list", "--json"}); code != 0 {
		t.Fatalf("statusline switch --list --json exit=%d stderr=%q", code, stderr.String())
	}
	var listResp struct {
		OK   bool `json:"ok"`
		Data struct {
			Accounts []statuslineSwitchEntry `json:"accounts"`
		} `json:"data"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &listResp); err != nil {
		t.Fatalf("decode list JSON: %v (%q)", err, stdout.String())
	}
	if !listResp.OK || len(listResp.Data.Accounts) != 3 || listResp.Data.Accounts[1].Alias != "Beta" {
		t.Fatalf("unexpected list output: %+v", listResp)
	}

	// 2. Supervised dispatch via --pid + --force + alias resolution.
	supPID := 71717
	sessionProcessAliveFunc = func(pid int) bool { return pid == supPID }
	if err := WriteSessionStateFile(a.paths, SessionStateRecord{
		PID:                  supPID,
		Account:              "a@example.invalid",
		State:                "active",
		SupportsManualSwitch: true,
	}); err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	stderr.Reset()
	if code := a.Run(context.Background(), []string{"statusline", "switch", "--pid", "71717", "--force", "--json", "Beta"}); code != 0 {
		t.Fatalf("supervised statusline switch exit=%d stderr=%q", code, stderr.String())
	}
	req, ok := hudipc.ReadSwitchRequest(a.paths.ConfigDir, supPID)
	if !ok || req.Action != "switch" || req.TargetEmail != "b@example.invalid" || !req.Force || req.Source != "picker" {
		t.Fatalf("expected forced picker SwitchRequest, got ok=%v req=%+v", ok, req)
	}

	// cancel pending switch
	hudipc.RemoveSwitchRequest(a.paths.ConfigDir, supPID)
	stdout.Reset()
	if code := a.Run(context.Background(), []string{"statusline", "switch", "--pid", "71717", "cancel"}); code != 0 {
		t.Fatalf("statusline switch cancel exit=%d stderr=%q", code, stderr.String())
	}
	reqCancel, ok := hudipc.ReadSwitchRequest(a.paths.ConfigDir, supPID)
	if !ok || reqCancel.Action != "cancel" || reqCancel.Source != "picker" {
		t.Fatalf("expected picker cancel request, got ok=%v req=%+v", ok, reqCancel)
	}

	// 3. Unsupervised disk switch + TTY interactive picker by 1-based index.
	sessionProcessAliveFunc = func(int) bool { return false }
	a.stdinTTY = true
	a.In = strings.NewReader("3\n")
	stdout.Reset()
	stderr.Reset()
	if code := a.Run(context.Background(), []string{"statusline", "switch"}); code != 0 {
		t.Fatalf("interactive TTY statusline switch exit=%d stderr=%q", code, stderr.String())
	}
	if got := a.credentials.StoredActiveEmail(); got != "c@example.invalid" {
		t.Fatalf("expected interactive selection 3 to switch disk to c@example.invalid, got %q", got)
	}
	marker, mOK := hudipc.ReadLastDiskSwitch(a.paths.ConfigDir, now, 10*time.Second)
	if !mOK || marker.AccountKey != hudipc.AccountKey("c@example.invalid") || marker.Alias != "Gamma" {
		t.Fatalf("expected LastDiskSwitch Gamma marker, got ok=%v marker=%+v", mOK, marker)
	}

	pickerEvents, readErr := hudipc.ReadClickDebugEvents(a.paths.ConfigDir, hudipc.ClickDebugFilter{Component: "picker", Limit: 20})
	if readErr != nil || len(pickerEvents) < 3 {
		t.Fatalf("expected >=3 picker click-debug events (switch, cancel, disk switch), got err=%v events=%+v", readErr, pickerEvents)
	}
	seenPicker := make(map[string]bool)
	for _, ev := range pickerEvents {
		seenPicker[ev.Event+":"+ev.Outcome] = true
	}
	for _, want := range []string{"switch:ok", "cancel:ok"} {
		if !seenPicker[want] {
			t.Fatalf("missing picker debug event %q in %+v", want, pickerEvents)
		}
	}
}

func setupManualSwitchTestAppWithBuffers(t *testing.T, baseNow time.Time) (*Application, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	a, stdout, stderr := newPhaseTestApp(t)
	a.quota = nil

	accs := NewAccounts()
	accA := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 90, baseNow)
	accA["name"] = "Alpha"
	accB := seedFamilyQuotaAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, baseNow)
	accB["name"] = "Beta"
	accC := seedFamilyQuotaAccount("c@example.invalid", "g1-pro-tier", "Google AI Pro", 90, 90, baseNow)
	accC["name"] = "Gamma"
	accs.Set("a@example.invalid", accA)
	accs.Set("b@example.invalid", accB)
	accs.Set("c@example.invalid", accC)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	if !a.credentials.ApplyWithoutReload(context.Background(), getString(accA, "token_data"), "a@example.invalid") {
		t.Fatal("failed to apply initial account")
	}
	settings, err := a.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.Aliases = map[string]string{
		"Alpha": "a@example.invalid",
		"Beta":  "b@example.invalid",
		"Gamma": "c@example.invalid",
	}
	if saveErr := a.store.SaveSettings(settings); saveErr != nil {
		t.Fatal(saveErr)
	}
	return a, stdout, stderr
}

package app

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestManualSwitchPersistsAutoSwapStateMetadata(t *testing.T) {
	origNow := autoSwapNow
	t0 := time.Date(2026, 12, 3, 23, 5, 0, 0, time.UTC)
	autoSwapNow = func() time.Time { return t0 }
	t.Cleanup(func() { autoSwapNow = origNow })

	a, _, _ := newPhaseTestApp(t)
	accs := NewAccounts()
	accs.Set("a@example.invalid", seedFamilyQuotaAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 90, 90, t0))
	accs.Set("b@example.invalid", seedFamilyQuotaAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, 90, t0))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}

	tokA := getString(accs.ByEmail["a@example.invalid"], "token_data")
	if !a.applyAccountWithMode(context.Background(), tokA, "A@Example.invalid", "manual") {
		t.Fatal("applyAccountWithMode(a) returned false")
	}
	st := a.loadAutoSwapState()
	if st.LastManualSwitchEmail != "a@example.invalid" {
		t.Fatalf("LastManualSwitchEmail = %q, want a@example.invalid", st.LastManualSwitchEmail)
	}
	if st.LastManualSwitchAt != isoTime(t0) {
		t.Fatalf("LastManualSwitchAt = %q, want %q", st.LastManualSwitchAt, isoTime(t0))
	}

	// Re-applying the same active account manually still refreshes LastManualSwitchAt.
	t1 := t0.Add(2 * time.Minute)
	autoSwapNow = func() time.Time { return t1 }
	if !a.applyAccountWithMode(context.Background(), tokA, "a@example.invalid", "") {
		t.Fatal("applyAccountWithMode(same account) returned false")
	}
	st = a.loadAutoSwapState()
	if st.LastManualSwitchEmail != "a@example.invalid" || st.LastManualSwitchAt != isoTime(t1) {
		t.Fatalf("same-account manual switch state = %+v, want email=a@example.invalid at=%q", st, isoTime(t1))
	}
}

func TestAutoSwapApplyAccountWithAsyncIDEPreservesManualSwitchMetadata(t *testing.T) {
	origNow := autoSwapNow
	t0 := time.Date(2026, 12, 3, 23, 5, 0, 0, time.UTC)
	autoSwapNow = func() time.Time { return t0 }
	t.Cleanup(func() { autoSwapNow = origNow })

	a, _, _ := newPhaseTestApp(t)
	accs := NewAccounts()
	accs.Set("a@example.invalid", seedFamilyQuotaAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 90, 90, t0))
	accs.Set("b@example.invalid", seedFamilyQuotaAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, 90, t0))
	accs.Set("c@example.invalid", seedFamilyQuotaAccount("c@example.invalid", "g1-pro-tier", "Google AI Pro", 90, 90, t0))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}

	tokB := getString(accs.ByEmail["b@example.invalid"], "token_data")
	if !a.applyAccountWithMode(context.Background(), tokB, "b@example.invalid", "manual") {
		t.Fatal("applyAccountWithMode(b) returned false")
	}

	t1 := t0.Add(3 * time.Minute)
	autoSwapNow = func() time.Time { return t1 }
	tokC := getString(accs.ByEmail["c@example.invalid"], "token_data")
	if !a.applyAccountWithAsyncIDE(context.Background(), tokC, "c@example.invalid", "manual") {
		t.Fatal("applyAccountWithAsyncIDE(c) returned false")
	}

	st := a.loadAutoSwapState()
	if st.LastManualSwitchEmail != "b@example.invalid" || st.LastManualSwitchAt != isoTime(t0) {
		t.Fatalf("auto-swap overwritten manual switch metadata: %+v", st)
	}
}

func TestAutoSwapResetClearsManualSwitchMetadata(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 23, 5, 0, 0, time.UTC)
	a, _, _ := newPhaseTestApp(t)
	a.saveAutoSwapState(AutoSwapState{
		CircuitOpen:           true,
		CircuitReason:         "test trip",
		LastSwapEmail:         "a@example.invalid",
		LastSwapAt:            isoTime(t0),
		LastManualSwitchEmail: "b@example.invalid",
		LastManualSwitchAt:    isoTime(t0),
	})

	if code := a.Run(context.Background(), []string{"auto-swap", "reset"}); code != 0 {
		t.Fatalf("auto-swap reset exited %d", code)
	}
	st := a.loadAutoSwapState()
	if st.LastManualSwitchEmail != "" || st.LastManualSwitchAt != "" {
		t.Fatalf("auto-swap reset must clear manual switch fields, got %+v", st)
	}
}

func TestPrepareBoundRunAutoModeDoesNotRecordManualSwitch(t *testing.T) {
	origNow := autoSwapNow
	t0 := time.Now().UTC().Truncate(time.Second)
	autoSwapNow = func() time.Time { return t0 }
	t.Cleanup(func() { autoSwapNow = origNow })

	a, _, _ := newPhaseTestApp(t)
	accs := NewAccounts()
	accs.Set("work@example.invalid", seedFamilyQuotaAccount("work@example.invalid", "g1-pro-tier", "Google AI Pro", 90, 90, t0))
	accs.Set("other@example.invalid", seedFamilyQuotaAccount("other@example.invalid", "g1-pro-tier", "Google AI Pro", 85, 85, t0))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.Policy.AllowApply = true
	settings.Quota.CandidateStaleSeconds = 3600
	settings.Profiles = map[string]Profile{"work": {Account: "work@example.invalid"}}
	settings.Bindings = []Binding{{Path: cwd, Profile: "work", Mode: "auto"}}
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	if err := a.prepareBoundRun(context.Background(), settings, &extendedOptions{}); err != nil {
		t.Fatalf("prepareBoundRun(auto) failed: %v", err)
	}
	st := a.loadAutoSwapState()
	if st.LastManualSwitchEmail != "" || st.LastManualSwitchAt != "" {
		t.Fatalf("auto directory binding must not record manual switch metadata, got %+v", st)
	}

	if err := a.prepareRunAccount(context.Background(), "other@example.invalid", settings); err != nil {
		t.Fatalf("prepareRunAccount failed: %v", err)
	}
	st = a.loadAutoSwapState()
	if st.LastManualSwitchEmail != "other@example.invalid" || st.LastManualSwitchAt != isoTime(t0) {
		t.Fatalf("explicit prepareRunAccount must record manual switch metadata, got %+v", st)
	}
}

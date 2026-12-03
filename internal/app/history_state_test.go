package app

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

func readRawRuntimeStateJSON(t *testing.T, path string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read runtime-state.json: %v", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal runtime-state.json: %v", err)
	}
	return raw
}

func TestSaveWatchNotificationStatePreservesConcurrentAutoSwapAndUnknownFields(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)

	// Seed runtime-state.json with an extra unknown top-level key and initial AutoSwap state.
	initial := map[string]any{
		"sent": map[string]string{"old@example.invalid:gemini:low": "2026-12-03T10:00:00Z"},
		"last": map[string]float64{"old@example.invalid:gemini": 50},
		"auto_swap": AutoSwapState{
			CircuitOpen:   false,
			LastSwapEmail: "a@example.invalid",
		},
		"custom_meta": map[string]any{"version": 1, "source": "daemon"},
	}
	if err := atomicWriteJSON(a.paths.RuntimeState, initial); err != nil {
		t.Fatalf("seed runtime-state.json: %v", err)
	}

	// Simulate watchOnce loading stale state before a concurrent circuit breaker trip.
	stale := a.loadNotificationState()
	if stale.AutoSwap == nil || stale.AutoSwap.CircuitOpen {
		t.Fatalf("expected stale loaded AutoSwap.CircuitOpen=false, got %+v", stale.AutoSwap)
	}

	// Concurrent swap / circuit breaker trip writes fresh AutoSwap state on disk.
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	tripped := AutoSwapState{
		LastSwapAt:    isoTime(now),
		LastSwapEmail: "b@example.invalid",
	}
	a.tripAutoSwapCircuit(&tripped, now, "tos_suspended")

	// watchOnce finishes and persists ONLY notification deltas.
	a.saveWatchNotificationState(
		map[string]string{"a@example.invalid:gemini:low": "2026-12-03T12:01:00Z"},
		map[string]float64{"a@example.invalid:gemini": 12.5},
	)

	// Fresh on-disk AutoSwap (CircuitOpen=true, LastSwapEmail, LastSwapAt) and
	// unknown top-level fields must be preserved alongside the new Sent/Last entries.
	got := a.loadNotificationState()
	if got.AutoSwap == nil || !got.AutoSwap.CircuitOpen || got.AutoSwap.CircuitReason != "tos_suspended" {
		t.Fatalf("AutoSwap circuit breaker was clobbered: %+v", got.AutoSwap)
	}
	if got.AutoSwap.LastSwapEmail != "b@example.invalid" || got.AutoSwap.LastSwapAt != isoTime(now) {
		t.Fatalf("AutoSwap swap metadata was clobbered: %+v", got.AutoSwap)
	}
	if got.Sent["a@example.invalid:gemini:low"] != "2026-12-03T12:01:00Z" || got.Sent["old@example.invalid:gemini:low"] != "2026-12-03T10:00:00Z" {
		t.Fatalf("unexpected Sent map: %+v", got.Sent)
	}
	if got.Last["a@example.invalid:gemini"] != 12.5 || got.Last["old@example.invalid:gemini"] != 50 {
		t.Fatalf("unexpected Last map: %+v", got.Last)
	}
	raw := readRawRuntimeStateJSON(t, a.paths.RuntimeState)
	if _, ok := raw["custom_meta"]; !ok {
		t.Fatalf("unknown top-level key custom_meta was dropped: %+v", raw)
	}
}

func TestSaveNotificationStatePreservesFieldsInBothDirections(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)

	initial := map[string]any{
		"sent": map[string]string{"a@example.invalid:gemini:low": "2026-12-03T10:00:00Z"},
		"last": map[string]float64{"a@example.invalid:gemini": 80},
		"auto_swap": AutoSwapState{
			CircuitOpen:   true,
			CircuitReason: "auth_failure",
		},
		"custom_meta": map[string]any{"keep": true},
	}
	if err := atomicWriteJSON(a.paths.RuntimeState, initial); err != nil {
		t.Fatalf("seed runtime-state.json: %v", err)
	}

	// 1. Notification-only saveNotificationState (AutoSwap == nil) must preserve CircuitOpen + custom_meta.
	a.saveNotificationState(runtimeNotificationState{
		Sent: map[string]string{"b@example.invalid:gemini:low": "2026-12-03T11:00:00Z"},
		Last: map[string]float64{"b@example.invalid:gemini": 15},
	})
	afterNotify := a.loadNotificationState()
	if afterNotify.AutoSwap == nil || !afterNotify.AutoSwap.CircuitOpen || afterNotify.AutoSwap.CircuitReason != "auth_failure" {
		t.Fatalf("nil-AutoSwap saveNotificationState clobbered AutoSwap: %+v", afterNotify.AutoSwap)
	}
	if afterNotify.Last["b@example.invalid:gemini"] != 15 {
		t.Fatalf("expected b Last=15, got %+v", afterNotify.Last)
	}

	// 2. Concurrent watch updates Last["a"] to 42 while an AutoSwap writer holds a stale snapshot.
	staleAutoSwapRT := runtimeNotificationState{
		Sent:     map[string]string{"a@example.invalid:gemini:low": "2026-12-03T10:00:00Z"},
		Last:     map[string]float64{"a@example.invalid:gemini": 80},
		AutoSwap: &AutoSwapState{CircuitOpen: false, LastSwapEmail: "c@example.invalid"},
	}
	a.saveWatchNotificationState(nil, map[string]float64{"a@example.invalid:gemini": 42})
	a.saveNotificationState(staleAutoSwapRT)

	afterAutoSwap := a.loadNotificationState()
	if afterAutoSwap.AutoSwap == nil || afterAutoSwap.AutoSwap.CircuitOpen || afterAutoSwap.AutoSwap.LastSwapEmail != "c@example.invalid" {
		t.Fatalf("AutoSwap update did not persist: %+v", afterAutoSwap.AutoSwap)
	}
	if afterAutoSwap.Last["a@example.invalid:gemini"] != 42 || afterAutoSwap.Last["b@example.invalid:gemini"] != 15 {
		t.Fatalf("AutoSwap write clobbered fresher on-disk Last values: %+v", afterAutoSwap.Last)
	}
	raw := readRawRuntimeStateJSON(t, a.paths.RuntimeState)
	if _, ok := raw["custom_meta"]; !ok {
		t.Fatalf("unknown top-level key custom_meta was dropped on AutoSwap write")
	}
}

func TestWatchOncePreservesAutoSwapAndUnknownFields(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()

	// Disable desktop notifications so watchOnce never spawns osascript/notify-send.
	settings := defaultSettings()
	settings.Notifications.Enabled = false
	settings.History.Enabled = false
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	accs := NewAccounts()
	accs.Set("alpha@example.invalid", seedDualWindowPoolAccount(
		"alpha@example.invalid", "g1-ultra-tier", "Google AI Ultra",
		65, now.Add(2*time.Hour),
		90, now.Add(24*time.Hour),
		now,
	))
	if err := a.store.Save(accs); err != nil {
		t.Fatalf("Save accounts: %v", err)
	}

	// Seed runtime-state.json with an active circuit breaker and extra field.
	if err := atomicWriteJSON(a.paths.RuntimeState, map[string]any{
		"auto_swap": AutoSwapState{
			CircuitOpen:   true,
			CircuitReason: "manual_trip",
			LastSwapEmail: "beta@example.invalid",
		},
		"custom_meta": "keep-me",
	}); err != nil {
		t.Fatalf("seed runtime-state.json: %v", err)
	}

	if _, err := a.watchOnce(context.Background(), extendedOptions{Once: true, Interval: time.Minute}); err != nil {
		t.Fatalf("watchOnce: %v", err)
	}

	got := a.loadNotificationState()
	if got.AutoSwap == nil || !got.AutoSwap.CircuitOpen || got.AutoSwap.CircuitReason != "manual_trip" || got.AutoSwap.LastSwapEmail != "beta@example.invalid" {
		t.Fatalf("watchOnce clobbered AutoSwap state: %+v", got.AutoSwap)
	}
	if len(got.Last) == 0 {
		t.Fatalf("expected watchOnce to record Last quota value, got %+v", got.Last)
	}
	raw := readRawRuntimeStateJSON(t, a.paths.RuntimeState)
	if _, ok := raw["custom_meta"]; !ok {
		t.Fatalf("watchOnce dropped unknown top-level key custom_meta")
	}
}

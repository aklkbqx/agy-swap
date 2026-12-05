package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type singleflightSpyVault struct {
	mu      sync.Mutex
	entries map[string]string
	gets    atomic.Int32
	deletes atomic.Int32
}

func (s *singleflightSpyVault) Has(_ context.Context, ref string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.entries[ref]
	return ok
}

func (s *singleflightSpyVault) Get(_ context.Context, ref string) (string, bool) {
	s.gets.Add(1)
	time.Sleep(10 * time.Millisecond)
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.entries[ref]
	return v, ok
}

func (s *singleflightSpyVault) Set(_ context.Context, ref, token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = make(map[string]string)
	}
	s.entries[ref] = token
	return true
}

func (s *singleflightSpyVault) Delete(_ context.Context, ref string) bool {
	s.deletes.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, ref)
	return true
}

func TestHybridVaultSingleflightMigration(t *testing.T) {
	primary := &singleflightSpyVault{entries: map[string]string{}}
	fallback := &singleflightSpyVault{entries: map[string]string{"ref-1": "tok-1"}}
	hv := &hybridVault{primary: primary, fallback: fallback}

	const workers = 12
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				if !hv.Has(context.Background(), "ref-1") {
					t.Errorf("Has(ref-1) = false, want true")
				}
			} else {
				got, ok := hv.Get(context.Background(), "ref-1")
				if !ok || got != "tok-1" {
					t.Errorf("Get(ref-1) = (%q, %v), want (tok-1, true)", got, ok)
				}
			}
		}(i)
	}
	wg.Wait()

	if fallback.gets.Load() != 1 {
		t.Fatalf("fallback.Get called %d times, want 1", fallback.gets.Load())
	}
	if fallback.deletes.Load() != 1 {
		t.Fatalf("fallback.Delete called %d times, want 1", fallback.deletes.Load())
	}
}

func TestHistoryReadTailAndLimit(t *testing.T) {
	dir := t.TempDir()
	histPath := filepath.Join(dir, "history.jsonl")
	var b strings.Builder
	// Write > 100 KiB of history events so multiple 64 KiB tail chunks are exercised.
	const total = 1200
	pad := strings.Repeat("x", 80)
	for i := 0; i < total; i++ {
		fmt.Fprintf(&b, `{"schema":1,"at":"2026-01-01T00:00:%02dZ","kind":"quota","email":"user%04d@example.com","data":{"pad":%q}}`+"\n", i%60, i, pad)
	}
	if err := os.WriteFile(histPath, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	a := &Application{paths: Paths{History: histPath}}
	events, err := a.readHistory(5)
	if err != nil {
		t.Fatalf("readHistory(5) failed: %v", err)
	}
	if len(events) != 5 {
		t.Fatalf("len(events) = %d, want 5", len(events))
	}
	if events[0].Email != "user1199@example.com" || events[4].Email != "user1195@example.com" {
		t.Fatalf("unexpected tail order: first=%s last=%s", events[0].Email, events[4].Email)
	}

	allEvents, err := a.readHistory(0)
	if err != nil {
		t.Fatalf("readHistory(0) failed: %v", err)
	}
	if len(allEvents) != total {
		t.Fatalf("len(allEvents) = %d, want %d", len(allEvents), total)
	}
}

func TestTUIViewLoadSettingsErrorPreservesSettings(t *testing.T) {
	dir := t.TempDir()
	settingsPath := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(settingsPath, []byte("{invalid-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &Application{
		store: &Store{paths: Paths{Settings: settingsPath}},
	}
	state := newTUIState(NewAccounts(), "")
	state.settings = defaultSettings()
	state.settings.AutoSwap.SwitchInPct = 42

	a.beginTUIView(state, tuiViewProfiles)
	if state.messageType != "error" || state.settingsLoaded {
		t.Fatalf("expected error state and settingsLoaded=false, got type=%q loaded=%v", state.messageType, state.settingsLoaded)
	}
	if state.settings.AutoSwap.SwitchInPct != 42 {
		t.Fatalf("expected existing settings to be preserved, got SwitchInPct=%d", state.settings.AutoSwap.SwitchInPct)
	}

	a.beginTUIForm(state, "profile-create")
	if state.mode == tuiForm {
		t.Fatalf("expected beginTUIForm to abort when loadSettings fails")
	}
}

func TestTUIHorizonRelayStripCachedCircuitOpen(t *testing.T) {
	now := time.Now().UTC()
	accs := NewAccounts()
	active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now)
	active["name"] = "Active Ultra"
	accs.Set("active@example.invalid", active)

	state := newTUIState(accs, "active@example.invalid")
	state.selectedEmail = "active@example.invalid"
	state.settings = defaultSettings()
	state.circuitOpen = true
	state.circuitOpenCheckedAt = now

	a := &Application{}
	rows := a.tuiHorizonRelayStrip(state, 110)
	joined := strings.ToLower(stripEscapes(strings.Join(rows, "\n")))
	if !strings.Contains(joined, "breaker open") {
		t.Fatalf("expected cached circuitOpen=true to render breaker open:\n%s", joined)
	}
}

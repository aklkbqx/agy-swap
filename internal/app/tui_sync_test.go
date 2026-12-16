package app

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestAFileWatchSeesAnotherWriteButNotTheFirstLook(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &fileWatch{path: path}
	if w.changed() {
		t.Fatal("the first look is not a change")
	}
	if err := os.WriteFile(path, []byte(`{"a":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !w.changed() || w.changed() {
		t.Fatal("a write is one change")
	}
}

func TestAntigravityWritingToItsLogMakesTheActiveAccountDueOncePaused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli.log")
	if err := os.WriteFile(path, []byte("start\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &tuiActivity{list: func() []string { return []string{path} }}
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	w.poll(now)
	if w.due(now.Add(time.Minute)) {
		t.Fatal("logs that did not change are not activity")
	}
	if err := os.WriteFile(path, []byte("start\nrequest\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.poll(now.Add(2 * time.Second))
	if w.due(now.Add(3 * time.Second)) {
		t.Fatal("the read waits for writing to pause")
	}
	if !w.due(now.Add(2*time.Second + tuiActivityQuiet)) {
		t.Fatal("activity followed by a pause makes the active account due")
	}
	w.read = now.Add(2*time.Second + tuiActivityQuiet)
	if w.due(now.Add(time.Minute)) {
		t.Fatal("one burst of activity is one read")
	}
	if err := os.WriteFile(path, []byte("start\nrequest\nmore\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.poll(w.read.Add(time.Second))
	if w.due(w.read.Add(time.Second + tuiActivityQuiet)) {
		t.Fatal("activity reads are at least tuiActivityGap apart")
	}
	if !w.due(w.read.Add(tuiActivityGap)) {
		t.Fatal("after the gap the next burst is read")
	}
}

func TestDueEmailsFollowTheScheduleAndActivity(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	fresh := scheduledAccount(now, 0.5, 0.5, now.Add(48*time.Hour))
	fresh["token_data"] = "t"
	stale := scheduledAccount(now.Add(-3*time.Minute), 0.5, 0.5, now.Add(48*time.Hour))
	stale["token_data"] = "t"
	accounts := NewAccounts()
	accounts.Set("active@example.com", fresh)
	accounts.Set("stale@example.com", stale)
	accounts.Set("none@example.com", Account{"email": "none@example.com"})
	state := newTUIState(accounts, "")
	state.active = "active@example.com"
	none := func(string) time.Time { return time.Time{} }
	if got := state.dueEmails(now, nil, none, false); len(got) != 1 || got[0] != "stale@example.com" {
		t.Fatalf("due = %v, want only the stale account", got)
	}
	if got := state.dueEmails(now, nil, none, true); len(got) != 2 || got[0] != "active@example.com" {
		t.Fatalf("with activity due = %v, want the active account too", got)
	}
	blocked := func(email string) time.Time { return now.Add(time.Minute) }
	if got := state.dueEmails(now, nil, blocked, true); len(got) != 0 {
		t.Fatalf("backing off, due = %v", got)
	}
}

func TestTUIActivityMaxDeferForcesDueUnderContinuousLogWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli.log")
	if err := os.WriteFile(path, []byte("start\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &tuiActivity{list: func() []string { return []string{path} }}
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	w.poll(now)

	// Simulate continuous log writes every 2s (< tuiActivityQuiet=3s) for 2 minutes.
	content := "start\n"
	for step := 2 * time.Second; step < tuiActivityMaxDefer; step += 2 * time.Second {
		content += "x\n"
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		tick := now.Add(step)
		w.poll(tick)
		if w.due(tick) {
			t.Fatalf("due fired early at %v before maxDefer=%v", step, tuiActivityMaxDefer)
		}
	}
	// At firstAt (2s) + tuiActivityMaxDefer, due must fire despite ongoing writes.
	ceilingTick := now.Add(2*time.Second + tuiActivityMaxDefer)
	content += "ceiling\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	w.poll(ceilingTick)
	if !w.due(ceilingTick) {
		t.Fatal("expected tuiActivity.due to fire once continuous writes hit tuiActivityMaxDefer")
	}
	w.markRead(ceilingTick)
	if w.due(ceilingTick.Add(5 * time.Second)) {
		t.Fatal("markRead must reset firstAt and clear due")
	}
}

func TestPassiveLimitRefreshEmailsRateLimitsActiveRefresh(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 10, 0, 0, time.UTC)
	stale := scheduledAccount(now.Add(-7*time.Minute), 0.12, 0.0, now.Add(48*time.Hour))
	stale["token_data"] = "tok"
	accounts := NewAccounts()
	accounts.Set("active@example.com", stale)
	state := newTUIState(accounts, "")
	state.active = "active@example.com"
	noBackoff := func(string) time.Time { return time.Time{} }
	tried := map[string]time.Time{}

	if got := state.passiveLimitRefreshEmails(now, tried, noBackoff, tuiPassiveLimitRefreshGap); len(got) != 1 || got[0] != "active@example.com" {
		t.Fatalf("stale active account after passive limit hit = %v, want [active@example.com]", got)
	}
	// Rate-limited within tuiPassiveLimitRefreshGap via tried map.
	tried["active@example.com"] = now.Add(-20 * time.Second)
	if got := state.passiveLimitRefreshEmails(now, tried, noBackoff, tuiPassiveLimitRefreshGap); len(got) != 0 {
		t.Fatalf("recently tried active account = %v, want nil", got)
	}
	// Allowed again after gap elapses, unless backed off.
	tried["active@example.com"] = now.Add(-2 * time.Minute)
	if got := state.passiveLimitRefreshEmails(now, tried, func(string) time.Time { return now.Add(time.Minute) }, tuiPassiveLimitRefreshGap); len(got) != 0 {
		t.Fatalf("backed-off active account = %v, want nil", got)
	}
	// Skipped if the API snapshot itself is already fresh (< 1m).
	fresh := scheduledAccount(now.Add(-15*time.Second), 0.12, 0.0, now.Add(48*time.Hour))
	fresh["token_data"] = "tok"
	accounts.Set("active@example.com", fresh)
	if got := state.passiveLimitRefreshEmails(now, map[string]time.Time{}, noBackoff, tuiPassiveLimitRefreshGap); len(got) != 0 {
		t.Fatalf("fresh snapshot active account = %v, want nil", got)
	}
}

type seedTestVault struct {
	mu    sync.Mutex
	calls map[string]int
	items map[string]string
}

func (v *seedTestVault) Get(_ context.Context, ref string) (string, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.calls == nil {
		v.calls = map[string]int{}
	}
	v.calls[ref]++
	val, ok := v.items[ref]
	return val, ok
}
func (v *seedTestVault) Set(_ context.Context, ref, val string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.items == nil {
		v.items = map[string]string{}
	}
	v.items[ref] = val
	return true
}
func (v *seedTestVault) Delete(_ context.Context, ref string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.items, ref)
	return true
}

func TestWarmVaultCacheWithSeedSkipsAlreadyProbedRefs(t *testing.T) {
	vault := &seedTestVault{
		items: map[string]string{
			"ref-1": "tok1",
			"ref-2": "tok2",
		},
	}
	app := &Application{vault: vault}
	accs := NewAccounts()
	accs.Set("a@example.com", Account{"email": "a@example.com", "secret_ref": "ref-1"})
	accs.Set("b@example.com", Account{"email": "b@example.com", "secret_ref": "ref-2"})

	seed := map[string]bool{"ref-1": true}
	got := app.warmVaultCacheWithSeed(context.Background(), accs, seed)
	if !got["ref-1"] || !got["ref-2"] {
		t.Fatalf("warmVaultCacheWithSeed = %+v, want both true", got)
	}
	if vault.calls["ref-1"] != 0 {
		t.Fatalf("ref-1 queried %d times despite seed cache, want 0", vault.calls["ref-1"])
	}
	if vault.calls["ref-2"] != 1 {
		t.Fatalf("ref-2 queried %d times, want 1", vault.calls["ref-2"])
	}
}

func TestSetAccountsWithVaultCachePreservesOnNilArgs(t *testing.T) {
	accs := NewAccounts()
	accs.Set("a@example.com", Account{"email": "a@example.com"})
	state := newTUIState(accs, "")
	state.setAccountsWithVaultCache(nil, map[string]bool{"ref-1": true})
	if !state.vaultCache["ref-1"] {
		t.Fatalf("expected initial vaultCache set, got %+v", state.vaultCache)
	}
	state.setAccountsWithVaultCache(nil, nil)
	if !state.vaultCache["ref-1"] {
		t.Fatalf("expected nil/nil update to preserve existing vaultCache, got %+v", state.vaultCache)
	}
	state.setAccountsWithVaultCache(accs, nil)
	if state.vaultCache != nil {
		t.Fatalf("expected new accounts with nil vaultCache to reset cache, got %+v", state.vaultCache)
	}
}

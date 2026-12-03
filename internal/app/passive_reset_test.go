package app

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestEffectivePoolResetStatesReboundAndSafetyRules(t *testing.T) {
	base := time.Date(2026, 10, 16, 14, 0, 0, 0, time.UTC)

	makeAcc := func(groups ...map[string]any) Account {
		list := make([]any, 0, len(groups))
		for _, g := range groups {
			list = append(list, g)
		}
		return Account{
			"email": "u@example.com",
			"quota_snapshot": map[string]any{
				"observed_at": isoTime(base.Add(-2 * time.Hour)),
				"tier":        map[string]any{"id": "pro", "name": "Pro"},
				"groups":      list,
			},
		}
	}
	mkBucket := func(window string, frac float64, resetAt time.Time) map[string]any {
		return map[string]any{
			"id":                 window,
			"name":               window,
			"window":             window,
			"remaining_fraction": frac,
			"reset_at":           isoTime(resetAt),
		}
	}

	t.Run("rebounds to weekly after 5h reset_at + 15s slack", func(t *testing.T) {
		acc := makeAcc(poolGroup("gemini", "Gemini models",
			mkBucket("weekly", 0.52, base.Add(48*time.Hour)),
			mkBucket("5h", 0.0, base.Add(-20*time.Second)),
		))
		states := effectivePoolResetStates(acc, base)
		if len(states) != 1 {
			t.Fatalf("states = %d, want 1", len(states))
		}
		st := states[0]
		if !st.FiveHourResetPassed || st.WeeklyResetPassed || !st.ReboundedToWeekly || st.CooldownActive {
			t.Fatalf("unexpected state: %+v", st)
		}
		if st.LimitingWindow != "weekly" || st.Limiting.fraction != 0.52 {
			t.Fatalf("limiting = %q %.2f, want weekly 0.52", st.LimitingWindow, st.Limiting.fraction)
		}
		// Both quotaGroupHealthsAt and poolViews must agree.
		healths := quotaGroupHealthsAt(acc, base)
		pools := poolViews(acc, base)
		if len(healths) != 1 || healths[0].fraction != 0.52 {
			t.Fatalf("quotaGroupHealthsAt = %+v, want 0.52", healths)
		}
		if len(pools) != 1 || pools[0].limitingWindow != "weekly" || pools[0].limiting.fraction != 0.52 || pools[0].state != poolPlenty {
			t.Fatalf("poolViews = %+v, want weekly 0.52 plenty", pools)
		}
		if status := accountStatusFor(pools, false); status != statusGeminiOnly {
			t.Fatalf("status = %v, want statusGeminiOnly", status)
		}
	})

	t.Run("slack < 15s blocks premature rebound", func(t *testing.T) {
		acc := makeAcc(poolGroup("gemini", "Gemini models",
			mkBucket("weekly", 0.52, base.Add(48*time.Hour)),
			mkBucket("5h", 0.0, base.Add(-10*time.Second)),
		))
		st := effectivePoolResetStates(acc, base)[0]
		if !st.Stale {
			t.Fatal("expected Stale when reset_at < now")
		}
		if st.FiveHourResetPassed || st.ReboundedToWeekly {
			t.Fatalf("expected slack to block rebound at +10s: %+v", st)
		}
		if st.LimitingWindow != "5h" || st.Limiting.fraction != 0 {
			t.Fatalf("limiting = %q %.2f, want 5h 0.00", st.LimitingWindow, st.Limiting.fraction)
		}
	})

	t.Run("active auto_429 cooldown blocks rebound", func(t *testing.T) {
		acc := makeAcc(poolGroup("gemini", "Gemini models",
			mkBucket("weekly", 0.70, base.Add(48*time.Hour)),
			mkBucket("5h", 0.0, base.Add(-5*time.Minute)),
		))
		apply429Cooldown(acc, "gemini", "Gemini 2.5 Pro", 10*time.Minute, base)
		st := effectivePoolResetStates(acc, base)[0]
		if !st.CooldownActive || !st.FiveHourResetPassed || st.ReboundedToWeekly {
			t.Fatalf("expected auto_429 cooldown to block rebound: %+v", st)
		}
		if st.Limiting.fraction != 0 || st.BackIn <= 0 {
			t.Fatalf("expected limited pool with BackIn > 0: %+v", st)
		}
		if got := accountStatusFor(poolViews(acc, base), false); got != statusLimited {
			t.Fatalf("status = %v, want statusLimited", got)
		}
	})

	t.Run("active non-superseded log cooldown blocks rebound", func(t *testing.T) {
		acc := makeAcc(poolGroup("third_party", "Claude and GPT models",
			mkBucket("weekly", 0.80, base.Add(48*time.Hour)),
			mkBucket("5h", 0.0, base.Add(-2*time.Minute)),
		))
		acc["quota_limits"] = map[string]any{
			"claude-sonnet": map[string]any{
				"model":       "Claude Sonnet",
				"family":      "claude",
				"reset_at":    isoTime(base.Add(30 * time.Minute)),
				"observed_at": isoTime(base.Add(-1 * time.Minute)),
				"source":      "log",
			},
		}
		st := effectivePoolResetStates(acc, base)[0]
		if !st.CooldownActive || st.ReboundedToWeekly {
			t.Fatalf("expected non-superseded log cooldown to block rebound: %+v", st)
		}
	})

	t.Run("weekly <= 0 paused blocks rebound and never synthesizes 5h reset_at", func(t *testing.T) {
		acc := makeAcc(poolGroup("third_party", "Claude and GPT models",
			mkBucket("weekly", 0.0, base.Add(12*time.Hour)),
		))
		st := effectivePoolResetStates(acc, base)[0]
		if !st.Paused || st.ReboundedToWeekly || st.FiveHour.present || !st.FiveHour.resetAt.IsZero() {
			t.Fatalf("unexpected paused state: %+v", st)
		}
	})

	t.Run("single-bucket 5h pool has no weekly bucket to rebound to", func(t *testing.T) {
		acc := makeAcc(poolGroup("gemini", "Gemini models",
			mkBucket("5h", 0.0, base.Add(-2*time.Minute)),
		))
		st := effectivePoolResetStates(acc, base)[0]
		if !st.FiveHourResetPassed || st.ReboundedToWeekly {
			t.Fatalf("single-bucket pool must not rebound: %+v", st)
		}
		if st.Limiting.fraction != 0 {
			t.Fatalf("must never fabricate 100%% on single-bucket reset, got %.2f", st.Limiting.fraction)
		}
	})

	t.Run("weekly reset passed never fabricates 100 percent", func(t *testing.T) {
		acc := makeAcc(poolGroup("gemini", "Gemini models",
			mkBucket("weekly", 0.0, base.Add(-3*time.Minute)),
			mkBucket("5h", 0.0, base.Add(-3*time.Minute)),
		))
		st := effectivePoolResetStates(acc, base)[0]
		if !st.WeeklyResetPassed || !st.FiveHourResetPassed || st.ReboundedToWeekly {
			t.Fatalf("expected WeeklyResetPassed with no rebound: %+v", st)
		}
		if st.Limiting.fraction != 0 {
			t.Fatalf("must never fabricate 100%% when weekly reset passed, got %.2f", st.Limiting.fraction)
		}
	})

	t.Run("zero time returns raw snapshot state for backwards compatibility", func(t *testing.T) {
		acc := makeAcc(poolGroup("gemini", "Gemini models",
			mkBucket("weekly", 0.52, base.Add(48*time.Hour)),
			mkBucket("5h", 0.0, base.Add(-5*time.Minute)),
		))
		rawHealth := quotaGroupHealths(acc)
		if len(rawHealth) != 1 || rawHealth[0].fraction != 0 {
			t.Fatalf("quotaGroupHealths(zero) = %+v, want raw 0.0", rawHealth)
		}
		rawPools := poolViews(acc, time.Time{})
		if len(rawPools) != 1 || rawPools[0].limiting.fraction != 0 || rawPools[0].reboundedToWeekly {
			t.Fatalf("poolViews(zero) = %+v, want raw 0.0 without rebound", rawPools)
		}
	})
}

func TestHorizonV7ResetPassedNeutralRenderingAllLocalesAndSizes(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")

	reboundedAcc := namedPoolAccount("Rebound User",
		poolGroup("gemini", "Gemini models",
			poolBucket("weekly", 0.52, 48*time.Hour),
			poolBucket("5h", 0.0, -5*time.Minute)),
		poolGroup("third_party", "Claude and GPT models",
			poolBucket("weekly", 0.0, -5*time.Minute)),
	)
	reboundedAcc["email"] = "rebound@studio.dev"
	reboundedAcc["plan"] = "Pro"

	accounts := NewAccounts()
	accounts.Set("rebound@studio.dev", reboundedAcc)

	a := &Application{
		Version:     "3.0.0",
		p:           makePalette(true),
		color:       true,
		renderClock: func() time.Time { return poolNow },
	}
	state := newTUIState(accounts, "")
	state.active = "rebound@studio.dev"
	state.selectedEmail = "rebound@studio.dev"

	desktop := a.tuiLines(state, 118, 34)
	desktopRaw := strings.Join(desktop, "\n")
	desktopPlain := stripEscapes(desktopRaw)
	if !strings.Contains(desktopPlain, "reset · verify") {
		t.Fatalf("desktop bay missing neutral 'reset · verify' for expired 5h bucket:\n%s", desktopPlain)
	}
	if !strings.Contains(desktopPlain, "reset passed") {
		t.Fatalf("desktop bay missing neutral 'reset passed' for expired weekly bucket:\n%s", desktopPlain)
	}
	if strings.Contains(desktopPlain, "100%") {
		t.Fatalf("expired buckets must NEVER fabricate 100%%:\n%s", desktopPlain)
	}
	if strings.Contains(desktopRaw, a.p.Green+"100%") {
		t.Fatalf("expired buckets must NEVER render bright green 100%%")
	}

	compact50 := stripEscapes(strings.Join(a.tuiLines(state, 48, 24), "\n"))
	if !strings.Contains(compact50, "reset?") {
		t.Fatalf("50x24 compact bay missing compact 'reset?':\n%s", compact50)
	}
	if strings.Contains(compact50, "100%") {
		t.Fatalf("50x24 compact bay fabricated 100%%:\n%s", compact50)
	}

	compact28 := stripEscapes(strings.Join(a.tuiLines(state, 26, 12), "\n"))
	if !strings.Contains(compact28, "Gem wk") || !strings.Contains(compact28, "52%") {
		t.Fatalf("28x12 compact bay must rebound Gem to weekly 52%%:\n%s", compact28)
	}
	if !strings.Contains(compact28, "reset?") {
		t.Fatalf("28x12 compact bay must show neutral reset? for expired C/G weekly:\n%s", compact28)
	}

	// Exact frame widths and zero bold box-drawing across ALL 5 locales and ALL 4 sizes.
	for _, info := range tuiLangOrder {
		state.lang = info.Code
		for _, sz := range [][2]int{{28, 12}, {50, 24}, {80, 24}, {120, 34}} {
			frame := a.tuiLines(state, sz[0]-2, sz[1])
			if len(frame) != sz[1] {
				t.Fatalf("lang=%s %dx%d rows=%d, want %d", info.Code, sz[0], sz[1], len(frame), sz[1])
			}
			for r, row := range frame {
				if got := visibleWidth(row); got != sz[0] {
					t.Fatalf("lang=%s %dx%d row %d width=%d, want %d (%q)", info.Code, sz[0], sz[1], r, got, sz[0], row)
				}
			}
			assertNoBoldBoxDrawingGlyphs(t, info.Code, frame)
		}
	}
}

func TestPassiveResetsInExtractionAndCooldown(t *testing.T) {
	line := `E1202 18:41:12.334187  71622 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 3h 25m.`
	info := classifyAgyErrorLine(line)
	if info.Class != agyErrClassQuota {
		t.Fatalf("class = %v, want quota", info.Class)
	}
	if info.ResetIn != 3*time.Hour+25*time.Minute {
		t.Fatalf("ResetIn = %v, want 3h25m", info.ResetIn)
	}

	// teeScanChild captures single-line and follow-up Resets in lines.
	var dst bytes.Buffer
	var wg sync.WaitGroup
	trig := &childTrigger{}
	retried := newRetriedErrorGate()
	input := "Third-party quota reached.\nResets in 2h 10m\n"
	wg.Add(1)
	teeScanChild(&wg, io.NopCloser(strings.NewReader(input)), &dst, retried, trig)
	wg.Wait()
	out := trig.snapshot()
	if out.Class != agyErrClassQuota || out.ResetIn != 2*time.Hour+10*time.Minute {
		t.Fatalf("teeScanChild outcome = %+v, want quota + 2h10m", out)
	}

	// screenTracker strips ANSI and returns the latest Resets in duration.
	var st screenTracker
	_, _ = st.Write([]byte("\x1b[31mQuota reached. Resets in 4h 0m\x1b[0m\n"))
	_, _ = st.Write([]byte("\x1b[33mRate limit exceeded. Resets in 12m 30s\x1b[0m\n"))
	if got := st.lastResetIn(); got != 12*time.Minute+30*time.Second {
		t.Fatalf("screenTracker.lastResetIn() = %v, want 12m30s", got)
	}

	// effective429Cooldown prefers exact extracted duration with sane clamping.
	if got := effective429Cooldown(900*time.Second, 3*time.Hour); got != 3*time.Hour {
		t.Fatalf("effective429Cooldown(900s, 3h) = %v, want 3h", got)
	}
	if got := effective429Cooldown(900*time.Second, 2*time.Minute); got != 2*time.Minute {
		t.Fatalf("effective429Cooldown(900s, 2m) = %v, want 2m", got)
	}
	if got := effective429Cooldown(900*time.Second, 3*time.Second); got != minExtracted429Cooldown {
		t.Fatalf("effective429Cooldown(900s, 3s) = %v, want %v", got, minExtracted429Cooldown)
	}
	if got := effective429Cooldown(900*time.Second, 30*24*time.Hour); got != maxLimitDuration {
		t.Fatalf("effective429Cooldown(900s, 30d) = %v, want %v", got, maxLimitDuration)
	}
	if got := effective429Cooldown(900*time.Second, 0); got != 900*time.Second {
		t.Fatalf("effective429Cooldown(900s, 0) = %v, want 900s", got)
	}
}

func TestTranscriptTokenReaderIncrementalAndRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	line1 := `{"input_tokens":1000,"cache_read_tokens":500,"output_tokens":200}` + "\n"
	if err := os.WriteFile(path, []byte(line1), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &transcriptTokenReader{}
	tok, ok := r.ReadTokens(path)
	if !ok || tok != 1700 {
		t.Fatalf("first read = (%d, %v), want (1700, true)", tok, ok)
	}
	firstOffset := r.offset
	if firstOffset != int64(len(line1)) {
		t.Fatalf("offset = %d, want %d", firstOffset, len(line1))
	}

	// Unchanged file hits fingerprint fast path without re-reading.
	tok2, ok2 := r.ReadTokens(path)
	if !ok2 || tok2 != 1700 || r.offset != firstOffset {
		t.Fatalf("cached read = (%d, %v, off=%d), want (1700, true, %d)", tok2, ok2, r.offset, firstOffset)
	}

	// Append a partial line, then finish it.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"input_tokens":2000,"cache_read_to`)
	_ = f.Close()
	tok3, ok3 := r.ReadTokens(path)
	if !ok3 || tok3 != 1700 || r.offset != firstOffset {
		t.Fatalf("partial line read = (%d, %v, off=%d), want (1700, true, %d)", tok3, ok3, r.offset, firstOffset)
	}

	f, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`kens":1000,"output_tokens":300}` + "\n")
	_ = f.Close()
	tok4, ok4 := r.ReadTokens(path)
	if !ok4 || tok4 != 3300 || r.offset <= firstOffset {
		t.Fatalf("completed append = (%d, %v, off=%d), want (3300, true, >%d)", tok4, ok4, r.offset, firstOffset)
	}

	// Truncate/rotate file to smaller new transcript -> offset resets cleanly.
	lineNew := `{"input_tokens":400,"cache_read_tokens":100,"output_tokens":50}` + "\n"
	if err := os.WriteFile(path, []byte(lineNew), 0o600); err != nil {
		t.Fatal(err)
	}
	tok5, ok5 := r.ReadTokens(path)
	if !ok5 || tok5 != 550 || r.offset != int64(len(lineNew)) {
		t.Fatalf("truncated read = (%d, %v, off=%d), want (550, true, %d)", tok5, ok5, r.offset, len(lineNew))
	}
}

func TestCachedStoreQuotaReaderDetectsQuotaCacheUpdates(t *testing.T) {
	dir := t.TempDir()
	paths := Paths{
		ConfigDir:      dir,
		Accounts:       filepath.Join(dir, "accounts.json"),
		AccountsLock:   filepath.Join(dir, ".accounts.lock"),
		QuotaCache:     filepath.Join(dir, "quota-cache.json"),
		QuotaCacheLock: filepath.Join(dir, ".quota-cache.lock"),
	}
	store := NewStore(paths)
	now := time.Now().UTC().Truncate(time.Second)
	accounts := NewAccounts()
	acc := scheduledAccount(now.Add(-2*time.Minute), 0.60, 0.60, now.Add(24*time.Hour))
	acc["email"] = "active@example.com"
	accounts.Set("active@example.com", acc)
	if err := store.Save(accounts); err != nil {
		t.Fatal(err)
	}

	reader := newCachedStoreQuotaReader(store)
	pct1, ok1 := reader.familyRemainingPct("active@example.com", "gemini")
	if !ok1 || pct1 != 60 {
		t.Fatalf("initial pct = (%.1f, %v), want (60, true)", pct1, ok1)
	}
	loadsAfterFirst := reader.loads
	// Second read with no file change must not reload store.
	pct2, ok2 := reader.familyRemainingPct("active@example.com", "gemini")
	if !ok2 || pct2 != 60 || reader.loads != loadsAfterFirst {
		t.Fatalf("cached pct = (%.1f, %v, loads=%d), want (60, true, %d)", pct2, ok2, reader.loads, loadsAfterFirst)
	}

	// Updating ONLY quota-cache.json triggers reload.
	updatedSnap := scheduledAccount(now, 0.12, 0.60, now.Add(24*time.Hour))["quota_snapshot"].(map[string]any)
	if err := store.SaveQuotaCache(map[string]QuotaCacheUpdate{
		"active@example.com": {Snapshot: updatedSnap, HasSnapshot: true},
	}); err != nil {
		t.Fatal(err)
	}
	pct3, ok3 := reader.familyRemainingPct("active@example.com", "gemini")
	if !ok3 || pct3 != 12 || reader.loads != loadsAfterFirst+1 {
		t.Fatalf("post-cache-update pct = (%.1f, %v, loads=%d), want (12, true, %d)", pct3, ok3, reader.loads, loadsAfterFirst+1)
	}
}

type presenceSpyVault struct {
	entries map[string]string
	gets    atomic.Int32
	has     atomic.Int32
}

func (v *presenceSpyVault) Get(_ context.Context, key string) (string, bool) {
	v.gets.Add(1)
	val, ok := v.entries[key]
	return val, ok
}
func (v *presenceSpyVault) Set(_ context.Context, key, val string) bool {
	if v.entries == nil {
		v.entries = map[string]string{}
	}
	v.entries[key] = val
	return true
}
func (v *presenceSpyVault) Delete(_ context.Context, key string) bool {
	delete(v.entries, key)
	return true
}
func (v *presenceSpyVault) Has(_ context.Context, key string) bool {
	v.has.Add(1)
	_, ok := v.entries[key]
	return ok
}

func TestTUIVaultHasZeroGetsSafeColdStartAndActivityProcessGate(t *testing.T) {
	spy := &presenceSpyVault{entries: map[string]string{"ref-1": "tok1", "ref-2": "tok2"}}
	accounts := NewAccounts()
	accounts.Set("a@example.com", Account{"email": "a@example.com", "secret_ref": "ref-1"})
	accounts.Set("b@example.com", Account{"email": "b@example.com", "secret_ref": "ref-2"})
	accounts.Set("c@example.com", Account{"email": "c@example.com", "secret_ref": "ref-missing"})

	a := &Application{vault: spy}
	cache := a.warmVaultCache(context.Background(), accounts)
	if spy.gets.Load() != 0 {
		t.Fatalf("warmVaultCache called vault.Get %d times, want 0", spy.gets.Load())
	}
	if spy.has.Load() != 3 || !cache["ref-1"] || !cache["ref-2"] || cache["ref-missing"] {
		t.Fatalf("unexpected warmVaultCache result: has=%d cache=%#v", spy.has.Load(), cache)
	}

	// accountNeedsAttention also uses vaultHas (0 Get calls).
	state := newTUIState(accounts, "")
	state.vault = spy
	needs, _ := state.accountNeedsAttention("c@example.com")
	if !needs || spy.gets.Load() != 0 {
		t.Fatalf("accountNeedsAttention needs=%v gets=%d, want true, 0", needs, spy.gets.Load())
	}

	// Safe cold-start: unsynced inactive accounts are NEVER swept; unsynced active IS refreshed.
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	state.active = "a@example.com"
	got := state.startupRefreshEmails(now, "safe")
	if !reflect.DeepEqual(got, []string{"a@example.com"}) {
		t.Fatalf("startupRefreshEmails(safe) = %#v, want [a@example.com]", got)
	}

	// Activity 7-dir walk is gated on active agy process presence.
	listCalls := 0
	running := false
	act := &tuiActivity{
		minGap:    tuiActivityGap,
		agyActive: func() bool { return running },
		list: func() []string {
			listCalls++
			return nil
		},
	}
	act.poll(now)
	if listCalls != 0 {
		t.Fatalf("idle agy still ran 7-dir list %d times", listCalls)
	}
	running = true
	act.poll(now.Add(tuiActivityList))
	if listCalls != 1 {
		t.Fatalf("active agy expected 1 list call, got %d", listCalls)
	}

	// Post-switch verify triggers on stale or ResetPassed, skips fresh non-expired.
	freshAcc := scheduledAccount(now.Add(-10*time.Second), 0.8, 0.8, now.Add(24*time.Hour))
	freshAcc["token_data"] = "tok"
	if accountNeedsPostSwitchVerify(freshAcc, now) {
		t.Fatal("fresh non-expired account should not trigger post-switch verify")
	}
	staleAcc := scheduledAccount(now.Add(-2*time.Minute), 0.8, 0.8, now.Add(24*time.Hour))
	staleAcc["token_data"] = "tok"
	if !accountNeedsPostSwitchVerify(staleAcc, now) {
		t.Fatal("stale account should trigger post-switch verify")
	}
	expiredAcc := scheduledAccount(now.Add(-10*time.Second), 0.0, 0.8, now.Add(-1*time.Minute))
	expiredAcc["token_data"] = "tok"
	if !accountNeedsPostSwitchVerify(expiredAcc, now) {
		t.Fatal("ResetPassed account should trigger post-switch verify")
	}

	// Dual-file accountsWatch detects quota-cache.json writes when accounts.json is untouched.
	dir := t.TempDir()
	paths := Paths{
		ConfigDir:      dir,
		Accounts:       filepath.Join(dir, "accounts.json"),
		AccountsLock:   filepath.Join(dir, ".accounts.lock"),
		QuotaCache:     filepath.Join(dir, "quota-cache.json"),
		QuotaCacheLock: filepath.Join(dir, ".quota-cache.lock"),
	}
	store := NewStore(paths)
	saveAccs := NewAccounts()
	saveAccs.Set("a@example.com", Account{"email": "a@example.com"})
	if err := store.Save(saveAccs); err != nil {
		t.Fatal(err)
	}
	watch := newAccountsFileWatch(store, paths.Accounts)
	if watch.Changed() {
		t.Fatal("first watch call must prime baseline and return false")
	}
	snap := scheduledAccount(now, 0.45, 0.45, now.Add(24*time.Hour))["quota_snapshot"].(map[string]any)
	if err := store.SaveQuotaCache(map[string]QuotaCacheUpdate{
		"a@example.com": {Snapshot: snap, HasSnapshot: true},
	}); err != nil {
		t.Fatal(err)
	}
	if !watch.Changed() {
		t.Fatal("accountsWatch must detect quota-cache.json update when accounts.json is untouched")
	}
}

func TestDueEmailsForModeWiresTier2StandbyPreWarm(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	accounts := NewAccounts()
	activeAcc := scheduledAccount(now.Add(-10*time.Second), 0.15, 0.80, now.Add(24*time.Hour))
	activeAcc["email"] = "active@example.com"
	activeAcc["token_data"] = "tok-a"
	accounts.Set("active@example.com", activeAcc)

	staleBackup := scheduledAccount(now.Add(-20*time.Minute), 0.90, 0.90, now.Add(24*time.Hour))
	staleBackup["email"] = "backup@example.com"
	staleBackup["token_data"] = "tok-b"
	accounts.Set("backup@example.com", staleBackup)

	state := newTUIState(accounts, "")
	state.active = "active@example.com"
	state.settings = defaultSettings()
	state.settings.AutoSwap.Enabled = true
	state.settings.Quota.PollMode = "safe"

	noBackoff := func(string) time.Time { return time.Time{} }
	due := state.dueEmailsForMode(now, map[string]time.Time{}, noBackoff, false, "safe")
	if !containsEmailFold(due, "backup@example.com") {
		t.Fatalf("dueEmailsForMode(safe, active<25%%, auto_swap=true) = %#v, want standby backup@example.com pre-warmed", due)
	}
}

func TestProactiveCompactorReachesVerifySwapReadyForUnhydratedTier3Backup(t *testing.T) {
	dir := t.TempDir()
	paths := Paths{
		Home:           dir,
		ConfigDir:      dir,
		Accounts:       filepath.Join(dir, "accounts.json"),
		AccountsLock:   filepath.Join(dir, ".accounts.lock"),
		Settings:       filepath.Join(dir, "settings.json"),
		QuotaCache:     filepath.Join(dir, "quota-cache.json"),
		QuotaCacheLock: filepath.Join(dir, ".quota-cache.lock"),
	}
	store := NewStore(paths)
	settings := defaultSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.Mode = "turn-boundary"
	settings.AutoSwap.ModelPolicy = "ask"
	settings.AutoSwap.PreCompactPct = 15
	settings.AutoSwap.PreCompactMinContextTokens = 1000
	if err := store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	accounts := NewAccounts()
	activeAcc := scheduledAccount(now, 0.10, 0.80, now.Add(24*time.Hour))
	activeAcc["email"] = "active@example.com"
	activeAcc["quota_snapshot"].(map[string]any)["models"] = map[string]any{
		"observed_at": isoTime(now),
		"available":   []any{"gemini-2.5-pro"},
		"disabled":    []any{},
	}
	accounts.Set("active@example.com", activeAcc)
	// Unhydrated Tier-3 backup (no snapshot or catalog yet -> modelMatchUnknown).
	accounts.Set("tier3@example.com", Account{"email": "tier3@example.com"})
	if err := store.Save(accounts); err != nil {
		t.Fatal(err)
	}

	a := &Application{paths: paths, store: store}
	// Dry-run gate must allow unhydrated Tier-3 backup to reach verifySwapReady.
	need := autoSwapNeed{Family: "gemini", Model: "Gemini 2.5 Pro"}
	if !a.proactiveSwapPossible("active@example.com", "", need, now) {
		t.Fatal("proactiveSwapPossible blocked unhydrated Tier-3 backup under default model_policy=ask")
	}

	verifyCalled := false
	var screen screenTracker
	_, _ = screen.Write([]byte("⬢ idle"))
	bridge := &ptyBridge{screen: &screen, input: newPTYInput(io.Discard)}
	model := &sessionModel{}
	model.set("Gemini 2.5 Pro", "gemini")
	sess := &monitorSession{bridge: bridge, model: model, email: "active@example.com"}

	comp := &proactiveCompactor{
		cfg:                settings.AutoSwap,
		poll:               10 * time.Millisecond,
		checkpointDeadline: time.Second,
		timing:             injectTiming{Idle: 0, Deadline: time.Second, Echo: time.Second, Poll: 5 * time.Millisecond},
		quotaPct:           func(string, string) (float64, bool) { return 10, true },
		contextSize:        func(string) (int, bool) { return 5000, true },
		swapPossible:       func(email string, n autoSwapNeed) bool { return a.proactiveSwapPossible(email, "", n, now) },
		verifySwapReady: func(_ context.Context, email string, n autoSwapNeed) bool {
			verifyCalled = true
			return false // simulate backup verified depleted -> must abort before /compact
		},
		convID:      func(*monitorSession) string { return "conv-1" },
		checkpoints: func(string) ([]transcriptCheckpoint, error) { return nil, nil },
		attempted:   map[string]bool{},
		preemptions: map[string]int{},
	}

	plan, ok := comp.eligibleWithContext(context.Background(), sess)
	if !ok {
		t.Fatal("expected eligibleWithContext to pass so attemptOutcome runs verifySwapReady")
	}
	outcome := comp.attemptOutcome(context.Background(), make(chan struct{}), sess, plan)
	if !verifyCalled || outcome != compactOutcomeSubmitted {
		t.Fatalf("verifyCalled=%v outcome=%v, want true + compactOutcomeSubmitted (without injecting /compact)", verifyCalled, outcome)
	}
}

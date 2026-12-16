package app

import (
	"strings"
	"testing"
	"time"
)

var poolNow = time.Date(2026, 10, 16, 14, 0, 0, 0, time.UTC)

func poolBucket(window string, fraction float64, resetIn time.Duration) map[string]any {
	return map[string]any{"id": window, "name": window, "window": window, "remaining_fraction": fraction, "reset_at": poolNow.Add(resetIn).Format(time.RFC3339)}
}

func poolAccount(groups ...map[string]any) Account {
	list := make([]any, 0, len(groups))
	for _, group := range groups {
		list = append(list, group)
	}
	return Account{"quota_snapshot": map[string]any{"observed_at": poolNow.Format(time.RFC3339), "tier": map[string]any{"id": "t", "name": "T"}, "groups": list}}
}

func poolGroup(id, name string, buckets ...map[string]any) map[string]any {
	list := make([]any, 0, len(buckets))
	for _, bucket := range buckets {
		list = append(list, bucket)
	}
	return map[string]any{"id": id, "name": name, "buckets": list}
}

func TestPoolViewsSplitWeeklyFromFiveHourAndPickTheTighterLimit(t *testing.T) {
	account := poolAccount(poolGroup("gemini", "Gemini models",
		poolBucket("weekly", 0.36, 125*time.Hour), poolBucket("5h", 0.93, 4*time.Hour)))
	pools := poolViews(account, poolNow)
	if len(pools) != 1 {
		t.Fatalf("pools = %#v", pools)
	}
	pool := pools[0]
	if pool.id != "gemini" || pool.label != "Gemini" {
		t.Fatalf("pool identity = %q %q", pool.id, pool.label)
	}
	if !pool.weekly.present || pool.weekly.fraction != 0.36 || !pool.fiveHour.present || pool.fiveHour.fraction != 0.93 {
		t.Fatalf("limits = %#v %#v", pool.weekly, pool.fiveHour)
	}
	if pool.limitingWindow != "weekly" || pool.limiting.fraction != 0.36 {
		t.Fatalf("limiting = %q %v", pool.limitingWindow, pool.limiting.fraction)
	}
	if pool.state != poolPlenty {
		t.Fatalf("state = %v", pool.state)
	}
}

func TestPoolStateUsesTheSameThresholdsAsTheQuotaBars(t *testing.T) {
	cases := []struct {
		fraction float64
		want     poolState
	}{
		{1, poolPlenty}, {0.31, poolPlenty}, {0.30, poolLow}, {0.11, poolLow},
		{0.10, poolNearlyOut}, {0.01, poolNearlyOut}, {0.005, poolNearlyOut},
		{0.0049, poolUsedUp}, {0.0007, poolUsedUp}, {0, poolUsedUp},
	}
	for _, tc := range cases {
		if got := poolStateFor(tc.fraction); got != tc.want {
			t.Fatalf("poolStateFor(%v) = %v, want %v", tc.fraction, got, tc.want)
		}
	}
}

func TestAnEmptyWeeklyLimitPausesTheMissingFiveHourLimitAndSetsBackIn(t *testing.T) {
	account := poolAccount(poolGroup("third_party", "Claude and GPT models", poolBucket("weekly", 0, 22*time.Hour+43*time.Minute)))
	pool := poolViews(account, poolNow)[0]
	if pool.label != "Claude/GPT" {
		t.Fatalf("label = %q", pool.label)
	}
	if pool.state != poolUsedUp || !pool.paused {
		t.Fatalf("state = %v paused = %v", pool.state, pool.paused)
	}
	if pool.backIn != 22*time.Hour+43*time.Minute {
		t.Fatalf("backIn = %v", pool.backIn)
	}
}

func TestAPoolWithQuotaIsNotPausedAndHasNoBackIn(t *testing.T) {
	pool := poolViews(poolAccount(poolGroup("gemini", "Gemini models", poolBucket("5h", 0.6, 90*time.Minute))), poolNow)[0]
	if pool.paused || pool.backIn != 0 {
		t.Fatalf("paused = %v backIn = %v", pool.paused, pool.backIn)
	}
	if pool.limitingWindow != "5h" || pool.weekly.present {
		t.Fatalf("limits = %#v window %q", pool.weekly, pool.limitingWindow)
	}
}

func TestAnEmptyFiveHourLimitReturnsAtItsOwnReset(t *testing.T) {
	account := poolAccount(poolGroup("gemini", "Gemini models", poolBucket("weekly", 0.5, 100*time.Hour), poolBucket("5h", 0, 2*time.Hour)))
	pool := poolViews(account, poolNow)[0]
	if pool.state != poolUsedUp || pool.paused || pool.backIn != 2*time.Hour {
		t.Fatalf("state = %v paused = %v backIn = %v", pool.state, pool.paused, pool.backIn)
	}
}

func TestStaleQuotaIsFlaggedWhenAResetHasPassed(t *testing.T) {
	account := poolAccount(poolGroup("gemini", "Gemini models", poolBucket("weekly", 0.5, -time.Hour)))
	if !poolViews(account, poolNow)[0].stale {
		t.Fatal("expected a stale pool")
	}
	fresh := poolAccount(poolGroup("gemini", "Gemini models", poolBucket("weekly", 0.5, time.Hour)))
	if poolViews(fresh, poolNow)[0].stale {
		t.Fatal("a pool with a future reset is not stale")
	}
}

func TestPoolViewsListGeminiFirstAndSkipEmptyGroups(t *testing.T) {
	account := poolAccount(
		poolGroup("third_party", "Claude and GPT models", poolBucket("weekly", 1, 100*time.Hour)),
		poolGroup("gemini", "Gemini models", poolBucket("weekly", 1, 100*time.Hour)),
		poolGroup("gemini", "Empty"),
	)
	pools := poolViews(account, poolNow)
	if len(pools) != 2 || pools[0].id != "gemini" || pools[1].id != "third_party" {
		t.Fatalf("pools = %#v", pools)
	}
	if got := poolViews(Account{}, poolNow); len(got) != 0 {
		t.Fatalf("an account without a snapshot has pools: %#v", got)
	}
}

func TestAccountStatusWords(t *testing.T) {
	gem := func(fraction float64) poolView {
		return poolView{id: "gemini", label: "Gemini", limiting: poolLimit{present: true, fraction: fraction}, state: poolStateFor(fraction)}
	}
	cg := func(fraction float64) poolView {
		return poolView{id: "third_party", label: "Claude/GPT", limiting: poolLimit{present: true, fraction: fraction}, state: poolStateFor(fraction)}
	}
	cases := []struct {
		name       string
		pools      []poolView
		needsToken bool
		want       tuiAccountStatus
		word       string
	}{
		{"both plenty", []poolView{gem(0.86), cg(1)}, false, statusReady, "READY"},
		{"gemini low is low", []poolView{gem(0.09), cg(0.41)}, false, statusLow, "LOW"},
		{"gemini plenty claude low is low", []poolView{gem(0.9), cg(0.3)}, false, statusLow, "LOW"},
		{"claude used up", []poolView{gem(0.36), cg(0)}, false, statusGeminiOnly, "GEMINI ONLY"},
		{"gemini used up", []poolView{gem(0), cg(0.64)}, false, statusClaudeGPTOnly, "CLAUDE/GPT ONLY"},
		{"both used up", []poolView{gem(0), cg(0)}, false, statusLimited, "LIMITED"},
		{"near-zero 0.07% gemini and empty c/g is limited", []poolView{gem(0.0007), cg(0)}, false, statusLimited, "LIMITED"},
		{"a single claude/gpt pool", []poolView{cg(1)}, false, statusClaudeGPTOnly, "CLAUDE/GPT ONLY"},
		{"a single gemini pool", []poolView{gem(0.73)}, false, statusGeminiOnly, "GEMINI ONLY"},
		{"a single custom non-shared pool", []poolView{{id: "argon", label: "Argon", limiting: poolLimit{present: true, fraction: 1}, state: poolPlenty}}, false, statusReady, "READY"},
		{"a single empty pool", []poolView{cg(0)}, false, statusLimited, "LIMITED"},
		{"no token wins", []poolView{gem(1), cg(1)}, true, statusNoToken, "NO TOKEN"},
		{"no snapshot yet", nil, false, statusPending, "…"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := accountStatusFor(tc.pools, tc.needsToken)
			if got != tc.want || got.String() != tc.word {
				t.Fatalf("status = %v %q, want %v %q", got, got.String(), tc.want, tc.word)
			}
		})
	}
}

func TestAccountBackInIsTheSoonestUsedUpPool(t *testing.T) {
	pools := []poolView{
		{state: poolUsedUp, backIn: 22 * time.Hour},
		{state: poolUsedUp, backIn: 2 * time.Hour},
		{state: poolPlenty},
	}
	if got := accountBackIn(pools); got != 2*time.Hour {
		t.Fatalf("backIn = %v", got)
	}
	if got := accountBackIn([]poolView{{state: poolPlenty}}); got != 0 {
		t.Fatalf("backIn = %v, want 0", got)
	}
}

func TestNearZeroFractionTreatedAsUsedUpAcrossTUIAndCLI(t *testing.T) {
	acc := poolAccount(
		poolGroup("gemini", "Gemini models", poolBucket("weekly", 0.0007, 48*time.Hour)),
		poolGroup("third_party", "Claude and GPT models", poolBucket("weekly", 0.0, 24*time.Hour)),
	)
	pools := poolViews(acc, poolNow)
	if status := accountStatusFor(pools, false); status != statusLimited {
		t.Fatalf("accountStatusFor = %v, want statusLimited for 0.07%% Gemini + 0%% C/G", status)
	}
	if rank := accountReadinessRank(acc, pools); rank != 1 {
		t.Fatalf("accountReadinessRank = %d, want 1 (statusLimited)", rank)
	}
	if wait, matched := quotaWait(acc, poolNow, "gemini"); !matched || wait != 48*time.Hour {
		t.Fatalf("quotaWait(gemini) = (%v, %v), want (48h, true)", wait, matched)
	}
	cli := accountStatus(acc, palette{}, poolNow)
	if !strings.Contains(cli, "Limited") || strings.Contains(cli, "Ready") {
		t.Fatalf("accountStatus = %q, want Limited (not Ready)", cli)
	}
}

func TestEffectivePoolResetStatesPicksTightestBucketAndLiveCooldownZeroesStaleSnapshot(t *testing.T) {
	// 1. Multiple 5h buckets: minimum fraction wins regardless of bucket order.
	for _, order := range []string{"zero-first", "zero-last"} {
		bZero := poolBucket("5h", 0.0, 4*time.Hour+44*time.Minute)
		bHigh := poolBucket("5h", 0.99, 4*time.Hour+43*time.Minute)
		buckets := []map[string]any{poolBucket("weekly", 0.12, 120*time.Hour), bZero, bHigh}
		if order == "zero-last" {
			buckets = []map[string]any{poolBucket("weekly", 0.12, 120*time.Hour), bHigh, bZero}
		}
		acc := poolAccount(poolGroup("gemini", "Gemini models", buckets...))
		pools := poolViews(acc, poolNow)
		if len(pools) != 1 {
			t.Fatalf("%s: pools = %#v", order, pools)
		}
		if pools[0].fiveHour.fraction != 0 || pools[0].limiting.fraction != 0 || pools[0].state != poolUsedUp {
			t.Fatalf("%s: got fiveHour=%v limiting=%v state=%v, want 0/0/poolUsedUp", order, pools[0].fiveHour.fraction, pools[0].limiting.fraction, pools[0].state)
		}
	}

	// 2. Live 429/log cooldown newer than a stale 5h=99% snapshot zeroes effective 5h/limiting
	//    without recursing on isLogLimitSupersededByRawSnapshot.
	staleObs := poolNow.Add(-7 * time.Minute)
	resetAt := poolNow.Add(4*time.Hour + 44*time.Minute)
	acc := Account{
		"email": "tase10@example.invalid",
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(staleObs),
			"tier":        map[string]any{"id": "g1-ultra-tier", "name": "Google AI Ultra"},
			"groups": []any{
				poolGroup("gemini", "Gemini models",
					poolBucket("weekly", 0.12, 120*time.Hour),
					poolBucket("5h", 0.99, 4*time.Hour+43*time.Minute)),
			},
		},
		"quota_limits": map[string]any{
			"log:gemini": map[string]any{
				"model":       "Gemini 4 Neon",
				"family":      "gemini",
				"source":      "log",
				"observed_at": isoTime(poolNow.Add(-1 * time.Minute)),
				"reset_at":    isoTime(resetAt),
			},
		},
	}
	pools := poolViews(acc, poolNow)
	if len(pools) != 1 || pools[0].state != poolUsedUp || pools[0].limiting.fraction != 0 || pools[0].fiveHour.fraction != 0 {
		t.Fatalf("stale 99%% with fresher log cooldown: got %+v, want 0%%/poolUsedUp", pools)
	}
	if pools[0].limitingWindow != "5h" || !pools[0].cooldownActive || pools[0].backIn != 4*time.Hour+44*time.Minute {
		t.Fatalf("unexpected cooldown overlay fields: %+v", pools[0])
	}

	// 3. A newer API snapshot (observed_at AFTER log limit) supersedes the stale log limit cleanly.
	getMap(acc["quota_snapshot"])["observed_at"] = isoTime(poolNow)
	poolsFresh := poolViews(acc, poolNow)
	if len(poolsFresh) != 1 || poolsFresh[0].state == poolUsedUp || poolsFresh[0].fiveHour.fraction != 0.99 {
		t.Fatalf("newer snapshot must supersede older log limit: got %+v", poolsFresh)
	}
}

func TestAvatarUTF8AndAccountStatusEarlierResetWithZeroFirst(t *testing.T) {
	if got := avatar("", "élan@example.com", false); got != "[ÉL]" {
		t.Fatalf("avatar non-ASCII email = %q, want [ÉL]", got)
	}

	// Group 0 has zero reset_at; group 1 has an earlier active reset_at that should be surfaced.
	acc := poolAccount(
		map[string]any{
			"id": "gemini",
			"buckets": []any{
				map[string]any{"id": "weekly", "window": "weekly", "remaining_fraction": 0.0},
			},
		},
		poolGroup("third_party", "Claude and GPT models", poolBucket("5h", 0.0, 2*time.Hour)),
	)
	got := accountStatus(acc, palette{}, poolNow)
	if !strings.Contains(got, "Limited") || !strings.Contains(got, "resets in") {
		t.Fatalf("accountStatus = %q, want Limited with reset duration from group 1", got)
	}
}

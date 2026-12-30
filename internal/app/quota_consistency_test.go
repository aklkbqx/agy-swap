package app

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAccountStatusAndCLIExplainCooldownOver100Pct(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	makeAcc := func(source string, snapAge time.Duration) Account {
		snapObs := now
		limitObs := now.Add(-snapAge)
		return Account{
			"email": "uni@example.invalid",
			"name":  "Uni",
			"quota_snapshot": map[string]any{
				"observed_at": isoTime(snapObs),
				"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "paid": true, "source": "paid", "unified": true, "aicode": true},
				"groups": []any{
					map[string]any{
						"id":   poolGemini,
						"name": "Gemini Models",
						"buckets": []any{
							map[string]any{"id": "gemini-weekly", "name": "Weekly Limit Remaining", "window": "weekly", "remaining_fraction": 1.0, "reset_at": isoTime(now.Add(7 * 24 * time.Hour))},
							map[string]any{"id": "gemini-5h", "name": "Five Hour Limit Remaining", "window": "5h", "remaining_fraction": 1.0, "reset_at": isoTime(now.Add(5 * time.Hour))},
						},
					},
				},
			},
			"quota_limits": map[string]any{
				"gemini": map[string]any{
					"model":       "Gemini",
					"family":      "gemini",
					"source":      source,
					"observed_at": isoTime(limitObs),
					"reset_at":    isoTime(now.Add(2*time.Hour + 14*time.Minute)),
				},
			},
		}
	}

	// 1. Fresh auto_429 over 100% raw Gemini must say Limited with rate-limit cooldown reason,
	// NOT disguise it as "Five Hour Limit Remaining".
	acc429 := makeAcc(cooldown429Source, 0)
	status429 := accountStatus(acc429, palette{}, now)
	if !strings.Contains(status429, "Limited") || !strings.Contains(strings.ToLower(status429), "rate-limit cooldown") {
		t.Fatalf("accountStatus(auto_429 over 100%%) = %q, want Limited with 'rate-limit cooldown'", status429)
	}
	if strings.Contains(status429, "Five Hour Limit Remaining") {
		t.Fatalf("accountStatus spoofed provider window name: %q", status429)
	}

	// 2. Manual cooldown over 100% raw Gemini must report manual cooldown reason.
	accManual := makeAcc("manual", 0)
	statusManual := accountStatus(accManual, palette{}, now)
	if !strings.Contains(statusManual, "Limited") || !strings.Contains(strings.ToLower(statusManual), "manual cooldown") {
		t.Fatalf("accountStatus(manual over 100%%) = %q, want Limited with 'manual cooldown'", statusManual)
	}

	// 3. CLI renderAccountListEntry keeps the raw 100.00% bar AND explains the active cooldown.
	f := newCLIFixture(t)
	var out bytes.Buffer
	f.a.Out = &out
	f.a.renderAccountListEntry(acc429, 1, "uni@example.invalid", "uni@example.invalid", cliArgs{}, now)
	rendered := out.String()
	if !strings.Contains(rendered, "100.00% remaining") {
		t.Fatalf("expected raw 100.00%% bar preserved:\n%s", rendered)
	}
	if !strings.Contains(strings.ToLower(rendered), "cooldown") || !strings.Contains(rendered, "2h 14m") {
		t.Fatalf("expected CLI entry to explain active cooldown with retry wait:\n%s", rendered)
	}

	// 4. Snapshot >=15m newer than auto_429 with raw 20% (<25% supersede threshold):
	// accountStatus must NOT report Ready · 20.00% while accountCooldown blocks the account.
	accLow := makeAcc(cooldown429Source, 20*time.Minute)
	getMap(getSlice(getMap(accLow["quota_snapshot"])["groups"])[0])["buckets"] = []any{
		map[string]any{"id": "gemini-weekly", "name": "Weekly Limit Remaining", "window": "weekly", "remaining_fraction": 0.20, "reset_at": isoTime(now.Add(7 * 24 * time.Hour))},
	}
	statusLow := accountStatus(accLow, palette{}, now)
	if strings.Contains(statusLow, "Ready") {
		t.Fatalf("accountStatus showed Ready while auto_429 cooldown is still active (raw 20%% < 25%%): %q", statusLow)
	}
	if !strings.Contains(strings.ToLower(statusLow), "cooldown") || !strings.Contains(statusLow, "2h 14m") || strings.Contains(statusLow, "7d") {
		t.Fatalf("expected cooldown expiry (2h 14m, not 7d) in status for 20%% + active auto_429: %q", statusLow)
	}
	// TUI accountStatusFor must match CLI/JSON by reporting LIMITED for the same non-fresher cooldown.
	if tuiSt := accountStatusFor(poolViews(accLow, now), false); tuiSt != statusLimited {
		t.Fatalf("TUI accountStatusFor(20%% + active auto_429) = %v, want LIMITED", tuiSt)
	}

	// 5. Shorter fresher auto_429 (2h) must NOT overwrite longer active manual cooldown (10h).
	accMixedCD := makeAcc(cooldown429Source, 0)
	accMixedCD["quota_limits"] = map[string]any{
		"manual_10h": map[string]any{
			"model":       "Gemini",
			"family":      "gemini",
			"source":      "manual",
			"observed_at": isoTime(now.Add(-5 * time.Minute)),
			"reset_at":    isoTime(now.Add(10 * time.Hour)),
		},
		"auto_2h": map[string]any{
			"model":       "Gemini",
			"family":      "gemini",
			"source":      cooldown429Source,
			"observed_at": isoTime(now),
			"reset_at":    isoTime(now.Add(2 * time.Hour)),
		},
	}
	states := effectivePoolResetStates(accMixedCD, now)
	if len(states) != 1 || states[0].CooldownReason != "manual" || !states[0].CooldownUntil.Equal(now.Add(10*time.Hour)) {
		t.Fatalf("shorter fresher cooldown clobbered longer manual cooldown: %+v", states)
	}

	// 6. accountStatus ranks exhausted pools by effReset (max(resetAt, cooldownUntil)),
	// so pool A (raw 0% in 30m + 5h manual cooldown) loses to pool B (raw 0% in 2h).
	accTwoPools := Account{
		"email": "two@example.invalid",
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(now),
			"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "paid": true, "source": "paid"},
			"groups": []any{
				map[string]any{
					"id": poolGemini, "name": "Gemini",
					"buckets": []any{map[string]any{"id": "gemini-5h", "name": "5-Hour", "window": "5h", "remaining_fraction": 0.0, "reset_at": isoTime(now.Add(30 * time.Minute))}},
				},
				map[string]any{
					"id": poolThirdParty, "name": "Claude/GPT",
					"buckets": []any{map[string]any{"id": "3p-5h", "name": "5-Hour", "window": "5h", "remaining_fraction": 0.0, "reset_at": isoTime(now.Add(2 * time.Hour))}},
				},
			},
		},
		"quota_limits": map[string]any{
			"gem_manual": map[string]any{
				"model": "Gemini", "family": "gemini", "source": "manual",
				"observed_at": isoTime(now), "reset_at": isoTime(now.Add(5 * time.Hour)),
			},
		},
	}
	statusTwo := accountStatus(accTwoPools, palette{}, now)
	if !strings.Contains(statusTwo, "2h") || strings.Contains(statusTwo, "5h") {
		t.Fatalf("accountStatus picked pool by raw resetAt instead of effReset: %q", statusTwo)
	}
}

func TestCoreJSONUsablePctZeroWhenAllPoolsInCooldownAndListForceMatchesCmdList(t *testing.T) {
	now := time.Now().UTC()
	a, out, errOut := newTestCoreJSONApp(t)
	acc := Account{
		"email": "cool@example.invalid",
		"name":  "Cool",
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(now),
			"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "paid": true, "source": "paid", "unified": true, "aicode": true},
			"groups": []any{
				map[string]any{
					"id":   poolGemini,
					"name": "Gemini Models",
					"buckets": []any{
						map[string]any{"id": "gemini-weekly", "name": "Weekly", "window": "weekly", "remaining_fraction": 1.0, "reset_at": isoTime(now.Add(7 * 24 * time.Hour))},
					},
				},
			},
		},
		"quota_limits": map[string]any{
			"gemini": map[string]any{
				"model":       "Gemini",
				"family":      "gemini",
				"source":      cooldown429Source,
				"observed_at": isoTime(now),
				"reset_at":    isoTime(now.Add(3 * time.Hour)),
			},
		},
	}
	item := a.buildCoreAccountJSON(acc, 1, "cool@example.invalid", "", "", now)
	if item.UsableRemainingPct == nil || *item.UsableRemainingPct != 0 {
		t.Fatalf("usable_remaining_pct when all shared pools in cooldown = %v, want 0 (raw=%v)", item.UsableRemainingPct, item.RemainingPct)
	}
	if len(item.Pools) != 1 || item.Pools[0]["cooldown_active"] != true || item.Pools[0]["cooldown_reason"] != cooldown429Source {
		t.Fatalf("expected cooldown provenance on JSON pool entry, got %#v", item.Pools)
	}

	// list --force --json (without --refresh) must match cmdList and NOT hit loadCodeAssist.
	var loadCalls atomic.Int32
	srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "loadCodeAssist") {
			loadCalls.Add(1)
		}
		w.WriteHeader(http.StatusInternalServerError)
	})
	home, server := setupFakeLocalHub(t, srv)
	_ = home
	a.http.cloudAPI = server.URL + "/v1internal:"
	accs, err := a.store.Load(true)
	if err != nil {
		t.Fatal(err)
	}
	// Make alpha's snapshot older than quotaCache so an accidental Refresh(false) would hit HTTP.
	alpha := accs.ByEmail["alpha@example.test"]
	getMap(alpha["quota_snapshot"])["observed_at"] = isoTime(now.Add(-2 * time.Hour))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := a.Run(context.Background(), []string{"list", "--force", "--json"}); code != 0 {
		t.Fatalf("list --force --json failed: %d err=%s", code, errOut.String())
	}
	if loadCalls.Load() != 0 {
		t.Fatalf("list --force --json triggered %d quota refresh calls without --refresh", loadCalls.Load())
	}
}

func TestReconcileSnapshotLogLimitsWithManualCooldownAndExplicitClock(t *testing.T) {
	now := time.Date(2026, 12, 29, 5, 0, 0, 0, time.UTC)
	acc := Account{
		"email": "mix@example.invalid",
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(now.Add(-2 * time.Minute)),
			"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "paid": true, "source": "paid"},
			"groups": []any{
				map[string]any{
					"id":   poolGemini,
					"name": "Gemini Models",
					"buckets": []any{
						map[string]any{"id": "gemini-weekly", "name": "Weekly", "window": "weekly", "remaining_fraction": 1.0, "reset_at": isoTime(now.Add(7 * 24 * time.Hour))},
					},
				},
			},
		},
		"quota_limits": map[string]any{
			"old_log": map[string]any{
				"model":       "Gemini",
				"family":      "gemini",
				"source":      "log",
				"observed_at": isoTime(now.Add(-10 * time.Minute)),
				"reset_at":    isoTime(now.Add(2 * time.Hour)),
			},
			"manual_lock": map[string]any{
				"model":       "Gemini",
				"family":      "gemini",
				"source":      "manual",
				"observed_at": isoTime(now.Add(-1 * time.Minute)),
				"reset_at":    isoTime(now.Add(1 * time.Hour)),
			},
		},
	}
	if !reconcileSnapshotLogLimitsAt(acc, now) {
		t.Fatal("expected stale log limit to be superseded even while manual cooldown is active")
	}
	limits := getMap(acc["quota_limits"])
	if _, stillLog := limits["old_log"]; stillLog {
		t.Fatalf("old_log should have been removed: %#v", limits)
	}
	if _, hasManual := limits["manual_lock"]; !hasManual {
		t.Fatalf("manual_lock must be preserved: %#v", limits)
	}
}

func TestLocalHubIncompleteSnapshotDoesNotShadowAICode(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		authResp string
		sumResp  string
	}{
		{
			name:     "unknown hub tier",
			authResp: `{"email":"uni@example.invalid"}`,
			sumResp:  `{"groups":[{"buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":1.0,"resetTime":"2030-01-01T00:00:00Z"}]}]}`,
		},
		{
			name:     "flat unwindowed summary",
			authResp: `{"email":"uni@example.invalid","paidTier":{"id":"g1-pro-tier","name":"Google AI Pro"}}`,
			sumResp:  `{"groups":[{"displayName":"All","buckets":[{"bucketId":"gemini-4-carbon-medium","displayName":"Gemini","remainingFraction":1.0}]}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, _ := setupFakeLocalHub(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/exa.language_server_pb.LanguageServerService/GetAuthStatus":
					fmt.Fprint(w, tc.authResp)
				case "/exa.language_server_pb.LanguageServerService/RetrieveUserQuotaSummary":
					fmt.Fprint(w, tc.sumResp)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			})

			a, _, _ := newPhaseTestApp(t)
			accs := NewAccounts()
			accs.Set("uni@example.invalid", Account{
				"email": "uni@example.invalid",
				"quota_snapshot": map[string]any{
					"observed_at": isoTime(now),
					"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "paid": true, "source": "paid", "unified": true, "aicode": true},
					"groups": []any{
						map[string]any{
							"id":   poolGemini,
							"name": "Gemini Models",
							"buckets": []any{
								map[string]any{"id": "gemini-5h", "name": "5-Hour", "window": "5h", "remaining_fraction": 0.09, "reset_at": isoTime(now.Add(2 * time.Hour))},
							},
						},
					},
				},
			})
			if err := a.store.Save(accs); err != nil {
				t.Fatal(err)
			}

			poller := newProactiveQuotaPoller(home, 60*time.Second, fetchLocalHubQuota, a.storedFamilyRemainingPct)
			poller.now = func() time.Time { return now }
			poller.storeAccount = func(email string) (Account, bool) {
				loaded, err := a.store.Load(false)
				if err != nil || loaded == nil {
					return nil, false
				}
				return loaded.Get(email)
			}
			pct, ok := poller.remainingPct(context.Background(), "uni@example.invalid", "gemini")
			if !ok || pct != 9 {
				t.Fatalf("incomplete hub snapshot shadowed AICode 9%% reading: got (%.2f, %v)", pct, ok)
			}

			// Also verify mergeQuotaSnapshot keeps verified aicode=true snapshot over newer unknown-tier hub snapshot.
			aicodeSnap := getMap(accs.ByEmail["uni@example.invalid"]["quota_snapshot"])
			hubSnap := map[string]any{
				"observed_at": isoTime(now.Add(time.Minute)),
				"tier":        map[string]any{"id": "unknown", "name": "Antigravity", "source": "hub"},
				"groups": []any{
					map[string]any{
						"id":   poolGemini,
						"name": "Gemini Models",
						"buckets": []any{
							map[string]any{"id": "gemini-weekly", "name": "Weekly", "window": "weekly", "remaining_fraction": 1.0, "reset_at": isoTime(now.Add(7 * 24 * time.Hour))},
						},
					},
				},
			}
			merged := mergeQuotaSnapshot(aicodeSnap, hubSnap, "uni@example.invalid")
			if getMap(merged["tier"])["aicode"] != true {
				t.Fatalf("unknown-tier hub snapshot overwrote verified AICode snapshot: %#v", merged)
			}
			// Cloud downgrade (non-hub fallback) MUST be allowed to replace stale aicode=true.
			cloudFallback := map[string]any{
				"observed_at": isoTime(now.Add(2 * time.Minute)),
				"tier":        map[string]any{"id": "standard-tier", "name": "Antigravity", "paid": false, "source": "fallback", "unified": true},
				"groups": []any{
					map[string]any{
						"id":   poolGemini,
						"name": "Gemini models",
						"buckets": []any{
							map[string]any{"id": "gemini_plan", "name": "Gemini", "window": "plan", "remaining_fraction": 1.0, "reset_at": ""},
						},
					},
				},
			}
			downgraded := mergeQuotaSnapshot(aicodeSnap, cloudFallback, "uni@example.invalid")
			if getMap(downgraded["tier"])["aicode"] == true {
				t.Fatalf("cloud fallback downgrade was blocked by hub guard: %#v", downgraded)
			}
		})
	}
}

func TestUnifiedAICodeProactiveSwitchOutThresholdMatrix(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	buildSnap := func(geminiWeekly, gemini5h, tpWeekly, tp5h float64, includeGemini, includeArgon bool, argonWeekly float64) map[string]any {
		groups := []any{}
		modelBuckets := []any{
			map[string]any{"model": map[string]any{"modelId": "claude-opus-5-5"}},
		}
		if includeGemini {
			modelBuckets = append(modelBuckets, map[string]any{"model": map[string]any{"modelId": "gemini-3.8-flash"}})
			groups = append(groups, map[string]any{
				"displayName": "Gemini Models",
				"buckets": []any{
					map[string]any{"bucketId": "gemini-weekly", "displayName": "Weekly", "refreshWindowLabel": "Weekly", "remainingFraction": geminiWeekly, "resetTime": isoTime(now.Add(6 * 24 * time.Hour))},
					map[string]any{"bucketId": "gemini-5h", "displayName": "5-Hour", "refreshWindowLabel": "5-hour", "remainingFraction": gemini5h, "resetTime": isoTime(now.Add(3 * time.Hour))},
				},
			})
		}
		groups = append(groups, map[string]any{
			"displayName": "Claude and GPT models",
			"buckets": []any{
				map[string]any{"bucketId": "3p-weekly", "displayName": "Weekly", "refreshWindowLabel": "Weekly", "remainingFraction": tpWeekly, "resetTime": isoTime(now.Add(6 * 24 * time.Hour))},
				map[string]any{"bucketId": "3p-5h", "displayName": "5-Hour", "refreshWindowLabel": "5-hour", "remainingFraction": tp5h, "resetTime": isoTime(now.Add(3 * time.Hour))},
			},
		})
		if includeArgon {
			modelBuckets = append(modelBuckets, map[string]any{"model": map[string]any{"modelId": "gemini-4-argon"}})
			groups = append(groups, map[string]any{
				"displayName": "Gemini 4 Argon",
				"buckets": []any{
					map[string]any{"bucketId": "gemini-argon-weekly", "displayName": "Weekly", "refreshWindowLabel": "Weekly", "remainingFraction": argonWeekly, "resetTime": isoTime(now.Add(6 * 24 * time.Hour))},
				},
			})
		}
		summary := aicodeQuotaSummary(map[string]any{"buckets": modelBuckets, "quotaSummary": map[string]any{"groups": groups}})
		parsedGroups, _ := quotaGroupsFromSummaryAt(summary, now)
		snap, err := normalizeQuotaSnapshot(map[string]any{
			"observed_at": isoTime(now),
			"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "paid": true, "source": "paid", "unified": true, "aicode": true},
			"groups":      parsedGroups,
		}, compactTestEmail)
		if err != nil {
			t.Fatalf("normalizeQuotaSnapshot: %v", err)
		}
		return snap
	}

	home := t.TempDir()
	writeTranscriptFixture(t, home, "conv-m", "transcript_full.jsonl", []string{bigContextTurn})
	cases := []struct {
		name     string
		snap     map[string]any
		family   string
		wantTrig bool
	}{
		{"gemini 11pct does not trigger", buildSnap(1.0, 0.11, 1.0, 1.0, true, false, 1.0), "gemini", false},
		{"gemini 10pct triggers", buildSnap(1.0, 0.10, 1.0, 1.0, true, false, 1.0), "gemini", true},
		{"gemini 9pct 5h triggers", buildSnap(1.0, 0.09, 1.0, 1.0, true, false, 1.0), "gemini", true},
		{"gemini 11pct weekly does not trigger", buildSnap(0.11, 0.80, 1.0, 1.0, true, false, 1.0), "gemini", false},
		{"gemini 10pct weekly triggers", buildSnap(0.10, 0.80, 1.0, 1.0, true, false, 1.0), "gemini", true},
		{"gemini 9pct weekly triggers", buildSnap(0.09, 0.80, 1.0, 1.0, true, false, 1.0), "gemini", true},
		{"3p 9pct triggers claude", buildSnap(1.0, 1.0, 1.0, 0.09, true, false, 1.0), "claude", true},
		{"3p 9pct does not trigger gemini", buildSnap(1.0, 1.0, 1.0, 0.09, true, false, 1.0), "gemini", false},
		{"unknown gemini does not assume 100 or trigger", buildSnap(1.0, 1.0, 1.0, 1.0, false, false, 1.0), "gemini", false},
		{"argon 9pct triggers argon only", buildSnap(1.0, 1.0, 1.0, 1.0, true, true, 0.09), "argon", true},
		{"argon 9pct does not trigger gemini", buildSnap(1.0, 1.0, 1.0, 1.0, true, true, 0.09), "gemini", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			acc := Account{"email": compactTestEmail, "quota_snapshot": tc.snap}
			poller := newProactiveQuotaPoller(home, 60*time.Second, nil, func(email, family string) (float64, bool) {
				return snapshotFamilyRemainingPctAt(acc, family, now)
			})
			poller.now = func() time.Time { return now }
			p := newTestCompactor(home, "conv-m", 0, true)
			p.cfg = AutoSwapConfig{Mode: "turn-boundary", SwitchOutPct: 10, PreCompactPct: 0, PreCompactMinContextTokens: 50000}
			p.timing.Idle = 0
			p.now = func() time.Time { return now }
			p.quotaPct = nil
			p.quotaPoller = poller
			b, _ := newTestBridge(false)
			p.setScreen(b.screen)
			model := &sessionModel{}
			model.set("Test Model", tc.family)
			sess := &monitorSession{bridge: b, model: model, email: compactTestEmail}
			_, got := p.eligibleWithContext(context.Background(), sess)
			if got != tc.wantTrig {
				t.Fatalf("eligibleWithContext(%s) = %v, want %v", tc.name, got, tc.wantTrig)
			}
		})
	}
}

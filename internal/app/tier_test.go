package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func tierSnapshotAccount(email, name, tierID, tierName, source string, paid, includePaidFlag bool, groups ...map[string]any) Account {
	tier := map[string]any{"id": tierID, "name": tierName}
	if source != "" {
		tier["source"] = source
	}
	if includePaidFlag {
		tier["paid"] = paid
	}
	rawGroups := make([]any, 0, len(groups))
	for _, g := range groups {
		rawGroups = append(rawGroups, g)
	}
	return Account{
		"email":      email,
		"name":       name,
		"token_data": sampleTokenWithRefresh("tok-"+email, "rt-"+email, time.Now().Add(time.Hour)),
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(time.Now().UTC()),
			"tier":        tier,
			"groups":      rawGroups,
		},
	}
}

func TestTierSortingAndPaidClassificationOrder(t *testing.T) {
	accounts := NewAccounts()
	// Insert in deliberately scrambled reverse/mixed order to test stable rank sort.
	accounts.Set("unknown@example.invalid", Account{"email": "unknown@example.invalid", "name": "Unknown Tier"})
	accounts.Set("free@example.invalid", tierSnapshotAccount("free@example.invalid", "Free Tier", "free-tier", "Free", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 1.0, 24*time.Hour))))
	accounts.Set("other-unpaid@example.invalid", tierSnapshotAccount("other-unpaid@example.invalid", "Standard", "standard-tier", "Standard", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 1.0, 24*time.Hour))))
	accounts.Set("pro-unpaid-weekly@example.invalid", tierSnapshotAccount("pro-unpaid-weekly@example.invalid", "Weekly Pro", "g1-pro-tier", "Google AI Pro", "", false, false,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.9, 24*time.Hour))))
	accounts.Set("pro-unpaid-manual@example.invalid", Account{
		"email": "pro-unpaid-manual@example.invalid", "name": "Manual Pro",
		"plan": "Pro", "tier": "Pro", "tier_source": "manual",
	})
	accounts.Set("pro-unpaid-current@example.invalid", tierSnapshotAccount("pro-unpaid-current@example.invalid", "CurrentTier Pro", "g1-pro-tier", "Google AI Pro", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.9, 3*time.Hour), poolBucket("weekly", 0.9, 24*time.Hour))))
	accounts.Set("pro-unpaid-override@example.invalid", func() Account {
		acc := tierSnapshotAccount("pro-unpaid-override@example.invalid", "Overridden Pro", "g1-pro-tier", "Google AI Pro", "paid", true, true,
			poolGroup("gemini", "Gemini", poolBucket("5h", 0.9, 3*time.Hour)))
		acc["paid_override"] = "unpaid"
		return acc
	}())
	accounts.Set("ultralite-unpaid@example.invalid", tierSnapshotAccount("ultralite-unpaid@example.invalid", "Unpaid UltraLite", "g1-ultra-lite-tier", "Google AI Ultra Lite", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.9, 24*time.Hour))))
	accounts.Set("ultra-unpaid@example.invalid", tierSnapshotAccount("ultra-unpaid@example.invalid", "Unpaid Ultra", "g1-ultra-tier", "Google AI Ultra", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.9, 24*time.Hour))))
	accounts.Set("other-paid@example.invalid", tierSnapshotAccount("other-paid@example.invalid", "Paid Standard", "standard-tier", "Standard", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.9, 24*time.Hour))))
	accounts.Set("pro-paid-5h@example.invalid", tierSnapshotAccount("pro-paid-5h@example.invalid", "Paid Pro 5h", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.8, 3*time.Hour), poolBucket("weekly", 0.9, 24*time.Hour))))
	accounts.Set("pro-paid-argon@example.invalid", tierSnapshotAccount("pro-paid-argon@example.invalid", "Paid Pro Argon", "g1-pro-tier", "Google AI Pro", "", false, false,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.8, 24*time.Hour)),
		poolGroup("argon", "Gemini 4 Argon", poolBucket("weekly", 0.7, 24*time.Hour))))
	accounts.Set("ultralite-paid@example.invalid", tierSnapshotAccount("ultralite-paid@example.invalid", "Paid UltraLite", "g1-ultra-lite-tier", "Google AI Ultra Lite", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.8, 3*time.Hour))))
	accounts.Set("ultra-paid@example.invalid", tierSnapshotAccount("ultra-paid@example.invalid", "Paid Ultra", "g1-ultra-tier", "Google AI Ultra", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.8, 3*time.Hour))))

	got := orderedAccountEmails(accounts)
	want := []string{
		"ultra-paid@example.invalid",
		"ultralite-paid@example.invalid",
		"pro-paid-5h@example.invalid",
		"pro-paid-argon@example.invalid",
		"other-paid@example.invalid",
		"ultra-unpaid@example.invalid",
		"ultralite-unpaid@example.invalid",
		"pro-unpaid-weekly@example.invalid",
		"pro-unpaid-current@example.invalid",
		"pro-unpaid-override@example.invalid",
		"pro-unpaid-manual@example.invalid",
		"other-unpaid@example.invalid",
		"free@example.invalid",
		"unknown@example.invalid",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("orderedAccountEmails mismatch:\n got: %v\nwant: %v", got, want)
	}
}

func TestTierPaidDetectionEdgeCasesAndOverride(t *testing.T) {
	// 1. Even if Google sends g1-pro-tier in paidTier, a Pro account returning ONLY
	// non-zero weekly quota (no Argon, no 5h) must classify as non-paid Pro.
	proG1WeeklyOnly := tierSnapshotAccount("weekly@example.invalid", "Weekly", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.95, 48*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("weekly", 1.0, 48*time.Hour)))
	if info := resolveAccountTier(proG1WeeklyOnly); info.Class != tierClassPro || info.Paid {
		t.Fatalf("weekly-only g1-pro-tier = %+v, want Pro + non-paid", info)
	}

	// 2. Exhausted 0% weekly Paid Pro where Google hides disabled 5h bucket stays Paid.
	exhaustedPaidPro := tierSnapshotAccount("exhausted@example.invalid", "Exhausted", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.0, 48*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("weekly", 0.0, 48*time.Hour)))
	if info := resolveAccountTier(exhaustedPaidPro); info.Class != tierClassPro || !info.Paid {
		t.Fatalf("exhausted paid Pro = %+v, want Pro + paid", info)
	}

	// 3. Free account NEVER becomes paid even if paid_override="paid".
	freeOverride := tierSnapshotAccount("free@example.invalid", "Free", "free-tier", "Free", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 1.0, 24*time.Hour)))
	freeOverride["paid_override"] = "paid"
	if info := resolveAccountTier(freeOverride); info.Class != tierClassFree || info.Paid {
		t.Fatalf("free with paid_override = %+v, want Free + non-paid", info)
	}

	// 4. paid_override="paid" promotes non-paid Pro to Paid Pro.
	proG1WeeklyOnly["paid_override"] = "paid"
	if info := resolveAccountTier(proG1WeeklyOnly); !info.Paid || info.Override != "paid" {
		t.Fatalf("promoted weekly-only Pro = %+v, want Paid", info)
	}
}

func TestQuotaFetchPersistsPaidTierSourceAndInvalidatesLegacyCache(t *testing.T) {
	var loads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			loads.Add(1)
			auth := r.Header.Get("Authorization")
			if strings.Contains(auth, "paid-acc") {
				fmt.Fprint(w, `{"cloudaicompanionProject":"proj-p","paidTier":{"id":"g1-pro-tier"}}`)
				return
			}
			fmt.Fprint(w, `{"cloudaicompanionProject":"proj-c","currentTier":{"id":"g1-pro-tier"}}`)
		case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
			fmt.Fprint(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.8,"resetTime":"2030-01-01T00:00:00Z"},{"bucketId":"gemini-5h","window":"5h","remainingFraction":0.9,"resetTime":"2030-01-01T01:00:00Z"}]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	httpSvc := NewHTTPService(nil)
	httpSvc.cloudAPI = server.URL + "/v1internal:"
	qs := NewQuotaService(httpSvc, nil)

	// Legacy cloud_project_cache without tier_source must refresh loadCodeAssist once.
	paidAcc := Account{
		"email":      "paid@example.invalid",
		"token_data": sampleTokenWithRefresh("paid-acc", "rt-paid", time.Now().Add(time.Hour)),
		"cloud_project_cache": map[string]any{
			"project_id": "proj-legacy",
			"tier":       map[string]any{"id": "g1-pro-tier"},
			"cached_at":  isoTime(time.Now().UTC()),
		},
	}
	snapPaid, err := qs.Fetch(context.Background(), paidAcc)
	if err != nil {
		t.Fatal(err)
	}
	if loads.Load() != 1 {
		t.Fatalf("expected legacy cache without tier_source to trigger loadCodeAssist once, got %d", loads.Load())
	}
	paidAcc["quota_snapshot"] = snapPaid
	if info := resolveAccountTier(paidAcc); !info.Paid || info.Source != "paid" {
		t.Fatalf("paid@ resolveAccountTier = %+v, want Paid + source=paid", info)
	}
	// Second fetch reuses updated cache with tier_source populated.
	if _, err = qs.Fetch(context.Background(), paidAcc); err != nil {
		t.Fatal(err)
	}
	if loads.Load() != 1 {
		t.Fatalf("expected second Fetch to reuse cache with tier_source, got %d load calls", loads.Load())
	}

	// Account returning currentTier g1-pro-tier (no paidTier) must classify as non-paid Pro.
	currAcc := Account{
		"email":      "curr@example.invalid",
		"token_data": sampleTokenWithRefresh("curr-acc", "rt-curr", time.Now().Add(time.Hour)),
	}
	snapCurr, err := qs.Fetch(context.Background(), currAcc)
	if err != nil {
		t.Fatal(err)
	}
	currAcc["quota_snapshot"] = snapCurr
	if info := resolveAccountTier(currAcc); info.Class != tierClassPro || info.Paid || info.Source != "current" {
		t.Fatalf("curr@ resolveAccountTier = %+v, want Pro + non-paid + source=current", info)
	}
}

func TestTUIAndCLITierSortingBadgesWidthsAndToggleOverride(t *testing.T) {
	f := newCLIFixture(t)
	accounts, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	freeAcc := tierSnapshotAccount("free@example.com", "Free User", "free-tier", "Free", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.9, 24*time.Hour)))
	nonPaidPro := tierSnapshotAccount("nonpaid@example.com", "Student Pro", "g1-pro-tier", "Google AI Pro", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.8, 24*time.Hour)))
	paidPro := tierSnapshotAccount("paidpro@example.com", "Paid Pro", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.7, 3*time.Hour), poolBucket("weekly", 0.8, 24*time.Hour)))
	ultraAcc := tierSnapshotAccount("ultra@example.com", "Ultra User", "g1-ultra-tier", "Google AI Ultra", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.6, 3*time.Hour), poolBucket("weekly", 0.9, 24*time.Hour)))
	brokenUltra := tierSnapshotAccount("broken@example.com", "Broken Ultra", "g1-ultra-tier", "Google AI Ultra", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.5, 3*time.Hour)))
	brokenUltra["eligibility"] = (&eligibilityError{Reason: "VALIDATION_REQUIRED", Message: "Verify"}).record(time.Now().UTC())

	accounts.Set("free@example.com", freeAcc)
	accounts.Set("nonpaid@example.com", nonPaidPro)
	accounts.Set("paidpro@example.com", paidPro)
	accounts.Set("ultra@example.com", ultraAcc)
	accounts.Set("broken@example.com", brokenUltra)
	if err = f.a.store.Save(accounts); err != nil {
		t.Fatal(err)
	}

	// CLI list puts [1] Ultra, [2] Broken Ultra, [3] Paid Pro, [4] Non-paid Pro, [5] Free.
	if code := f.run("", "list"); code != 0 {
		t.Fatalf("list failed: %s", f.errOut)
	}
	listOut := f.out.String()
	idx := func(s string) int { return strings.Index(listOut, s) }
	if !appearInOrder(idx, "ultra@example.com", "broken@example.com", "paidpro@example.com", "nonpaid@example.com", "free@example.com") {
		t.Fatalf("cli list order unexpected:\n%s", listOut)
	}
	if !strings.Contains(listOut, "Google AI Pro · non-paid") {
		t.Fatalf("cli list missing non-paid indicator:\n%s", listOut)
	}

	// Numeric switch resolves against the tier-sorted index [4] -> nonpaid@example.com.
	if code := f.run("", "switch", "4"); code != 0 {
		t.Fatalf("switch 4 failed: %s", f.errOut)
	}
	if !strings.Contains(f.out.String(), "nonpaid@example.com") {
		t.Fatalf("switch 4 picked wrong account: %s", f.out.String())
	}

	// CLI account paid / unpaid / auto-paid commands + account list --json order & fields.
	if code := f.run("", "account", "paid", "nonpaid@example.com", "--json"); code != 0 {
		t.Fatalf("account paid failed: %s", f.errOut)
	}
	var res map[string]any
	if err = json.Unmarshal(f.out.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if data := getMap(res["data"]); data["paid"] != true || getString(data, "paid_override") != "paid" {
		t.Fatalf("unexpected account paid JSON: %#v", res)
	}
	if code := f.run("", "account", "paid", "free@example.com", "--json"); code == 0 {
		t.Fatalf("expected account paid on Free tier to fail, got out=%s", f.out.String())
	}
	if code := f.run("", "account", "auto-paid", "nonpaid@example.com", "--json"); code != 0 {
		t.Fatalf("account auto-paid failed: %s", f.errOut)
	}
	if code := f.run("", "account", "list", "--json"); code != 0 {
		t.Fatalf("account list failed: %s", f.errOut)
	}
	var listRes struct {
		Data []map[string]any `json:"data"`
	}
	if err = json.Unmarshal(f.out.Bytes(), &listRes); err != nil {
		t.Fatal(err)
	}
	if len(listRes.Data) < 5 || getString(listRes.Data[0], "email") != "ultra@example.com" || getString(listRes.Data[2], "email") != "paidpro@example.com" || getString(listRes.Data[3], "email") != "nonpaid@example.com" {
		t.Fatalf("account list JSON order/fields unexpected: %#v", listRes.Data)
	}
	if listRes.Data[3]["paid"] != false || getString(listRes.Data[3], "tier_source") != "current" {
		t.Fatalf("expected nonpaid@ paid=false & tier_source=current, got %#v", listRes.Data[3])
	}

	accounts, err = f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}

	// TUI partitionedEmails keeps ready sorted by tier+paid, attention in bottom section, search works.
	f.a.p = makePalette(true)
	f.a.color = true
	state := newTUIState(accounts, "")
	ready, attention := state.partitionedEmails()
	wantReady := "ultra@example.com,paidpro@example.com,nonpaid@example.com,free@example.com"
	if strings.Join(ready, ",") != wantReady {
		t.Fatalf("TUI ready order = %v, want %s", ready, wantReady)
	}
	if len(attention) != 1 || attention[0] != "broken@example.com" {
		t.Fatalf("TUI attention = %v, want broken@example.com", attention)
	}
	state.search = "pro"
	filtered := state.visibleEmails()
	if strings.Join(filtered, ",") != "paidpro@example.com,nonpaid@example.com" {
		t.Fatalf("filtered search order = %v, want paidpro then nonpaid", filtered)
	}
	state.search = ""
	state.selectedEmail = "nonpaid@example.com"
	for _, sz := range [][2]int{{110, 34}, {78, 34}, {48, 24}} {
		lines := f.a.tuiLines(state, sz[0], sz[1])
		for rowIdx, row := range lines {
			if w := visibleWidth(row); w != sz[0]+2 {
				t.Fatalf("width mismatch %dx%d row %d: got %d, want %d", sz[0]+2, sz[1], rowIdx, w, sz[0]+2)
			}
		}
		if sz[0] >= 72 {
			plain := stripEscapes(strings.Join(lines, "\n"))
			if !strings.Contains(plain, "Google AI Pro (non-paid)") {
				t.Fatalf("desktop relay strip missing non-paid label at width %d:\n%s", sz[0]+2, plain)
			}
			expectedBadge := "Pro·f"
			if sz[0] >= 84 {
				expectedBadge = "Pro·free"
			}
			if !strings.Contains(plain, expectedBadge) {
				t.Fatalf("ledger missing %q at width %d:\n%s", expectedBadge, sz[0]+2, plain)
			}
		}
	}

	// TUI `t` toggles paid override on synced Pro accounts cleanly and resets on second press.
	ctrl := &tuiController{app: f.a, state: state, invalidateRefresh: func() {}}
	ctrl.toggleTier()
	if info := resolveAccountTier(ctrl.state.accounts.ByEmail["nonpaid@example.com"]); !info.Paid || info.Override != "paid" {
		t.Fatalf("first t toggle on non-paid Pro = %+v, want paid override", info)
	}
	ctrl.toggleTier()
	if info := resolveAccountTier(ctrl.state.accounts.ByEmail["nonpaid@example.com"]); info.Paid || info.Override != "" {
		t.Fatalf("second t toggle reset = %+v, want auto non-paid", info)
	}
}

func TestAutoSwapPrefersPaidProOverUnpaidPro(t *testing.T) {
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	defer func() { autoSwapPaceSleep = origSleep }()

	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	accounts := NewAccounts()
	active := tierSnapshotAccount("active@example.invalid", "Active", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.02, 2*time.Hour)))
	unpaidProHigh := tierSnapshotAccount("unpaid-pro@example.invalid", "Unpaid Pro", "g1-pro-tier", "Google AI Pro", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.99, 24*time.Hour)))
	paidProMid := tierSnapshotAccount("paid-pro@example.invalid", "Paid Pro", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.60, 3*time.Hour)))

	accounts.Set("active@example.invalid", active)
	accounts.Set("unpaid-pro@example.invalid", unpaidProHigh)
	accounts.Set("paid-pro@example.invalid", paidProMid)
	if err := a.store.Save(accounts); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.Quota.CandidateStaleSeconds = 3600
	settings.AutoSwap.TierPolicy = "highest-paid"
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	outcome := a.attemptGuardrailedAutoSwap(context.Background(), "active@example.invalid", "", "gemini", now)
	if !outcome.Swapped || outcome.TargetEmail != "paid-pro@example.invalid" {
		t.Fatalf("expected auto-swap to pick paid-pro@ over unpaid-pro@ (99%%), got %+v", outcome)
	}
}

func TestTierReadinessOrderingWithinSameTier(t *testing.T) {
	// 1. Within Paid Ultra: ready > low > gem only > c/g only > pending > limited > ineligible verify.
	ultraAccounts := NewAccounts()
	verifyUltra := tierSnapshotAccount("u-verify@example.invalid", "Verify Ultra", "g1-ultra-tier", "Google AI Ultra", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 1.0, 24*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("weekly", 1.0, 24*time.Hour)))
	verifyUltra["eligibility"] = (&eligibilityError{Reason: "VALIDATION_REQUIRED", Message: "Verify"}).record(time.Now().UTC())
	ultraAccounts.Set("u-verify@example.invalid", verifyUltra)
	ultraAccounts.Set("u-limited@example.invalid", tierSnapshotAccount("u-limited@example.invalid", "Limited Ultra", "g1-ultra-tier", "Google AI Ultra", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.0, 24*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("weekly", 0.0, 24*time.Hour))))
	ultraAccounts.Set("u-pending@example.invalid", Account{
		"email": "u-pending@example.invalid", "name": "Pending Ultra",
		"cloud_project_cache": map[string]any{
			"project_id":  "proj-pending",
			"tier":        map[string]any{"id": "g1-ultra-tier", "name": "Google AI Ultra"},
			"tier_source": "paid",
			"paid":        true,
			"cached_at":   isoTime(time.Now().UTC()),
		},
	})
	ultraAccounts.Set("u-cg-only@example.invalid", tierSnapshotAccount("u-cg-only@example.invalid", "CG Only Ultra", "g1-ultra-tier", "Google AI Ultra", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.0, 24*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("weekly", 1.0, 24*time.Hour))))
	ultraAccounts.Set("u-gem-only@example.invalid", tierSnapshotAccount("u-gem-only@example.invalid", "Gem Only Ultra", "g1-ultra-tier", "Google AI Ultra", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.6, 24*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("weekly", 0.0, 24*time.Hour))))
	ultraAccounts.Set("u-low@example.invalid", tierSnapshotAccount("u-low@example.invalid", "Low Ultra", "g1-ultra-tier", "Google AI Ultra", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.01, 24*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("weekly", 0.49, 24*time.Hour))))
	ultraAccounts.Set("u-ready@example.invalid", tierSnapshotAccount("u-ready@example.invalid", "Ready Ultra", "g1-ultra-tier", "Google AI Ultra", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.48, 24*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("weekly", 0.50, 24*time.Hour))))

	gotUltra := orderedAccountEmails(ultraAccounts)
	wantUltra := []string{
		"u-ready@example.invalid",
		"u-low@example.invalid",
		"u-gem-only@example.invalid",
		"u-cg-only@example.invalid",
		"u-pending@example.invalid",
		"u-limited@example.invalid",
		"u-verify@example.invalid",
	}
	if strings.Join(gotUltra, ",") != strings.Join(wantUltra, ",") {
		t.Fatalf("Ultra readiness order mismatch:\n got: %v\nwant: %v", gotUltra, wantUltra)
	}

	// 2. Within Paid Pro (all ready): higher minShared reserve first, then higher Gemini, then saved order.
	proAccounts := NewAccounts()
	proAccounts.Set("p-38@example.invalid", tierSnapshotAccount("p-38@example.invalid", "Pro 38", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.89, 3*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("5h", 0.38, 3*time.Hour))))
	proAccounts.Set("p-tie-cg@example.invalid", tierSnapshotAccount("p-tie-cg@example.invalid", "Pro Tie CG", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.50, 3*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("5h", 0.90, 3*time.Hour))))
	proAccounts.Set("p-tie-gem@example.invalid", tierSnapshotAccount("p-tie-gem@example.invalid", "Pro Tie Gem", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.90, 3*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("5h", 0.50, 3*time.Hour))))
	proAccounts.Set("p-98@example.invalid", tierSnapshotAccount("p-98@example.invalid", "Pro 98", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 1.0, 3*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("5h", 0.98, 3*time.Hour))))
	proAccounts.Set("p-100@example.invalid", tierSnapshotAccount("p-100@example.invalid", "Pro 100", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.996, 3*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("5h", 1.0, 3*time.Hour))))
	proAccounts.Set("p-tie-exact-a@example.invalid", tierSnapshotAccount("p-tie-exact-a@example.invalid", "Tie Exact A", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.75, 3*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("5h", 0.75, 3*time.Hour))))
	proAccounts.Set("p-tie-exact-b@example.invalid", tierSnapshotAccount("p-tie-exact-b@example.invalid", "Tie Exact B", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.75, 3*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("5h", 0.75, 3*time.Hour))))

	gotPro := orderedAccountEmails(proAccounts)
	wantPro := []string{
		"p-100@example.invalid",
		"p-98@example.invalid",
		"p-tie-exact-a@example.invalid",
		"p-tie-exact-b@example.invalid",
		"p-tie-gem@example.invalid",
		"p-tie-cg@example.invalid",
		"p-38@example.invalid",
	}
	if strings.Join(gotPro, ",") != strings.Join(wantPro, ",") {
		t.Fatalf("Pro reserve order mismatch:\n got: %v\nwant: %v", gotPro, wantPro)
	}
}

func TestTierGroupSectionsAndHeaders(t *testing.T) {
	accounts := NewAccounts()
	accounts.Set("free@example.invalid", tierSnapshotAccount("free@example.invalid", "Free", "free-tier", "Free", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 1.0, 24*time.Hour))))
	accounts.Set("pro-unpaid@example.invalid", tierSnapshotAccount("pro-unpaid@example.invalid", "Pro Unpaid", "g1-pro-tier", "Google AI Pro", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.9, 24*time.Hour))))
	accounts.Set("pro-paid@example.invalid", tierSnapshotAccount("pro-paid@example.invalid", "Pro Paid", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.8, 3*time.Hour), poolBucket("weekly", 0.9, 24*time.Hour))))
	accounts.Set("ultra-paid@example.invalid", tierSnapshotAccount("ultra-paid@example.invalid", "Ultra Paid", "g1-ultra-tier", "Google AI Ultra", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.8, 3*time.Hour), poolBucket("weekly", 0.9, 24*time.Hour))))

	ordered := orderedAccountEmails(accounts)
	sections := groupAccountEmailsByTier(accounts, ordered)
	if len(sections) != 4 {
		t.Fatalf("got %d sections, want 4: %+v", len(sections), sections)
	}
	wantKeys := []string{"ultra-paid", "pro-paid", "pro-unpaid", "free"}
	for i, wantKey := range wantKeys {
		if sections[i].Group.Key != wantKey || len(sections[i].Emails) != 1 {
			t.Fatalf("section %d = %+v, want key %s with 1 email", i, sections[i], wantKey)
		}
	}
	if !shouldShowTierGroupHeaders(sections) {
		t.Fatal("expected multi-tier sections to show headers")
	}

	unknownOnly := NewAccounts()
	unknownOnly.Set("legacy@example.invalid", Account{"email": "legacy@example.invalid", "name": "Legacy"})
	unknownSections := groupAccountEmailsByTier(unknownOnly, orderedAccountEmails(unknownOnly))
	if shouldShowTierGroupHeaders(unknownSections) {
		t.Fatalf("did not expect group header for single unknown-tier section: %+v", unknownSections)
	}
	singleProSections := groupAccountEmailsByTier(accounts, []string{"pro-paid@example.invalid"})
	if !shouldShowTierGroupHeaders(singleProSections) {
		t.Fatalf("expected group header for filtered known-tier section: %+v", singleProSections)
	}
}

func TestTUITierGroupDividersHitsAndScroll(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")

	f := newCLIFixture(t)
	accounts := NewAccounts()
	accounts.Set("free@example.invalid", tierSnapshotAccount("free@example.invalid", "Free Track", "free-tier", "Free", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.0, 24*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("weekly", 1.0, 24*time.Hour))))
	accounts.Set("pro-unpaid@example.invalid", tierSnapshotAccount("pro-unpaid@example.invalid", "Pro Student", "g1-pro-tier", "Google AI Pro", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.9, 24*time.Hour))))
	accounts.Set("pro-paid@example.invalid", tierSnapshotAccount("pro-paid@example.invalid", "Pro Reserve", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 1.0, 3*time.Hour), poolBucket("weekly", 1.0, 24*time.Hour))))
	accounts.Set("ultra-low@example.invalid", tierSnapshotAccount("ultra-low@example.invalid", "Ultra Low", "g1-ultra-tier", "Google AI Ultra", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.01, 2*time.Hour), poolBucket("weekly", 0.10, 24*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("5h", 0.49, 2*time.Hour), poolBucket("weekly", 0.49, 24*time.Hour))))
	accounts.Set("ultra-ready@example.invalid", tierSnapshotAccount("ultra-ready@example.invalid", "Ultra Ready", "g1-ultra-tier", "Google AI Ultra", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.51, 2*time.Hour), poolBucket("weekly", 0.48, 24*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("5h", 0.50, 2*time.Hour), poolBucket("weekly", 0.50, 24*time.Hour))))

	f.a.p = makePalette(true)
	f.a.color = true
	state := newTUIState(accounts, "")
	state.selectedEmail = "ultra-ready@example.invalid"

	for _, sz := range [][2]int{{110, 34}, {78, 24}, {48, 24}, {38, 24}, {26, 12}} {
		lines := f.a.tuiLines(state, sz[0], sz[1])
		if len(lines) != sz[1] {
			t.Fatalf("%dx%d row count = %d, want %d", sz[0]+2, sz[1], len(lines), sz[1])
		}
		for r, line := range lines {
			if w := visibleWidth(line); w != sz[0]+2 {
				t.Fatalf("%dx%d row %d width = %d, want %d", sz[0]+2, sz[1], r, w, sz[0]+2)
			}
		}
	}

	desktopPlain := stripEscapes(strings.Join(f.a.tuiLines(state, 110, 34), "\n"))
	ledgerStart := strings.Index(desktopPlain, "ACCOUNTS · ")
	if ledgerStart < 0 {
		t.Fatalf("desktop output missing ACCOUNTS header:\n%s", desktopPlain)
	}
	ledgerPlain := desktopPlain[ledgerStart:]
	idx := func(s string) int { return strings.Index(ledgerPlain, s) }
	for _, want := range []string{"ULTRA · 2", "Ultra Ready", "Ultra Low", "PRO · 1", "Pro Reserve", "PRO · NON-PAID · 1", "Pro Student", "FREE · 1", "Free Track"} {
		if idx(want) < 0 {
			t.Fatalf("desktop grouped ledger missing %q:\n%s", want, ledgerPlain)
		}
	}
	if !appearInOrder(idx, "ULTRA · 2", "Ultra Ready", "Ultra Low", "PRO · 1", "Pro Reserve",
		"PRO · NON-PAID · 1", "Pro Student", "FREE · 1", "Free Track") {
		t.Fatalf("desktop tier group / readiness order mismatch:\n%s", ledgerPlain)
	}
	// Header rows must never register clickable hitAccount entries (only 5 account hits).
	hitCount := 0
	for _, h := range state.hits {
		if h.kind == hitAccount {
			hitCount++
		}
	}
	if hitCount != 5 {
		t.Fatalf("desktop hitAccount count = %d, want 5 (dividers must have empty hits)", hitCount)
	}

	// Compact 50x24 shows grouped headers and keeps "" hits for divider rows.
	compactRows, compactHits := f.a.tuiHorizonCompactRowsHits(state, 48, 12, true)
	compactJoined := stripEscapes(strings.Join(compactRows, "\n"))
	if !strings.Contains(compactJoined, "ULTRA · 2") || !strings.Contains(compactJoined, "FREE · 1") {
		t.Fatalf("compact grouped ledger missing tier dividers:\n%s", compactJoined)
	}
	if len(compactHits) == 0 || compactHits[0] != "" {
		t.Fatalf("expected compact row 0 hit to be empty string for tier divider, got %v", compactHits)
	}

	// Scrolling up to the first account in a subsequent group reveals its tier group divider above it.
	state.selectedEmail = "ultra-ready@example.invalid"
	_, _ = f.a.tuiHorizonTabularRowsHits(state, 108, 4, true)
	state.selectedEmail = "free@example.invalid"
	_, _ = f.a.tuiHorizonTabularRowsHits(state, 108, 4, true)
	state.selectedEmail = "pro-paid@example.invalid"
	scrolledRows, scrolledHits := f.a.tuiHorizonTabularRowsHits(state, 108, 4, true)
	scrolledPlain := stripEscapes(strings.Join(scrolledRows, "\n"))
	if !strings.Contains(scrolledPlain, "PRO · 1") || !strings.Contains(scrolledPlain, "Pro Reserve") {
		t.Fatalf("expected scrolling up to first account in PRO group to include header row:\n%s (hits=%v)", scrolledPlain, scrolledHits)
	}
}

func TestCLIListTierGroupHeadersAndPlainMode(t *testing.T) {
	f := newCLIFixture(t)
	accounts, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	accounts.Set("free@example.invalid", tierSnapshotAccount("free@example.invalid", "Free Account", "free-tier", "Free", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 1.0, 24*time.Hour))))
	accounts.Set("pro-unpaid@example.invalid", tierSnapshotAccount("pro-unpaid@example.invalid", "Student Pro", "g1-pro-tier", "Google AI Pro", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.9, 24*time.Hour))))
	accounts.Set("pro-paid-low@example.invalid", tierSnapshotAccount("pro-paid-low@example.invalid", "Paid Pro Low", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.3, 3*time.Hour), poolBucket("weekly", 0.3, 24*time.Hour))))
	accounts.Set("pro-paid-high@example.invalid", tierSnapshotAccount("pro-paid-high@example.invalid", "Paid Pro High", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.9, 3*time.Hour), poolBucket("weekly", 0.9, 24*time.Hour))))
	accounts.Set("ultra@example.invalid", tierSnapshotAccount("ultra@example.invalid", "Ultra Account", "g1-ultra-tier", "Google AI Ultra", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.6, 3*time.Hour), poolBucket("weekly", 0.8, 24*time.Hour))))
	if err := f.a.store.Save(accounts); err != nil {
		t.Fatal(err)
	}

	if code := f.run("", "list"); code != 0 {
		t.Fatalf("list failed: %d err=%s", code, f.errOut)
	}
	out := f.out.String()
	if strings.Contains(out, "\x1b") {
		t.Fatalf("plain CLI list contained ANSI escapes:\n%s", out)
	}
	wants := []string{
		"── Google AI Ultra (1) ─",
		"[1] [UA] Ultra Account <ultra@example.invalid>",
		"── Google AI Pro (2) ─",
		"[2] [PP] Paid Pro High <pro-paid-high@example.invalid>",
		"[3] [PP] Paid Pro Low <pro-paid-low@example.invalid>",
		"── Google AI Pro (non-paid) (1) ─",
		"[4] [SP] Student Pro <pro-unpaid@example.invalid>",
		"── Free (1) ─",
		"[5] [FA] Free Account <free@example.invalid>",
	}
	prev := -1
	for _, want := range wants {
		pos := strings.Index(out, want)
		if pos <= prev {
			t.Fatalf("expected %q after index %d (got %d) in CLI list:\n%s", want, prev, pos, out)
		}
		prev = pos
	}
}

// An account Google labels Ultra but whose model catalog matches Free is
// not ranked as paid Ultra: auto-swap would pick it first and then fail on
// models it cannot run.
func TestLabelOnlyUltraIsNotPaid(t *testing.T) {
	ultra := func(email string, groups ...map[string]any) Account {
		return tierSnapshotAccount(email, email, "g1-ultra-tier", "Google AI Ultra", "paid", true, true, groups...)
	}
	weekly := func(frac float64) map[string]any {
		return poolGroup("gemini", "Gemini", poolBucket("weekly", frac, 7*24*time.Hour))
	}
	full := poolGroup("gemini", "Gemini", poolBucket("5h", 0.9, 3*time.Hour), poolBucket("weekly", 0.9, 48*time.Hour))
	thirdParty := poolGroup("third_party", "Claude/GPT", poolBucket("5h", 1.0, 3*time.Hour))

	cases := []struct {
		name string
		acc  Account
		paid bool
	}{
		{"restricted catalog", withModelCatalog(ultra("r@example.invalid", weekly(0)),
			[]any{"gemini-4-hydrogen-high", "claude-sonnet-4-6"}, []any{"gemini-4-neon", "gemini-4-argon"}), false},
		{"restricted catalog beats a full quota shape", withModelCatalog(ultra("rq@example.invalid", full, thirdParty),
			[]any{"gemini-4-hydrogen-high"}, []any{"gemini-4-neon"}), false},
		{"full catalog", withModelCatalog(ultra("f@example.invalid", weekly(0)),
			[]any{"gemini-4-neon-high", "gemini-4-argon", "claude-opus-5-5"}, nil), true},
		// Quota alone does not tell: Google omits an unused window (no reset
		// time) and the 5-hour window while the weekly one is spent, so an
		// idle or spent genuine Ultra also shows a weekly Gemini bucket only.
		{"no catalog, Gemini weekly only", ultra("w@example.invalid", weekly(0.9)), true},
		{"no catalog, Gemini weekly spent", ultra("e@example.invalid", weekly(0)), true},
		{"no catalog, weekly Gemini plus Claude/GPT", ultra("t@example.invalid", weekly(0.9), thirdParty), true},
		{"no catalog, 5h window", ultra("h@example.invalid", full), true},
		{"no quota yet", ultra("n@example.invalid"), true},
	}
	for _, tc := range cases {
		if info := resolveAccountTier(tc.acc); info.Class != tierClassUltra || info.Paid != tc.paid {
			t.Errorf("%s: %+v, want Ultra paid=%v", tc.name, info, tc.paid)
		}
	}

	restricted := cases[0].acc
	if rank := accountAutoSwapTierRank(restricted); rank == 6 {
		t.Fatalf("label-only Ultra must not get the paid Ultra auto-swap rank")
	}
	restricted["paid_override"] = "paid"
	if info := resolveAccountTier(restricted); !info.Paid {
		t.Fatalf("paid override must still win: %+v", info)
	}
}

// appearInOrder reports whether each text sits strictly after the one before
// it, by the positions idx returns.
func appearInOrder(idx func(string) int, texts ...string) bool {
	for i := 1; i < len(texts); i++ {
		if idx(texts[i-1]) >= idx(texts[i]) {
			return false
		}
	}
	return true
}

func TestTierProTrialDetectionAndCacheSelfHealing(t *testing.T) {
	now := time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)

	// 1. resolveCodeAssistTier detects trial metadata across field forms and marks paid=false.
	for _, tc := range []struct {
		name    string
		paidMap map[string]any
	}{
		{
			name:    "name with trial badge",
			paidMap: map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro · Trial"},
		},
		{
			name:    "isTrial bool flag",
			paidMap: map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "isTrial": true},
		},
		{
			name:    "upgradeSubscriptionText mentions trial",
			paidMap: map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "upgradeSubscriptionText": "Upgrade after free trial"},
		},
	} {
		tierMap, source, paid := resolveCodeAssistTier(map[string]any{"paidTier": tc.paidMap}, nil)
		if source != "paid" || paid || tierMap == nil {
			t.Fatalf("%s: resolveCodeAssistTier = (tier=%v source=%q paid=%v), want source=paid paid=false", tc.name, tierMap, source, paid)
		}
	}

	// 2. Stored Pro Trial account with stale paid:true is self-healed by resolveAccountTier & grouping.
	trialAcc := Account{
		"email": "tase05@example.invalid",
		"name":  "Tase 05",
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(now),
			"tier": map[string]any{
				"id":     "g1-pro-tier",
				"name":   "Google AI Pro · Trial",
				"source": "paid",
				"paid":   true,
			},
			"groups": []any{
				poolGroup("gemini", "Gemini", poolBucket("5h", 1.0, 5*time.Hour), poolBucket("weekly", 1.0, 6*24*time.Hour)),
			},
		},
	}
	if info := resolveAccountTier(trialAcc); info.Class != tierClassPro || info.Paid {
		t.Fatalf("resolveAccountTier(trial) = %+v, want Class=tierClassPro Paid=false", info)
	}
	if full := accountTierFullLabel(trialAcc); full != "Google AI Pro · Trial" {
		t.Fatalf("accountTierFullLabel(trial) = %q, want %q", full, "Google AI Pro · Trial")
	}
	grp := accountTierGroupFor(trialAcc)
	if grp.Key != "pro-trial" || grp.TUILabel != "PRO · TRIAL" || grp.CLILabel != "Google AI Pro (trial)" || grp.Paid {
		t.Fatalf("accountTierGroupFor(trial) = %+v, want pro-trial / PRO · TRIAL / Google AI Pro (trial) / Paid=false", grp)
	}
	if b := accountTierBadgeForWidth(trialAcc, 9); b != "Pro·trial" {
		t.Fatalf("accountTierBadgeForWidth(trial, 9) = %q, want Pro·trial", b)
	}
	if b := accountTierBadgeForWidth(trialAcc, 8); b != "Pro·tr" {
		t.Fatalf("accountTierBadgeForWidth(trial, 8) = %q, want Pro·tr", b)
	}
	if b := accountTierBadgeForWidth(trialAcc, 5); b != "Pro·t" {
		t.Fatalf("accountTierBadgeForWidth(trial, 5) = %q, want Pro·t", b)
	}
	if !accountIsFreeTier(trialAcc) {
		t.Fatal("accountIsFreeTier(trial) = false, want true so exclude_free_tier filters Pro Trial")
	}

	// Non-trial unpaid Pro Student remains on pro-unpaid / PRO · NON-PAID / Pro·free.
	studentAcc := tierSnapshotAccount("student@example.invalid", "Pro Student", "g1-pro-tier", "Google AI Pro", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.9, 24*time.Hour)))
	if sGrp := accountTierGroupFor(studentAcc); sGrp.Key != "pro-unpaid" || sGrp.TUILabel != "PRO · NON-PAID" {
		t.Fatalf("student account group = %+v, want pro-unpaid / PRO · NON-PAID", sGrp)
	}
	if b := accountTierBadgeForWidth(studentAcc, 8); b != "Pro·free" {
		t.Fatalf("student account badge(8) = %q, want Pro·free", b)
	}
	if accountIsFreeTier(studentAcc) {
		t.Fatal("accountIsFreeTier(non-trial Pro Student) = true, want false")
	}

	// 3. rememberedProject self-heals cloud_project_cache entries with trial tier and stale paid:true.
	q := NewQuotaService(NewHTTPService(io.Discard), nil)
	cachedAcc := Account{
		"email": "tase05@example.invalid",
		"cloud_project_cache": map[string]any{
			"project_id":  "proj-trial",
			"cached_at":   isoTime(now.Add(-time.Minute)),
			"tier_source": "paid",
			"paid":        true,
			"tier": map[string]any{
				"id":   "g1-pro-tier",
				"name": "Google AI Pro · Trial",
			},
		},
	}
	q.now = func() time.Time { return now }
	memo, ok := q.rememberedProject(cachedAcc, "tase05@example.invalid")
	if !ok || memo.tierPaid {
		t.Fatalf("rememberedProject(trial with stale paid:true) = (%+v, ok=%v), want ok=true tierPaid=false", memo, ok)
	}
}

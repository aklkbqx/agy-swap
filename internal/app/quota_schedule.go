package app

import (
	"errors"
	"hash/fnv"
	"sort"
	"strings"
	"time"
)

// The TUI reads each account's quota on its own schedule instead of all at
// once every minute: in safe mode (default) inactive accounts are never polled
// in the background and the active account is refreshed passively on activity;
// balanced and live modes opt into periodic polling.

const (
	quotaActiveEvery         = 20 * time.Second
	quotaOtherEvery          = 2 * time.Minute
	quotaSafeActiveCap       = 2 * time.Minute
	quotaSmartActiveFallback = 2 * time.Minute
	quotaSmartStaleDefault   = 10 * time.Minute
	quotaBalancedAct         = 60 * time.Second
	quotaBalancedOther       = 10 * time.Minute
	// quotaResetSlack is how long after a reset Google is asked again, so the
	// answer already shows the fresh pool.
	quotaResetSlack = 3 * time.Second
	quotaBackoffMax = 10 * time.Minute
)

// safeResetJitter returns a deterministic 15–45s per-account jitter so multiple
// accounts whose reset_at aligns never wake up and poll simultaneously.
func safeResetJitter(email string) time.Duration {
	h := fnv.New32a()
	_, _ = h.Write([]byte(email))
	return 15*time.Second + time.Duration(h.Sum32()%31)*time.Second
}

// quotaDueAt is when an account's quota should next be read in live mode: zero for at once.
// tried is the last read that failed (zero for none) and backoffUntil the end
// of a back-off after Google refused.
func quotaDueAt(account Account, active bool, tried, backoffUntil time.Time) time.Time {
	return quotaDueAtForMode(account, active, tried, backoffUntil, "live")
}

// quotaDueAtForMode computes the next scheduled quota poll according to
// settings.Quota.PollMode ("safe", "smart", "balanced", or "live").
func quotaDueAtForMode(account Account, active bool, tried, backoffUntil time.Time, mode string) time.Time {
	return quotaDueAtForModeWithStale(account, active, tried, backoffUntil, mode, quotaSmartStaleDefault)
}

func quotaDueAtForModeWithStale(account Account, active bool, tried, backoffUntil time.Time, mode string, staleWindow time.Duration) time.Time {
	if _, ineligible := accountEligibility(account); ineligible {
		// Never poll VERIFY or SUSPENDED accounts automatically in the background.
		return time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	if persisted := accountBackoffUntil(account); persisted.After(backoffUntil) {
		backoffUntil = persisted
	}
	switch mode {
	case "safe":
		return quotaDueAtSafeMode(account, active, tried, backoffUntil)
	case "smart":
		return quotaDueAtSmartMode(account, active, tried, backoffUntil, staleWindow)
	case "balanced":
		every := quotaBalancedOther
		if active {
			every = quotaBalancedAct
		}
		return quotaDueAtPeriodicMode(account, every, safeResetJitter(getString(account, "email")), tried, backoffUntil)
	default:
		every := quotaOtherEvery
		if active {
			every = quotaActiveEvery
		}
		return quotaDueAtPeriodicMode(account, every, quotaResetSlack, tried, backoffUntil)
	}
}

func quotaDueAtSmartMode(account Account, active bool, tried, backoffUntil time.Time, staleWindow time.Duration) time.Time {
	if staleWindow <= 0 {
		staleWindow = quotaSmartStaleDefault
	}
	email := getString(account, "email")
	jitter := safeResetJitter(email)
	observed, err := parseUTC(getString(getMap(account["quota_snapshot"]), "observed_at"))
	var due time.Time
	if err == nil {
		if active {
			due = observed.Add(quotaSmartActiveFallback)
		} else {
			due = observed.Add(staleWindow)
		}
		if wait, _ := quotaWait(account, observed, ""); wait > 0 {
			waitDue := observed.Add(wait + jitter)
			if active || waitDue.Before(due) {
				due = waitDue
			}
		}
		if reset, ok := nextQuotaReset(account, observed); ok && reset.Add(jitter).Before(due) {
			due = reset.Add(jitter)
		}
	}
	if !tried.IsZero() && tried.Add(quotaSafeActiveCap).After(due) {
		due = tried.Add(quotaSafeActiveCap)
	}
	if backoffUntil.After(due) {
		due = backoffUntil
	}
	return due
}

// accountHasUnverifiedPassedReset reports whether a snapshot has an observed
// reset boundary (wait duration or reset_at) that elapsed on or before now
// without a subsequent refresh.
func accountHasUnverifiedPassedReset(account Account, now time.Time) bool {
	if account == nil || now.IsZero() {
		return false
	}
	observed, err := parseUTC(getString(getMap(account["quota_snapshot"]), "observed_at"))
	if err != nil {
		return false
	}
	if wait, matched := quotaWait(account, observed, ""); matched && wait > 0 && !observed.Add(wait).After(now) {
		return true
	}
	if reset, ok := nextQuotaReset(account, observed); ok && !reset.After(now) {
		return true
	}
	return false
}

func quotaDueAtSafeMode(account Account, active bool, tried, backoffUntil time.Time) time.Time {
	// Tier-3 zero-polling: sleeping inactive accounts NEVER auto-poll in the
	// background (even after reset_at passes).
	if !active {
		return time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	observed, err := parseUTC(getString(getMap(account["quota_snapshot"]), "observed_at"))
	var due time.Time
	if err == nil {
		wait, _ := quotaWait(account, observed, "")
		if wait <= 0 {
			// Healthy active account: stay passive until activity or manual refresh.
			return time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
		}
		due = observed.Add(wait + safeResetJitter(getString(account, "email")))
	}
	if !tried.IsZero() && tried.Add(quotaSafeActiveCap).After(due) {
		due = tried.Add(quotaSafeActiveCap)
	}
	if backoffUntil.After(due) {
		due = backoffUntil
	}
	return due
}

func quotaDueAtPeriodicMode(account Account, every, resetSlack time.Duration, tried, backoffUntil time.Time) time.Time {
	observed, err := parseUTC(getString(getMap(account["quota_snapshot"]), "observed_at"))
	var due time.Time
	if err == nil {
		due = observed.Add(every)
		if wait, _ := quotaWait(account, observed, ""); wait > 0 {
			due = observed.Add(wait + resetSlack)
		}
		if reset, ok := nextQuotaReset(account, observed); ok && reset.Add(resetSlack).Before(due) {
			due = reset.Add(resetSlack)
		}
	}
	if !tried.IsZero() && tried.Add(every).After(due) {
		due = tried.Add(every)
	}
	if backoffUntil.After(due) {
		due = backoffUntil
	}
	return due
}

// nextQuotaReset is the earliest pool reset after the snapshot was taken.
func nextQuotaReset(account Account, observed time.Time) (time.Time, bool) {
	var earliest time.Time
	for _, rawGroup := range quotaGroups(account) {
		for _, rawBucket := range getSlice(getMap(rawGroup)["buckets"]) {
			reset, err := parseUTC(getString(getMap(rawBucket), "reset_at"))
			if err != nil || !reset.After(observed) {
				continue
			}
			if earliest.IsZero() || reset.Before(earliest) {
				earliest = reset
			}
		}
	}
	return earliest, !earliest.IsZero()
}

// quotaBackoff is one account's back-off after Google refused a read: the
// wait doubles from the active interval up to ten minutes, with jitter so
// accounts do not retry together, and a good read clears it.
type quotaBackoff struct {
	wait time.Duration
}

func (b *quotaBackoff) fail(now time.Time, random func() float64) time.Time {
	switch {
	case b.wait == 0:
		b.wait = quotaActiveEvery
	case b.wait < quotaBackoffMax:
		b.wait = min(2*b.wait, quotaBackoffMax)
	}
	// Jitter takes up to a quarter off, never adding past the cap.
	jitter := time.Duration(float64(b.wait/4) * random())
	if b.wait == quotaBackoffMax {
		jitter = 0
	}
	return now.Add(b.wait - jitter)
}

func (b *quotaBackoff) failWithRetryAfter(now time.Time, retryAfter time.Duration, random func() float64) time.Time {
	until := b.fail(now, random)
	if retryAfter > 0 {
		if raUntil := now.Add(retryAfter); raUntil.After(until) {
			until = raUntil
		}
	}
	return until
}

func (b *quotaBackoff) succeed() { b.wait = 0 }

const (
	tier2PreWarmActiveThresholdPct = 25.0
	tier2PreWarmMaxProbes          = 3
	tier2PreWarmFreshWindow        = 5 * time.Minute
)

// activePreWarmPoolPct picks the shared pool to pre-warm for. When one shared
// pool is actively draining in (0%, 25%) while another is already 0% (dead/unused
// family), prefer the actively draining pool so standby pre-warming targets the
// family the user is actually consuming.
func activePreWarmPoolPct(account Account, now time.Time) (float64, string, bool) {
	groups := quotaGroupHealthsAt(account, now)
	drainingFound := false
	drainingPct := 100.0
	drainingFamily := ""
	minFound := false
	minPct := 100.0
	minFamily := ""
	for _, g := range groups {
		if g.id == poolArgon {
			continue
		}
		fam := g.id
		if g.id == poolThirdParty {
			fam = "claude"
		}
		pct := g.fraction * 100
		if !minFound || pct < minPct {
			minFound = true
			minPct = pct
			minFamily = fam
		}
		if pct > 0 && pct < tier2PreWarmActiveThresholdPct {
			if !drainingFound || pct < drainingPct {
				drainingFound = true
				drainingPct = pct
				drainingFamily = fam
			}
		}
	}
	if drainingFound {
		return drainingPct, drainingFamily, true
	}
	return minPct, minFamily, minFound
}

type tier2PreWarmCand struct {
	email     string
	tierScore int
	pct       float64
	known     bool
	age       time.Duration
	hasSnap   bool
	modelOK   bool
	orderIdx  int
}

// tier2StandbyPreWarmEmails returns up to 1 standby email to pre-warm when
// auto_swap.enabled && active min shared pool < 25% (walks up to 3 top candidates
// until 1 fresh modelOK && pct >= SwitchInPct standby is confirmed; nil if satisfied).
func tier2StandbyPreWarmEmails(accounts *Accounts, settings AppSettings, active string, now time.Time, backoff func(string) time.Time, tried map[string]time.Time) []string {
	if accounts == nil || accounts.Len() < 2 || !settings.AutoSwap.Enabled {
		return nil
	}
	activeNorm := normalizeEmail(active)
	if activeNorm == "" {
		return nil
	}
	activeAcc, ok := accounts.Get(activeNorm)
	if !ok || activeAcc == nil {
		return nil
	}
	minPct, family, hasMin := activePreWarmPoolPct(activeAcc, now)
	if !hasMin || minPct >= tier2PreWarmActiveThresholdPct {
		return nil
	}
	cands := collectTier2StandbyCandidates(accounts, settings, activeNorm, activeAcc, family, now)
	if len(cands) == 0 {
		return nil
	}
	freshWin := minDuration(candidateStaleWindow(settings), tier2PreWarmFreshWindow)
	switchIn := float64(settings.AutoSwap.SwitchInPct)
	for _, c := range cands {
		if c.hasSnap && c.age <= freshWin && c.known && c.pct >= switchIn && c.modelOK {
			return nil
		}
	}
	probes := minInt(len(cands), tier2PreWarmMaxProbes)
	for i := 0; i < probes; i++ {
		c := cands[i]
		if c.hasSnap && c.age <= freshWin && c.modelOK {
			continue
		}
		if backoff != nil && backoff(c.email).After(now) {
			continue
		}
		if accountBackoffUntil(accounts.ByEmail[c.email]).After(now) {
			continue
		}
		if tried != nil {
			if last, ok := tried[c.email]; ok && !last.IsZero() && now.Sub(last) < quotaSafeActiveCap {
				continue
			}
		}
		return []string{c.email}
	}
	return nil
}

func collectTier2StandbyCandidates(accounts *Accounts, settings AppSettings, activeNorm string, activeAcc Account, family string, now time.Time) []tier2PreWarmCand {
	cfg := settings.AutoSwap
	activeRank := accountTierRank(activeAcc)
	activeUnrestricted := !catalogLooksRestricted(activeAcc)
	requireCatalog := cfg.ModelPolicy != "allow-fallback"
	cands := make([]tier2PreWarmCand, 0, accounts.Len())
	for idx, email := range accounts.Order {
		if strings.EqualFold(email, activeNorm) {
			continue
		}
		acc := accounts.ByEmail[email]
		if acc == nil || accountIsProtected(acc) || accountIsSuspended(acc) || accountTokenReauthRequired(acc) {
			continue
		}
		if _, ineligible := accountEligibility(acc); ineligible {
			continue
		}
		if cfg.ExcludeFreeTier && accountIsFreeTier(acc) {
			continue
		}
		rank := accountTierRank(acc)
		if cfg.TierPolicy == "same-tier-only" && activeRank >= 0 && rank != activeRank {
			continue
		}
		if wait, hasWait := accountCooldown(acc, now, family); hasWait && wait > 0 {
			continue
		}
		catalogFresh := modelCatalogFresh(acc, now)
		if requireCatalog && activeUnrestricted && catalogFresh && catalogLooksRestricted(acc) {
			continue
		}
		pct, known := accountFamilyRemainingPctAt(acc, family, now)
		age, hasSnap := quotaAge(acc, now)
		modelOK := !requireCatalog || (catalogFresh && (!activeUnrestricted || !catalogLooksRestricted(acc)))
		cands = append(cands, tier2PreWarmCand{
			email:     email,
			tierScore: tierPriorityScore(activeRank, rank, cfg.TierPolicy, cfg.PreferPaidTiers),
			pct:       pct,
			known:     known,
			age:       age,
			hasSnap:   hasSnap,
			modelOK:   modelOK,
			orderIdx:  idx,
		})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].tierScore != cands[j].tierScore {
			return cands[i].tierScore < cands[j].tierScore
		}
		if cands[i].known != cands[j].known {
			return cands[i].known
		}
		if cands[i].pct != cands[j].pct {
			return cands[i].pct > cands[j].pct
		}
		return cands[i].orderIdx < cands[j].orderIdx
	})
	return cands
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

// backsOff says Google refused for load (429) or failed (5xx), which more
// requests would not fix.
func backsOff(err error) bool {
	var cloud *cloudError
	if errors.As(err, &cloud) {
		return cloud.Status == 429 || cloud.Status >= 500
	}
	var httpErr *httpStatusError
	if errors.As(err, &httpErr) {
		return httpErr.Status == 429 || httpErr.Status >= 500
	}
	return false
}

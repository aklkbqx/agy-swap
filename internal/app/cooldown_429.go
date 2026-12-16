package app

import (
	"errors"
	"time"
)

// cooldown429Source marks cooldowns the supervisor sets after a 429, so they
// are never mistaken for log-derived limits and dropped by a fresh snapshot.
const cooldown429Source = "auto_429"

// cooldown429Model names the limit when the failing model is unknown; the
// store requires every limit to name one.
const cooldown429Model = "rate limit (429)"

func cooldown429Key(family string) string { return "auto429:" + family }

// apply429Cooldown keeps an account out of auto-swap candidates for cooldown
// after it returned a 429. An empty or unknown family cools every family,
// because the store only holds limits for known families. A longer cooldown
// the account already has for a family stays as it is. It reports whether
// the account changed.
func apply429Cooldown(account Account, family, model string, cooldown time.Duration, now time.Time) bool {
	if account == nil || cooldown <= 0 {
		return false
	}
	families := []string{family}
	if !isQuotaFamily(family) {
		families = quotaFamilies
	}
	model = firstString(cleanText(model), cooldown429Model)
	limits := getMap(account["quota_limits"])
	changed := false
	for _, fam := range families {
		if wait, known := accountCooldown(account, now, fam); known && wait >= cooldown {
			continue
		}
		if limits == nil {
			limits = make(map[string]any)
		}
		limits[cooldown429Key(fam)] = map[string]any{
			"model":       model,
			"family":      fam,
			"reset_at":    isoTime(now.Add(cooldown)),
			"observed_at": isoTime(now),
			"source":      cooldown429Source,
		}
		changed = true
	}
	if changed {
		account["quota_limits"] = limits
	}
	return changed
}

// minExtracted429Cooldown floors passive "Resets in <dur>" cooldowns so clock
// skew never causes an immediate retry storm before Google's reset settles.
const minExtracted429Cooldown = 15 * time.Second

// effective429Cooldown chooses the cooldown recorded after a quota/rate-limit
// error: when agy reported an exact "Resets in <dur>" (> 0), prefer that
// duration (clamped to [minExtracted429Cooldown, maxLimitDuration]) instead of
// always overwriting with the fixed fallback cooldown.
func effective429Cooldown(fallback, resetIn time.Duration) time.Duration {
	if resetIn > 0 {
		if resetIn < minExtracted429Cooldown {
			return minExtracted429Cooldown
		}
		if resetIn > maxLimitDuration {
			return maxLimitDuration
		}
		return resetIn
	}
	return fallback
}

// cool429AccountWithReset records a 429 cooldown preferring an extracted
// ResetIn duration over the configured fallback cooldown.
func (a *Application) cool429AccountWithReset(email, family, model string, fallback, resetIn time.Duration) error {
	return a.cool429AccountWithResetAt(email, family, model, fallback, resetIn, time.Time{})
}

func (a *Application) cool429AccountWithResetAt(email, family, model string, fallback, resetIn time.Duration, at time.Time) error {
	now := autoSwapNow().UTC()
	if at.IsZero() || at.After(now) {
		at = now
	}
	return a.cool429AccountAt(email, family, model, effective429Cooldown(fallback, resetIn), at)
}

// cool429Account records a 429 cooldown on email in the account store,
// retrying once if another process saved the store in between.
func (a *Application) cool429Account(email, family, model string, cooldown time.Duration) error {
	return a.cool429AccountAt(email, family, model, cooldown, autoSwapNow().UTC())
}

func (a *Application) cool429AccountAt(email, family, model string, cooldown time.Duration, now time.Time) error {
	if email == "" || cooldown <= 0 {
		return nil
	}
	if now.IsZero() {
		now = autoSwapNow().UTC()
	}
	for attempt := 0; ; attempt++ {
		accounts, err := a.store.Load(false)
		if err != nil {
			return err
		}
		if !apply429Cooldown(accounts.ByEmail[email], family, model, cooldown, now.UTC()) {
			return nil
		}
		err = a.store.Save(accounts)
		if errors.Is(err, errStoreConflict) && attempt == 0 {
			continue
		}
		return err
	}
}

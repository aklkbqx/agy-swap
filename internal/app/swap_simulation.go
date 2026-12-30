package app

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

type simulatedCandidate struct {
	Email     string   `json:"email"`
	Remaining *float64 `json:"remaining_pct,omitempty"`
	Reason    string   `json:"reason"`
}

type swapPreview struct {
	Active      string               `json:"active"`
	Family      string               `json:"family,omitempty"`
	Remaining   *float64             `json:"remaining_pct,omitempty"`
	Threshold   int                  `json:"switch_out_pct"`
	SwitchIn    int                  `json:"switch_in_pct"`
	Decision    string               `json:"decision"`
	Reason      string               `json:"reason"`
	WaitSeconds int                  `json:"wait_seconds,omitempty"`
	Target      string               `json:"target,omitempty"`
	Candidates  []simulatedCandidate `json:"candidates"`
}

func (a *Application) cmdSwapSimulation(opts extendedOptions) int {
	const cmd = "auto-swap simulate"
	accounts, s, err := a.inspectionSnapshot()
	if err != nil {
		return a.extendedError(cmd, opts, err)
	}
	if _, ok := s.Profiles[opts.Profile]; opts.Profile != "" && !ok {
		return a.extendedError(cmd, opts, errors.New("unknown profile"))
	}
	active := a.credentials.StoredActiveEmail()
	if _, ok := accounts.Get(active); !ok || !inRecommendationScope(s, opts.Profile, "", active) {
		return a.extendedError(cmd, opts, errors.New("no saved active account in this scope"))
	}
	family := effectiveRecommendationFamily(s, opts.Profile, opts.Family)
	need := autoSwapNeed{Family: family, ActiveModelFamily: family, Model: opts.Model, Class: string(agyErrClassProactive)}
	report := a.simulateSwap(accounts, s, a.loadAutoSwapState(), active, opts.Profile, need, a.renderTime().UTC())
	if opts.JSON {
		return a.extendedResult(cmd, opts, report, nil)
	}
	fmt.Fprintf(a.Out, "Simulation · saved quota only\n%s  %s  %s\n", active, firstString(family, "shared pools"), previewPercent(report.Remaining))
	if report.Threshold > 0 {
		fmt.Fprintf(a.Out, "Switch out at %d%% or less · switch in at %d%% or more\n", report.Threshold, report.SwitchIn)
	} else {
		fmt.Fprintln(a.Out, "Quota threshold off. Switch only after an error.")
	}
	for _, row := range report.Candidates {
		fmt.Fprintf(a.Out, "  %s  %s  %s\n", row.Email, previewPercent(row.Remaining), previewReason(row.Reason))
	}
	if report.Target != "" {
		fmt.Fprintf(a.Out, "Would switch to %s after verification.\n", report.Target)
	} else {
		fmt.Fprintf(a.Out, "Decision: %s (%s)\n", report.Decision, previewReason(report.Reason))
	}
	return 0
}

func previewPercent(pct *float64) string {
	if pct == nil {
		return "—"
	}
	return formatQuotaPercent(*pct)
}

func previewReason(reason string) string {
	switch reason {
	case "below_threshold":
		return "below switch-in minimum"
	case "above_threshold":
		return "quota above switch-out threshold"
	case "reactive_only":
		return "only on an error"
	case "circuit_open":
		return "paused for safety"
	case "reauth_required":
		return "sign in again"
	case "needs_refresh":
		return "refresh quota before choosing"
	case "model_fallback":
		return "another model may be available, verify it first"
	case "model_unconfirmed":
		return "model availability needs verification"
	case "no_candidate":
		return "no eligible account"
	default:
		return strings.ReplaceAll(reason, "_", " ")
	}
}

// Simulate only the quota threshold decision. A live attempt must still
// verify the session identity, model availability and credentials.
func (a *Application) simulateSwap(accounts *Accounts, s AppSettings, state AutoSwapState, active, profile string, need autoSwapNeed, now time.Time) swapPreview {
	cfg := s.AutoSwap
	acc := accounts.ByEmail[active]
	r := swapPreview{Active: active, Family: need.Family, Threshold: cfg.SwitchOutPct, SwitchIn: cfg.SwitchInPct, Decision: "stay", Candidates: []simulatedCandidate{}}
	pct, known := accountFamilyRemainingPctAt(acc, need.Family, now)
	if need.Family != "" {
		pct, known = snapshotFamilyRemainingPctAt(acc, need.Family, now)
	}
	if known && freshCandidateQuota(acc, now, candidateStaleWindow(s)) && !previewResetPassed(acc, need.Family, now) {
		r.Remaining = &pct
	}
	switch {
	case state.CircuitOpen:
		r.Reason = "circuit_open"
	case !cfg.Enabled:
		r.Reason = "disabled"
	case !isProactiveCompactMode(cfg.Mode) || cfg.SwitchOutPct <= 0:
		r.Reason = "reactive_only"
	case accountTokenReauthRequired(acc):
		r.Decision, r.Reason = "verify", "reauth_required"
	case r.Remaining == nil:
		r.Decision, r.Reason = "verify", "needs_refresh"
	case pct > float64(cfg.SwitchOutPct):
		r.Reason = "above_threshold"
	case manualDwellActive(state, active, cfg, now):
		r.Reason = "manual_switch_pause"
	}
	if r.Reason != "" {
		return r
	}
	if guard, stop, _ := autoSwapGateCheck(cfg, accounts, state, active, need.Family, true, now); stop {
		r.Reason = guard.Status
		r.WaitSeconds = guard.WaitSeconds
		return r
	}
	pool := a.collectAutoSwapCandidatesWithState(cfg, accounts, s, &state, active, "", profile, need, now)
	r.Reason = "no_candidate"
	for _, c := range pool.candidates {
		row := previewCandidate(c, accounts.ByEmail[c.email], s, need, now)
		if r.Reason == "no_candidate" {
			switch row.Reason {
			case "eligible":
				r.Decision, r.Reason, r.Target = "switch", "threshold_reached", c.email
			case "needs_refresh", "model_unconfirmed":
				r.Decision, r.Reason = "verify", row.Reason
			}
		}
		r.Candidates = append(r.Candidates, row)
	}
	for _, email := range accounts.Order {
		if reason := pool.rejected[email]; reason != "" && inRecommendationScope(s, profile, "", email) {
			r.Candidates = append(r.Candidates, simulatedCandidate{Email: email, Reason: reason})
		}
	}
	if r.Target != "" {
		// The live guard records a transition. Own the slice before trying it.
		state.RecentTransitions = append([]AutoSwapTransition(nil), state.RecentTransitions...)
		resetSince := func(prev time.Time) bool {
			return accountHadPoolResetSince(accounts.ByEmail[r.Target], need.Family, prev, now)
		}
		if _, trip := state.recordSwapTransitionAndCheckPingPongWithReset(active, r.Target, need.Class, cfg.MinDwellSeconds, now, resetSince); trip {
			r.Decision, r.Reason, r.Target = "stay", "circuit_open", ""
		}
	} else if r.Reason == "no_candidate" && cfg.ModelPolicy == "allow-fallback" {
		for _, fb := range a.rankFallbackCandidates(cfg, accounts, &pool) {
			if state.accountCooldownRemaining(fb.email, now) <= 0 {
				r.Decision, r.Reason = "verify", "model_fallback"
				break
			}
		}
	}
	return r
}

func previewCandidate(c autoSwapCandidate, candidate Account, s AppSettings, need autoSwapNeed, now time.Time) simulatedCandidate {
	row := simulatedCandidate{Email: c.email}
	switch {
	case !c.hasSnap || c.age > minDuration(candidateStaleWindow(s), proactiveVerifyFreshWindow) || !c.known || previewResetPassed(candidate, need.Family, now):
		row.Reason = "needs_refresh"
	case need.Model != "" && (!modelCatalogFresh(candidate, now) || !c.modelOK):
		row.Reason = "model_unconfirmed"
	default:
		row.Remaining = &c.pct
		if c.pct < float64(s.AutoSwap.SwitchInPct) {
			row.Reason = "below_threshold"
		} else {
			row.Reason = "eligible"
		}
	}
	return row
}

func previewResetPassed(acc Account, family string, now time.Time) bool {
	for _, st := range effectivePoolResetStates(acc, now) {
		if poolInFamily(acc, st.ID, family) && isLimitingWindowResetPassed(st, now) {
			return true
		}
	}
	return false
}

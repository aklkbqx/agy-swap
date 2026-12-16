package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	defaultRefreshMinGap    = 15 * time.Second
	defaultBootGateMinGap   = 2 * time.Second
	defaultResumeWaveMaxAge = 90 * time.Second
	defaultRouteWindow      = 10 * time.Second
	defaultRouteMaxHits     = 30
	defaultAuthFailWindow   = 60 * time.Second
	defaultAuthMaxFails     = 10
	defaultAuthCooldown     = 15 * time.Second
)

// Governor enforces host-wide & per-provider fail-closed circuit breakers,
// refresh rate limiting, route/auth rate limiting, shared boot-gate pacing, and
// macOS memory/session budget checks.
type Governor struct {
	mu             sync.Mutex
	homeDir        string
	now            func() time.Time
	refreshMinGap  time.Duration
	bootGateMinGap time.Duration
	lastRefresh    map[string]time.Time
	routeHits      map[string][]time.Time
	authFailures   []time.Time
	authBlockedTil time.Time
	lastBootAt     time.Time
	breaker        BreakerState
	hostSource     string
}

func NewGovernor(homeDir string) *Governor {
	return &Governor{
		homeDir:        homeDir,
		now:            time.Now,
		refreshMinGap:  defaultRefreshMinGap,
		bootGateMinGap: defaultBootGateMinGap,
		lastRefresh:    map[string]time.Time{},
		routeHits:      map[string][]time.Time{},
		breaker: BreakerState{
			ByProvider: map[string]ProviderBreaker{},
		},
	}
}

// TripHost opens the fail-closed host-wide circuit breaker (e.g. on ToS or
// VERIFY account challenges). Blocks all automated swaps until Reset.
func (g *Governor) TripHost(reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.breaker.HostOpen = true
	g.breaker.HostReason = strings.TrimSpace(reason)
	g.breaker.TrippedAt = g.now().UTC().Format(time.RFC3339)
	g.hostSource = "manual"
}

// TripProvider opens a single provider's circuit breaker while allowing
// opt-in cross-provider failover to healthy alternative providers.
func (g *Governor) TripProvider(provider, reason string) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.breaker.ByProvider == nil {
		g.breaker.ByProvider = map[string]ProviderBreaker{}
	}
	g.breaker.ByProvider[provider] = ProviderBreaker{
		Open:      true,
		Reason:    strings.TrimSpace(reason),
		TrippedAt: g.now().UTC().Format(time.RFC3339),
	}
}

func isHostSevereBreakerReason(reason string) bool {
	low := strings.ToLower(reason)
	return strings.Contains(low, "tos") || strings.Contains(low, "verify") || strings.Contains(low, "suspended")
}

// SyncProviderBreaker mirrors external provider breaker state (e.g. agy-swap's
// persisted runtime-state.json circuit_open) into the unified governor.
func (g *Governor) SyncProviderBreaker(provider string, open bool, reason string) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.breaker.ByProvider == nil {
		g.breaker.ByProvider = map[string]ProviderBreaker{}
	}
	if open {
		existing := g.breaker.ByProvider[provider]
		if !existing.Open {
			existing.TrippedAt = g.now().UTC().Format(time.RFC3339)
		}
		existing.Open = true
		existing.Reason = strings.TrimSpace(reason)
		g.breaker.ByProvider[provider] = existing
		// Fail-closed: ToS or VERIFY signals also trip the host-wide breaker
		// without overwriting an explicit manual TripHost source.
		if isHostSevereBreakerReason(reason) && (!g.breaker.HostOpen || g.hostSource == "sync:"+provider) {
			g.breaker.HostOpen = true
			g.breaker.HostReason = provider + ": " + strings.TrimSpace(reason)
			g.hostSource = "sync:" + provider
			if g.breaker.TrippedAt == "" {
				g.breaker.TrippedAt = g.now().UTC().Format(time.RFC3339)
			}
		}
		return
	}
	delete(g.breaker.ByProvider, provider)
	if g.breaker.HostOpen && g.hostSource == "sync:"+provider {
		g.reconcileSyncedHostBreakerLocked()
	}
}

func (g *Governor) reconcileSyncedHostBreakerLocked() {
	for prov, pb := range g.breaker.ByProvider {
		if pb.Open && isHostSevereBreakerReason(pb.Reason) {
			g.breaker.HostOpen = true
			g.breaker.HostReason = prov + ": " + strings.TrimSpace(pb.Reason)
			g.hostSource = "sync:" + prov
			return
		}
	}
	g.breaker.HostOpen = false
	g.breaker.HostReason = ""
	g.breaker.TrippedAt = ""
	g.hostSource = ""
}

// Reset clears either one provider breaker or (when provider == "") all
// provider breakers plus the host-wide circuit breaker.
func (g *Governor) Reset(provider string) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	g.mu.Lock()
	defer g.mu.Unlock()
	if provider == "" {
		g.breaker.HostOpen = false
		g.breaker.HostReason = ""
		g.breaker.TrippedAt = ""
		g.hostSource = ""
		g.breaker.ByProvider = map[string]ProviderBreaker{}
		return
	}
	delete(g.breaker.ByProvider, provider)
	if g.breaker.HostOpen && (g.hostSource == "sync:"+provider || strings.HasPrefix(strings.ToLower(g.breaker.HostReason), provider+":")) {
		g.reconcileSyncedHostBreakerLocked()
	}
}

// State returns a deep copy of the current unified breaker state.
func (g *Governor) State() BreakerState {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := BreakerState{
		HostOpen:   g.breaker.HostOpen,
		HostReason: g.breaker.HostReason,
		TrippedAt:  g.breaker.TrippedAt,
		ByProvider: make(map[string]ProviderBreaker, len(g.breaker.ByProvider)),
	}
	for k, v := range g.breaker.ByProvider {
		out.ByProvider[k] = v
	}
	return out
}

// CheckSwapAllowed enforces fail-closed breaker rules before any swap.
func (g *Governor) CheckSwapAllowed(provider string, force bool) error {
	st := g.State()
	if st.HostOpen {
		return fmt.Errorf("host circuit breaker is open (%s); reset via POST /v1/breaker/reset", st.HostReason)
	}
	if force {
		return nil
	}
	if pb, ok := st.ByProvider[strings.ToLower(strings.TrimSpace(provider))]; ok && pb.Open {
		return fmt.Errorf("%s circuit breaker is open (%s); reset via POST /v1/breaker/reset", provider, pb.Reason)
	}
	return nil
}

// AllowRefresh enforces per-provider refresh rate-limiting so callers cannot
// hammer upstream quota APIs.
func (g *Governor) AllowRefresh(provider string) (bool, time.Duration) {
	key := strings.ToLower(strings.TrimSpace(provider))
	if key == "" {
		key = "_all"
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if key == "_all" {
		for _, last := range g.lastRefresh {
			if elapsed := now.Sub(last); elapsed < g.refreshMinGap {
				return false, g.refreshMinGap - elapsed
			}
		}
	} else {
		if last, ok := g.lastRefresh[key]; ok {
			if elapsed := now.Sub(last); elapsed < g.refreshMinGap {
				return false, g.refreshMinGap - elapsed
			}
		}
		if lastAll, ok := g.lastRefresh["_all"]; ok {
			if elapsed := now.Sub(lastAll); elapsed < g.refreshMinGap {
				return false, g.refreshMinGap - elapsed
			}
		}
	}
	g.lastRefresh[key] = now
	return true, 0
}

// AllowRoute enforces a bounded sliding-window rate limit per mutating/health endpoint.
func (g *Governor) AllowRoute(route string) (bool, time.Duration) {
	route = strings.TrimSpace(route)
	if route == "" {
		return true, 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.routeHits == nil {
		g.routeHits = map[string][]time.Time{}
	}
	now := g.now()
	cutoff := now.Add(-defaultRouteWindow)
	hits := g.routeHits[route]
	kept := hits[:0]
	for _, ts := range hits {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= defaultRouteMaxHits {
		wait := kept[0].Add(defaultRouteWindow).Sub(now)
		if wait < time.Second {
			wait = time.Second
		}
		g.routeHits[route] = kept
		return false, wait
	}
	g.routeHits[route] = append(kept, now)
	return true, 0
}

// AllowAuthAttempt reports whether authentication attempts are allowed or temporarily backed off.
func (g *Governor) AllowAuthAttempt() (bool, time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if !g.authBlockedTil.IsZero() && now.Before(g.authBlockedTil) {
		return false, g.authBlockedTil.Sub(now)
	}
	return true, 0
}

// RecordAuthFailure logs a failed token attempt and trips a short backoff on repeated failures.
func (g *Governor) RecordAuthFailure() {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	cutoff := now.Add(-defaultAuthFailWindow)
	kept := g.authFailures[:0]
	for _, ts := range g.authFailures {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	kept = append(kept, now)
	g.authFailures = kept
	if len(kept) >= defaultAuthMaxFails {
		g.authBlockedTil = now.Add(defaultAuthCooldown)
	}
}

// RecordAuthSuccess resets consecutive failed auth counters after valid token presentation.
func (g *Governor) RecordAuthSuccess() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.authFailures = nil
	g.authBlockedTil = time.Time{}
}

// CheckMemoryAndWaveBudget verifies macOS VM pressure and hc-auto-resume's
// active wave budget without applying the global bootGateMinGap across panes.
func (g *Governor) CheckMemoryAndWaveBudget(budget MemoryBudget) error {
	if budget.Supported && budget.VMPressureLevel >= 4 {
		return errors.New("macOS VM pressure is critical; deferring automated agent relaunch")
	}
	if g.resumeWaveSaturated() {
		return errors.New("hc-auto-resume wave budget is currently saturated; deferring launch")
	}
	return nil
}

// CheckBootBudget verifies that launching or relaunching an agent does not
// violate macOS memory pressure or hc-auto-resume's active wave budget.
func (g *Governor) CheckBootBudget(budget MemoryBudget) error {
	if err := g.CheckMemoryAndWaveBudget(budget); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	minGap := g.bootGateMinGap
	if budget.Supported && (budget.OverBudget || budget.VMPressureLevel >= 2) && minGap < 5*time.Second {
		minGap = 5 * time.Second
	}
	if !g.lastBootAt.IsZero() && now.Sub(g.lastBootAt) < minGap {
		return fmt.Errorf("boot gate pacing active (wait %s)", (minGap - now.Sub(g.lastBootAt)).Round(100*time.Millisecond))
	}
	g.lastBootAt = now
	return nil
}

// resumeWaveSaturated inspects ~/.local/state/herdr-core/session-locks/.resume_budget.json
// read-only so swapd never collides with an active hc-auto-resume recovery wave.
func (g *Governor) resumeWaveSaturated() bool {
	if g.homeDir == "" {
		return false
	}
	path := filepath.Join(g.homeDir, ".local", "state", "herdr-core", "session-locks", ".resume_budget.json")
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return false
	}
	var doc struct {
		MaxAgents int                `json:"max_agents"`
		InFlight  map[string]float64 `json:"in_flight"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.MaxAgents <= 0 {
		return false
	}
	cutoff := float64(g.now().Add(-defaultResumeWaveMaxAge).Unix())
	active := 0
	for _, ts := range doc.InFlight {
		if ts >= cutoff {
			active++
		}
	}
	return active >= doc.MaxAgents
}

// CountWorkingPanes returns the count of active panes for provider whose OSC
// 7501 state is currently "working" (used by the Active-Turn Guard).
func CountWorkingPanes(fleet []FleetSession, provider string) int {
	provider = strings.ToLower(strings.TrimSpace(provider))
	n := 0
	for _, s := range fleet {
		if !strings.EqualFold(s.Provider, provider) {
			continue
		}
		if strings.EqualFold(s.State, "working") {
			n++
		}
	}
	return n
}

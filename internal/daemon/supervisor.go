package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/daemon/providers"
)

const (
	defaultSwitchOutThresholdPct = 5.0
	defaultShellWaitTimeout      = 4 * time.Second
	defaultShellPollInterval     = 150 * time.Millisecond
	defaultExitGraceDelay        = 2 * time.Second
)

// Supervisor orchestrates turn-boundary auto-swap and opt-in cross-provider
// failover directly over herdr-core (`hc`) PTYs without nested double-PTYs.
type Supervisor struct {
	hc                HCClient
	registry          *providers.Registry
	gov               *Governor
	handoff           *HandoffEngine
	dryRun            bool
	now               func() time.Time
	onEvent           func(Event)
	shellWaitTimeout  time.Duration
	shellPollInterval time.Duration
	exitGraceDelay    time.Duration

	mu            sync.Mutex
	thresholdPct  float64
	lastActionAt  string
	lastAction    string
	activeActions map[string]bool // terminalID -> swap in progress
}

func NewSupervisor(hc HCClient, registry *providers.Registry, gov *Governor, handoff *HandoffEngine, dryRun bool) *Supervisor {
	return &Supervisor{
		hc:                hc,
		registry:          registry,
		gov:               gov,
		handoff:           handoff,
		dryRun:            dryRun,
		now:               time.Now,
		shellWaitTimeout:  defaultShellWaitTimeout,
		shellPollInterval: defaultShellPollInterval,
		exitGraceDelay:    defaultExitGraceDelay,
		thresholdPct:      defaultSwitchOutThresholdPct,
		activeActions:     map[string]bool{},
	}
}

func (s *Supervisor) SetEventSink(fn func(Event)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onEvent = fn
}

func (s *Supervisor) emit(kind string, data any) {
	s.mu.Lock()
	fn := s.onEvent
	s.mu.Unlock()
	if fn != nil {
		fn(Event{Type: kind, Data: data})
	}
}

func (s *Supervisor) recordAction(desc string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastActionAt = s.now().UTC().Format(time.RFC3339)
	s.lastAction = desc
}

func (s *Supervisor) Summary(globalAgyEnabled bool, fleet []FleetSession) AutoSwapSummary {
	supervised := 0
	for _, f := range fleet {
		if f.AutoSwap {
			supervised++
		}
	}
	s.mu.Lock()
	lastAt := s.lastActionAt
	lastAct := s.lastAction
	s.mu.Unlock()
	return AutoSwapSummary{
		GlobalAgyEnabled: globalAgyEnabled,
		SupervisorActive: s.hc != nil && s.hc.Available(),
		SupervisedPanes:  supervised,
		DryRun:           s.dryRun,
		LastActionAt:     lastAt,
		LastAction:       lastAct,
	}
}

// MergeFleet combines live herdr-core terminals (with labels + OSC 7501 state)
// with local process telemetry (RSS MB, CPU%, swap counts).
func (s *Supervisor) MergeFleet(ctx context.Context, local []FleetSession) []FleetSession {
	fleet, _ := s.MergeFleetWithTerms(ctx, local)
	return fleet
}

// MergeFleetWithTerms is like MergeFleet but also returns the fetched
// HCTerminal slice so a poll tick can reuse it in EvaluateOnceWithTerminals.
func (s *Supervisor) MergeFleetWithTerms(ctx context.Context, local []FleetSession) ([]FleetSession, []HCTerminal) {
	if s.hc == nil || !s.hc.Available() {
		return local, nil
	}
	terms, err := s.hc.ListTerminals(ctx)
	if err != nil {
		return local, nil
	}
	localByPID := make(map[int]FleetSession, len(local))
	usedPID := make(map[int]bool, len(local))
	for _, ls := range local {
		if ls.PID > 0 {
			localByPID[ls.PID] = ls
		}
	}

	out := make([]FleetSession, 0, len(terms)+len(local))
	for _, term := range terms {
		provider := inferTerminalProvider(term)
		if provider == "" {
			continue
		}
		cwd := term.EffectiveCWD()
		proj := ""
		if cwd != "" {
			proj = filepath.Base(filepath.Clean(cwd))
		}
		state := normalizeTerminalState(term)
		fs := FleetSession{
			TerminalID:    term.EffectiveID(),
			PID:           term.EffectivePID(),
			Provider:      provider,
			Account:       strings.TrimSpace(term.Labels["herdr.account"]),
			AccountScope:  strings.TrimSpace(term.Labels["herdr.account_scope"]),
			SessionID:     strings.TrimSpace(term.Labels["agent.session"]),
			CWD:           cwd,
			Project:       proj,
			State:         state,
			AutoSwap:      isAutoSwapLabelOn(term.Labels["herdr.auto_swap"]),
			FailoverChain: parseFailoverChain(term.Labels["herdr.failover_chain"]),
			Labels:        term.Labels,
		}
		matchedPID, ls, ok := matchLocalSessionByPID(localByPID, term)
		if ok {
			usedPID[matchedPID] = true
			fs.PID = matchedPID
			fs.RSSMB = ls.RSSMB
			fs.CPUPct = ls.CPUPct
			fs.SwapCount = ls.SwapCount
			if fs.Account == "" {
				fs.Account = ls.Account
			}
		}
		out = append(out, fs)
	}
	for _, ls := range local {
		if ls.PID > 0 && usedPID[ls.PID] {
			continue
		}
		out = append(out, ls)
	}
	return out, terms
}

// TogglePaneAutoSwap stamps `herdr.auto_swap` (and optional `herdr.failover_chain`)
// on a live terminal pane via `hc label` — instant toggle with zero restart!
func (s *Supervisor) TogglePaneAutoSwap(ctx context.Context, req AutoSwapRequest) error {
	if s.hc == nil || !s.hc.Available() {
		return errors.New("herdr-core (hc) is unavailable")
	}
	tid, err := providers.ValidateCLIArg("terminal_id", req.TerminalID, true)
	if err != nil {
		return errors.New("terminal_id is required and must be valid for pane-scoped auto-swap toggle")
	}
	val := "off"
	if req.Enabled {
		val = "on"
	}
	labels := map[string]string{"herdr.auto_swap": val}
	if len(req.FailoverChain) > 0 {
		cleaned := make([]string, 0, len(req.FailoverChain))
		for _, p := range req.FailoverChain {
			if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
				if err := providers.RejectControlChars("failover_chain", p); err != nil {
					return err
				}
				cleaned = append(cleaned, p)
			}
		}
		labels["herdr.failover_chain"] = strings.Join(cleaned, ",")
	}
	if err := s.hc.SetLabels(ctx, tid, labels); err != nil {
		return err
	}
	s.recordAction(fmt.Sprintf("pane %s auto_swap=%s", tid, val))
	return nil
}

// ExecuteHandoff generates/uses a redacted `task-brain.handoff.v5` brief and
// performs in-place, split, or new-tab handoff across accounts or providers.
func (s *Supervisor) ExecuteHandoff(ctx context.Context, req HandoffRequest) (HandoffResult, error) {
	if tid := strings.TrimSpace(req.TerminalID); tid != "" && !req.DryRun && !s.dryRun {
		if !s.beginPaneAction(tid) {
			return HandoffResult{}, fmt.Errorf("handoff already in progress for terminal %s", tid)
		}
		defer s.endPaneAction(tid)
	}
	return s.executeHandoffLocked(ctx, req)
}

func (s *Supervisor) executeHandoffLocked(ctx context.Context, req HandoffRequest) (HandoffResult, error) {
	targetProvider := strings.ToLower(strings.TrimSpace(req.TargetProvider))
	if targetProvider == "" {
		return HandoffResult{}, errors.New("target_provider is required")
	}
	placement := strings.ToLower(strings.TrimSpace(req.Placement))
	if placement == "" {
		placement = "in-place"
	}
	if placement != "in-place" && placement != "split" && placement != "tab" {
		return HandoffResult{}, fmt.Errorf("invalid placement %q (use in-place, split, or tab)", placement)
	}

	adapter, ok := s.registry.Get(targetProvider)
	if !ok {
		return HandoffResult{}, fmt.Errorf("%w: %s", providers.ErrProviderNotFound, targetProvider)
	}

	cwd, sourceProvider, terminalTail := s.resolveHandoffSource(ctx, req)
	handoffFile, err := s.ensureHandoffBrief(cwd, sourceProvider, targetProvider, req.HandoffFile, req.Goal, terminalTail)
	if err != nil {
		return HandoffResult{}, err
	}
	targetAccount := resolveHandoffTargetAccount(ctx, adapter, req.TargetAccount)
	if validateErr := providers.RejectControlChars("target_account", targetAccount); validateErr != nil {
		return HandoffResult{}, validateErr
	}

	prompt := fmt.Sprintf("Read %s immediately and continue the active task from current workspace state without repeating completed work.", handoffFile)
	argv, env, err := buildProviderHandoffArgv(adapter, targetProvider, targetAccount, prompt)
	if err != nil {
		return HandoffResult{}, err
	}

	res := HandoffResult{
		Executed:       false,
		Placement:      placement,
		HandoffFile:    handoffFile,
		SourceProvider: sourceProvider,
		TargetProvider: targetProvider,
		TargetAccount:  targetAccount,
		LaunchArgv:     argv,
		LaunchEnv:      env,
	}
	if req.DryRun || s.dryRun {
		res.Warnings = append(res.Warnings, "dry_run: handoff brief written, launch not executed")
		return res, nil
	}

	if s.hc == nil || !s.hc.Available() {
		res.Warnings = append(res.Warnings, "hc unavailable: returning launch_argv for caller execution")
		return res, nil
	}

	inPlace := placement == "in-place" && req.TerminalID != ""
	launchLine := ""
	if inPlace {
		// Close the running agent before anything shared changes: if it does not
		// exit, the pane and the active account both stay as they were.
		launchLine, err = formatCheckedShellCommand(withLaunchEnv(argv, env))
		if err != nil {
			return res, err
		}
		if err := s.returnPaneToShell(ctx, req.TerminalID); err != nil {
			return res, err
		}
	}

	globalSwap := isGlobalProviderAccount(targetProvider, targetAccount)
	// For global-singleton providers (agy / non-env gemini OAuth), switch global account first.
	if globalSwap && targetAccount != "" {
		swapRes, swapErr := adapter.Swap(ctx, providers.SwapRequest{
			Provider:     targetProvider,
			Account:      targetAccount,
			Mode:         "global",
			NoRestartIDE: true,
			Automated:    true,
		})
		if swapErr != nil {
			res.Warnings = append(res.Warnings, "global swap failed: "+swapErr.Error())
			return res, swapErr
		} else if len(swapRes.Warnings) > 0 {
			res.Warnings = append(res.Warnings, swapRes.Warnings...)
		}
	}

	return s.dispatchHandoff(ctx, req, cwd, sourceProvider, launchLine, globalSwap, res)
}

func (s *Supervisor) resolveHandoffSource(ctx context.Context, req HandoffRequest) (cwd, sourceProvider, terminalTail string) {
	cwd = strings.TrimSpace(req.CWD)
	sourceProvider = strings.TrimSpace(req.SourceProvider)
	if req.TerminalID != "" && s.hc != nil && s.hc.Available() {
		if term, err := s.hc.GetTerminal(ctx, req.TerminalID); err == nil {
			if cwd == "" {
				cwd = term.EffectiveCWD()
			}
			if sourceProvider == "" {
				sourceProvider = inferTerminalProvider(term)
			}
		}
		if tail, err := s.hc.Read(ctx, req.TerminalID, 40); err == nil {
			terminalTail = tail
		}
	}
	if cwd == "" {
		cwd = "."
	}
	return cwd, sourceProvider, terminalTail
}

func (s *Supervisor) ensureHandoffBrief(cwd, sourceProvider, targetProvider, existingFile, goal, terminalTail string) (string, error) {
	handoffFile := strings.TrimSpace(existingFile)
	if handoffFile != "" {
		if err := providers.RejectControlChars("handoff_file", handoffFile); err != nil {
			return "", err
		}
		if s.handoff != nil {
			return s.handoff.ValidateHandoffFile(handoffFile)
		}
		info, err := os.Lstat(handoffFile)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", errors.New("invalid handoff_file: must be a regular non-symlink file")
		}
		return handoffFile, nil
	}
	if s.handoff == nil {
		return "", nil
	}
	written, err := s.handoff.WriteBrief(cwd, sourceProvider, targetProvider, goal, terminalTail)
	if err != nil {
		return "", fmt.Errorf("write handoff brief: %w", err)
	}
	return written, nil
}

func resolveHandoffTargetAccount(ctx context.Context, adapter providers.ProviderAdapter, requested string) string {
	targetAccount := strings.TrimSpace(requested)
	if targetAccount == "" || strings.EqualFold(targetAccount, "best") {
		if snap, err := adapter.Snapshot(ctx); err == nil && snap.RecommendedID != "" {
			targetAccount = snap.RecommendedID
		}
	}
	return targetAccount
}

func isGlobalProviderAccount(provider, account string) bool {
	switch provider {
	case "agy":
		return true
	case "gemini":
		acc := strings.ToLower(strings.TrimSpace(account))
		return !strings.HasPrefix(acc, "env:") && !strings.HasPrefix(acc, "profile:")
	default:
		return false
	}
}

func (s *Supervisor) dispatchHandoff(
	ctx context.Context,
	req HandoffRequest,
	cwd, sourceProvider, launchLine string,
	globalSwap bool,
	res HandoffResult,
) (HandoffResult, error) {
	scope := "isolated"
	if globalSwap {
		scope = "global"
	}
	handoffFrom := sourceProvider
	if handoffFrom == "" {
		handoffFrom = "unknown"
	}
	labels := map[string]string{
		"herdr.provider":      res.TargetProvider,
		"herdr.account":       res.TargetAccount,
		"herdr.account_scope": scope,
		"herdr.handoff_from":  fmt.Sprintf("%s->%s", handoffFrom, res.TargetProvider),
	}

	if launchLine != "" {
		if err := s.hc.SetLabels(ctx, req.TerminalID, labels); err != nil {
			return res, err
		}
		if err := s.hc.Send(ctx, req.TerminalID, launchLine); err != nil {
			return res, err
		}
		res.Executed = true
		res.TerminalID = req.TerminalID
		s.recordAction(fmt.Sprintf("handoff %s -> %s (%s) in-place on %s", handoffFrom, res.TargetProvider, res.TargetAccount, req.TerminalID))
		s.emit("swap_event", res)
		return res, nil
	}

	termID, err := s.hc.RunBackground(ctx, cwd, withLaunchEnv(res.LaunchArgv, res.LaunchEnv), labels)
	if err != nil {
		return res, err
	}
	res.Executed = true
	res.TerminalID = termID
	s.recordAction(fmt.Sprintf("handoff %s -> %s (%s) %s", handoffFrom, res.TargetProvider, res.TargetAccount, res.Placement))
	s.emit("swap_event", res)
	return res, nil
}

// returnPaneToShell closes the agent running in terminalID and waits until its
// persistent shell is idle, so the launch command is never typed into an agent.
func (s *Supervisor) returnPaneToShell(ctx context.Context, terminalID string) error {
	term, err := s.hc.GetTerminal(ctx, terminalID)
	if err != nil {
		return fmt.Errorf("inspect terminal %s: %w", terminalID, err)
	}
	if term.IsIdleShell() {
		return nil
	}
	// hc send submits Enter automatically; omit trailing "\n" to avoid double-submit.
	if err := s.hc.Send(ctx, terminalID, "/exit"); err != nil {
		return fmt.Errorf("ask the agent in terminal %s to exit: %w", terminalID, err)
	}
	if s.exitGraceDelay > 0 {
		timer := time.NewTimer(s.exitGraceDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	if termAfter, err := s.hc.GetTerminal(ctx, terminalID); err != nil || !termAfter.IsIdleShell() {
		_ = s.hc.Interrupt(ctx, terminalID)
	}
	return s.waitForIdleShell(ctx, terminalID)
}

func (s *Supervisor) waitForIdleShell(ctx context.Context, terminalID string) error {
	timeout := s.shellWaitTimeout
	if timeout <= 0 {
		timeout = defaultShellWaitTimeout
	}
	interval := s.shellPollInterval
	if interval <= 0 {
		interval = defaultShellPollInterval
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		if term, err := s.hc.GetTerminal(ctx, terminalID); err == nil && term.IsIdleShell() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			if term, err := s.hc.GetTerminal(ctx, terminalID); err == nil && term.IsIdleShell() {
				return nil
			}
			return fmt.Errorf("timed out waiting for terminal %s to return to idle shell", terminalID)
		case <-ticker.C:
		}
	}
}

// EvaluateOnce inspects all herdr.auto_swap=on panes at turn boundaries and
// triggers either Sticky+Fill-First same-provider swap OR opt-in cross-provider
// failover (via herdr.failover_chain) when the current provider is exhausted.
func (s *Supervisor) EvaluateOnce(ctx context.Context, snap Snapshot) []HandoffResult {
	return s.EvaluateOnceWithTerminals(ctx, snap, nil)
}

// EvaluateOnceWithTerminals runs EvaluateOnce reusing pre-fetched terminals
// when provided (avoiding duplicate hc ls / hc get subprocesses per poll tick).
func (s *Supervisor) EvaluateOnceWithTerminals(ctx context.Context, snap Snapshot, terms []HCTerminal) []HandoffResult {
	if s.hc == nil || !s.hc.Available() {
		return nil
	}
	if snap.Breaker.HostOpen {
		return nil // Host-wide fail-closed halt (e.g. ToS / VERIFY)
	}
	byProvider := make(map[string]providers.ProviderSnapshot, len(snap.Providers))
	for _, p := range snap.Providers {
		byProvider[strings.ToLower(p.ID)] = p
	}

	if terms == nil {
		var err error
		terms, err = s.hc.ListTerminals(ctx)
		if err != nil {
			return nil
		}
	}

	var results []HandoffResult
	for _, term := range terms {
		if !isAutoSwapLabelOn(term.Labels["herdr.auto_swap"]) {
			continue
		}
		if !term.IsTurnBoundary() {
			continue // Never interrupt an active mid-turn stream!
		}
		tid := term.EffectiveID()
		if !s.beginPaneAction(tid) {
			continue
		}
		res, acted := s.evaluatePane(ctx, term, byProvider, snap.Breaker, snap.MemoryBudget)
		s.endPaneAction(tid)
		if acted {
			results = append(results, res)
			if isGlobalProviderAccount(res.TargetProvider, res.TargetAccount) {
				if adapter, ok := s.registry.Get(res.TargetProvider); ok {
					if updated, err := adapter.Snapshot(ctx); err == nil {
						byProvider[strings.ToLower(res.TargetProvider)] = updated
					}
				}
			}
		}
	}
	return results
}

func (s *Supervisor) evaluatePane(
	ctx context.Context,
	term HCTerminal,
	byProvider map[string]providers.ProviderSnapshot,
	breaker BreakerState,
	memBudget MemoryBudget,
) (HandoffResult, bool) {
	curProvider := inferTerminalProvider(term)
	if curProvider == "" {
		return HandoffResult{}, false
	}
	ps, ok := byProvider[curProvider]
	if !ok {
		return HandoffResult{}, false
	}
	provBreaker := breaker.ByProvider[curProvider]
	curAcct := strings.TrimSpace(term.Labels["herdr.account"])
	if curAcct == "" {
		curAcct = ps.ActiveAccount
	}

	if breaker.HostOpen || (s.gov != nil && s.gov.State().HostOpen) {
		return HandoffResult{}, false
	}
	threshold := s.thresholdPct
	if ps.SwitchOutPct != nil {
		threshold = *ps.SwitchOutPct
	}
	needsSwap, exhaustedProvider := paneNeedsSwap(ps, curAcct, provBreaker.Open, threshold)
	if ps.BreakerOpen && s.gov != nil {
		reason := ps.BreakerReason
		if reason == "" {
			reason = "provider breaker open"
		}
		if isGlobalProviderAccount(curProvider, curAcct) {
			s.gov.TripHost(reason)
			return HandoffResult{}, false
		}
		s.gov.TripProvider(curProvider, reason)
		provBreaker.Open = true
	}
	if !needsSwap {
		if curAcct != "" {
			for _, acc := range ps.Accounts {
				if (strings.EqualFold(acc.ID, curAcct) || strings.EqualFold(acc.Alias, curAcct)) &&
					(acc.Health == providers.HealthSuspended || acc.Health == providers.HealthVerify) {
					if s.gov != nil {
						reason := fmt.Sprintf("%s active account %s requires halt (%s)", curProvider, curAcct, acc.Health)
						if isGlobalProviderAccount(curProvider, curAcct) {
							s.gov.TripHost(reason)
						} else {
							s.gov.TripProvider(curProvider, reason)
						}
					}
					break
				}
			}
		}
		return HandoffResult{}, false
	}
	if s.gov != nil {
		if err := s.gov.CheckMemoryAndWaveBudget(memBudget); err != nil {
			return HandoffResult{}, false
		}
	}

	// 1. Try same-provider Sticky + Fill-First switch if provider isn't exhausted/broken.
	if !exhaustedProvider && !provBreaker.Open {
		nextAcct := bestAlternativeAccount(ps, curAcct, threshold)
		if nextAcct != "" {
			res, err := s.executeHandoffLocked(ctx, HandoffRequest{
				TerminalID:     term.EffectiveID(),
				CWD:            term.EffectiveCWD(),
				SourceProvider: curProvider,
				TargetProvider: curProvider,
				TargetAccount:  nextAcct,
				Placement:      "in-place",
			})
			return res, err == nil
		}
	}

	// 2. Opt-in Automated Cross-Provider Failover via `herdr.failover_chain`.
	chain := parseFailoverChain(term.Labels["herdr.failover_chain"])
	for _, nextProv := range chain {
		if nextProv == curProvider {
			continue
		}
		if breaker.ByProvider[nextProv].Open {
			continue
		}
		cand, exists := byProvider[nextProv]
		if !exists || !cand.Available || cand.RecommendedID == "" || (cand.ID == "agy" && cand.Stale) {
			continue
		}
		if !hasHealthyAccountAbove(cand, s.thresholdPct) {
			continue
		}
		res, err := s.executeHandoffLocked(ctx, HandoffRequest{
			TerminalID:     term.EffectiveID(),
			CWD:            term.EffectiveCWD(),
			SourceProvider: curProvider,
			TargetProvider: nextProv,
			TargetAccount:  cand.RecommendedID,
			Placement:      "in-place",
		})
		return res, err == nil
	}
	return HandoffResult{}, false
}

func (s *Supervisor) beginPaneAction(tid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeActions[tid] {
		return false
	}
	s.activeActions[tid] = true
	return true
}

func (s *Supervisor) endPaneAction(tid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.activeActions, tid)
}

func paneNeedsSwap(ps providers.ProviderSnapshot, curAcct string, breakerOpen bool, thresholdPct float64) (needsSwap, providerExhausted bool) {
	if breakerOpen || ps.BreakerOpen {
		return true, true
	}
	if ps.ID == "agy" && ps.Stale {
		return false, false
	}
	if ps.SwitchOutPct != nil {
		thresholdPct = *ps.SwitchOutPct
		if thresholdPct <= 0 {
			return false, false
		}
	}
	var curRem *float64
	matched := false
	for _, acc := range ps.Accounts {
		if strings.EqualFold(acc.ID, curAcct) || strings.EqualFold(acc.Alias, curAcct) {
			matched = true
			if acc.Health == providers.HealthSuspended || acc.Health == providers.HealthVerify {
				return false, true
			}
			if ps.ID == "agy" && acc.Stale && acc.Eligible {
				return false, false
			}
			curRem = acc.RemainingPct
			if !acc.Eligible || acc.Health == providers.HealthLimited || acc.Health == providers.HealthReauth {
				needsSwap = true
			}
			break
		}
	}
	if !matched && curAcct == "" {
		curRem = ps.RemainingPct
	}
	if curRem != nil && *curRem <= thresholdPct {
		needsSwap = true
	}
	if !needsSwap {
		return false, false
	}
	return true, !hasHealthyAccountAbove(ps, thresholdPct)
}

func hasHealthyAccountAbove(ps providers.ProviderSnapshot, floor float64) bool {
	for _, acc := range ps.Accounts {
		if acc.SkipRecommendation || !acc.Eligible || acc.Protected || acc.Disabled ||
			acc.Health == providers.HealthSuspended || acc.Health == providers.HealthVerify || acc.Health == providers.HealthReauth {
			continue
		}
		if acc.RemainingPct == nil || *acc.RemainingPct > floor {
			return true
		}
	}
	return false
}

func bestAlternativeAccount(ps providers.ProviderSnapshot, curAcct string, floor float64) string {
	filtered := make([]providers.AccountSnapshot, 0, len(ps.Accounts))
	for _, acc := range ps.Accounts {
		if strings.EqualFold(acc.ID, curAcct) || strings.EqualFold(acc.Alias, curAcct) {
			continue
		}
		if acc.SkipRecommendation || !acc.Eligible || acc.Health == providers.HealthSuspended || acc.Health == providers.HealthVerify || acc.Health == providers.HealthReauth {
			continue
		}
		if acc.RemainingPct != nil && *acc.RemainingPct <= floor {
			continue
		}
		acc.Active = false
		filtered = append(filtered, acc)
	}
	return providers.RecommendStickyFillFirst(filtered, floor)
}

func buildProviderHandoffArgv(adapter providers.ProviderAdapter, providerID, account, prompt string) ([]string, map[string]string, error) {
	switch providerID {
	case "agy":
		// Mutual-exclusion with ~/.local/bin/agy wrapper: never stack double-PTY!
		return adapter.BuildIsolatedLaunch(account, []string{"-i", prompt})
	case "claude":
		if account != "" {
			return adapter.BuildIsolatedLaunch(account, []string{"--", prompt})
		}
		return []string{"claude", "--", prompt}, nil, nil
	case "codex":
		if account != "" {
			return adapter.BuildIsolatedLaunch(account, []string{"--", prompt})
		}
		return []string{"codex", "--", prompt}, nil, nil
	case "gemini":
		return adapter.BuildIsolatedLaunch(account, []string{"-i", prompt})
	default:
		return adapter.BuildIsolatedLaunch(account, []string{"--", prompt})
	}
}

func matchLocalSessionByPID(localByPID map[int]FleetSession, term HCTerminal) (int, FleetSession, bool) {
	if term.Foreground.PID > 0 {
		if ls, ok := localByPID[term.Foreground.PID]; ok {
			return term.Foreground.PID, ls, true
		}
	}
	if term.PID > 0 {
		if ls, ok := localByPID[term.PID]; ok {
			return term.PID, ls, true
		}
	}
	return 0, FleetSession{}, false
}

func inferTerminalProvider(term HCTerminal) string {
	for _, key := range []string{"herdr.provider", "agent.kind"} {
		if v := strings.ToLower(strings.TrimSpace(term.Labels[key])); v != "" {
			return normalizeProviderName(v)
		}
	}
	if app := strings.ToLower(strings.TrimSpace(term.Status.App)); app != "" {
		return normalizeProviderName(app)
	}
	if fg := strings.ToLower(strings.TrimSpace(term.Foreground.Name)); fg != "" {
		return normalizeProviderName(fg)
	}
	if ag := strings.ToLower(strings.TrimSpace(term.Agent)); ag != "" {
		return normalizeProviderName(ag)
	}
	return ""
}

func normalizeProviderName(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "agy", "antigravity", "agy-swap":
		return "agy"
	case "claude", "claude-code", "cswap":
		return "claude"
	case "codex":
		return "codex"
	case "gemini", "gemini-cli":
		return "gemini"
	case "kimi", "kimi-code":
		return "kimi"
	case "opencode":
		return "opencode"
	default:
		return ""
	}
}

func normalizeTerminalState(term HCTerminal) string {
	st := strings.ToLower(strings.TrimSpace(term.Status.State))
	if st != "" {
		return st
	}
	if term.IsIdleShell() {
		return "idle"
	}
	return "active"
}

func isAutoSwapLabelOn(val string) bool {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "on", "true", "1", "yes":
		return true
	default:
		return false
	}
}

func parseFailoverChain(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if norm := normalizeProviderName(p); norm != "" {
			out = append(out, norm)
		}
	}
	return out
}

func withLaunchEnv(argv []string, env map[string]string) []string {
	if len(env) == 0 {
		return argv
	}
	merged := make(map[string]string, len(env))
	rest := argv
	if len(argv) > 0 && (argv[0] == "env" || filepath.Base(argv[0]) == "env") {
		i := 1
		for i < len(argv) {
			if eq := strings.IndexByte(argv[i], '='); eq > 0 {
				k := argv[i][:eq]
				v := argv[i][eq+1:]
				if providers.ValidateEnvKey(k) && providers.RejectControlChars("env value", v) == nil {
					merged[k] = v
				}
				i++
				continue
			}
			break
		}
		rest = argv[i:]
	}
	for k, v := range env {
		if providers.ValidateEnvKey(k) && providers.RejectControlChars("env value", v) == nil {
			merged[k] = v
		}
	}
	if len(merged) == 0 {
		return argv
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, 1+len(keys)+len(rest))
	out = append(out, "env")
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	out = append(out, rest...)
	return out
}

func formatCheckedShellCommand(argv []string) (string, error) {
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		if err := providers.RejectControlChars("launch argv", arg); err != nil {
			return "", err
		}
		quoted[i] = shQuote(arg)
	}
	return strings.Join(quoted, " "), nil
}

func shQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(s); i++ {
		if !isShellSafeByte(s[i]) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// isShellSafeByte reports whether c can appear unquoted in a POSIX shell word.
func isShellSafeByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '/' || c == '.' || c == '_' || c == '-' || c == '=' || c == ':'
}

package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/daemon"
	"github.com/aklkbqx/agy-swap/v3/internal/daemon/providers"
	"github.com/aklkbqx/agy-swap/v3/internal/termsig"
)

type serveOptions struct {
	Help         bool
	Plist        bool
	Host         string
	Port         int
	PollInterval time.Duration
	DryRun       bool
}

func parseServeArgs(argv []string) (serveOptions, error) {
	argv = expandFlagEquals(argv)
	opts := serveOptions{
		Host:         "127.0.0.1",
		Port:         daemon.DefaultPort,
		PollInterval: time.Duration(daemon.DefaultPollInterval) * time.Second,
	}
	if envPort := strings.TrimSpace(os.Getenv("AGY_SWAPD_PORT")); envPort != "" {
		if p, err := strconv.Atoi(envPort); err == nil && p > 0 && p <= 65535 {
			opts.Port = p
		}
	}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		take := func() (string, error) {
			if i+1 >= len(argv) {
				return "", fmt.Errorf("%s requires a value", arg)
			}
			i++
			return argv[i], nil
		}
		switch arg {
		case "-h", "--help":
			opts.Help = true
		case "plist":
			opts.Plist = true
		case "--dry-run":
			opts.DryRun = true
		case "--host":
			v, err := take()
			if err != nil {
				return opts, err
			}
			opts.Host = v
		case "--port":
			v, err := take()
			if err != nil {
				return opts, err
			}
			p, err := strconv.Atoi(v)
			if err != nil || p < 0 || p > 65535 {
				return opts, fmt.Errorf("invalid port %q (must be 0..65535)", v)
			}
			opts.Port = p
		case "--poll-interval":
			v, err := take()
			if err != nil {
				return opts, err
			}
			d, err := time.ParseDuration(v)
			if err != nil || d < time.Second || d > time.Hour {
				return opts, errors.New("poll-interval must be between 1s and 1h")
			}
			opts.PollInterval = d
		default:
			return opts, fmt.Errorf("unknown serve option %q", arg)
		}
	}
	return opts, nil
}

// cmdServe runs the loopback-only unified multi-provider daemon (`agy-swap serve`)
// or prints the macOS LaunchAgent plist (`agy-swap serve plist`).
func (a *Application) cmdServe(ctx context.Context, argv []string) int {
	opts, err := parseServeArgs(argv)
	if err != nil {
		fmt.Fprintf(a.Err, "agy-swap: serve: %v\n", err)
		return 2
	}
	if opts.Help {
		fmt.Fprintln(a.Out, `usage: agy-swap serve [--host 127.0.0.1] [--port 37919] [--poll-interval 15s] [--dry-run]
       agy-swap serve plist [--port 37919]

Run the loopback-only unified multi-provider swap daemon (HTTP + WebSocket)
and herdr-core (hc) turn-boundary supervisor.`)
		return 0
	}
	if opts.Plist {
		exe, _ := os.Executable()
		fmt.Fprint(a.Out, daemon.GenerateLaunchAgentPlist(exe, a.paths.Home, opts.Port))
		return 0
	}

	srv, err := a.newDaemonServer(opts)
	if err != nil {
		fmt.Fprintf(a.Err, "agy-swap: serve: %v\n", err)
		return 1
	}

	runCtx, stop := signal.NotifyContext(ctx, termsig.Terminate(os.Interrupt)...)
	defer stop()

	info, err := srv.Start(runCtx)
	if err != nil {
		fmt.Fprintf(a.Err, "agy-swap: serve: %v\n", err)
		return 1
	}
	fmt.Fprintf(a.Out, "agy-swapd listening on http://%s:%d (pid=%d, dry_run=%v)\n", info.Host, info.Port, info.PID, opts.DryRun)

	<-runCtx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	return 0
}

func (a *Application) newDaemonServer(opts serveOptions) (*daemon.Server, error) {
	bridge := &appAgyBridge{app: a}
	runner := providers.OSCommandRunner{}
	reg := providers.DefaultRegistry(bridge, a.paths.Home, a.paths.ConfigDir, runner)
	return daemon.NewServer(daemon.ServerConfig{
		Host:         opts.Host,
		Port:         opts.Port,
		Version:      a.displayVersion(),
		HomeDir:      a.paths.Home,
		ConfigDir:    a.paths.ConfigDir,
		PollInterval: opts.PollInterval,
		DryRun:       opts.DryRun,
		Registry:     reg,
		HC:           daemon.NewExecHCClient("", runner),
		Telemetry:    bridge,
		OnTrace: func(stage, event, account, target, outcome string, durationMs int64, data map[string]any) {
			a.traceJournal(stage, event, account, target, outcome, 0, durationMs, data)
		},
	})
}

// appAgyBridge adapts Application's native Store, Credentials, QuotaService,
// AutoSwapState, sessions, and Doctor checks directly into internal/daemon
// without duplicating OAuth/keychain logic or exposing secrets.
type appAgyBridge struct {
	app *Application
}

func (b *appAgyBridge) Snapshot(ctx context.Context, refresh bool) (providers.ProviderSnapshot, error) {
	a := b.app
	accounts, err := a.store.Load(true)
	if err != nil {
		return providers.ProviderSnapshot{}, err
	}
	settings, _ := a.loadSettings()
	var warnings []string
	if refresh && accounts.Len() > 0 {
		a.applyQuotaSettings(settings)
		for email, failure := range a.quota.Refresh(ctx, accounts, true, nil) {
			warnings = append(warnings, email+": "+failure)
		}
	}
	active := a.activeEmail(ctx, accounts, a.credentials.Current(ctx))
	aliasByEmail := a.aliasMapByEmail(settings)
	state := a.loadAutoSwapState()
	now := a.renderTime()

	snap := providers.ProviderSnapshot{
		ID:        "agy",
		Name:      "Antigravity",
		Available: true,
		Capabilities: providers.ProviderCapabilities{
			SwapScope:              providers.ScopeGlobal,
			SupportsAutoSwap:       true,
			SupportsQuotaRefresh:   true,
			SupportsDoctor:         true,
			SupportsIsolatedLaunch: false,
			PreferBoundarySwap:     true,
			SharedAuthWith:         []string{"gemini"},
		},
		Health:          providers.HealthUnknown,
		BreakerOpen:     state.CircuitOpen,
		BreakerReason:   state.CircuitReason,
		AutoSwapEnabled: settings.AutoSwap.Enabled,
		Accounts:        make([]providers.AccountSnapshot, 0, accounts.Len()),
		Warnings:        warnings,
		ObservedAt:      now.UTC().Format(time.RFC3339),
	}

	for i, email := range orderedAccountEmails(accounts) {
		acc := accounts.ByEmail[email]
		alias := aliasByEmail[strings.ToLower(email)]
		elig, isIneligible := accountEligibility(acc)
		suspended := accountIsSuspended(acc)
		reauth := isAccountReauthRequired(acc)
		tierInfo := resolveAccountTier(acc)
		paidVal := tierInfo.Paid

		entry := providers.AccountSnapshot{
			Provider:     "agy",
			ID:           email,
			Email:        email,
			Alias:        alias,
			Label:        providers.ShortEmailLabel(email, alias),
			Slot:         i + 1,
			Tier:         accountTierDisplayLabel(acc),
			Paid:         &paidVal,
			Trial:        tierInfo.Trial,
			Restricted:   catalogLooksRestricted(acc) || accountExcludesThirdParty(acc),
			ModelSummary: accountPositiveModelSummary(acc),
			Active:       strings.EqualFold(active, email),
			Protected:    accountIsProtected(acc),
			Eligible:     !isIneligible && !suspended && !reauth,
			Health:       providers.HealthUnknown,
		}
		qSnap := getMap(acc["quota_snapshot"])
		hasLimits := len(activeLimits(acc, now.UTC())) > 0
		if qSnap != nil || hasLimits {
			if qSnap != nil {
				entry.ObservedAt = getString(qSnap, "observed_at")
			}
			entry.Pools, entry.RemainingPct, entry.EarliestResetAt = buildDaemonPoolsForAccount(acc, now.UTC())
			if usablePct, ok := bestUsableSharedPoolRemainingPctAt(acc, now.UTC()); ok && (entry.RemainingPct == nil || *entry.RemainingPct > 0 || usablePct > 0) {
				u := usablePct
				entry.UsableRemainingPct = &u
			}
			entry.Health = providers.HealthFromRemaining(entry.RemainingPct)
		}
		switch {
		case suspended:
			entry.Health = providers.HealthSuspended
			entry.Warnings = append(entry.Warnings, "account suspended")
			if entry.Active && settings.AutoSwap.HaltOnTosViolation {
				snap.BreakerOpen = true
				if snap.BreakerReason == "" {
					snap.BreakerReason = "suspended account detected for active account: " + entry.ID
				}
			}
		case isIneligible && elig != nil:
			entry.Health = providers.HealthVerify
			entry.Warnings = append(entry.Warnings, "verification required")
			if entry.Active {
				snap.BreakerOpen = true
				if snap.BreakerReason == "" {
					snap.BreakerReason = "verification required for active account: " + entry.ID
				}
			}
		case reauth:
			entry.Health = providers.HealthReauth
			entry.Warnings = append(entry.Warnings, "reauth required")
		}
		if entry.Active {
			snap.ActiveAccount = entry.ID
			snap.ActiveLabel = entry.Label
			snap.RemainingPct = entry.RemainingPct
			snap.EarliestResetAt = entry.EarliestResetAt
			snap.Health = entry.Health
		}
		snap.Accounts = append(snap.Accounts, entry)
	}
	if snap.BreakerOpen {
		snap.Health = providers.HealthBreaker
	}
	snap.RecommendedID = providers.RecommendStickyFillFirst(snap.Accounts, float64(settings.Policy.MinRemainingPct))
	return snap, nil
}

func buildDaemonPoolsFromGroups(rawGroups []any) []providers.PoolSnapshot {
	var pools []providers.PoolSnapshot
	for _, rg := range rawGroups {
		g := getMap(rg)
		gid := getString(g, "id")
		gname := getString(g, "name")
		for _, rb := range getSlice(g["buckets"]) {
			b := getMap(rb)
			frac, ok := getFloat(b["remaining_fraction"])
			if !ok {
				continue
			}
			rem, used := providers.RemainingFromFraction(frac)
			win := getString(b, "window")
			id := firstString(b["id"], gid+"-"+win)
			label := strings.TrimSpace(gname + " " + getString(b, "name"))
			pools = append(pools, providers.PoolSnapshot{
				ID:           id,
				Label:        label,
				Window:       win,
				RemainingPct: providers.FloatPtr(rem),
				UsedPct:      providers.FloatPtr(used),
				ResetAt:      getString(b, "reset_at"),
			})
		}
	}
	return pools
}

func buildDaemonPoolsForAccount(acc Account, now time.Time) ([]providers.PoolSnapshot, *float64, string) {
	states := effectivePoolResetStates(acc, now)
	pools := make([]providers.PoolSnapshot, 0, len(states)+1)
	if len(states) > 0 {
		for _, st := range states {
			lim := st.Limiting
			expiredReset := !st.CooldownActive && !st.Paused && isPoolFractionUsedUp(lim.fraction) &&
				((st.LimitingWindow == "5h" && st.FiveHourResetPassed) ||
					(st.LimitingWindow == "weekly" && st.WeeklyResetPassed) ||
					(!st.FiveHour.present && !st.Weekly.present && !lim.resetAt.IsZero() && now.After(lim.resetAt.Add(quotaResetReboundSlack))))
			var remPtr, usedPtr *float64
			if !expiredReset {
				rem, used := providers.RemainingFromFraction(lim.fraction)
				remPtr = providers.FloatPtr(rem)
				usedPtr = providers.FloatPtr(used)
			}
			resetAt := ""
			if !lim.resetAt.IsZero() {
				resetAt = isoTime(lim.resetAt.UTC())
			}
			pools = append(pools, providers.PoolSnapshot{
				ID:           st.ID,
				Label:        st.Label,
				Window:       st.LimitingWindow,
				RemainingPct: remPtr,
				UsedPct:      usedPtr,
				ResetAt:      resetAt,
			})
		}
	} else {
		pools = buildDaemonPoolsFromGroups(quotaGroups(acc))
	}
	var snapObs time.Time
	if qSnap := getMap(acc["quota_snapshot"]); qSnap != nil {
		snapObs, _ = parseUTC(getString(qSnap, "observed_at"))
	}
	for _, al := range activeLimits(acc, now) {
		if isLogLimitSupersededByRawSnapshot(acc, al.Limit) {
			continue
		}
		limitObs, obsErr := parseUTC(getString(al.Limit, "observed_at"))
		isAuto429 := getString(al.Limit, "source") == cooldown429Source
		if len(states) > 0 && !isAuto429 && !snapObs.IsZero() && (obsErr != nil || limitObs.Before(snapObs)) {
			continue
		}
		fam := firstNonEmpty(getString(al.Limit, "family"), getString(al.Limit, "model"), "cooldown")
		covered := false
		for i := range pools {
			if poolInFamily(acc, pools[i].ID, fam) {
				if pools[i].RemainingPct == nil || *pools[i].RemainingPct > 0 {
					pools[i].RemainingPct = providers.FloatPtr(0)
					pools[i].UsedPct = providers.FloatPtr(100)
					pools[i].ResetAt = isoTime(now.Add(al.Remaining).UTC())
				}
				covered = true
			}
		}
		if !covered {
			pools = append(pools, providers.PoolSnapshot{
				ID:           fam,
				Label:        fam,
				Window:       "cooldown",
				RemainingPct: providers.FloatPtr(0),
				UsedPct:      providers.FloatPtr(100),
				ResetAt:      isoTime(now.Add(al.Remaining).UTC()),
			})
		}
	}
	remPct, earliestReset := providers.FinalizePools(pools)
	return pools, remPct, earliestReset
}

func (b *appAgyBridge) Switch(ctx context.Context, req providers.SwapRequest) (providers.SwapResult, error) {
	a := b.app
	if !req.DryRun {
		if lockPath := autoSwapLockPath(a.paths.ConfigDir); lockPath != "" {
			if ensurePrivateDir(filepath.Dir(lockPath)) == nil {
				if lock, lErr := acquireFileLock(lockPath); lErr == nil {
					defer func() { _ = lock.Close() }()
				}
			}
		}
	}
	accounts, err := a.store.Load(true)
	if err != nil {
		return providers.SwapResult{}, err
	}
	settings, _ := a.loadSettings()
	from := a.activeEmail(ctx, accounts, a.credentials.Current(ctx))
	target := strings.TrimSpace(req.Account)
	if target == "" || strings.EqualFold(target, "best") {
		snap, sErr := b.Snapshot(ctx, false)
		if sErr != nil {
			return providers.SwapResult{}, sErr
		}
		target = snap.RecommendedID
	}
	email, err := resolveConfiguredTarget(target, accounts, settings)
	if err != nil {
		return providers.SwapResult{}, err
	}
	if email == "" {
		return providers.SwapResult{}, fmt.Errorf("account %q not found", target)
	}
	acc := accounts.ByEmail[email]
	if isAccountReauthRequired(acc) {
		return providers.SwapResult{}, fmt.Errorf("account %s requires re-authentication", email)
	}
	if inelig, blocked := accountEligibility(acc); blocked && inelig != nil {
		return providers.SwapResult{}, fmt.Errorf("account %s is not eligible: %s", email, firstString(inelig.Reason, "blocked"))
	}
	token, tokenErr := a.accountToken(ctx, acc)
	if tokenErr != nil {
		return providers.SwapResult{}, tokenErr
	}
	reloadMode := ""
	if req.NoRestartIDE {
		reloadMode = "manual"
	}
	if !a.applyAccountWithModeManual(ctx, token, email, reloadMode, !req.Automated) {
		return providers.SwapResult{Provider: "agy", Mode: "global", From: from, To: email, Switched: false}, errors.New("credential apply failed")
	}
	if req.Automated {
		now := a.renderTime().UTC()
		st := a.loadAutoSwapState()
		ts := isoTime(now)
		st.LastSwapAt = ts
		st.LastSwapEmail = email
		st.LastSwapFamily = req.Family
		kept, _, _ := pruneRollingTimestamps(st.SwapTimestamps, now)
		kept = append(kept, ts)
		st.SwapTimestamps = kept
		a.saveAutoSwapState(st)
	}
	return providers.SwapResult{
		Provider:     "agy",
		Switched:     true,
		Mode:         "global",
		From:         from,
		To:           email,
		Reason:       "switched",
		BoundaryNote: "global ~/.gemini session updated (shared with gemini OAuth)",
	}, nil
}

func (b *appAgyBridge) ToggleAutoSwap(_ context.Context, enabled bool) error {
	_, err := b.app.store.UpdateSettings(func(s *AppSettings) error {
		s.AutoSwap.Enabled = enabled
		return nil
	})
	return err
}

func (b *appAgyBridge) ResetBreaker(_ context.Context) error {
	if lockPath := autoSwapLockPath(b.app.paths.ConfigDir); lockPath != "" {
		if ensurePrivateDir(filepath.Dir(lockPath)) == nil {
			if lock, err := acquireFileLock(lockPath); err == nil {
				defer func() { _ = lock.Close() }()
			}
		}
	}
	st := b.app.loadAutoSwapState()
	st.CircuitOpen = false
	st.CircuitReason = ""
	st.CircuitTrippedAt = ""
	st.ConsecutiveFailures = 0
	st.ConsecutiveZeroProgress = 0
	st.LastZeroProgressEmail = ""
	st.LastZeroProgressAt = ""
	st.AccountCooldowns = nil
	st.AccountZeroProgress = nil
	st.AccountLastZeroProgressAt = nil
	st.RecentTransitions = nil
	b.app.saveAutoSwapState(st)
	return nil
}

func (b *appAgyBridge) Doctor(ctx context.Context) []providers.DoctorCheck {
	checks, _ := b.app.collectDoctorChecks(ctx, false)
	out := make([]providers.DoctorCheck, 0, len(checks))
	for _, c := range checks {
		out = append(out, providers.DoctorCheck{
			Provider: "agy",
			Name:     c.Name,
			Status:   c.Status,
			Message:  c.Message,
		})
	}
	return out
}

func (b *appAgyBridge) LocalSessions(_ context.Context) ([]daemon.FleetSession, daemon.MemoryBudget) {
	sessions, _ := discoverLocalSessionsFunc(b.app.paths.Home)
	budget := probeLocalSessionBudgetFunc(parseMaxLocalSessionsEnv(), defaultMaxCompressorMB)
	out := make([]daemon.FleetSession, 0, len(sessions))
	for _, s := range sessions {
		out = append(out, daemon.FleetSession{
			PID:       s.PID,
			Provider:  "agy",
			Account:   s.Email,
			CWD:       s.CWD,
			Project:   s.Project,
			State:     s.State,
			AutoSwap:  s.AutoSwap,
			SwapCount: s.SwapCount,
			RSSMB:     s.RSSMB,
			CPUPct:    s.CPUPct,
		})
	}
	mb := daemon.MemoryBudget{
		Supported:        budget.Supported,
		AgySessions:      budget.AgySessions,
		ClaudeSessions:   budget.ClaudeSessions,
		TotalSessions:    budget.TotalSessions,
		MaxLocalSessions: budget.MaxLocalSessions,
		CompressorMB:     budget.CompressorMB,
		MaxCompressorMB:  budget.MaxCompressorMB,
		SwapUsedMB:       budget.SwapUsedMB,
		VMPressureLevel:  budget.VMPressureLevel,
		OverBudget:       budget.OverBudget,
		Reasons:          budget.Reasons,
	}
	return out, mb
}

func (b *appAgyBridge) HistoryAndForecast(_ context.Context, limit int) (any, any, error) {
	events, err := b.app.readHistory(limit)
	if err != nil {
		return nil, nil, err
	}
	accounts, accErr := b.app.store.Load(false)
	forecasts := make([]map[string]any, 0)
	if accErr == nil && accounts != nil {
		now := time.Now().UTC()
		for _, email := range accounts.Order {
			acc := accounts.ByEmail[email]
			rem, group, reset, known := snapshotMinimum(acc)
			if !known {
				continue
			}
			item := map[string]any{
				"provider":      "agy",
				"email":         email,
				"remaining_pct": rem,
				"group":         group,
			}
			if !reset.IsZero() && reset.After(now) {
				item["reset_at"] = isoTime(reset)
				item["reset_in_sec"] = int(reset.Sub(now).Seconds())
			}
			forecasts = append(forecasts, item)
		}
	}
	return events, forecasts, nil
}

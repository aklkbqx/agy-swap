package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/colab"
	"golang.org/x/term"
)

func colabConfigFromSettings(s AppSettings, opts extendedOptions) colab.Config {
	cfg := colab.Config{
		AccountsDir:   strings.TrimSpace(s.Colab.AccountsDir),
		LedgerPath:    strings.TrimSpace(s.Colab.LedgerPath),
		FallbackProxy: strings.TrimSpace(s.Colab.FallbackProxy),
		SlotFilter:    strings.TrimSpace(opts.Slot),
	}
	if dir := strings.TrimSpace(opts.Dir); dir != "" {
		cfg.AccountsDir = dir
	}
	if cfg.SlotFilter == "" {
		if acct := strings.TrimSpace(opts.Account); acct != "" && !strings.Contains(acct, "@") {
			cfg.SlotFilter = acct
		}
	}
	if s.Colab.LiveTimeoutSeconds > 0 {
		cfg.LiveTimeout = time.Duration(s.Colab.LiveTimeoutSeconds) * time.Second
	}
	if s.Colab.StaleAfterSeconds > 0 {
		cfg.StaleAfter = time.Duration(s.Colab.StaleAfterSeconds) * time.Second
	}
	return colab.ResolveConfig(cfg)
}

func (a *Application) loadAccounts() (*Accounts, error) {
	if a == nil || a.store == nil {
		return NewAccounts(), nil
	}
	return a.store.Load(false)
}

func (a *Application) colabAccountRefs() []colab.AccountRef {
	accounts, err := a.loadAccounts()
	if err != nil || accounts == nil {
		return nil
	}
	active := ""
	if a.credentials != nil {
		active = a.credentials.StoredActiveEmail()
	}
	emails := orderedAccountEmails(accounts)
	refs := make([]colab.AccountRef, 0, len(emails))
	for i, email := range emails {
		acc := accounts.ByEmail[email]
		refs = append(refs, colab.AccountRef{
			Email:  email,
			Name:   cleanText(getString(acc, "name")),
			Active: active != "" && strings.EqualFold(active, email),
			Tier:   accountTierDisplayLabel(acc),
			Index:  i + 1,
		})
	}
	return refs
}

func (a *Application) colabWidth(opts extendedOptions) int {
	if opts.Width > 0 {
		return opts.Width
	}
	if a != nil && a.stdoutTTY {
		if file, ok := a.Out.(*os.File); ok {
			if w, _, err := term.GetSize(int(file.Fd())); err == nil && w > 0 {
				return w
			}
		}
	}
	if cols := strings.TrimSpace(os.Getenv("COLUMNS")); cols != "" {
		if w, err := strconv.Atoi(cols); err == nil && w > 0 {
			return w
		}
	}
	return 0
}

func (a *Application) colabColor(opts extendedOptions) bool {
	return a != nil && a.stdoutTTY && !opts.NoColor && os.Getenv("NO_COLOR") == "" && !opts.JSON
}

func (a *Application) buildColabSnapshot(ctx context.Context, cfg colab.Config, opts extendedOptions, live bool) colab.Snapshot {
	if a != nil && a.renderClock != nil {
		cfg.Clock = a.renderClock
	}
	var runner colab.CommandRunner
	if a != nil {
		runner = a.colabRunner
	}
	snap := colab.BuildSnapshot(ctx, cfg, a.colabAccountRefs(), live, runner)
	if opts.Slot == "" {
		if acctEmail := strings.TrimSpace(opts.Account); acctEmail != "" && strings.Contains(acctEmail, "@") {
			snap = filterColabSnapshotByEmail(snap, acctEmail)
		}
	}
	return snap
}

func filterColabSnapshotByEmail(snap colab.Snapshot, email string) colab.Snapshot {
	matchedSlots := make([]colab.SlotInfo, 0, len(snap.Slots))
	allowedSlots := make(map[string]bool)
	for _, slot := range snap.Slots {
		matches := strings.EqualFold(strings.TrimSpace(slot.Email), email) ||
			(slot.Account != nil && strings.EqualFold(strings.TrimSpace(slot.Account.Email), email))
		if matches {
			matchedSlots = append(matchedSlots, slot)
			allowedSlots[slot.Slot] = true
		}
	}
	filteredAlerts := make([]colab.AlertItem, 0, len(snap.Alerts))
	for _, alert := range snap.Alerts {
		if alert.Slot == "" || allowedSlots[alert.Slot] {
			filteredAlerts = append(filteredAlerts, alert)
		}
	}
	filteredUnbound := make([]colab.AccountRef, 0, len(snap.Unbound))
	for _, ref := range snap.Unbound {
		if strings.EqualFold(strings.TrimSpace(ref.Email), email) {
			filteredUnbound = append(filteredUnbound, ref)
		}
	}
	snap.Slots = matchedSlots
	snap.Alerts = filteredAlerts
	snap.Unbound = filteredUnbound
	snap.Summary = snap.ComputeSummary()
	return snap
}

func (a *Application) colabStatuslineSegment(ctx context.Context) string {
	settings, err := a.loadSettings()
	if err != nil {
		settings = defaultSettings()
	}
	cfg := colabConfigFromSettings(settings, extendedOptions{})
	snap := a.buildColabSnapshot(ctx, cfg, extendedOptions{}, false)
	return colab.RenderStatuslineSegment(snap)
}

func (a *Application) cmdColab(ctx context.Context, opts extendedOptions, positional []string) int {
	sub := "status"
	if len(positional) > 0 {
		sub = strings.ToLower(strings.TrimSpace(positional[0]))
	}
	switch sub {
	case "", "status":
		return a.cmdColabStatus(ctx, opts, positional)
	case "watch":
		return a.cmdColabWatch(ctx, opts, positional)
	case "doctor":
		return a.cmdColabDoctor(ctx, opts, positional)
	case "help":
		a.printColabUsage(a.Out)
		return 0
	default:
		return a.extendedError("colab", opts, fmt.Errorf("unknown subcommand %q (expected status, watch, or doctor)", sub))
	}
}

func (a *Application) cmdColabStatus(ctx context.Context, opts extendedOptions, positional []string) int {
	if len(positional) > 2 {
		return a.extendedError("colab status", opts, fmt.Errorf("unexpected argument %q", positional[2]))
	}
	if len(positional) == 2 {
		if opts.Slot != "" {
			return a.extendedError("colab status", opts, fmt.Errorf("unexpected argument %q (slot already set via --slot)", positional[1]))
		}
		opts.Slot = strings.TrimSpace(positional[1])
	}
	settings, err := a.loadSettings()
	if err != nil {
		return a.extendedError("colab status", opts, err)
	}
	cfg := colabConfigFromSettings(settings, opts)
	snap := a.buildColabSnapshot(ctx, cfg, opts, opts.Live)
	if opts.JSON {
		return a.extendedResult("colab status", opts, snap.Scrubbed(), nil)
	}
	fmt.Fprint(a.Out, colab.RenderFullWithOptions(snap, colab.RenderOptions{
		Width:   a.colabWidth(opts),
		Color:   a.colabColor(opts),
		Verbose: opts.Verbose,
	}))
	return 0
}

func (a *Application) cmdColabWatch(ctx context.Context, opts extendedOptions, positional []string) int {
	if len(positional) > 1 {
		return a.extendedError("colab watch", opts, fmt.Errorf("unexpected argument %q", positional[1]))
	}
	settings, err := a.loadSettings()
	if err != nil {
		return a.extendedError("colab watch", opts, err)
	}
	cfg := colabConfigFromSettings(settings, opts)
	interval := colab.DefaultWatchInterval
	if opts.IntervalSet {
		interval = opts.Interval
	}
	watchOpts := colab.WatchOptions{
		Interval:   interval,
		Live:       opts.Live,
		Once:       opts.Once,
		JSON:       opts.JSON,
		EventsOnly: opts.EventsOnly,
		Color:      a.colabColor(opts),
		Verbose:    opts.Verbose,
		Width:      opts.Width,
		WidthFn:    func() int { return a.colabWidth(opts) },
		IsTTY:      a.stdoutTTY,
		Out:        a.Out,
		SnapshotFn: func(watchCtx context.Context, live bool) colab.Snapshot {
			return a.buildColabSnapshot(watchCtx, cfg, opts, live)
		},
	}
	if !opts.Once && !opts.JSON && !opts.EventsOnly && a.stdoutTTY {
		termSnap := captureTerminalState(a.In, a.Out)
		defer termSnap.Restore(true)
		enableTUIRawOutput(a.Out)
	}
	if watchErr := colab.RunWatch(ctx, watchOpts); watchErr != nil {
		return a.extendedError("colab watch", opts, watchErr)
	}
	return 0
}

func (a *Application) cmdColabDoctor(ctx context.Context, opts extendedOptions, positional []string) int {
	if len(positional) > 1 {
		return a.extendedError("colab doctor", opts, fmt.Errorf("unexpected argument %q", positional[1]))
	}
	settings, err := a.loadSettings()
	if err != nil {
		return a.extendedError("colab doctor", opts, err)
	}
	cfg := colabConfigFromSettings(settings, opts)
	snap := a.buildColabSnapshot(ctx, cfg, opts, opts.Live)
	report := colab.RunDoctor(snap, cfg)
	if opts.JSON {
		scrubbed := report.Scrubbed()
		if !scrubbed.Healthy {
			a.writeJSON(extendedEnvelope{Schema: stateSchema, Command: "colab doctor", OK: false, Data: scrubbed})
			return 1
		}
		return a.extendedResult("colab doctor", opts, scrubbed, nil)
	}
	fmt.Fprint(a.Out, colab.RenderDoctor(report, a.colabColor(opts), a.colabWidth(opts)))
	if !report.Healthy {
		return 1
	}
	return 0
}

func (a *Application) printColabUsage(w io.Writer) {
	fmt.Fprintln(w, `usage: agy-swap colab [status|watch|doctor] [options]

Inspect local Google Colab CLI slots, rented GPUs, compute units, and passive GPU load.

subcommands:
  status    Show slot inventory, rented GPUs, and load telemetry (default)
  watch     Continuously watch slots and GPU state changes (--once for single tick)
  doctor    Audit Colab directories, permissions, auth state, and proxy configuration

options:
  --live             Run read-only live Colab CLI probes (whoami, sessions, usage)
  --slot SLOT        Filter output to a single slot (e.g. default, slot1)
  --account EMAIL    Filter output to a single account email or slot name
  --dir PATH         Override Colab accounts directory
  --json             Emit JSON output (NDJSON stream for watch)
  --once             Run a single watch tick and exit (watch)
  --interval DUR     Watch polling interval (default 2s)
  --events-only      Emit only state-change events (watch)
  -v, --verbose      Show endpoint, project/lease, and last activity details
  --width N          Override render width (60..240; auto-detects terminal width)
  --no-color         Disable ANSI color output`)
}

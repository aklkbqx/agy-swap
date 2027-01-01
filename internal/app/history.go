package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

type historyEvent struct {
	Schema int            `json:"schema"`
	At     string         `json:"at"`
	Kind   string         `json:"kind"`
	Email  string         `json:"email,omitempty"`
	Data   map[string]any `json:"data,omitempty"`
}

func historyFirstLineFresh(path string, retentionDays int) bool {
	if retentionDays <= 0 {
		return true
	}
	header, err := readHeaderBytes(path, 2048)
	if err != nil || len(header) == 0 {
		return false
	}
	firstLine, _, ok := strings.Cut(string(header), "\n")
	if !ok || strings.TrimSpace(firstLine) == "" {
		return false
	}
	var event historyEvent
	if json.Unmarshal([]byte(firstLine), &event) != nil {
		return false
	}
	at, parseErr := parseUTC(event.At)
	if parseErr != nil {
		return false
	}
	cutoff := time.Now().UTC().Add(-time.Duration(retentionDays) * 24 * time.Hour)
	return !at.Before(cutoff)
}

func (a *Application) appendHistory(kind, email string, data map[string]any) error {
	settings, err := a.loadSettings()
	if err != nil || !settings.History.Enabled {
		return err
	}
	lock, err := acquireFileLock(a.paths.History + ".lock")
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	event := historyEvent{Schema: historySchema, At: isoTime(time.Now().UTC()), Kind: cleanText(kind), Email: normalizeEmail(email), Data: data}
	encoded, err := json.Marshal(event)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	if dirErr := ensurePrivateDir(a.paths.ConfigDir); dirErr != nil {
		return dirErr
	}
	file, err := os.OpenFile(a.paths.History, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(encoded)
	info, statErr := file.Stat()
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	maxBytes := settings.History.MaxBytes
	if maxBytes <= 0 {
		maxBytes = maxHistoryBytes
	}
	if statErr == nil && info.Size() <= int64(maxBytes) && historyFirstLineFresh(a.paths.History, settings.History.RetentionDays) {
		return nil
	}
	return a.trimHistoryUnlocked(settings.History.MaxBytes, settings.History.RetentionDays)
}

func (a *Application) trimHistory(maxBytes, retentionDays int) error {
	lock, err := acquireFileLock(a.paths.History + ".lock")
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	return a.trimHistoryUnlocked(maxBytes, retentionDays)
}

func (a *Application) trimHistoryUnlocked(maxBytes, retentionDays int) error {
	if maxBytes <= 0 {
		maxBytes = maxHistoryBytes
	}
	data, err := os.ReadFile(a.paths.History)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	cutoff := time.Now().UTC().Add(-time.Duration(retentionDays) * 24 * time.Hour)
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if line == "" {
			continue
		}
		var event historyEvent
		if json.Unmarshal([]byte(line), &event) != nil {
			continue
		}
		at, parseErr := parseUTC(event.At)
		if parseErr == nil && at.Before(cutoff) {
			continue
		}
		kept = append(kept, line)
	}
	start := len(kept)
	size := 0
	for i := len(kept) - 1; i >= 0; i-- {
		lineSize := len(kept[i]) + 1
		if size+lineSize > maxBytes {
			break
		}
		size += lineSize
		start = i
	}
	if start == len(kept) {
		return atomicWrite(a.paths.History, nil, 0o600)
	}
	return atomicWrite(a.paths.History, []byte(strings.Join(kept[start:], "\n")+"\n"), 0o600)
}

func (a *Application) readHistory(limit int) ([]historyEvent, error) {
	f, err := os.Open(a.paths.History)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if size <= 0 {
		return nil, nil
	}
	const maxReadBytes = int64(256 * 1024 * 1024)
	const chunkSize = int64(64 * 1024)
	minOffset := int64(0)
	if size > maxReadBytes {
		minOffset = size - maxReadBytes
	}
	capHint := 256
	if limit > 0 && limit < capHint {
		capHint = limit
	}
	events := make([]historyEvent, 0, capHint)
	var carry []byte
	offset := size

	parseBlock := func(block []byte) bool {
		end := len(block)
		for end > 0 {
			nl := bytes.LastIndexByte(block[:end], '\n')
			var line []byte
			if nl >= 0 {
				line = block[nl+1 : end]
				end = nl
			} else {
				line = block[:end]
				end = 0
			}
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			var event historyEvent
			if json.Unmarshal(line, &event) == nil {
				events = append(events, event)
				if limit > 0 && len(events) >= limit {
					return true
				}
			}
		}
		return false
	}

	for offset > minOffset {
		start := offset - chunkSize
		if start < minOffset {
			start = minOffset
		}
		n := int(offset - start)
		chunk := make([]byte, n)
		if _, err := f.ReadAt(chunk, start); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		offset = start
		var buf []byte
		if len(carry) > 0 {
			buf = make([]byte, len(chunk)+len(carry))
			copy(buf, chunk)
			copy(buf[len(chunk):], carry)
			carry = nil
		} else {
			buf = chunk
		}
		if offset > minOffset {
			nl := bytes.IndexByte(buf, '\n')
			if nl < 0 {
				carry = buf
				continue
			}
			carry = append([]byte(nil), buf[:nl]...)
			buf = buf[nl+1:]
		}
		if parseBlock(buf) {
			return events, nil
		}
	}
	if len(carry) > 0 && minOffset == 0 {
		parseBlock(carry)
	}
	return events, nil
}

func (a *Application) cmdHistory(opts extendedOptions, positional []string) int {
	sub := "list"
	if len(positional) > 0 {
		sub = positional[0]
	}
	switch sub {
	case "list":
		events, err := a.readHistory(opts.Limit)
		if err != nil {
			return a.extendedError("history list", opts, err)
		}
		if opts.JSON {
			return a.extendedResult("history list", opts, events, nil)
		}
		for _, event := range events {
			fmt.Fprintf(a.Out, "%s  %-12s  %-30s\n", event.At, event.Kind, event.Email)
		}
		return 0
	case "clear":
		if !opts.Force {
			return a.extendedError("history clear", opts, errors.New("rerun with --force to remove history"))
		}
		if err := a.clearHistory(); err != nil {
			return a.extendedError("history clear", opts, err)
		}
		if opts.JSON {
			return a.extendedResult("history clear", opts, map[string]any{"cleared": true}, nil)
		}
		return 0
	case "export":
		events, err := a.readHistory(0)
		if err != nil {
			return a.extendedError("history export", opts, err)
		}
		target := opts.Output
		if target == "" && len(positional) > 1 {
			target = positional[1]
		}
		if target == "" {
			target = "-"
		}
		if target == "-" {
			for _, event := range events {
				data, _ := json.Marshal(event)
				fmt.Fprintln(a.Out, string(data))
			}
			return 0
		}
		data, _ := json.MarshalIndent(events, "", "  ")
		if err := atomicWrite(target, append(data, '\n'), 0o600); err != nil {
			return a.extendedError("history export", opts, err)
		}
		if opts.JSON {
			return a.extendedResult("history export", opts, map[string]any{"path": target, "count": len(events)}, nil)
		}
		return 0
	default:
		return a.extendedError("history", opts, fmt.Errorf("unknown subcommand %q", sub))
	}
}

func (a *Application) cmdHistoryStats(opts extendedOptions) int {
	events, err := a.readHistory(0)
	if err != nil {
		return a.extendedError("stats", opts, err)
	}
	byKind := map[string]int{}
	byEmail := map[string]int{}
	var newest, oldest string
	for _, event := range events {
		byKind[event.Kind]++
		if event.Email != "" {
			byEmail[event.Email]++
		}
		if newest == "" || event.At > newest {
			newest = event.At
		}
		if oldest == "" || event.At < oldest {
			oldest = event.At
		}
	}
	data := map[string]any{"events": len(events), "by_kind": byKind, "by_email": byEmail, "newest": newest, "oldest": oldest}
	if opts.JSON {
		return a.extendedResult("stats", opts, data, nil)
	}
	fmt.Fprintf(a.Out, "Events: %d\n", len(events))
	keys := make([]string, 0, len(byKind))
	for key := range byKind {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fmt.Fprintf(a.Out, "  %-18s %d\n", key, byKind[key])
	}
	return 0
}

// snapshotMinimum is the tightest shared pool (see familyPools), so a used-up
// Argon pool does not read as an empty account.
func snapshotMinimum(account Account) (float64, string, time.Time, bool) {
	return snapshotMinimumAt(account, time.Time{})
}

func snapshotMinimumAt(account Account, now time.Time) (float64, string, time.Time, bool) {
	groups := quotaGroupHealthsAt(account, now)
	var best *quotaGroupHealth
	for i := range groups {
		group := &groups[i]
		if !poolInFamily(account, group.id, "") {
			continue
		}
		if best == nil || group.fraction < best.fraction {
			best = group
		}
	}
	if best == nil {
		return 0, "", time.Time{}, false
	}
	return best.fraction * 100, best.label, best.resetAt, true
}

func (a *Application) cmdForecast(ctx context.Context, opts extendedOptions, positional []string) int {
	accounts, err := a.store.Load(true)
	if err != nil {
		return a.extendedError("forecast", opts, err)
	}
	settings, _ := a.loadSettings()
	target := opts.Account
	if target == "" && len(positional) > 0 {
		target = positional[0]
	}
	if target == "" {
		target = "all"
	}
	if opts.Refresh {
		a.applyQuotaSettings(settings)
		a.quota.Refresh(ctx, accounts, true, nil)
	}
	resolvedTarget := ""
	if target != "all" {
		resolvedTarget, err = resolveConfiguredTarget(target, accounts, settings)
		if err != nil || resolvedTarget == "" {
			if err == nil {
				err = errors.New("account not found")
			}
			return a.extendedError("forecast", opts, err)
		}
	}
	now := a.renderTime().UTC()
	result := make([]map[string]any, 0)
	for _, email := range accounts.Order {
		if resolvedTarget != "" {
			if resolvedTarget != email {
				continue
			}
		}
		account := accounts.ByEmail[email]
		if opts.JSON {
			result = append(result, forecastItem(account, email, settings, now))
			continue
		}
		fmt.Fprintln(a.Out, email)
		printQuotaReport(a.Out, quotaReports(account, settings, "", now), false, resolveRunTUIWidth(a.Out))
	}
	if opts.JSON {
		return a.extendedResult("forecast", opts, result, nil)
	}
	return 0
}

type runtimeNotificationState struct {
	Sent     map[string]string  `json:"sent,omitempty"`
	Last     map[string]float64 `json:"last,omitempty"`
	AutoSwap *AutoSwapState     `json:"auto_swap,omitempty"`
}

func (a *Application) loadNotificationState() runtimeNotificationState {
	data, err := os.ReadFile(a.paths.RuntimeState)
	if err != nil {
		return runtimeNotificationState{Sent: map[string]string{}, Last: map[string]float64{}}
	}
	var state runtimeNotificationState
	if json.Unmarshal(data, &state) != nil || state.Sent == nil {
		state.Sent = map[string]string{}
	}
	if state.Last == nil {
		state.Last = map[string]float64{}
	}
	return state
}
func (a *Application) mergeRuntimeState(sentUpdates map[string]string, lastUpdates map[string]float64, autoSwap *AutoSwapState, preserveExistingNotify bool) error {
	if a.paths.RuntimeState == "" {
		return nil
	}
	lock, err := acquireFileLock(a.paths.RuntimeState + ".lock")
	if err != nil {
		return fmt.Errorf("lock runtime state: %w", err)
	}
	defer func() { _ = lock.Close() }()
	raw, err := a.readRawRuntimeState()
	if err != nil {
		return err
	}
	diskSent := map[string]string{}
	if entry, ok := raw["sent"]; ok && (json.Unmarshal(entry, &diskSent) != nil || diskSent == nil) {
		diskSent = map[string]string{}
	}
	diskLast := map[string]float64{}
	if entry, ok := raw["last"]; ok && (json.Unmarshal(entry, &diskLast) != nil || diskLast == nil) {
		diskLast = map[string]float64{}
	}
	for k, v := range sentUpdates {
		if _, exists := diskSent[k]; !preserveExistingNotify || !exists {
			diskSent[k] = v
		}
	}
	for k, v := range lastUpdates {
		if _, exists := diskLast[k]; !preserveExistingNotify || !exists {
			diskLast[k] = v
		}
	}
	if len(diskSent) > 0 {
		if enc, err := json.Marshal(diskSent); err == nil {
			raw["sent"] = enc
		}
	}
	if len(diskLast) > 0 {
		if enc, err := json.Marshal(diskLast); err == nil {
			raw["last"] = enc
		}
	}
	if autoSwap != nil {
		if enc, err := json.Marshal(autoSwap); err == nil {
			raw["auto_swap"] = enc
		}
	}
	if err := atomicWriteJSON(a.paths.RuntimeState, raw); err != nil {
		return fmt.Errorf("write runtime state: %w", err)
	}
	return nil
}

// readRawRuntimeState returns the saved fields. A file that no longer parses is
// copied aside first, so the next write cannot destroy the only record of it.
// The caller must hold the runtime state lock.
func (a *Application) readRawRuntimeState() (map[string]json.RawMessage, error) {
	raw := map[string]json.RawMessage{}
	data, err := os.ReadFile(a.paths.RuntimeState)
	if errors.Is(err, os.ErrNotExist) {
		return raw, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read runtime state: %w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return raw, nil
	}
	if parseErr := json.Unmarshal(data, &raw); parseErr != nil {
		aside := a.paths.RuntimeState + ".corrupt-" + time.Now().UTC().Format("20060102T150405.000000000Z")
		if err := os.WriteFile(aside, data, 0o600); err != nil {
			return nil, fmt.Errorf("keep damaged runtime state: %w", err)
		}
		a.traceJournal("state", "corrupt", "", "", parseErr.Error(), 0, 0, map[string]any{"kept_as": filepath.Base(aside)})
		return map[string]json.RawMessage{}, nil
	}
	if raw == nil {
		raw = map[string]json.RawMessage{}
	}
	return raw, nil
}

func (a *Application) traceStateSaveError(err error) {
	if err != nil {
		a.traceJournal("state", "save_failed", "", "", err.Error(), 0, 0, nil)
	}
}

func (a *Application) saveNotificationState(state runtimeNotificationState) {
	a.traceStateSaveError(a.mergeRuntimeState(state.Sent, state.Last, state.AutoSwap, state.AutoSwap != nil))
}

func (a *Application) saveWatchNotificationState(sentUpdates map[string]string, lastUpdates map[string]float64) {
	if len(sentUpdates) == 0 && len(lastUpdates) == 0 {
		return
	}
	a.traceStateSaveError(a.mergeRuntimeState(sentUpdates, lastUpdates, nil, false))
}

func (a *Application) notifyIfDue(state *runtimeNotificationState, key, title, body string, cooldown time.Duration) {
	now := time.Now().UTC()
	previous := state.Sent[key]
	if previous != "" {
		if sentAt, parseErr := parseUTC(previous); parseErr == nil && now.Sub(sentAt) < cooldown {
			return
		}
	}
	a.notify(title, body)
	state.Sent[key] = isoTime(now)
}

func (a *Application) notify(title, body string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if runtime.GOOS == "darwin" {
		_ = exec.CommandContext(ctx, "osascript",
			"-e", "on run {t, b}",
			"-e", "display notification b with title t",
			"-e", "end run",
			"--", title, body,
		).Run()
		return
	}
	if runtime.GOOS == "linux" {
		if _, err := exec.LookPath("notify-send"); err == nil {
			_ = exec.CommandContext(ctx, "notify-send", "--", title, body).Run()
			return
		}
	}
	if runtime.GOOS == "windows" {
		_ = exec.CommandContext(ctx, "powershell", "-NoProfile", "-Command", "[console]::beep(900,150)").Run()
	}
}

func (a *Application) watchOnce(ctx context.Context, opts extendedOptions) (map[string]any, error) {
	accounts, err := a.store.Load(true)
	if err != nil {
		return nil, err
	}
	settings, err := a.loadSettings()
	if err != nil {
		return nil, err
	}
	if opts.Interval <= 0 {
		opts.Interval = time.Minute
	}
	if opts.Profile != "" {
		profile, ok := settings.Profiles[opts.Profile]
		if !ok {
			return nil, errors.New("profile not found")
		}
		if opts.Account == "" {
			opts.Account = profile.Account
		}
		if opts.Threshold < 0 && (profile.NotifyThresholdSet || profile.NotifyThreshold > 0) {
			opts.Threshold = profile.NotifyThreshold
		}
	}
	selected := ""
	if opts.Account != "" {
		selected, err = resolveConfiguredTarget(opts.Account, accounts, settings)
		if err != nil {
			return nil, err
		}
		if selected == "" {
			return nil, errors.New("account not found")
		}
	}
	a.applyQuotaSettings(settings)
	now := time.Now().UTC()
	var failures map[string]string
	if opts.Refresh {
		failures = a.quota.refreshSelected(ctx, accounts, true, nil, selected)
	} else {
		due := a.watchDueEmails(ctx, accounts, settings, selected, now)
		if len(due) > 0 {
			failures = a.quota.RefreshEmails(ctx, accounts, due)
		}
	}
	state := a.loadNotificationState()
	beforeSent := make(map[string]string, len(state.Sent))
	for k, v := range state.Sent {
		beforeSent[k] = v
	}
	beforeLast := make(map[string]float64, len(state.Last))
	for k, v := range state.Last {
		beforeLast[k] = v
	}
	now = time.Now().UTC()
	summaries := make([]map[string]any, 0, accounts.Len())
	for _, email := range accounts.Order {
		if selected != "" && email != selected {
			continue
		}
		summary := a.watchAccountSummary(email, accounts.ByEmail[email], settings, opts, failures[email], &state, now)
		summaries = append(summaries, summary)
	}
	sentUpdates := map[string]string{}
	for k, v := range state.Sent {
		if prev, ok := beforeSent[k]; !ok || prev != v {
			sentUpdates[k] = v
		}
	}
	lastUpdates := map[string]float64{}
	for k, v := range state.Last {
		if prev, ok := beforeLast[k]; !ok || prev != v {
			lastUpdates[k] = v
		}
	}
	a.saveWatchNotificationState(sentUpdates, lastUpdates)
	return map[string]any{"observed_at": isoTime(now), "accounts": summaries, "errors": failures}, nil
}

func (a *Application) watchAccountSummary(email string, account Account, settings AppSettings, opts extendedOptions, failure string, state *runtimeNotificationState, now time.Time) map[string]any {
	_, needsVerify := accountEligibility(account)
	remaining, group, reset, known := snapshotMinimum(account)
	summary := map[string]any{"email": email, "remaining_pct": remaining, "group": group, "known": known}
	if needsVerify {
		summary["verify_required"] = true
	}
	if known && !reset.IsZero() {
		summary["reset_at"] = isoTime(reset)
	}
	key := email + ":" + group
	threshold := settings.Notifications.Threshold
	if opts.Threshold >= 0 {
		threshold = opts.Threshold
	}
	cooldown := time.Duration(settings.Notifications.CooldownSeconds) * time.Second
	if known && !needsVerify {
		previous, previouslyKnown := state.Last[key]
		if settings.Notifications.Enabled && settings.Notifications.Reset && previouslyKnown && previous <= float64(threshold) && remaining > float64(threshold) {
			a.notifyIfDue(state, key+":reset", "agy-swap quota reset", fmt.Sprintf("%s: %s is %.1f%% available again", email, group, remaining), cooldown)
		}
		state.Last[key] = remaining
		if age, ageOK := quotaAge(account, now); settings.Notifications.Enabled && settings.Notifications.Stale && ageOK && age > 2*opts.Interval {
			summary["stale"] = true
			a.notifyIfDue(state, key+":stale", "agy-swap quota stale", fmt.Sprintf("%s: %s data is %s old", email, group, formatDuration(age.Seconds())), cooldown)
		}
		if !previouslyKnown || previous != remaining {
			event := map[string]any{"remaining_pct": remaining, "group": group}
			if !reset.IsZero() {
				event["reset_at"] = isoTime(reset)
			}
			_ = a.appendHistory("quota", email, event)
		}
		if settings.Notifications.Enabled && remaining <= float64(threshold) {
			a.notifyIfDue(state, key+":low", "agy-swap quota warning", fmt.Sprintf("%s: %.1f%% remaining", email, remaining), cooldown)
		}
	}
	if failure != "" {
		summary["error"] = failure
		lower := strings.ToLower(failure)
		if settings.Notifications.Enabled && settings.Notifications.AuthFailure && !strings.HasPrefix(failure, eligibilityErrorPrefix) && (strings.Contains(failure, "401") || strings.Contains(lower, "oauth") || strings.Contains(lower, "token") || strings.Contains(lower, "auth")) {
			a.notifyIfDue(state, email+":auth", "agy-swap authentication", email+": "+failure, cooldown)
		}
	}
	return summary
}

func (a *Application) watchDueEmails(ctx context.Context, accounts *Accounts, settings AppSettings, selected string, now time.Time) []string {
	if accounts == nil || accounts.Len() == 0 {
		return nil
	}
	mode := settings.Quota.PollMode
	if strings.TrimSpace(mode) == "" {
		mode = "safe"
	}
	active := ""
	if a.credentials != nil {
		active = a.activeEmail(ctx, accounts, a.credentials.Current(ctx))
	}
	var due []string
	for _, email := range accounts.Order {
		if selected != "" && email != selected {
			continue
		}
		isActive := strings.EqualFold(email, active)
		if !quotaDueAtForMode(accounts.ByEmail[email], isActive, time.Time{}, a.quota.BackoffUntil(email), mode).After(now) {
			due = append(due, email)
		}
	}
	return due
}

func (a *Application) cmdWatch(ctx context.Context, opts extendedOptions, positional []string) int {
	stopUpdateCheck := a.startBackgroundUpdateCheck(ctx)
	defer stopUpdateCheck()
	if opts.Account == "" && len(positional) > 0 {
		opts.Account = positional[0]
	}
	for {
		data, err := a.watchOnce(ctx, opts)
		if err != nil {
			return a.extendedError("watch", opts, err)
		}
		if opts.JSON {
			a.extendedResult("watch", opts, data, nil)
		} else {
			fmt.Fprintf(a.Out, "[%s] quota watch\n", time.Now().Format(time.RFC3339))
			for _, item := range data["accounts"].([]map[string]any) {
				if known, ok := item["known"].(bool); ok && !known {
					fmt.Fprintf(a.Out, "  %-30s %7s\n", item["email"], "unknown")
				} else {
					fmt.Fprintf(a.Out, "  %-30s %6.1f%%\n", item["email"], item["remaining_pct"])
				}
			}
		}
		if opts.Once {
			return 0
		}
		timer := time.NewTimer(opts.Interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0
		case <-timer.C:
		}
	}
}

func (a *Application) clearHistory() error {
	lock, err := acquireFileLock(a.paths.History + ".lock")
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := os.Remove(a.paths.History); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

const (
	EnduranceEventProactiveCompact = "proactive_compact"
	EnduranceEventSwarmDrain       = "swarm_drain"
	EnduranceEventWaitForReset     = "wait_for_reset"
	EnduranceEventHandoffChainStep = "handoff_chain_step"
	EnduranceEventMemPressurePace  = "mem_pressure_pace"

	maxEnduranceDataKeys     = 16
	maxEnduranceDataValueLen = 256
)

var allowedEnduranceEventKinds = map[string]bool{
	EnduranceEventProactiveCompact: true,
	EnduranceEventSwarmDrain:       true,
	EnduranceEventWaitForReset:     true,
	EnduranceEventHandoffChainStep: true,
	EnduranceEventMemPressurePace:  true,
}

func isSensitiveEnduranceKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	for _, banned := range []string{"token", "secret", "refresh", "password", "authorization", "cookie", "credential", "private_key"} {
		if strings.Contains(lower, banned) {
			return true
		}
	}
	return false
}

func sanitizeEnduranceEventData(data map[string]any) map[string]any {
	if len(data) == 0 {
		return nil
	}
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]any, min(len(keys), maxEnduranceDataKeys))
	for _, rawKey := range keys {
		if len(out) >= maxEnduranceDataKeys {
			break
		}
		key := cleanText(rawKey)
		if key == "" || isSensitiveEnduranceKey(key) {
			continue
		}
		switch v := data[rawKey].(type) {
		case string:
			cleaned := cleanText(v)
			if len(cleaned) > maxEnduranceDataValueLen {
				cleaned = cleaned[:maxEnduranceDataValueLen]
			}
			out[key] = cleaned
		case bool, int, int32, int64, uint, uint32, uint64, float32, float64:
			out[key] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// AppendEnduranceEvent appends a bounded endurance lifecycle event to
// history-v1.jsonl using the standard historyEvent schema so existing
// switch/quota readers and retention/size trimming stay untouched.
func (a *Application) AppendEnduranceEvent(kind, email string, data map[string]any) error {
	if a == nil {
		return nil
	}
	kind = strings.ToLower(strings.TrimSpace(kind))
	if !allowedEnduranceEventKinds[kind] {
		return fmt.Errorf("unsupported endurance event kind %q", kind)
	}
	return a.appendHistory(kind, email, sanitizeEnduranceEventData(data))
}

// Recording failure must not pretend a successful credential change failed.
func (a *Application) recordSwitch(email string) {
	if err := a.appendHistory("switch", email, nil); err != nil && a.Err != nil {
		fmt.Fprintf(a.Err, "Switched account, but history could not be saved: %v\n", err)
	}
}

// resolveAccountIdentity ensures email has stable per-account installation_id
// and installation_uuid persisted in accounts.json, returning them without
// touching Antigravity's local session identity files.
func (a *Application) resolveAccountIdentity(email string) (string, string) {
	if a == nil || a.store == nil || strings.TrimSpace(email) == "" {
		return "", ""
	}
	for attempt := 0; attempt < 2; attempt++ {
		accounts, err := a.store.Load(false)
		if err != nil || accounts == nil {
			return "", ""
		}
		acc, ok := accounts.Get(email)
		if !ok || acc == nil {
			return "", ""
		}
		hadID := strings.TrimSpace(getString(acc, "installation_id")) != ""
		hadUUID := strings.TrimSpace(getString(acc, "installation_uuid")) != ""
		installID, installUUID := ensureAccountIdentity(acc)
		if installID == "" && installUUID == "" {
			return "", ""
		}
		if hadID && hadUUID {
			return installID, installUUID
		}
		saveErr := a.store.Save(accounts)
		if saveErr == nil || !errors.Is(saveErr, errStoreConflict) {
			return installID, installUUID
		}
	}
	return "", ""
}

// syncAccountLocalIdentityLocked writes email's installation identity files;
// callers MUST already hold SessionLock.
func (a *Application) syncAccountLocalIdentityLocked(email string) {
	installID, installUUID := a.resolveAccountIdentity(email)
	if installID != "" || installUUID != "" {
		syncAccountIdentityFiles(a.paths.Home, installID, installUUID)
	}
}

// syncAccountLocalIdentity ensures email has persisted per-account identity IDs
// and syncs local installation files under SessionLock only when email matches
// the currently active session on disk (preventing split-brain with a different
// account's OAuth token).
func (a *Application) syncAccountLocalIdentity(email string) {
	if a == nil || a.store == nil || strings.TrimSpace(email) == "" {
		return
	}
	installID, installUUID := a.resolveAccountIdentity(email)
	if installID == "" && installUUID == "" {
		return
	}
	if a.paths.SessionLock != "" {
		lock, err := acquireFileLock(a.paths.SessionLock)
		if err != nil {
			return
		}
		defer func() { _ = lock.Close() }()
	}
	if a.credentials != nil {
		if active := a.credentials.StoredActiveEmail(); active != "" && !strings.EqualFold(active, email) {
			return
		}
	}
	syncAccountIdentityFiles(a.paths.Home, installID, installUUID)
}

type ideReloadPlan struct {
	mode        string
	waitTimeout time.Duration
	email       string
	isGCPTos    bool
}

func (a *Application) applyAccountCore(ctx context.Context, token, email, overrideMode string) (bool, *ideReloadPlan) {
	prevEmail := a.credentials.StoredActiveEmail()
	prevRefresh := tokenRefreshToken(a.credentials.readOAuthToken())
	// Resolve per-account installation UUIDs first, then write OAuth session
	// files, google_accounts.json, and installation identity files atomically
	// inside SessionLock so local identity and credentials can never split-brain.
	installID, installUUID := a.resolveAccountIdentity(email)
	if !a.credentials.ApplyWithoutReloadWithIdentity(ctx, token, email, installID, installUUID) {
		return false, nil
	}
	a.recordSwitch(email)

	changed := !strings.EqualFold(prevEmail, email) || (prevRefresh != "" && prevRefresh != tokenRefreshToken(token))
	if !changed && strings.TrimSpace(overrideMode) == "" {
		return true, nil
	}
	settings, _ := a.loadSettings()
	mode := strings.TrimSpace(overrideMode)
	if mode == "" {
		mode = settings.IDE.ReloadMode
	}
	waitTimeout := time.Duration(settings.IDE.WaitForIdleTimeoutMs) * time.Millisecond
	if waitTimeout <= 0 {
		waitTimeout = 30 * time.Second
	}
	isGCPTos := oauthAuthMethod(decodeToken(token)) != "consumer"
	return true, &ideReloadPlan{
		mode:        mode,
		waitTimeout: waitTimeout,
		email:       email,
		isGCPTos:    isGCPTos,
	}
}

func (a *Application) applyAccount(ctx context.Context, token, email string) bool {
	return a.applyAccountWithMode(ctx, token, email, "")
}

func (a *Application) applyAccountWithMode(ctx context.Context, token, email, overrideMode string) bool {
	return a.applyAccountWithModeManual(ctx, token, email, overrideMode, true)
}

func (a *Application) applyAccountWithModeManual(ctx context.Context, token, email, overrideMode string, recordManual bool) bool {
	var record func(string) error
	if recordManual {
		record = a.recordManualSwitch
	}
	return a.applyAccountThenRecord(ctx, token, email, overrideMode, record)
}

// applyAccountThenRecord applies the credentials, then runs record before the
// IDE reload. A caller that already holds the auto-swap lock must pass
// recordManualSwitchLocked: taking the lock twice in one process never returns.
func (a *Application) applyAccountThenRecord(ctx context.Context, token, email, overrideMode string, record func(string) error) bool {
	ok, plan := a.applyAccountCore(ctx, token, email, overrideMode)
	if !ok {
		return false
	}
	if record != nil {
		a.traceStateSaveError(record(email))
	}
	if plan == nil {
		return true
	}
	a.reloadIDEForSwitch(ctx, plan.mode, plan.waitTimeout, plan.email, plan.isGCPTos)
	return true
}

// applyAccountWithAsyncIDE applies account credentials, local identity, and
// history synchronously, then runs any IDE reload on a detached bounded context
// in the background so CLI auto-swap never stalls on IDE idle waits.
func (a *Application) applyAccountWithAsyncIDE(ctx context.Context, token, email, overrideMode string) bool {
	ok, plan := a.applyAccountCore(ctx, token, email, overrideMode)
	if !ok || plan == nil {
		return ok
	}
	if !a.shouldRunAsyncIDEReload() {
		return true
	}
	timeout := plan.waitTimeout + 10*time.Second
	if timeout < 15*time.Second {
		timeout = 15 * time.Second
	}
	settings, _ := a.loadSettings()
	bootGateHoldCap := time.Duration(settings.AutoSwap.BootGateHoldCapMs) * time.Millisecond
	if bootGateHoldCap <= 0 {
		bootGateHoldCap = time.Duration(defaultBootGateHoldCapMs) * time.Millisecond
	}
	waitBootGate := settings.AutoSwap.BootGateEnabledOrDefault()
	onDone := asyncIDEReloadDoneHook
	go func(p ideReloadPlan) {
		if onDone != nil {
			defer onDone()
		}
		reloadCtx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		if waitBootGate {
			_ = WaitBootGateIdle(reloadCtx, a.paths, bootGateHoldCap)
		}
		a.reloadIDEForSwitchInternal(reloadCtx, p.mode, p.waitTimeout, p.email, p.isGCPTos, false)
	}(*plan)
	return true
}

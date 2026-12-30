package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"time"
)

func numericField(value any, keys ...string) (float64, bool) {
	if object, ok := value.(map[string]any); ok {
		for _, key := range keys {
			if number, ok := getFloat(object[key]); ok {
				return number, true
			}
		}
		for _, child := range object {
			if number, ok := numericField(child, keys...); ok {
				return number, true
			}
		}
	}
	if list, ok := value.([]any); ok {
		for _, child := range list {
			if number, ok := numericField(child, keys...); ok {
				return number, true
			}
		}
	}
	return 0, false
}

func stringField(value any, keys ...string) string {
	if object, ok := value.(map[string]any); ok {
		for _, key := range keys {
			if text := cleanText(getString(object, key)); text != "" {
				return text
			}
		}
		for _, child := range object {
			if text := stringField(child, keys...); text != "" {
				return text
			}
		}
	}
	if list, ok := value.([]any); ok {
		for _, child := range list {
			if text := stringField(child, keys...); text != "" {
				return text
			}
		}
	}
	return ""
}

type statuslineWindowKey struct {
	groupID string
	window  string
}

type parsedStatuslineQuota struct {
	groups      []any
	disabled    map[statuslineWindowKey]bool
	minFraction float64
	minReset    time.Time
	hasLimit    bool
}

func parseStatuslineQuotaBucketKey(key string, resetAt, now time.Time) (groupID, groupName, bucketID, bucketName, window string, ok bool) {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return "", "", "", "", "", false
	}
	switch {
	case strings.HasSuffix(lower, "-weekly") || strings.HasSuffix(lower, "_weekly") || strings.Contains(lower, "weekly"):
		window = "weekly"
	case strings.HasSuffix(lower, "-5h") || strings.HasSuffix(lower, "_5h") || strings.Contains(lower, "5h") || strings.Contains(lower, "5_hour") || strings.Contains(lower, "5-hour"):
		window = "5h"
	case !resetAt.IsZero():
		if resetAt.Sub(now) <= 5*time.Hour+10*time.Minute {
			window = "5h"
		} else {
			window = "weekly"
		}
	default:
		return "", "", "", "", "", false
	}
	switch {
	case strings.Contains(lower, "argon"):
		groupID, groupName = poolArgon, "Argon models"
	case strings.HasPrefix(lower, "gemini"):
		groupID, groupName = poolGemini, "Gemini models"
	case strings.HasPrefix(lower, "3p") || strings.HasPrefix(lower, "third_party") || strings.HasPrefix(lower, "third-party") || strings.HasPrefix(lower, "claude") || strings.HasPrefix(lower, "gpt"):
		groupID, groupName = poolThirdParty, "Claude and GPT models"
	default:
		trimmed := strings.TrimSuffix(strings.TrimSuffix(lower, "-"+window), "_"+window)
		groupID = quotaPoolForBucket(trimmed, window)
		groupName = titleWord(strings.ReplaceAll(groupID, "_", " "))
	}
	if !validQuotaID(groupID) || !validQuotaWindow(window) {
		return "", "", "", "", "", false
	}
	bucketID = cleanText(key)
	if bucketID == "" {
		bucketID = groupID + "-" + window
	}
	bucketName = window
	switch window {
	case "weekly":
		bucketName = "Weekly"
	case "5h":
		bucketName = "5-Hour"
	}
	return groupID, groupName, bucketID, bucketName, window, true
}

func parseStatuslineBucketReset(bucket map[string]any, now time.Time) time.Time {
	for _, k := range []string{"reset_time", "resetTime", "reset_at", "resetAt"} {
		if raw := strings.TrimSpace(getString(bucket, k)); raw != "" {
			if ts, err := parseUTC(raw); err == nil {
				return ts
			}
		}
	}
	for _, k := range []string{"reset_in_seconds", "resetInSeconds"} {
		if secs, ok := getFloat(bucket[k]); ok && !math.IsNaN(secs) && !math.IsInf(secs, 0) && secs >= 0 {
			return now.Add(time.Duration(secs * float64(time.Second))).UTC()
		}
	}
	return time.Time{}
}

type statuslineBucketEntry struct {
	estimated        bool
	id, name, window string
	fraction         float64
	resetAt          time.Time
}

type statuslineGroupEntry struct {
	id, name string
	buckets  map[string]statuslineBucketEntry
}

func parseStatuslineQuotaMap(rawQuota map[string]any, now time.Time) parsedStatuslineQuota {
	keys := make([]string, 0, len(rawQuota))
	for k := range rawQuota {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	byGroup := map[string]*statuslineGroupEntry{}
	out := parsedStatuslineQuota{disabled: map[statuslineWindowKey]bool{}}
	for _, key := range keys {
		bucket := getMap(rawQuota[key])
		if bucket == nil {
			continue
		}
		resetAt := parseStatuslineBucketReset(bucket, now)
		if bucket["disabled"] == true {
			if groupID, _, _, _, window, valid := parseStatuslineQuotaBucketKey(key, resetAt, now); valid {
				out.disabled[statuslineWindowKey{groupID: groupID, window: window}] = true
			}
			continue
		}
		frac, ok := getFloat(bucket["remaining_fraction"])
		if !ok {
			frac, ok = getFloat(bucket["remainingFraction"])
		}
		if !ok || math.IsNaN(frac) || math.IsInf(frac, 0) {
			continue
		}
		frac = max(0, min(1, frac))
		if !out.hasLimit || frac < out.minFraction || (frac == out.minFraction && !resetAt.IsZero() && (out.minReset.IsZero() || resetAt.Before(out.minReset))) {
			out.hasLimit = true
			out.minFraction = frac
			out.minReset = resetAt
		}
		if resetAt.IsZero() {
			continue
		}
		groupID, groupName, bucketID, bucketName, window, valid := parseStatuslineQuotaBucketKey(key, resetAt, now)
		if !valid {
			continue
		}
		delete(out.disabled, statuslineWindowKey{groupID: groupID, window: window})
		grp := byGroup[groupID]
		if grp == nil {
			grp = &statuslineGroupEntry{id: groupID, name: groupName, buckets: map[string]statuslineBucketEntry{}}
			byGroup[groupID] = grp
		}
		prev, exists := grp.buckets[window]
		if !exists || frac < prev.fraction || (frac == prev.fraction && resetAt.Before(prev.resetAt)) {
			grp.buckets[window] = statuslineBucketEntry{id: bucketID, name: bucketName, window: window, fraction: frac, resetAt: resetAt}
		}
	}
	out.groups = buildStatuslineQuotaGroups(byGroup)
	return out
}

func buildStatuslineQuotaGroups(byGroup map[string]*statuslineGroupEntry) []any {
	rank := map[string]int{poolGemini: 0, poolThirdParty: 1, poolArgon: 2}
	groupRank := func(id string) int {
		if r, ok := rank[id]; ok {
			return r
		}
		return 3
	}
	groupIDs := make([]string, 0, len(byGroup))
	for id := range byGroup {
		groupIDs = append(groupIDs, id)
	}
	sort.Slice(groupIDs, func(i, j int) bool {
		if ri, rj := groupRank(groupIDs[i]), groupRank(groupIDs[j]); ri != rj {
			return ri < rj
		}
		return groupIDs[i] < groupIDs[j]
	})
	groups := make([]any, 0, len(groupIDs))
	for _, id := range groupIDs {
		grp := byGroup[id]
		buckets := make([]any, 0, len(grp.buckets))
		for _, win := range []string{"weekly", "5h"} {
			if b, ok := grp.buckets[win]; ok {
				bucket := map[string]any{"id": b.id, "name": b.name, "window": b.window, "remaining_fraction": b.fraction, "reset_at": isoTime(b.resetAt)}
				if b.estimated {
					bucket["reset_estimated"] = true
				}
				buckets = append(buckets, bucket)
			}
		}
		if len(buckets) > 0 {
			groups = append(groups, map[string]any{"id": grp.id, "name": grp.name, "buckets": buckets})
		}
	}
	return groups
}

func statuslineModelName(obj map[string]any) string {
	if obj == nil {
		return ""
	}
	if modelObj := getMap(obj["model"]); modelObj != nil {
		return firstString(cleanText(getString(modelObj, "display_name")), cleanText(getString(modelObj, "id")))
	}
	return cleanText(getString(obj, "model"))
}

func canonicalStatuslineTierID(planTier string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(planTier))
	isTrial := tierTextLooksTrial(lower)
	switch {
	case strings.Contains(lower, "ultra lite") || strings.Contains(lower, "ultra-lite") || strings.Contains(lower, "ultra_lite"):
		return "g1-ultra-lite-tier", !isTrial
	case strings.Contains(lower, "ultra"):
		return "g1-ultra-tier", !isTrial
	case strings.Contains(lower, "pro"):
		return "g1-pro-tier", !isTrial
	case strings.Contains(lower, "free"):
		return "free-tier", false
	default:
		return strings.NewReplacer(" ", "-", "_", "-").Replace(lower), false
	}
}

func statuslineSnapshotTier(existing Account, planTier string) map[string]any {
	if existing != nil {
		if tier, ok := normalizeSnapshotTier(getMap(getMap(existing["quota_snapshot"])["tier"])); ok {
			delete(tier, "hub")
			return tier
		}
	}
	if planTier = cleanText(planTier); planTier != "" {
		id, paid := canonicalStatuslineTierID(planTier)
		out := map[string]any{"id": id, "name": planTier, "paid": paid}
		if tierTextLooksTrial(planTier) {
			out["trial"] = true
		}
		return out
	}
	return map[string]any{"id": "unknown", "name": "Unknown"}
}

func indexStatuslineGroups(rawGroups []any) map[string]*statuslineGroupEntry {
	byGroup := map[string]*statuslineGroupEntry{}
	for _, rawGroup := range rawGroups {
		g := getMap(rawGroup)
		id := strings.ToLower(cleanText(getString(g, "id")))
		if id == "" {
			continue
		}
		entry := &statuslineGroupEntry{id: id, name: firstString(cleanText(getString(g, "name")), titleWord(strings.ReplaceAll(id, "_", " "))), buckets: map[string]statuslineBucketEntry{}}
		for _, rawBucket := range getSlice(g["buckets"]) {
			b := getMap(rawBucket)
			win := getString(b, "window")
			frac, ok := getFloat(b["remaining_fraction"])
			resetAt, err := parseUTC(getString(b, "reset_at"))
			if !ok || err != nil || !validQuotaWindow(win) {
				continue
			}
			entry.buckets[win] = statuslineBucketEntry{estimated: b["reset_estimated"] == true, id: firstString(cleanText(getString(b, "id")), id+"-"+win), name: firstString(cleanText(getString(b, "name")), win), window: win, fraction: max(0, min(1, frac)), resetAt: resetAt}
		}
		if len(entry.buckets) > 0 {
			byGroup[id] = entry
		}
	}
	return byGroup
}

// mergeStatuslineGroupsWithExisting merges a partial statusline quota map into
// existing hydrated groups: pools absent from rawQuota are kept intact, omitted
// non-expired windows within a pool are kept, and explicitly disabled windows
// are removed.
func mergeStatuslineGroupsWithExisting(existing Account, incomingGroups []any, disabled map[statuslineWindowKey]bool, now time.Time) []any {
	byGroup := indexStatuslineGroups(incomingGroups)
	existingGroups := indexStatuslineGroups(quotaGroups(existing))
	for exID, exGrp := range existingGroups {
		incGrp := byGroup[exID]
		if incGrp == nil {
			kept := map[string]statuslineBucketEntry{}
			for win, b := range exGrp.buckets {
				if disabled[statuslineWindowKey{groupID: exID, window: win}] {
					continue
				}
				kept[win] = b
			}
			if len(kept) > 0 {
				byGroup[exID] = &statuslineGroupEntry{id: exGrp.id, name: exGrp.name, buckets: kept}
			}
			continue
		}
		for win, b := range exGrp.buckets {
			if _, present := incGrp.buckets[win]; present {
				continue
			}
			if disabled[statuslineWindowKey{groupID: exID, window: win}] {
				continue
			}
			if !b.resetAt.IsZero() && b.resetAt.After(now) {
				incGrp.buckets[win] = b
			}
		}
	}
	return buildStatuslineQuotaGroups(byGroup)
}

func (a *Application) persistStatuslineQuota(email, planTier string, parsed parsedStatuslineQuota, now time.Time) {
	email = normalizeEmail(email)
	if a == nil || a.store == nil || email == "" || len(parsed.groups) == 0 {
		return
	}
	accounts, err := a.store.Load(false)
	if err != nil || accounts == nil {
		return
	}
	existing, ok := accounts.Get(email)
	if !ok {
		return
	}
	mergedGroups := mergeStatuslineGroupsWithExisting(existing, parsed.groups, parsed.disabled, now)
	snap := map[string]any{
		"observed_at": isoTime(now),
		"tier":        statuslineSnapshotTier(existing, planTier),
		"groups":      mergedGroups,
	}
	if getMap(snap["tier"])["aicode"] == true {
		snap = withStoredModelCatalog(snap, existing)
	}
	norm, err := normalizeQuotaSnapshot(snap, email)
	if err != nil {
		return
	}
	_ = a.store.SaveQuotaCache(map[string]QuotaCacheUpdate{
		email: {
			Snapshot:    norm,
			HasSnapshot: true,
		},
	})
}

func (a *Application) statuslineFromInput(value any) string {
	obj, _ := value.(map[string]any)
	email := firstString(cleanText(getString(obj, "email")), stringField(value, "email", "account_email", "account"))
	planTier := firstString(cleanText(getString(obj, "plan_tier")), stringField(value, "plan_tier", "plan", "tier"))
	plan := firstString(firstString(planTier, statuslineModelName(obj)), stringField(value, "model"))

	var remaining float64
	var hasRemaining bool
	var reset string

	rawQuota := getMap(obj["quota"])
	hasQuotaMap := len(rawQuota) > 0
	if hasQuotaMap {
		now := time.Now().UTC()
		parsed := parseStatuslineQuotaMap(rawQuota, now)
		if parsed.hasLimit {
			remaining, hasRemaining = parsed.minFraction*100, true
			if !parsed.minReset.IsZero() {
				reset = isoTime(parsed.minReset)
			}
			a.persistStatuslineQuota(email, planTier, parsed, now)
		}
	}
	if !hasRemaining && !hasQuotaMap {
		remaining, hasRemaining = numericField(value, "remaining_percent", "quota_percent", "remaining_pct", "remainingPercent")
	}
	if !hasRemaining && !hasQuotaMap {
		if fraction, ok := numericField(value, "remaining_fraction", "remainingFraction"); ok {
			remaining, hasRemaining = fraction*100, true
		}
	}
	if !hasRemaining && !hasQuotaMap {
		if used, ok := numericField(value, "used_percent"); ok {
			remaining, hasRemaining = 100-used, true
		}
	}
	if obj != nil {
		if known, present := obj["known"].(bool); present && !known {
			hasRemaining = false
		}
	}
	if reset == "" && !hasQuotaMap {
		reset = stringField(value, "reset_at", "resetAt", "reset_time", "resetTime")
	}
	parts := []string{"agy-swap"}
	if email != "" {
		parts = append(parts, email)
	}
	if plan != "" {
		parts = append(parts, plan)
	}
	if hasRemaining {
		parts = append(parts, fmt.Sprintf("quota %.0f%%", max(0, min(100, remaining))))
	}
	if !hasRemaining {
		parts = append(parts, "quota unknown")
	}
	if reset != "" {
		if parsed, err := parseUTC(reset); err == nil {
			reset = parsed.Local().Format("15:04")
		}
		parts = append(parts, "reset "+reset)
	}
	if seg := a.supervisorBlockedSegment(time.Now().UTC()); seg != "" {
		parts = append(parts, seg)
	}
	if len(parts) == 1 {
		parts = append(parts, "ready")
	}
	return strings.Join(parts, " · ")
}

func (a *Application) cmdStatusline(ctx context.Context, opts extendedOptions, positional []string) int {
	sub := "render"
	if len(positional) > 0 {
		sub = positional[0]
	}
	switch sub {
	case "switch":
		return a.cmdStatuslineSwitch(ctx, opts, positional[1:])
	case "render", "run":
		var data []byte
		if !a.stdinTTY && a.In != nil {
			var readErr error
			data, readErr = io.ReadAll(io.LimitReader(a.In, maxTokenBytes+1))
			if readErr != nil {
				return a.extendedError("statusline render", opts, readErr)
			}
		}
		if len(data) > maxTokenBytes {
			return a.extendedError("statusline render", opts, errors.New("statusline input exceeds limit"))
		}
		var value any
		if strings.TrimSpace(string(data)) != "" {
			if err := json.Unmarshal(data, &value); err != nil {
				return a.extendedError("statusline render", opts, fmt.Errorf("invalid statusline JSON: %w", err))
			}
		} else {
			accounts, err := a.store.Load(false)
			if err != nil {
				return a.extendedError("statusline render", opts, err)
			}
			active := a.activeEmail(ctx, accounts, a.credentials.Current(ctx))
			if account, ok := accounts.Get(active); ok {
				remaining, group, reset, known := snapshotMinimum(account)
				value = map[string]any{"email": active, "remaining_percent": remaining, "group": group, "known": known}
				if known && !reset.IsZero() {
					value.(map[string]any)["reset_at"] = isoTime(reset)
				}
			} else {
				value = map[string]any{"email": active}
			}
		}
		line := a.statuslineFromInput(value)
		if opts.Colab {
			if seg := a.colabStatuslineSegment(ctx); seg != "" {
				line += " · " + seg
			}
		}
		if opts.JSON {
			return a.extendedResult("statusline render", opts, map[string]string{"text": line}, nil)
		}
		fmt.Fprintln(a.Out, line)
		return 0
	case "install":
		settings, err := a.loadSettings()
		if err != nil {
			return a.extendedError("statusline install", opts, err)
		}
		settings.Statusline = StatuslineConfig{Installed: true, Command: "agy-swap statusline render"}
		if err := a.store.SaveSettings(settings); err != nil {
			return a.extendedError("statusline install", opts, err)
		}
		data := map[string]any{"installed": true, "command": settings.Statusline.Command, "hint": "pipe your CLI statusline JSON into: agy-swap statusline render"}
		if opts.JSON {
			return a.extendedResult("statusline install", opts, data, nil)
		}
		fmt.Fprintln(a.Out, data["hint"])
		return 0
	case "uninstall":
		settings, err := a.loadSettings()
		if err != nil {
			return a.extendedError("statusline uninstall", opts, err)
		}
		settings.Statusline = StatuslineConfig{}
		if err := a.store.SaveSettings(settings); err != nil {
			return a.extendedError("statusline uninstall", opts, err)
		}
		if opts.JSON {
			return a.extendedResult("statusline uninstall", opts, map[string]any{"installed": false}, nil)
		}
		return 0
	case "test":
		line := a.statuslineFromInput(map[string]any{"email": "test@example.com", "remaining_percent": 42, "plan": "Google AI Pro", "reset_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
		if opts.JSON {
			return a.extendedResult("statusline test", opts, map[string]string{"text": line}, nil)
		}
		fmt.Fprintln(a.Out, line)
		return 0
	default:
		return a.extendedError("statusline", opts, fmt.Errorf("unknown subcommand %q", sub))
	}
}

package colab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	maxSessionsFileBytes = 4 * 1024 * 1024
	maxLedgerFileBytes   = 4 * 1024 * 1024
	maxCacheFileBytes    = 4 * 1024 * 1024
	maxReadmeFileBytes   = 1024 * 1024
)

type cachedSlotMeta struct {
	Email       string     `json:"email,omitempty"`
	Fingerprint string     `json:"fingerprint,omitempty"`
	Usage       *UsageInfo `json:"usage,omitempty"`
	UpdatedAt   string     `json:"updated_at_utc,omitempty"`
}

func (m *cachedSlotMeta) UnmarshalJSON(data []byte) error {
	type canonical cachedSlotMeta
	var raw struct {
		canonical
		ADCFingerprint    string   `json:"adc_fingerprint"`
		BalanceUnits      *float64 `json:"balance_units"`
		UsageRatePerHr    *float64 `json:"usage_rate_per_hr"`
		ActiveAssignments *int     `json:"active_assignments"`
		ObservedAtUTC     string   `json:"observed_at_utc"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*m = cachedSlotMeta(raw.canonical)
	if m.Fingerprint == "" && raw.ADCFingerprint != "" {
		m.Fingerprint = raw.ADCFingerprint
	}
	if m.UpdatedAt == "" && raw.ObservedAtUTC != "" {
		m.UpdatedAt = raw.ObservedAtUTC
	}
	if m.Usage == nil && (raw.BalanceUnits != nil || raw.UsageRatePerHr != nil || raw.ActiveAssignments != nil) {
		m.Usage = &UsageInfo{
			BalanceUnits:      raw.BalanceUnits,
			UsageRatePerHr:    raw.UsageRatePerHr,
			ActiveAssignments: raw.ActiveAssignments,
			ObservedAtUTC:     raw.ObservedAtUTC,
			Source:            "cache",
		}
	}
	return nil
}

type metaCache struct {
	SchemaVersion int                       `json:"schema_version"`
	Slots         map[string]cachedSlotMeta `json:"slots"`
}

type rawSessionEntry struct {
	Name           string `json:"name"`
	Endpoint       string `json:"endpoint"`
	Accelerator    string `json:"accelerator"`
	Variant        string `json:"variant"`
	MachineShape   string `json:"machine_shape"`
	TokenExpiresAt string `json:"token_expires_at"`
	LastExecution  []any  `json:"last_execution"`
	Running        any    `json:"running"`
	URL            string `json:"url"`
}

type ledgerEntry struct {
	SessionName         string
	EndpointID          string
	GPUType             string
	AccountSlot         string
	Project             string
	Purpose             string
	OwnerAgent          string
	OwnerConversationID string
	CreatedAtUTC        string
	StoppedAtUTC        string
	ReleasedAtUTC       string
	UpdatedAtUTC        string
	Status              string
	SharingPolicy       string
	KeepaliveLog        string
	Bucket              string
	LatestTime          time.Time
	HasLatestTime       bool
}

type slotCandidate struct {
	info        SlotInfo
	fingerprint string
}

// DiscoverLocal discovers local Colab slots, accounts, passive GPU rentals, and ledger metadata without network calls.
func DiscoverLocal(cfg Config, accounts []AccountRef) Snapshot {
	resolved := ResolveConfig(cfg)
	now := resolved.Clock().UTC()

	snap := Snapshot{
		SchemaVersion:  SchemaVersion,
		GeneratedAtUTC: now.Format(time.RFC3339),
		LiveProbed:     false,
		Slots:          []SlotInfo{},
		Unbound:        []AccountRef{},
		Alerts:         []AlertItem{},
	}

	cache := loadMetaCache(resolved.MetaCachePath)
	readmeEmails := parseAccountsREADME(filepath.Join(resolved.AccountsDir, "README.md"))

	var candidates []slotCandidate

	defaultDirInfo, defaultDirErr := os.Stat(resolved.DefaultColabDir)
	defaultDirExists := defaultDirErr == nil && defaultDirInfo.IsDir()
	_, cacheHasDefault := cache.Slots["default"]
	if defaultDirExists || readmeEmails["default"] != "" || cacheHasDefault || resolved.SlotFilter == "default" {
		authStatus := "unconfigured"
		if defaultDirExists {
			authStatus = "ready"
		}
		defSlot := SlotInfo{
			Slot:         "default",
			AuthType:     "oauth2_keyring",
			AuthStatus:   authStatus,
			ConfigDir:    resolved.DefaultColabDir,
			SessionsFile: filepath.Join(resolved.DefaultColabDir, "sessions.json"),
			Usage:        UsageInfo{Source: "none"},
			GPUs:         []GPURental{},
		}
		if runtime.GOOS != "windows" {
			if sessInfo, sessErr := os.Stat(defSlot.SessionsFile); sessErr == nil && !sessInfo.IsDir() {
				if perm := sessInfo.Mode().Perm(); perm != 0o600 {
					msg := fmt.Sprintf("sessions.json mode %04o != 0600", perm)
					defSlot.PermissionWarnings = append(defSlot.PermissionWarnings, msg)
					snap.Alerts = append(snap.Alerts, AlertItem{
						Level:   "warn",
						Code:    "permission",
						Slot:    "default",
						Message: msg,
					})
				}
			}
		}
		candidates = append(candidates, slotCandidate{info: defSlot})
	}

	if resolved.AccountsDir != "" {
		if entries, readErr := os.ReadDir(resolved.AccountsDir); readErr == nil {
			for _, entry := range entries {
				if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
					continue
				}
				slotName := entry.Name()
				if slotName == "default" {
					continue
				}
				cand := inspectIsolatedSlot(resolved.AccountsDir, slotName, &snap.Alerts)
				candidates = append(candidates, cand)
			}
		}
	}

	sort.Slice(candidates, func(i, j int) bool {
		return naturalSlotLess(candidates[i].info.Slot, candidates[j].info.Slot)
	})

	homeDir, homeErr := os.UserHomeDir()
	if homeErr != nil {
		homeDir = ""
	}
	for i := range candidates {
		slot := &candidates[i].info
		fp := candidates[i].fingerprint

		resolveSlotCachedMeta(slot, fp, cache, readmeEmails)

		rentals, sessAlerts := parseSessionsFile(slot.Slot, slot.SessionsFile, homeDir, now)
		slot.GPUs = append(slot.GPUs, rentals...)
		snap.Alerts = append(snap.Alerts, sessAlerts...)
	}

	// Join accounts across all discovered slots before SlotFilter so Unbound stays accurate.
	boundEmails := joinAccounts(candidates, accounts)
	for _, acc := range accounts {
		norm := strings.ToLower(strings.TrimSpace(acc.Email))
		if norm == "" || !boundEmails[norm] {
			snap.Unbound = append(snap.Unbound, acc)
		}
	}

	// Filter slots if SlotFilter is set.
	for _, cand := range candidates {
		if resolved.SlotFilter != "" && cand.info.Slot != resolved.SlotFilter {
			continue
		}
		snap.Slots = append(snap.Slots, cand.info)
	}
	if resolved.SlotFilter != "" {
		filteredAlerts := make([]AlertItem, 0, len(snap.Alerts))
		for _, alert := range snap.Alerts {
			if alert.Slot == "" || alert.Slot == resolved.SlotFilter {
				filteredAlerts = append(filteredAlerts, alert)
			}
		}
		snap.Alerts = filteredAlerts
	}

	ledgerEntries, ledgerExists := parseLedgerFile(resolved.LedgerPath)
	if ledgerExists {
		applyLedgerEnrichment(&snap, ledgerEntries, resolved.SlotFilter)
	}

	for i := range snap.Slots {
		for j := range snap.Slots[i].GPUs {
			g := &snap.Slots[i].GPUs[j]
			if g.Source == "ledger_only" || g.IsForeign {
				continue
			}
			g.Load = CollectGPULoad(*g, resolved.HistoryDir, now, resolved.StaleAfter)
		}
	}

	snap.Summary = snap.ComputeSummary()
	return snap
}

// BuildSnapshot discovers local slots and optionally runs read-only live Colab CLI probes.
func BuildSnapshot(ctx context.Context, cfg Config, accounts []AccountRef, live bool, runner CommandRunner) Snapshot {
	snap := DiscoverLocal(cfg, accounts)
	if !live {
		return snap
	}
	return ProbeLive(ctx, snap, cfg, runner)
}

func inspectIsolatedSlot(accountsDir string, slotName string, alerts *[]AlertItem) slotCandidate {
	slotDir := filepath.Join(accountsDir, slotName)
	adcPath := filepath.Join(slotDir, "adc.json")
	pendingPath := filepath.Join(slotDir, ".oauth_pending.json")
	sessionsPath := filepath.Join(slotDir, "sessions.json")

	slot := SlotInfo{
		Slot:         slotName,
		AuthType:     "adc",
		AuthStatus:   "unconfigured",
		ConfigDir:    slotDir,
		SessionsFile: sessionsPath,
		Usage:        UsageInfo{Source: "none"},
		GPUs:         []GPURental{},
	}

	var fingerprint string
	// SECURITY: os.Stat only — never open or read adc.json or .oauth_pending.json.
	adcInfo, adcErr := os.Stat(adcPath)
	if adcErr == nil && !adcInfo.IsDir() {
		slot.AuthStatus = "ready"
		fingerprint = fmt.Sprintf("%d:%d", adcInfo.ModTime().UnixNano(), adcInfo.Size())
	} else {
		pendingInfo, pendingErr := os.Stat(pendingPath)
		if pendingErr == nil && !pendingInfo.IsDir() {
			slot.AuthStatus = "pending_auth"
		}
	}

	if runtime.GOOS != "windows" {
		if dirInfo, dirErr := os.Stat(slotDir); dirErr == nil {
			if perm := dirInfo.Mode().Perm(); perm != 0o700 {
				msg := fmt.Sprintf("slot directory mode %04o != 0700", perm)
				slot.PermissionWarnings = append(slot.PermissionWarnings, msg)
				*alerts = append(*alerts, AlertItem{
					Level:   "warn",
					Code:    "permission",
					Slot:    slotName,
					Message: msg,
				})
			}
		}
		if adcErr == nil && !adcInfo.IsDir() {
			if perm := adcInfo.Mode().Perm(); perm != 0o600 {
				msg := fmt.Sprintf("adc.json mode %04o != 0600", perm)
				slot.PermissionWarnings = append(slot.PermissionWarnings, msg)
				*alerts = append(*alerts, AlertItem{
					Level:   "warn",
					Code:    "permission",
					Slot:    slotName,
					Message: msg,
				})
			}
		}
		if sessInfo, sessErr := os.Stat(sessionsPath); sessErr == nil && !sessInfo.IsDir() {
			if perm := sessInfo.Mode().Perm(); perm != 0o600 {
				msg := fmt.Sprintf("sessions.json mode %04o != 0600", perm)
				slot.PermissionWarnings = append(slot.PermissionWarnings, msg)
				*alerts = append(*alerts, AlertItem{
					Level:   "warn",
					Code:    "permission",
					Slot:    slotName,
					Message: msg,
				})
			}
		}
	}

	return slotCandidate{info: slot, fingerprint: fingerprint}
}

func resolveSlotCachedMeta(slot *SlotInfo, fp string, cache metaCache, readmeEmails map[string]string) {
	slot.EmailSource = "unknown"
	cached, hasCached := cache.Slots[slot.Slot]
	cacheValid := false
	if hasCached {
		if slot.AuthType == "oauth2_keyring" {
			cacheValid = cached.Fingerprint == ""
		} else if fp != "" && cached.Fingerprint == fp {
			cacheValid = true
		}
	}

	if cacheValid && strings.TrimSpace(cached.Email) != "" {
		slot.Email = strings.TrimSpace(cached.Email)
		slot.EmailSource = "cache"
	} else if rmEmail := strings.TrimSpace(readmeEmails[slot.Slot]); rmEmail != "" {
		slot.Email = rmEmail
		slot.EmailSource = "readme"
	}

	if cacheValid && cached.Usage != nil {
		u := *cached.Usage
		u.Source = "cache"
		slot.Usage = u
	}
}

func joinAccounts(candidates []slotCandidate, accounts []AccountRef) map[string]bool {
	byEmail := make(map[string]AccountRef, len(accounts))
	for _, acc := range accounts {
		norm := strings.ToLower(strings.TrimSpace(acc.Email))
		if norm != "" {
			byEmail[norm] = acc
		}
	}
	bound := make(map[string]bool)
	for i := range candidates {
		norm := strings.ToLower(strings.TrimSpace(candidates[i].info.Email))
		if norm == "" {
			continue
		}
		if acc, ok := byEmail[norm]; ok {
			accCopy := acc
			candidates[i].info.Account = &accCopy
			bound[norm] = true
		}
	}
	return bound
}

func parseSessionsFile(slotName string, path string, homeDir string, now time.Time) ([]GPURental, []AlertItem) {
	f, _, openErr := openRegularFileReadOnly(path)
	if openErr != nil {
		return nil, nil
	}
	defer func() { _ = f.Close() }()

	data, readErr := io.ReadAll(io.LimitReader(f, maxSessionsFileBytes))
	if readErr != nil {
		return nil, []AlertItem{{
			Level:   "warn",
			Code:    "probe_error",
			Slot:    slotName,
			Message: fmt.Sprintf("failed to read sessions.json: %v", readErr),
		}}
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "{}" || trimmed == "[]" {
		return nil, nil
	}

	var rawEntries []rawSessionEntry
	if strings.HasPrefix(trimmed, "[") {
		if arrErr := json.Unmarshal([]byte(trimmed), &rawEntries); arrErr != nil {
			return nil, []AlertItem{{
				Level:   "warn",
				Code:    "probe_error",
				Slot:    slotName,
				Message: "corrupt sessions.json array",
			}}
		}
	} else {
		var objMap map[string]rawSessionEntry
		if objErr := json.Unmarshal([]byte(trimmed), &objMap); objErr != nil {
			return nil, []AlertItem{{
				Level:   "warn",
				Code:    "probe_error",
				Slot:    slotName,
				Message: "corrupt sessions.json object",
			}}
		}
		keys := make([]string, 0, len(objMap))
		for k := range objMap {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			entry := objMap[k]
			if entry.Name == "" {
				entry.Name = k
			}
			rawEntries = append(rawEntries, entry)
		}
	}

	var rentals []GPURental
	var alerts []AlertItem
	for _, raw := range rawEntries {
		gpuType := strings.TrimSpace(raw.Accelerator)
		if strings.EqualFold(gpuType, "NONE") || gpuType == "" {
			if strings.EqualFold(raw.Variant, "DEFAULT") || strings.EqualFold(raw.Variant, "CPU") || strings.EqualFold(gpuType, "NONE") {
				gpuType = "CPU"
			}
		}
		execTarget, execAt := extractLastExecution(raw.LastExecution, homeDir)
		rental := GPURental{
			Slot:           slotName,
			SessionName:    strings.TrimSpace(raw.Name),
			GPUType:        gpuType,
			EndpointID:     strings.TrimSpace(raw.Endpoint),
			Variant:        strings.TrimSpace(raw.Variant),
			MachineShape:   strings.TrimSpace(raw.MachineShape),
			Region:         extractRegionFromURL(raw.URL),
			Source:         "local",
			Running:        stringifyRunning(raw.Running),
			LastExecTarget: execTarget,
			LastExecAt:     execAt,
			TokenExpiresAt: strings.TrimSpace(raw.TokenExpiresAt),
			Load: GPULoadInfo{
				Status:          "unknown",
				TelemetrySource: "none",
			},
		}
		if rental.TokenExpiresAt != "" {
			if exp, ok := ParseTimestampUTC(rental.TokenExpiresAt, false); ok && exp.Before(now) {
				alerts = append(alerts, AlertItem{
					Level:       "warn",
					Code:        "token_expired",
					Slot:        slotName,
					SessionName: rental.SessionName,
					Message:     fmt.Sprintf("runtime token expired at %s", exp.Format(time.RFC3339)),
				})
			}
		}
		rentals = append(rentals, rental)
	}
	return rentals, alerts
}

func extractRegionFromURL(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	u, parseErr := url.Parse(trimmed)
	if parseErr != nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return ""
	}
	parts := strings.Split(host, ".")
	for i := 1; i < len(parts); i++ {
		if parts[i] == "prod" && parts[i-1] != "" {
			return parts[i-1]
		}
	}
	return ""
}

func extractLastExecution(arr []any, homeDir string) (string, string) {
	if len(arr) == 0 {
		return "", ""
	}
	var target string
	var ts string
	if s, ok := arr[0].(string); ok {
		target = sanitizeHostHomePrefix(scrubInlineSecrets(strings.TrimSpace(s)), homeDir)
	}
	for i := len(arr) - 1; i >= 1; i-- {
		s, ok := arr[i].(string)
		if !ok {
			continue
		}
		trimmed := strings.TrimSpace(s)
		if trimmed != "" {
			ts = trimmed
			break
		}
	}
	return target, ts
}

func sanitizeHostHomePrefix(val string, homeDir string) string {
	if val == "" || homeDir == "" {
		return val
	}
	cleanHome := filepath.Clean(homeDir)
	if val == cleanHome {
		return "~"
	}
	sep := string(filepath.Separator)
	if strings.HasPrefix(val, cleanHome+sep) {
		return "~" + val[len(cleanHome):]
	}
	if strings.HasPrefix(val, cleanHome+"/") {
		return "~" + val[len(cleanHome):]
	}
	return val
}

func stringifyRunning(v any) string {
	switch typed := v.(type) {
	case string:
		return strings.TrimSpace(typed)
	case bool:
		if typed {
			return "running"
		}
		return ""
	default:
		return ""
	}
}

func parseAccountsREADME(path string) map[string]string {
	out := make(map[string]string)
	if strings.TrimSpace(path) == "" {
		return out
	}
	f, _, openErr := openRegularFileReadOnly(path)
	if openErr != nil {
		return out
	}
	defer func() { _ = f.Close() }()

	data, readErr := io.ReadAll(io.LimitReader(f, maxReadmeFileBytes))
	if readErr != nil {
		return out
	}

	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "|") {
			continue
		}
		cells := strings.Split(trimmed, "|")
		var slotCandidateName string
		var emailCandidate string
		for _, cell := range cells {
			clean := strings.TrimSpace(strings.Trim(cell, "`* "))
			if clean == "" || strings.HasPrefix(clean, "---") {
				continue
			}
			if strings.Contains(clean, "@") && !strings.ContainsAny(clean, " \t") {
				if emailCandidate == "" {
					emailCandidate = clean
				}
				continue
			}
			if slotCandidateName == "" && isValidSlotToken(clean) {
				slotCandidateName = clean
			}
		}
		if slotCandidateName != "" && emailCandidate != "" {
			if _, exists := out[slotCandidateName]; !exists {
				out[slotCandidateName] = emailCandidate
			}
		}
	}
	return out
}

func isValidSlotToken(s string) bool {
	if s == "default" {
		return true
	}
	if strings.HasPrefix(s, "slot") && len(s) > 4 {
		return true
	}
	return false
}

func loadMetaCache(path string) metaCache {
	empty := metaCache{
		SchemaVersion: SchemaVersion,
		Slots:         make(map[string]cachedSlotMeta),
	}
	if strings.TrimSpace(path) == "" {
		return empty
	}
	f, _, openErr := openRegularFileReadOnly(path)
	if openErr != nil {
		return empty
	}
	defer func() { _ = f.Close() }()

	data, readErr := io.ReadAll(io.LimitReader(f, maxCacheFileBytes))
	if readErr != nil {
		return empty
	}
	var loaded metaCache
	if unmarshalErr := json.Unmarshal(data, &loaded); unmarshalErr != nil {
		return empty
	}
	if loaded.Slots == nil {
		loaded.Slots = make(map[string]cachedSlotMeta)
	}
	if loaded.SchemaVersion == 0 {
		loaded.SchemaVersion = SchemaVersion
	}
	return loaded
}

func saveMetaCache(path string, cache metaCache) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if cache.SchemaVersion == 0 {
		cache.SchemaVersion = SchemaVersion
	}
	if cache.Slots == nil {
		cache.Slots = make(map[string]cachedSlotMeta)
	}

	rawBytes, marshalErr := json.Marshal(cache)
	if marshalErr != nil {
		return marshalErr
	}
	var generic any
	if unmarshalErr := json.Unmarshal(rawBytes, &generic); unmarshalErr != nil {
		return unmarshalErr
	}
	scrubbed := ScrubSecrets(generic)
	cleanBytes, cleanErr := json.MarshalIndent(scrubbed, "", "  ")
	if cleanErr != nil {
		return cleanErr
	}
	cleanBytes = append(cleanBytes, '\n')

	dir := filepath.Dir(path)
	if mkdirErr := os.MkdirAll(dir, 0o700); mkdirErr != nil {
		return mkdirErr
	}

	tmpFile, tempErr := os.CreateTemp(dir, ".meta_cache-*.tmp")
	if tempErr != nil {
		return tempErr
	}
	tmpName := tmpFile.Name()
	cleanupNeeded := true
	defer func() {
		if cleanupNeeded {
			_ = os.Remove(tmpName)
		}
	}()

	if runtime.GOOS != "windows" {
		if chmodErr := tmpFile.Chmod(0o600); chmodErr != nil {
			_ = tmpFile.Close()
			return chmodErr
		}
	}
	if _, writeErr := tmpFile.Write(cleanBytes); writeErr != nil {
		_ = tmpFile.Close()
		return writeErr
	}
	if syncErr := tmpFile.Sync(); syncErr != nil {
		_ = tmpFile.Close()
		return syncErr
	}
	if closeErr := tmpFile.Close(); closeErr != nil {
		return closeErr
	}
	if renameErr := os.Rename(tmpName, path); renameErr != nil {
		return renameErr
	}
	cleanupNeeded = false
	return nil
}

func parseLedgerFile(path string) ([]ledgerEntry, bool) {
	if strings.TrimSpace(path) == "" {
		return nil, false
	}
	f, _, openErr := openRegularFileReadOnly(path)
	if openErr != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()

	data, readErr := io.ReadAll(io.LimitReader(f, maxLedgerFileBytes))
	if readErr != nil {
		return nil, false
	}

	var root map[string]any
	if unmarshalErr := json.Unmarshal(data, &root); unmarshalErr != nil {
		return nil, false
	}

	return loadLedgerEntries(root), true
}

func isTerminalLedgerStatus(entry ledgerEntry) bool {
	switch strings.ToLower(strings.TrimSpace(entry.Status)) {
	case "stopped", "released", "terminated", "deleted", "reclaimed":
		return true
	}
	return strings.TrimSpace(entry.StoppedAtUTC) != "" || strings.TrimSpace(entry.ReleasedAtUTC) != ""
}

func latestLedgerEntryTime(m map[string]any) (time.Time, bool) {
	var latest time.Time
	has := false
	for _, key := range []string{
		"stopped_at_utc",
		"stopped_utc",
		"stopped_at",
		"released_at_utc",
		"released_utc",
		"released_at",
		"updated_at_utc",
		"updated_utc",
		"updated_at",
		"created_at_utc",
		"created_utc",
		"created_at",
		"allocated_at_utc",
	} {
		raw := firstString(m, key)
		if raw == "" {
			continue
		}
		if ts, ok := ParseTimestampUTC(raw, false); ok {
			if !has || ts.After(latest) {
				latest = ts
				has = true
			}
		}
	}
	return latest, has
}

func ledgerEntryBeats(cand ledgerEntry, cur ledgerEntry) bool {
	candSessTerm := cand.Bucket == "sessions" && isTerminalLedgerStatus(cand)
	curSessTerm := cur.Bucket == "sessions" && isTerminalLedgerStatus(cur)
	if candSessTerm && cur.Bucket == "instances" && cur.Status == "active" {
		return true
	}
	if curSessTerm && cand.Bucket == "instances" && cand.Status == "active" {
		return false
	}

	if cand.HasLatestTime != cur.HasLatestTime {
		return cand.HasLatestTime
	}
	if cand.HasLatestTime && cur.HasLatestTime {
		if cand.LatestTime.After(cur.LatestTime) {
			return true
		}
		if cur.LatestTime.After(cand.LatestTime) {
			return false
		}
	}

	candTerm := isTerminalLedgerStatus(cand)
	curTerm := isTerminalLedgerStatus(cur)
	if candTerm != curTerm {
		return candTerm
	}
	if cand.Bucket != cur.Bucket {
		return cand.Bucket == "sessions"
	}
	return false
}

func mergeLedgerEntry(cur ledgerEntry, cand ledgerEntry) ledgerEntry {
	winner, loser := cur, cand
	if ledgerEntryBeats(cand, cur) {
		winner, loser = cand, cur
	}
	if winner.SessionName == "" {
		winner.SessionName = loser.SessionName
	}
	if winner.EndpointID == "" {
		winner.EndpointID = loser.EndpointID
	}
	if winner.GPUType == "" {
		winner.GPUType = loser.GPUType
	}
	if winner.AccountSlot == "" {
		winner.AccountSlot = loser.AccountSlot
	}
	if winner.Project == "" {
		winner.Project = loser.Project
	}
	if winner.Purpose == "" {
		winner.Purpose = loser.Purpose
	}
	if winner.OwnerAgent == "" {
		winner.OwnerAgent = loser.OwnerAgent
	}
	if winner.OwnerConversationID == "" {
		winner.OwnerConversationID = loser.OwnerConversationID
	}
	if winner.CreatedAtUTC == "" {
		winner.CreatedAtUTC = loser.CreatedAtUTC
	}
	if winner.SharingPolicy == "" {
		winner.SharingPolicy = loser.SharingPolicy
	}
	if winner.KeepaliveLog == "" {
		winner.KeepaliveLog = loser.KeepaliveLog
	}
	return winner
}

func loadLedgerEntries(root map[string]any) []ledgerEntry {
	var deduped []ledgerEntry
	byEndpoint := make(map[string]int)
	bySlotSession := make(map[string]int)
	bySession := make(map[string]int)

	registerKeys := func(idx int, e ledgerEntry) {
		if ep := strings.ToLower(strings.TrimSpace(e.EndpointID)); ep != "" {
			byEndpoint[ep] = idx
		}
		sl := strings.ToLower(strings.TrimSpace(e.AccountSlot))
		if sn := strings.ToLower(strings.TrimSpace(e.SessionName)); sn != "" {
			bySlotSession[sl+"::"+sn] = idx
			if _, exists := bySession[sn]; !exists {
				bySession[sn] = idx
			}
		}
	}

	findMatch := func(e ledgerEntry) int {
		normEP := strings.ToLower(strings.TrimSpace(e.EndpointID))
		normSlot := strings.ToLower(strings.TrimSpace(e.AccountSlot))
		normSess := strings.ToLower(strings.TrimSpace(e.SessionName))

		if normEP != "" {
			if idx, ok := byEndpoint[normEP]; ok {
				return idx
			}
		}
		if normSess != "" {
			var candidates []int
			if normSlot != "" {
				if idx, ok := bySlotSession[normSlot+"::"+normSess]; ok {
					candidates = append(candidates, idx)
				}
				if idx, ok := bySlotSession["::"+normSess]; ok {
					candidates = append(candidates, idx)
				}
			} else {
				if idx, ok := bySlotSession["::"+normSess]; ok {
					candidates = append(candidates, idx)
				}
				if idx, ok := bySlotSession["default::"+normSess]; ok {
					candidates = append(candidates, idx)
				}
				if idx, ok := bySession[normSess]; ok {
					candidates = append(candidates, idx)
				}
			}
			for _, idx := range candidates {
				existingEP := strings.ToLower(strings.TrimSpace(deduped[idx].EndpointID))
				if normEP != "" && existingEP != "" && normEP != existingEP {
					continue
				}
				return idx
			}
		}
		return -1
	}

	for _, key := range []string{"sessions", "instances"} {
		list, ok := root[key].([]any)
		if !ok || len(list) == 0 {
			continue
		}
		for _, item := range list {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			latestTS, hasLatest := latestLedgerEntryTime(m)
			entry := ledgerEntry{
				SessionName:         firstString(m, "session_name", "session", "name"),
				EndpointID:          firstString(m, "endpoint_id", "endpoint"),
				GPUType:             firstString(m, "gpu_type", "gpu", "requested_gpu", "gpu_model"),
				AccountSlot:         firstString(m, "account_slot", "slot"),
				Project:             firstString(m, "project", "owner_project"),
				Purpose:             firstString(m, "purpose", "task_summary", "task"),
				OwnerAgent:          firstString(m, "owner_agent", "agent"),
				OwnerConversationID: firstString(m, "owner_conversation_id", "conversation_id"),
				CreatedAtUTC:        firstString(m, "created_at_utc", "created_utc", "created_at", "allocated_at_utc"),
				StoppedAtUTC:        firstString(m, "stopped_at_utc", "stopped_utc", "stopped_at"),
				ReleasedAtUTC:       firstString(m, "released_at_utc", "released_utc", "released_at"),
				UpdatedAtUTC:        firstString(m, "updated_at_utc", "updated_utc", "updated_at"),
				Status:              strings.ToLower(firstString(m, "status")),
				SharingPolicy:       resolveSharingPolicy(m),
				KeepaliveLog:        firstString(m, "keepalive_log", "layer2_log"),
				Bucket:              key,
				LatestTime:          latestTS,
				HasLatestTime:       hasLatest,
			}
			if entry.SessionName == "" && entry.EndpointID == "" {
				continue
			}
			if entry.Status == "active" && isTerminalLedgerStatus(entry) {
				if strings.TrimSpace(entry.StoppedAtUTC) != "" {
					entry.Status = "stopped"
				} else if strings.TrimSpace(entry.ReleasedAtUTC) != "" {
					entry.Status = "released"
				}
			}

			if matchIdx := findMatch(entry); matchIdx >= 0 {
				deduped[matchIdx] = mergeLedgerEntry(deduped[matchIdx], entry)
				registerKeys(matchIdx, entry)
				registerKeys(matchIdx, deduped[matchIdx])
			} else {
				idx := len(deduped)
				deduped = append(deduped, entry)
				registerKeys(idx, entry)
			}
		}
	}
	return deduped
}

func resolveSharingPolicy(m map[string]any) string {
	raw := strings.ToLower(strings.TrimSpace(firstString(m, "sharing_policy")))
	if raw == "shared" || raw == "locked" {
		return raw
	}
	if b, ok := m["shared_compute_allowed"].(bool); ok && b {
		return "shared"
	}
	if b, ok := m["shared_use"].(bool); ok && b {
		return "shared"
	}
	if b, ok := m["do_not_touch_by_others"].(bool); ok && b {
		return "locked"
	}
	return ""
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok {
			trimmed := strings.TrimSpace(v)
			if trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func applyLedgerEnrichment(snap *Snapshot, entries []ledgerEntry, slotFilter string) {
	matchedEntry := make([]bool, len(entries))

	for i := range snap.Slots {
		slot := &snap.Slots[i]
		for j := range slot.GPUs {
			g := &slot.GPUs[j]
			idx := findMatchingLedgerIndex(g, slot.Slot, entries)
			if idx < 0 {
				if g.IsActiveGPU() && !g.IsForeign {
					snap.Alerts = append(snap.Alerts, AlertItem{
						Level:       "warn",
						Code:        "unregistered_gpu",
						Slot:        slot.Slot,
						SessionName: g.SessionName,
						Message:     fmt.Sprintf("active GPU session %q is not registered in ledger", g.SessionName),
					})
				}
				continue
			}
			matchedEntry[idx] = true
			e := entries[idx]
			g.Project = e.Project
			g.Purpose = e.Purpose
			g.OwnerAgent = e.OwnerAgent
			g.OwnerConversationID = e.OwnerConversationID
			g.CreatedAtUTC = e.CreatedAtUTC
			g.LedgerStatus = e.Status
			g.SharingPolicy = e.SharingPolicy
			g.KeepaliveLog = e.KeepaliveLog
		}
	}

	slotIndex := make(map[string]int, len(snap.Slots))
	for i := range snap.Slots {
		slotIndex[snap.Slots[i].Slot] = i
	}

	for idx, e := range entries {
		if matchedEntry[idx] {
			continue
		}
		if e.Status != "active" || isTerminalLedgerStatus(e) {
			continue
		}
		targetSlot := e.AccountSlot
		if targetSlot == "" {
			targetSlot = "default"
		}
		if slotFilter != "" && targetSlot != slotFilter {
			continue
		}
		snap.Alerts = append(snap.Alerts, AlertItem{
			Level:       "warn",
			Code:        "ledger_drift",
			Slot:        targetSlot,
			SessionName: e.SessionName,
			Message:     fmt.Sprintf("ledger active session %q missing from local sessions.json", e.SessionName),
		})
		if si, ok := slotIndex[targetSlot]; ok {
			snap.Slots[si].GPUs = append(snap.Slots[si].GPUs, GPURental{
				Slot:                targetSlot,
				SessionName:         e.SessionName,
				GPUType:             e.GPUType,
				EndpointID:          e.EndpointID,
				Variant:             "GPU",
				Source:              "ledger_only",
				Project:             e.Project,
				Purpose:             e.Purpose,
				OwnerAgent:          e.OwnerAgent,
				OwnerConversationID: e.OwnerConversationID,
				CreatedAtUTC:        e.CreatedAtUTC,
				LedgerStatus:        e.Status,
				SharingPolicy:       e.SharingPolicy,
				KeepaliveLog:        e.KeepaliveLog,
				Load: GPULoadInfo{
					Status:          "unknown",
					TelemetrySource: "none",
				},
			})
		}
	}
}

func findMatchingLedgerIndex(g *GPURental, slotName string, entries []ledgerEntry) int {
	best := -1
	for i, e := range entries {
		if g.EndpointID == "" || e.EndpointID == "" || g.EndpointID != e.EndpointID {
			continue
		}
		if e.AccountSlot == "" || e.AccountSlot == slotName {
			return i
		}
		if best < 0 {
			best = i
		}
	}
	if best >= 0 {
		return best
	}
	for i, e := range entries {
		if g.EndpointID != "" && e.EndpointID != "" && g.EndpointID != e.EndpointID {
			continue
		}
		if g.SessionName != "" && e.SessionName != "" && g.SessionName == e.SessionName {
			if e.AccountSlot == "" || e.AccountSlot == slotName {
				return i
			}
			if best < 0 {
				best = i
			}
		}
	}
	return best
}

func naturalSlotLess(a string, b string) bool {
	if a == b {
		return false
	}
	if a == "default" {
		return true
	}
	if b == "default" {
		return false
	}
	ca := splitNaturalChunks(a)
	cb := splitNaturalChunks(b)
	n := len(ca)
	if len(cb) < n {
		n = len(cb)
	}
	for i := 0; i < n; i++ {
		if ca[i].isNum && cb[i].isNum {
			if ca[i].num != cb[i].num {
				return ca[i].num < cb[i].num
			}
			continue
		}
		if ca[i].raw != cb[i].raw {
			return ca[i].raw < cb[i].raw
		}
	}
	if len(ca) != len(cb) {
		return len(ca) < len(cb)
	}
	return a < b
}

type naturalChunk struct {
	raw   string
	num   int
	isNum bool
}

func splitNaturalChunks(s string) []naturalChunk {
	var chunks []naturalChunk
	i := 0
	for i < len(s) {
		isDigit := s[i] >= '0' && s[i] <= '9'
		j := i + 1
		for j < len(s) {
			d := s[j] >= '0' && s[j] <= '9'
			if d != isDigit {
				break
			}
			j++
		}
		part := s[i:j]
		if isDigit {
			if val, convErr := strconv.Atoi(part); convErr == nil {
				chunks = append(chunks, naturalChunk{raw: part, num: val, isNum: true})
			} else {
				chunks = append(chunks, naturalChunk{raw: part})
			}
		} else {
			chunks = append(chunks, naturalChunk{raw: part})
		}
		i = j
	}
	return chunks
}

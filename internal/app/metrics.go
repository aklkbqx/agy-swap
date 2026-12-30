package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxChainMetricFileBytes = 256 * 1024

type localRuntimeMetrics struct {
	CompressorBytes      int64
	SwapBytes            int64
	VMPressureLevel      int
	WaitingResetSessions int
	ActiveChains         int
}

var (
	metricsHostMemoryMu       sync.Mutex
	metricsHostMemoryCached   HostMemorySnapshot
	metricsHostMemoryCachedAt time.Time
	metricsHostMemoryCacheTTL = 2 * time.Second
	metricsHostMemoryFunc     func() HostMemorySnapshot
)

func readMetricsHostMemory() HostMemorySnapshot {
	if metricsHostMemoryFunc != nil {
		return metricsHostMemoryFunc()
	}
	if metricsHostMemoryCacheTTL <= 0 {
		return probeHostMemoryFunc()
	}
	now := time.Now()
	metricsHostMemoryMu.Lock()
	defer metricsHostMemoryMu.Unlock()
	if !metricsHostMemoryCachedAt.IsZero() && now.Sub(metricsHostMemoryCachedAt) < metricsHostMemoryCacheTTL {
		return metricsHostMemoryCached
	}
	snap := probeHostMemoryFunc()
	metricsHostMemoryCached = snap
	metricsHostMemoryCachedAt = now
	return snap
}

func (a *Application) effectiveMetricsPaths() Paths {
	if a == nil {
		return Paths{}
	}
	if strings.TrimSpace(a.paths.ConfigDir) != "" || strings.TrimSpace(a.paths.Home) != "" {
		return a.paths
	}
	if a.store != nil {
		return a.store.paths
	}
	return a.paths
}

func countWaitingResetSessions(paths Paths) int {
	states, err := ReadLiveSessionStates(paths)
	if err != nil {
		return 0
	}
	waiting := 0
	for _, st := range states {
		if strings.EqualFold(strings.TrimSpace(st.State), "waiting_reset") {
			waiting++
		}
	}
	return waiting
}

func countActiveHandoffChains(paths Paths) int {
	dir := paths.ChainsDirPath()
	if dir == "" {
		return 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	active := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, readErr := readLimited(filepath.Join(dir, entry.Name()), maxChainMetricFileBytes)
		if readErr != nil || len(raw) == 0 {
			continue
		}
		var doc struct {
			SupervisorPID int    `json:"supervisor_pid"`
			PID           int    `json:"pid"`
			Status        string `json:"status"`
		}
		if unmarshalErr := json.Unmarshal(raw, &doc); unmarshalErr != nil {
			continue
		}
		status := strings.ToLower(strings.TrimSpace(doc.Status))
		if status == "completed" || status == "closed" {
			continue
		}
		pid := doc.SupervisorPID
		if pid <= 0 {
			pid = doc.PID
		}
		if pid > 0 && sessionProcessAliveFunc(pid) {
			active++
		}
	}
	return active
}

func (a *Application) collectLocalRuntimeMetrics() localRuntimeMetrics {
	mem := readMetricsHostMemory()
	compBytes := mem.CompressorBytes
	if compBytes == 0 && mem.CompressorMB > 0 {
		compBytes = mem.CompressorMB * 1024 * 1024
	}
	swapBytes := mem.SwapUsedBytes
	if swapBytes == 0 && mem.SwapUsedMB > 0 {
		swapBytes = mem.SwapUsedMB * 1024 * 1024
	}
	paths := a.effectiveMetricsPaths()
	return localRuntimeMetrics{
		CompressorBytes:      compBytes,
		SwapBytes:            swapBytes,
		VMPressureLevel:      mem.VMPressureLevel,
		WaitingResetSessions: countWaitingResetSessions(paths),
		ActiveChains:         countActiveHandoffChains(paths),
	}
}

func metricAccountID(email string) string {
	digest := sha256.Sum256([]byte(strings.ToLower(email)))
	return hex.EncodeToString(digest[:])[:12]
}

func (a *Application) metricsSnapshot(ctx context.Context, refresh bool) (map[string]any, error) {
	accounts, err := a.store.Load(true)
	if err != nil {
		return nil, err
	}
	failures := map[string]string{}
	if refresh {
		failures = a.quota.Refresh(ctx, accounts, true, nil)
	}
	samples := make([]map[string]any, 0)
	for _, email := range accounts.Order {
		account := accounts.ByEmail[email]
		item := map[string]any{"account_id": metricAccountID(email), "email": email}
		for _, rawGroup := range quotaGroups(account) {
			group := getMap(rawGroup)
			for _, rawBucket := range getSlice(group["buckets"]) {
				bucket := getMap(rawBucket)
				fraction, known := getFloat(bucket["remaining_fraction"])
				if !known {
					continue
				}
				key := "family_" + getString(group, "id")
				if previous, ok := item[key].(float64); !ok || fraction < previous {
					item[key] = fraction
				}
				if reset := confirmedQuotaReset(bucket); reset != "" {
					item["reset_"+getString(bucket, "id")] = reset
				}
			}
		}
		if failure := failures[email]; failure != "" {
			item["error"] = failure
		}
		samples = append(samples, item)
	}
	local := a.collectLocalRuntimeMetrics()
	return map[string]any{
		"schema":       stateSchema,
		"generated_at": isoTime(time.Now().UTC()),
		"accounts":     samples,
		"local": map[string]any{
			"compressor_bytes":       local.CompressorBytes,
			"swap_bytes":             local.SwapBytes,
			"vm_pressure_level":      local.VMPressureLevel,
			"waiting_reset_sessions": local.WaitingResetSessions,
			"active_chains":          local.ActiveChains,
		},
	}, nil
}

func (a *Application) cmdMetrics(ctx context.Context, opts extendedOptions, positional []string) int {
	sub := "render"
	if len(positional) > 0 {
		sub = positional[0]
	}
	snapshot, err := a.metricsSnapshot(ctx, opts.Refresh)
	if err != nil {
		return a.extendedError("metrics", opts, err)
	}
	if sub == "json" || opts.JSON {
		opts.JSON = true
		return a.extendedResult("metrics "+sub, opts, snapshot, nil)
	}
	if sub != "render" && sub != "prometheus" {
		return a.extendedError("metrics", opts, errors.New("usage: metrics [render|prometheus|json]"))
	}
	localMap, _ := snapshot["local"].(map[string]any)
	compBytes, _ := localMap["compressor_bytes"].(int64)
	swapBytes, _ := localMap["swap_bytes"].(int64)
	vmPressure, _ := localMap["vm_pressure_level"].(int)
	waitingReset, _ := localMap["waiting_reset_sessions"].(int)
	activeChains, _ := localMap["active_chains"].(int)

	lines := []string{
		"# HELP agy_swap_up agy-swap local metrics exporter status",
		"# TYPE agy_swap_up gauge",
		"agy_swap_up 1",
		"# HELP agy_swap_local_compressor_bytes Local host compressed memory usage in bytes",
		"# TYPE agy_swap_local_compressor_bytes gauge",
		fmt.Sprintf("agy_swap_local_compressor_bytes %d", compBytes),
		"# HELP agy_swap_local_swap_bytes Local host swap usage in bytes",
		"# TYPE agy_swap_local_swap_bytes gauge",
		fmt.Sprintf("agy_swap_local_swap_bytes %d", swapBytes),
		"# HELP agy_swap_local_vm_pressure_level Local host VM pressure level (0=unknown, 1=normal, 2=warn, 4=critical)",
		"# TYPE agy_swap_local_vm_pressure_level gauge",
		fmt.Sprintf("agy_swap_local_vm_pressure_level %d", vmPressure),
		"# HELP agy_swap_waiting_reset_sessions Number of live local sessions waiting for quota reset",
		"# TYPE agy_swap_waiting_reset_sessions gauge",
		fmt.Sprintf("agy_swap_waiting_reset_sessions %d", waitingReset),
		"# HELP agy_swap_active_chains Number of active supervised handoff chains",
		"# TYPE agy_swap_active_chains gauge",
		fmt.Sprintf("agy_swap_active_chains %d", activeChains),
		"# HELP agy_swap_account_error Whether quota refresh failed for an account (1=error)",
		"# TYPE agy_swap_account_error gauge",
		"# HELP agy_swap_quota_remaining Remaining quota fraction per account and model family",
		"# TYPE agy_swap_quota_remaining gauge",
	}
	var errorLines, quotaLines []string
	for _, raw := range snapshot["accounts"].([]map[string]any) {
		id := raw["account_id"]
		if _, ok := raw["error"].(string); ok {
			errorLines = append(errorLines, fmt.Sprintf("agy_swap_account_error{account=\"%v\"} 1", id))
		}
		families := make([]string, 0, len(raw))
		for key := range raw {
			if strings.HasPrefix(key, "family_") {
				families = append(families, key)
			}
		}
		sort.Strings(families)
		for _, key := range families {
			fraction, ok := raw[key].(float64)
			if !ok {
				continue
			}
			family := strings.TrimPrefix(key, "family_")
			quotaLines = append(quotaLines, fmt.Sprintf("agy_swap_quota_remaining{account=\"%v\",family=\"%s\"} %g", id, family, fraction))
		}
	}
	lines = append(lines, errorLines...)
	lines = append(lines, quotaLines...)
	for _, line := range lines {
		fmt.Fprintln(a.Out, line)
	}
	return 0
}

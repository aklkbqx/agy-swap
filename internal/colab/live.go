package colab

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxLiveProbeWorkers = 4

var (
	reWhoamiEmail     = regexp.MustCompile(`(?i)^\s*email\s*:\s*(\S+@\S+)\s*$`)
	reUsageBalance    = regexp.MustCompile(`(?i)current\s+balance\s*:\s*([0-9,]+(?:\.[0-9]+)?)\s*compute\s+units`)
	reUsageRate       = regexp.MustCompile(`(?i)usage\s+rate\s*:\s*([0-9,]+(?:\.[0-9]+)?)\s*/\s*hr`)
	reUsageAssigns    = regexp.MustCompile(`(?i)active\s+assignments\s*:\s*([0-9]+)`)
	reSessionLineHead = regexp.MustCompile(`^\[([^\]]+)\]\s+(\S+)\s*$`)
	reBearerToken     = regexp.MustCompile(`(?i)\b(bearer\s+)\S+`)
	reBasicAuth       = regexp.MustCompile(`(?i)\b(basic\s+)[A-Za-z0-9+/=]{8,}`)
	reInlineJWT       = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}(?:\.[A-Za-z0-9_-]{2,})?\b`)
	reGoogleOAuth     = regexp.MustCompile(`\bya29\.[A-Za-z0-9._-]+\b`)
	reGoogleRefresh   = regexp.MustCompile(`1//[A-Za-z0-9._-]+`)
	reGoogleAPIKey    = regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{20,}\b`)
	reOAuthClientSec  = regexp.MustCompile(`\bGOCSPX-[0-9A-Za-z_-]{10,}\b`)
	reProxyCreds      = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*)://[^\s/@]+@`)
	reCookieHeader    = regexp.MustCompile(`(?i)\b((?:set-)?cookie\s*:\s*|x-colab-runtime-proxy-token\s*[:=]\s*)[^\r\n]+`)
	reGoogleCookieVal = regexp.MustCompile(`(?i)\b((?:__Secure-[13]PSID(?:TS|CC)?|SAPISID|APISID|HSID|SSID|SID)=)[^;\s"']+`)
	reQuerySecret     = regexp.MustCompile(`(?i)([?&](?:access_token|key|token|authuser_secret)=)[^&\s"']+`)
)

// RunColabCommand executes a single read-only Colab CLI subcommand (`whoami`, `sessions`, or `usage`) with proxy sanitization and optional fallback retry.
func RunColabCommand(ctx context.Context, cfg Config, slot SlotInfo, subcommand string, runner CommandRunner) (string, string, int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !AllowedSubcommands[subcommand] {
		return "", "", -1, fmt.Errorf("colab subcommand %q is not in read-only allowlist", subcommand)
	}
	resolved := ResolveConfig(cfg)

	var tmpDir string
	args := make([]string, 0, 5)
	if slot.AuthType == "adc" {
		args = append(args, "--auth=adc")
	} else {
		args = append(args, "--auth=oauth2")
	}

	if subcommand == "sessions" {
		var tmpErr error
		tmpDir, tmpErr = os.MkdirTemp("", "agy-swap-colab-probe-*")
		if tmpErr != nil {
			return "", "", -1, fmt.Errorf("create ephemeral colab config dir: %w", tmpErr)
		}
		defer func() { _ = os.RemoveAll(tmpDir) }()

		tmpSessPath := filepath.Join(tmpDir, "sessions.json")
		perm := os.FileMode(0o600)
		if writeErr := os.WriteFile(tmpSessPath, []byte("{}"), perm); writeErr != nil {
			return "", "", -1, fmt.Errorf("write ephemeral sessions.json: %w", writeErr)
		}
		args = append(args, "--config", tmpSessPath)
	}
	args = append(args, subcommand)

	baseEnv := os.Environ()
	var adcPath string
	if slot.AuthType == "adc" && slot.ConfigDir != "" {
		adcPath = filepath.Join(slot.ConfigDir, "adc.json")
	}

	primaryEnv := buildProbeEnv(baseEnv, adcPath, "")
	primaryCtx, primaryCancel := context.WithTimeout(ctx, resolved.LiveTimeout)
	stdout, stderr, exitCode, runErr := invokeRunner(primaryCtx, resolved, args, primaryEnv, runner)
	primaryCancel()

	currentProxy := firstEnvValue(baseEnv, "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy")
	if ctx.Err() == nil && resolved.FallbackProxy != "" && resolved.FallbackProxy != currentProxy && validateProxyURL(resolved.FallbackProxy) == nil && isRetryableProxyFailure(stdout, stderr, exitCode, runErr) {
		retryEnv := buildProbeEnv(baseEnv, adcPath, resolved.FallbackProxy)
		retryCtx, retryCancel := context.WithTimeout(ctx, resolved.LiveTimeout)
		rOut, rErrOut, rCode, rErr := invokeRunner(retryCtx, resolved, args, retryEnv, runner)
		retryCancel()
		return rOut, rErrOut, rCode, rErr
	}

	return stdout, stderr, exitCode, runErr
}

// ProbeLive concurrently queries ready Colab slots using read-only CLI probes and merges results into snap.
func ProbeLive(ctx context.Context, snap Snapshot, cfg Config, runner CommandRunner) Snapshot {
	if ctx == nil {
		ctx = context.Background()
	}
	resolved := ResolveConfig(cfg)
	now := resolved.Clock().UTC()
	snap.LiveProbed = true
	snap.GeneratedAtUTC = now.Format(time.RFC3339)

	type probeOutcome struct {
		slotIdx   int
		email     string
		hasEmail  bool
		usage     UsageInfo
		hasUsage  bool
		sessions  []GPURental
		hasSess   bool
		probeErrs []string
	}

	readyIndices := make([]int, 0, len(snap.Slots))
	for i := range snap.Slots {
		if snap.Slots[i].AuthStatus == "ready" {
			readyIndices = append(readyIndices, i)
		}
	}

	outcomes := make([]probeOutcome, len(readyIndices))
	sem := make(chan struct{}, maxLiveProbeWorkers)
	var wg sync.WaitGroup

	for oi, slotIdx := range readyIndices {
		wg.Add(1)
		go func(outIdx int, sIdx int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				outcomes[outIdx] = probeOutcome{
					slotIdx:   sIdx,
					probeErrs: []string{ctx.Err().Error()},
				}
				return
			}
			defer func() { <-sem }()

			slot := snap.Slots[sIdx]
			res := probeOutcome{slotIdx: sIdx}

			runSub := func(sub string) (string, string, int, error) {
				return RunColabCommand(ctx, resolved, slot, sub, runner)
			}

			wOut, wErrOut, wCode, wErr := runSub("whoami")
			if wErr == nil && wCode == 0 {
				if email, ok := ParseWhoamiOutput(wOut); ok {
					res.email = email
					res.hasEmail = true
				}
			} else {
				res.probeErrs = append(res.probeErrs, formatProbeErr("whoami", wOut, wErrOut, wCode, wErr))
			}

			uOut, uErrOut, uCode, uErr := runSub("usage")
			if uErr == nil && uCode == 0 {
				if usage, ok := ParseUsageOutput(uOut, now); ok {
					res.usage = usage
					res.hasUsage = true
				}
			} else {
				res.probeErrs = append(res.probeErrs, formatProbeErr("usage", uOut, uErrOut, uCode, uErr))
			}

			sOut, sErrOut, sCode, sErr := runSub("sessions")
			if sErr == nil && sCode == 0 {
				if rentals, ok := ParseSessionsOutput(sOut); ok {
					res.sessions = rentals
					res.hasSess = true
				}
			} else {
				res.probeErrs = append(res.probeErrs, formatProbeErr("sessions", sOut, sErrOut, sCode, sErr))
			}

			outcomes[outIdx] = res
		}(oi, slotIdx)
	}
	wg.Wait()

	cache := loadMetaCache(resolved.MetaCachePath)
	cacheDirty := false

	for _, res := range outcomes {
		slot := &snap.Slots[res.slotIdx]
		if res.hasEmail {
			slot.Email = res.email
			slot.EmailSource = "live"
		}
		if res.hasUsage {
			slot.Usage = res.usage
		}
		if res.hasSess {
			merged, foreignAlerts := mergeLiveSessions(slot, res.sessions, resolved, now)
			slot.GPUs = merged
			snap.Alerts = append(snap.Alerts, foreignAlerts...)
		}
		if len(res.probeErrs) > 0 {
			errMsg := strings.Join(res.probeErrs, "; ")
			slot.ProbeError = errMsg
			snap.Alerts = append(snap.Alerts, AlertItem{
				Level:   "warn",
				Code:    "probe_error",
				Slot:    slot.Slot,
				Message: errMsg,
			})
		}
		if res.hasEmail || res.hasUsage {
			fp := readSlotFingerprint(*slot)
			if cache.Slots == nil {
				cache.Slots = make(map[string]cachedSlotMeta)
			}
			entry := cache.Slots[slot.Slot]
			sameEmail := res.hasEmail && entry.Email != "" && strings.EqualFold(entry.Email, slot.Email)
			emailChanged := res.hasEmail && entry.Email != "" && !strings.EqualFold(entry.Email, slot.Email)
			rotated := emailChanged || (entry.Fingerprint != "" && entry.Fingerprint != fp && !sameEmail)
			if rotated {
				entry = cachedSlotMeta{}
			}
			if res.hasEmail {
				entry.Email = slot.Email
			} else if entry.Email == "" && !rotated {
				entry.Email = slot.Email
			}
			if res.hasUsage {
				uCopy := slot.Usage
				entry.Usage = &uCopy
			} else if !rotated && entry.Usage != nil && slot.Usage.Source == "none" && (!res.hasEmail || entry.Email == "" || sameEmail) {
				uCopy := *entry.Usage
				uCopy.Source = "cache"
				slot.Usage = uCopy
			}
			entry.Fingerprint = fp
			entry.UpdatedAt = now.Format(time.RFC3339)
			cache.Slots[slot.Slot] = entry
			cacheDirty = true
		}
	}

	rebindAccountsOnSnapshot(&snap)

	if cacheDirty && resolved.MetaCachePath != "" {
		if saveErr := saveMetaCache(resolved.MetaCachePath, cache); saveErr != nil {
			snap.Alerts = append(snap.Alerts, AlertItem{
				Level:   "warn",
				Code:    "probe_error",
				Message: fmt.Sprintf("failed to save meta cache: %v", saveErr),
			})
		}
	}

	snap.Summary = snap.ComputeSummary()
	return snap
}

// ParseWhoamiOutput extracts the authenticated email address from `colab whoami` output.
func ParseWhoamiOutput(output string) (string, bool) {
	cleaned := stripColabBanners(output)
	for _, rawLine := range strings.Split(cleaned, "\n") {
		if m := reWhoamiEmail.FindStringSubmatch(rawLine); len(m) > 1 {
			email := strings.TrimSpace(m[1])
			if strings.Contains(email, "@") && !strings.HasPrefix(email, "<") {
				return email, true
			}
		}
	}
	return "", false
}

// ParseUsageOutput extracts compute unit balance, burn rate, and active assignments from `colab usage` output.
func ParseUsageOutput(output string, now time.Time) (UsageInfo, bool) {
	cleaned := stripColabBanners(output)
	info := UsageInfo{
		Source:        "live",
		ObservedAtUTC: now.UTC().Format(time.RFC3339),
	}
	var matched bool

	if m := reUsageBalance.FindStringSubmatch(cleaned); len(m) > 1 {
		if val, parseErr := parseCommaFloat(m[1]); parseErr == nil {
			info.BalanceUnits = &val
			matched = true
		}
	}
	if m := reUsageRate.FindStringSubmatch(cleaned); len(m) > 1 {
		if val, parseErr := parseCommaFloat(m[1]); parseErr == nil {
			info.UsageRatePerHr = &val
			matched = true
		}
	}
	if m := reUsageAssigns.FindStringSubmatch(cleaned); len(m) > 1 {
		if val, parseErr := strconv.Atoi(strings.TrimSpace(m[1])); parseErr == nil {
			info.ActiveAssignments = &val
			matched = true
		}
	}

	return info, matched
}

// ParseSessionsOutput parses `colab sessions` lines, including foreign `[?]` server-side assignments.
func ParseSessionsOutput(output string) ([]GPURental, bool) {
	cleaned := stripColabBanners(output)
	trimmed := strings.TrimSpace(cleaned)
	if trimmed == "" {
		return nil, false
	}
	if strings.Contains(strings.ToLower(trimmed), "no active sessions found on server") {
		return []GPURental{}, true
	}

	var rentals []GPURental
	for _, rawLine := range strings.Split(trimmed, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || !strings.HasPrefix(line, "[") {
			continue
		}
		parts := strings.Split(line, "|")
		headMatch := reSessionLineHead.FindStringSubmatch(strings.TrimSpace(parts[0]))
		if len(headMatch) < 3 {
			continue
		}
		name := strings.TrimSpace(headMatch[1])
		endpoint := strings.TrimSpace(headMatch[2])

		rental := GPURental{
			SessionName: name,
			EndpointID:  endpoint,
			Source:      "cloud",
			IsForeign:   name == "?",
			Load: GPULoadInfo{
				Status:          "unknown",
				TelemetrySource: "none",
			},
		}

		for _, part := range parts[1:] {
			kv := strings.SplitN(strings.TrimSpace(part), ":", 2)
			if len(kv) != 2 {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(kv[0]))
			val := strings.TrimSpace(kv[1])
			switch key {
			case "hardware":
				rental.GPUType = val
			case "shape":
				rental.MachineShape = val
			case "variant":
				rental.Variant = val
			case "status":
				if strings.HasPrefix(strings.ToUpper(val), "BUSY") {
					rental.Running = val
				} else if strings.EqualFold(val, "IDLE") {
					rental.Load.Status = "idle"
				} else {
					rental.Running = val
				}
			}
		}
		rentals = append(rentals, rental)
	}

	if len(rentals) == 0 {
		return nil, false
	}
	return rentals, true
}

const maxColabCommandOutputBytes = 2 << 20

type cappedOutputBuffer struct {
	buf bytes.Buffer
	max int
}

func (c *cappedOutputBuffer) Write(p []byte) (int, error) {
	if c.max <= 0 {
		return len(p), nil
	}
	rem := c.max - c.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = c.buf.Write(p[:rem])
		} else {
			_, _ = c.buf.Write(p)
		}
	}
	return len(p), nil
}

func invokeRunner(ctx context.Context, cfg Config, args []string, env []string, runner CommandRunner) (string, string, int, error) {
	if runner != nil {
		return runner(ctx, cfg.ColabBin, args, env)
	}
	cmd := exec.CommandContext(ctx, cfg.ColabBin, args...)
	cmd.Env = env
	stdoutBuf := cappedOutputBuffer{max: maxColabCommandOutputBytes}
	stderrBuf := cappedOutputBuffer{max: maxColabCommandOutputBytes}
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	runErr := cmd.Run()
	exitCode := 0
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			runErr = fmt.Errorf("%w (%w)", ctxErr, runErr)
		}
	}
	return stdoutBuf.buf.String(), stderrBuf.buf.String(), exitCode, runErr
}

func envKeyMatch(have string, wants ...string) bool {
	for _, want := range wants {
		if runtime.GOOS == "windows" {
			if strings.EqualFold(have, want) {
				return true
			}
		} else if have == want {
			return true
		}
	}
	return false
}

func buildProbeEnv(baseEnv []string, adcPath string, fallbackProxy string) []string {
	hasHTTPSProxy := fallbackProxy != "" || firstEnvValue(baseEnv, "HTTPS_PROXY", "https_proxy") != ""
	out := make([]string, 0, len(baseEnv)+5)

	for _, kv := range baseEnv {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		key := kv[:eq]
		val := kv[eq+1:]

		if envKeyMatch(key, "GOOGLE_APPLICATION_CREDENTIALS") {
			continue
		}
		if fallbackProxy != "" {
			if envKeyMatch(key, "HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy") {
				continue
			}
		} else if hasHTTPSProxy && envKeyMatch(key, "ALL_PROXY", "all_proxy") {
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(val)), "socks") {
				continue
			}
		}
		out = append(out, kv)
	}

	if adcPath != "" {
		out = append(out, "GOOGLE_APPLICATION_CREDENTIALS="+adcPath)
	}
	if fallbackProxy != "" {
		out = append(out,
			"HTTPS_PROXY="+fallbackProxy,
			"https_proxy="+fallbackProxy,
			"HTTP_PROXY="+fallbackProxy,
			"http_proxy="+fallbackProxy,
		)
	}
	return out
}

func firstEnvValue(env []string, keys ...string) string {
	for _, want := range keys {
		for _, kv := range env {
			eq := strings.IndexByte(kv, '=')
			if eq <= 0 {
				continue
			}
			if envKeyMatch(kv[:eq], want) {
				v := strings.TrimSpace(kv[eq+1:])
				if v != "" {
					return v
				}
			}
		}
	}
	return ""
}

func isRetryableProxyFailure(stdout string, stderr string, exitCode int, runErr error) bool {
	if runErr == nil && exitCode == 0 {
		return false
	}
	var sb strings.Builder
	sb.WriteString(stderr)
	sb.WriteByte('\n')
	sb.WriteString(stdout)
	if runErr != nil {
		sb.WriteByte('\n')
		sb.WriteString(runErr.Error())
	}
	combined := strings.ToLower(sb.String())
	for _, needle := range []string{
		"403",
		"tunnel",
		"tls",
		"eof",
		"timeout",
		"timed out",
		"deadline exceeded",
		"connection reset",
		"connection refused",
		"proxy",
	} {
		if strings.Contains(combined, needle) {
			return true
		}
	}
	return false
}

func formatProbeErr(subcommand string, stdout string, stderr string, exitCode int, runErr error) string {
	detail := strings.TrimSpace(stripColabBanners(stderr))
	if detail == "" {
		detail = strings.TrimSpace(stripColabBanners(stdout))
	}
	if detail == "" && runErr != nil {
		detail = runErr.Error()
	}
	if detail == "" {
		detail = fmt.Sprintf("exit code %d", exitCode)
	}
	detail = sanitizeDisplayText(scrubInlineSecrets(detail))
	if r := []rune(detail); len(r) > 120 {
		detail = string(r[:117]) + "..."
	}
	return fmt.Sprintf("%s: %s", subcommand, detail)
}

func scrubInlineSecrets(s string) string {
	cleaned := reBearerToken.ReplaceAllString(s, `${1}[REDACTED]`)
	cleaned = reBasicAuth.ReplaceAllString(cleaned, `${1}[REDACTED]`)
	cleaned = reInlineJWT.ReplaceAllString(cleaned, "[REDACTED_JWT]")
	cleaned = reGoogleOAuth.ReplaceAllString(cleaned, "[REDACTED_TOKEN]")
	cleaned = reGoogleRefresh.ReplaceAllString(cleaned, "[REDACTED_TOKEN]")
	cleaned = reGoogleAPIKey.ReplaceAllString(cleaned, "[REDACTED_KEY]")
	cleaned = reOAuthClientSec.ReplaceAllString(cleaned, "[REDACTED_SECRET]")
	cleaned = reCookieHeader.ReplaceAllString(cleaned, `${1}[REDACTED]`)
	cleaned = reGoogleCookieVal.ReplaceAllString(cleaned, `${1}[REDACTED]`)
	cleaned = reQuerySecret.ReplaceAllString(cleaned, `${1}[REDACTED]`)
	cleaned = reProxyCreds.ReplaceAllString(cleaned, "${1}://[REDACTED]@")
	return cleaned
}

func stripColabBanners(output string) string {
	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "[colab] a new version") ||
			strings.HasPrefix(lower, "a new version of google-colab-cli") ||
			strings.Contains(lower, "pip install -u google-colab-cli") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

func mergeLiveSessions(slot *SlotInfo, cloudRentals []GPURental, resolved Config, now time.Time) ([]GPURental, []AlertItem) {
	localByEndpoint := make(map[string]int)
	localByName := make(map[string]int)
	var localEntries []GPURental
	var ledgerOnly []GPURental

	for _, g := range slot.GPUs {
		if g.Source == "ledger_only" {
			ledgerOnly = append(ledgerOnly, g)
			continue
		}
		idx := len(localEntries)
		localEntries = append(localEntries, g)
		if g.EndpointID != "" {
			localByEndpoint[g.EndpointID] = idx
		}
		if g.SessionName != "" && g.SessionName != "?" {
			localByName[g.SessionName] = idx
		}
	}

	matchedLocal := make([]bool, len(localEntries))
	merged := make([]GPURental, 0, len(cloudRentals)+len(ledgerOnly))
	var alerts []AlertItem

	for _, c := range cloudRentals {
		c.Slot = slot.Slot
		localIdx, matched := localByEndpoint[c.EndpointID]
		if !matched && c.SessionName != "" && c.SessionName != "?" {
			localIdx, matched = localByName[c.SessionName]
		}

		if matched {
			matchedLocal[localIdx] = true
			localMatch := localEntries[localIdx]
			localMatch.Source = "both"
			if c.GPUType != "" {
				localMatch.GPUType = c.GPUType
			}
			if c.MachineShape != "" {
				localMatch.MachineShape = c.MachineShape
			}
			if c.Variant != "" {
				localMatch.Variant = c.Variant
			}
			if c.Running != "" {
				localMatch.Running = c.Running
			} else if strings.EqualFold(c.Load.Status, "idle") {
				localMatch.Running = ""
			}
			if localMatch.EndpointID == "" {
				localMatch.EndpointID = c.EndpointID
			}
			localMatch.Load = CollectGPULoad(localMatch, resolved.HistoryDir, now, resolved.StaleAfter)
			merged = append(merged, localMatch)
			continue
		}

		if c.IsForeign {
			c.Load = GPULoadInfo{
				Status:          "unknown",
				TelemetrySource: "none",
			}
			alerts = append(alerts, AlertItem{
				Level:       "warn",
				Code:        "foreign_gpu",
				Slot:        slot.Slot,
				SessionName: c.SessionName,
				Message:     fmt.Sprintf("foreign [?] runtime %s (%s) active on server without local state", c.EndpointID, c.GPUType),
			})
		} else {
			c.Load = CollectGPULoad(c, resolved.HistoryDir, now, resolved.StaleAfter)
		}
		merged = append(merged, c)
	}

	for idx, local := range localEntries {
		if matchedLocal[idx] {
			continue
		}
		if strings.EqualFold(local.LedgerStatus, "active") {
			local.Source = "ledger_only"
			merged = append(merged, local)
			alerts = append(alerts, AlertItem{
				Level:       "warn",
				Code:        "ledger_drift",
				Slot:        slot.Slot,
				SessionName: local.SessionName,
				Message:     fmt.Sprintf("ledger-tracked session %q (%s) is no longer active on server", local.SessionName, local.EndpointID),
			})
		} else {
			alerts = append(alerts, AlertItem{
				Level:       "warn",
				Code:        "stale_local_session",
				Slot:        slot.Slot,
				SessionName: local.SessionName,
				Message:     fmt.Sprintf("local session %q (%s) is no longer reported by live Colab sessions", local.SessionName, local.EndpointID),
			})
		}
	}

	for _, lo := range ledgerOnly {
		matchedIdx := -1
		for mi := range merged {
			m := merged[mi]
			if (lo.EndpointID != "" && m.EndpointID == lo.EndpointID) ||
				(lo.SessionName != "" && lo.SessionName != "?" && m.SessionName == lo.SessionName) {
				matchedIdx = mi
				break
			}
		}
		if matchedIdx < 0 {
			merged = append(merged, lo)
			continue
		}
		m := &merged[matchedIdx]
		if m.SessionName == "" || m.SessionName == "?" {
			m.SessionName = lo.SessionName
		}
		if m.Project == "" {
			m.Project = lo.Project
		}
		if m.Purpose == "" {
			m.Purpose = lo.Purpose
		}
		if m.OwnerAgent == "" {
			m.OwnerAgent = lo.OwnerAgent
		}
		if m.OwnerConversationID == "" {
			m.OwnerConversationID = lo.OwnerConversationID
		}
		if m.CreatedAtUTC == "" {
			m.CreatedAtUTC = lo.CreatedAtUTC
		}
		if m.LedgerStatus == "" {
			m.LedgerStatus = lo.LedgerStatus
		}
		if m.SharingPolicy == "" {
			m.SharingPolicy = lo.SharingPolicy
		}
		if m.KeepaliveLog == "" {
			m.KeepaliveLog = lo.KeepaliveLog
		}
		if m.Source == "cloud" {
			m.Source = "both"
			m.IsForeign = false
		}
		m.Load = CollectGPULoad(*m, resolved.HistoryDir, now, resolved.StaleAfter)
	}
	return merged, alerts
}

func readSlotFingerprint(slot SlotInfo) string {
	if slot.AuthType != "adc" || slot.ConfigDir == "" {
		return ""
	}
	adcPath := filepath.Join(slot.ConfigDir, "adc.json")
	info, statErr := os.Stat(adcPath)
	if statErr != nil || info.IsDir() {
		return ""
	}
	return fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size())
}

func rebindAccountsOnSnapshot(snap *Snapshot) {
	allByEmail := make(map[string]AccountRef)
	for _, acc := range snap.Unbound {
		norm := strings.ToLower(strings.TrimSpace(acc.Email))
		if norm != "" {
			allByEmail[norm] = acc
		}
	}
	for _, slot := range snap.Slots {
		if slot.Account != nil {
			norm := strings.ToLower(strings.TrimSpace(slot.Account.Email))
			if norm != "" {
				allByEmail[norm] = *slot.Account
			}
		}
	}
	if len(allByEmail) == 0 {
		return
	}

	bound := make(map[string]bool)
	for i := range snap.Slots {
		norm := strings.ToLower(strings.TrimSpace(snap.Slots[i].Email))
		if norm == "" {
			continue
		}
		if acc, ok := allByEmail[norm]; ok {
			accCopy := acc
			snap.Slots[i].Account = &accCopy
			bound[norm] = true
		} else {
			snap.Slots[i].Account = nil
		}
	}

	var unbound []AccountRef
	for _, acc := range snap.Unbound {
		norm := strings.ToLower(strings.TrimSpace(acc.Email))
		if norm == "" || !bound[norm] {
			unbound = append(unbound, acc)
		}
	}
	for _, acc := range allByEmail {
		norm := strings.ToLower(strings.TrimSpace(acc.Email))
		if bound[norm] {
			continue
		}
		already := false
		for _, u := range unbound {
			if strings.EqualFold(strings.TrimSpace(u.Email), norm) {
				already = true
				break
			}
		}
		if !already {
			unbound = append(unbound, acc)
		}
	}
	if unbound == nil {
		unbound = []AccountRef{}
	}
	sort.Slice(unbound, func(i, j int) bool {
		if unbound[i].Index != unbound[j].Index {
			return unbound[i].Index < unbound[j].Index
		}
		li := strings.ToLower(strings.TrimSpace(unbound[i].Email))
		lj := strings.ToLower(strings.TrimSpace(unbound[j].Email))
		if li != lj {
			return li < lj
		}
		return unbound[i].Email < unbound[j].Email
	})
	snap.Unbound = unbound
}

func parseCommaFloat(raw string) (float64, error) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(raw), ",", "")
	return strconv.ParseFloat(cleaned, 64)
}

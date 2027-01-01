package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

const darwinHandlerBundleID = "com.aklkbqx.agyswap.handler"

func darwinHandlerInfoPlistForExecutable(execName string) string {
	execName = strings.TrimSpace(execName)
	if execName == "" {
		execName = "AgySwapHandler"
	}
	replacer := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	safeExec := replacer.Replace(execName)
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleDevelopmentRegion</key>
	<string>en</string>
	<key>CFBundleExecutable</key>
	<string>` + safeExec + `</string>
	<key>CFBundleIdentifier</key>
	<string>` + darwinHandlerBundleID + `</string>
	<key>CFBundleInfoDictionaryVersion</key>
	<string>6.0</string>
	<key>CFBundleName</key>
	<string>AgySwapHandler</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleShortVersionString</key>
	<string>1.0</string>
	<key>CFBundleVersion</key>
	<string>1</string>
	<key>LSBackgroundOnly</key>
	<true/>
	<key>LSMinimumSystemVersion</key>
	<string>12.0</string>
	<key>LSUIElement</key>
	<true/>
	<key>CFBundleURLTypes</key>
	<array>
		<dict>
			<key>CFBundleURLName</key>
			<string>agy-swap URL</string>
			<key>CFBundleURLSchemes</key>
			<array>
				<string>agy-swap</string>
			</array>
		</dict>
	</array>
</dict>
</plist>
`
}

// ClickHandlerInfo describes the native OS agy-swap:// click-handler registration.
type ClickHandlerInfo struct {
	Supported bool   `json:"supported"`
	Installed bool   `json:"installed"`
	Method    string `json:"method"`
	Path      string `json:"path,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

func resolveStableBinaryFromExe(exe string) string {
	exe = strings.TrimSpace(exe)
	if exe == "" {
		return ""
	}
	base := strings.ToLower(filepath.Base(exe))
	if strings.HasPrefix(base, "agy-statusline") {
		candidate := filepath.Join(filepath.Dir(exe), "agy-swap"+filepath.Ext(exe))
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			return candidate
		}
	}
	resolved, evalErr := filepath.EvalSymlinks(exe)
	if evalErr != nil || strings.TrimSpace(resolved) == "" {
		resolved = exe
	}
	// Map Homebrew Cellar paths back to the stable <prefix>/bin/agy-swap symlink
	// so upgrades do not break the compiled OS click handler.
	if cellarIdx := strings.Index(resolved, string(filepath.Separator)+"Cellar"+string(filepath.Separator)+"agy-swap"+string(filepath.Separator)); cellarIdx > 0 {
		stableName := "agy-swap" + filepath.Ext(resolved)
		stableCand := filepath.Join(resolved[:cellarIdx], "bin", stableName)
		if evalStable, err := filepath.EvalSymlinks(stableCand); err == nil && filepath.Clean(evalStable) == filepath.Clean(resolved) {
			return stableCand
		}
	}
	rBase := strings.ToLower(filepath.Base(resolved))
	if strings.HasPrefix(rBase, "agy-statusline") {
		candidate := filepath.Join(filepath.Dir(resolved), "agy-swap"+filepath.Ext(resolved))
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			return candidate
		}
	}
	return exe
}

func resolveSelfExecutablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		return "", fmt.Errorf("resolve executable path: %w", err)
	}
	return resolveStableBinaryFromExe(exe), nil
}

// InstallClickHandlerForBinary installs the native OS silent URL handler pointing to binPath.
func InstallClickHandlerForBinary(binPath string) (ClickHandlerInfo, error) {
	path := strings.TrimSpace(binPath)
	if path == "" {
		resolved, err := resolveSelfExecutablePath()
		if err != nil {
			return ClickHandlerInfo{}, err
		}
		path = resolved
	}
	return installClickHandlerOS(path)
}

// UninstallClickHandler removes the native OS URL handler registration if present.
func UninstallClickHandler() error {
	return uninstallClickHandlerOS()
}

// InspectClickHandler reports the current OS URL handler installation state.
func InspectClickHandler() ClickHandlerInfo {
	return inspectClickHandlerOS()
}

func (a *Application) cmdClickHandler(opts extendedOptions, positional []string) int {
	sub := "status"
	if len(positional) > 0 {
		sub = strings.ToLower(strings.TrimSpace(positional[0]))
	}
	switch sub {
	case "install":
		info, err := InstallClickHandlerForBinary("")
		if err != nil {
			return a.extendedError("click-handler install", opts, err)
		}
		if opts.JSON {
			return a.extendedResult("click-handler install", opts, info, nil)
		}
		fmt.Fprintf(a.Out, "Installed %s click handler (%s): %s\n", hudipc.ClickScheme+"://", info.Method, info.Path)
		return 0
	case "uninstall", "remove":
		if err := UninstallClickHandler(); err != nil {
			return a.extendedError("click-handler uninstall", opts, err)
		}
		info := InspectClickHandler()
		if opts.JSON {
			return a.extendedResult("click-handler uninstall", opts, info, nil)
		}
		fmt.Fprintf(a.Out, "Uninstalled %s click handler.\n", hudipc.ClickScheme+"://")
		return 0
	case "status":
		info := InspectClickHandler()
		if opts.JSON {
			return a.extendedResult("click-handler status", opts, info, nil)
		}
		state := "not installed"
		if info.Installed {
			state = "installed"
		}
		line := fmt.Sprintf("Click handler (%s://): %s (%s)", hudipc.ClickScheme, state, info.Method)
		if info.Path != "" {
			line += " · " + info.Path
		}
		if info.Detail != "" {
			line += " · " + info.Detail
		}
		fmt.Fprintln(a.Out, line)
		return 0
	default:
		return a.extendedError("click-handler", opts, errors.New("usage: agy-swap click-handler [install|uninstall|status]"))
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (a *Application) logClickDebug(supPID int, component, event, outcome, reason string, data map[string]any) {
	if a == nil || strings.TrimSpace(a.paths.ConfigDir) == "" {
		return
	}
	hudipc.AppendClickDebugEvent(a.paths.ConfigDir, hudipc.ClickDebugEvent{
		SupPID:    supPID,
		Component: component,
		Event:     event,
		Outcome:   outcome,
		Reason:    reason,
		Data:      data,
	})
}

const (
	openURLRateLimitMax     = 20
	openURLRateLimitWindow  = 10 * time.Second
	supervisorSessionMaxAge = 24 * time.Hour
)

// Signed and rejected links are counted separately, so a page that fires
// forged links cannot use up the budget of the user's own clicks.
const (
	openURLSigned   = "signed"
	openURLRejected = "rejected"
)

// allowOpenURLInvoke records one link of the given kind and reports whether it
// is within the limit. Each click is its own process, hence the file lock.
func allowOpenURLInvoke(swapDir, kind string, now time.Time) bool {
	if strings.TrimSpace(swapDir) == "" {
		return true
	}
	dir := filepath.Join(swapDir, "journals")
	if err := ensurePrivateDir(dir); err != nil {
		return true
	}
	path := filepath.Join(dir, ".open-url-rate.json")
	if fi, lerr := os.Lstat(path); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		return false
	}
	lock, err := acquireFileLock(filepath.Join(dir, ".open-url-rate.lock"))
	if err != nil {
		return true
	}
	defer func() { _ = lock.Close() }()

	hits := map[string][]int64{}
	if raw, err := os.ReadFile(path); err == nil {
		if uErr := json.Unmarshal(raw, &hits); uErr != nil || hits == nil {
			hits = map[string][]int64{} // unreadable or older format: start counting again
		}
	}
	cutoff := now.Add(-openURLRateLimitWindow).UnixNano()
	kept := make([]int64, 0, len(hits[kind])+1)
	for _, ts := range hits[kind] {
		// A timestamp from the future (clock moved back) would never expire.
		if ts >= cutoff && ts <= now.UnixNano() {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= openURLRateLimitMax {
		return false
	}
	hits[kind] = append(kept, now.UnixNano())
	if payload, mErr := json.Marshal(hits); mErr == nil {
		_ = atomicWrite(path, payload, 0o600)
	}
	return true
}

func (a *Application) cmdOpenURL(ctx context.Context, opts extendedOptions, positional []string) int {
	if len(positional) == 0 && len(opts.RunArgs) > 0 {
		positional = opts.RunArgs
	}
	rawURL := ""
	if len(positional) > 0 {
		rawURL = positional[0]
	}
	redactedURL := hudipc.RedactClickURL(rawURL)
	a.logClickDebug(0, "url", "invoked", "ok", "", map[string]any{
		"arg_count":    len(positional),
		"url_redacted": redactedURL,
	})

	if len(positional) != 1 {
		a.logClickDebug(0, "url", "arg_error", "error", "invalid_arg_count", map[string]any{
			"arg_count": len(positional),
		})
		return a.extendedError("_open-url", opts, errors.New("usage: agy-swap _open-url <agy-swap://...>"))
	}
	now := autoSwapNow()
	rateLimited := func(kind string) error {
		if allowOpenURLInvoke(a.paths.ConfigDir, kind, now) {
			return nil
		}
		a.logClickDebug(0, "url", "rate_limited", "error", "rate_limit_exceeded", map[string]any{
			"url_redacted": redactedURL,
			"kind":         kind,
		})
		return errors.New("click URL dispatch rate-limited; retry shortly")
	}
	act, err := hudipc.ParseClickURL(positional[0])
	if err != nil {
		if limitErr := rateLimited(openURLRejected); limitErr != nil {
			return a.extendedError("_open-url", opts, limitErr)
		}
		a.logClickDebug(0, "url", "parse_failed", "error", err.Error(), map[string]any{
			"url_redacted": redactedURL,
		})
		return a.extendedError("_open-url", opts, fmt.Errorf("invalid click URI: %w", err))
	}
	sec, err := hudipc.LoadClickSecret(a.paths.ConfigDir)
	if err != nil {
		a.logClickDebug(act.SupervisorPID, "url", "secret_failed", "error", err.Error(), map[string]any{
			"action":      act.Action,
			"account_key": act.AccountKey,
		})
		return a.extendedError("_open-url", opts, fmt.Errorf("click signing secret unavailable: %w", err))
	}
	if !hudipc.VerifyClickToken(sec, act.Action, act.AccountKey, act.SupervisorPID, act.Bucket, act.Signature, now) {
		if limitErr := rateLimited(openURLRejected); limitErr != nil {
			return a.extendedError("_open-url", opts, limitErr)
		}
		nowBucket := hudipc.ClickWindowBucket(now)
		a.logClickDebug(act.SupervisorPID, "url", "verify_failed", "error", "signature_or_bucket_mismatch", map[string]any{
			"action":       act.Action,
			"account_key":  act.AccountKey,
			"bucket":       act.Bucket,
			"now_bucket":   nowBucket,
			"bucket_delta": nowBucket - act.Bucket,
		})
		return a.extendedError("_open-url", opts, errors.New("click signature verification failed or expired"))
	}
	if limitErr := rateLimited(openURLSigned); limitErr != nil {
		return a.extendedError("_open-url", opts, limitErr)
	}

	if act.Action == "cancel" {
		return a.dispatchURLCancel(opts, act)
	}
	return a.dispatchURLSwitch(ctx, opts, act)
}

func (a *Application) inspectLiveSupervisorSessionForPID(pid int) (alive, sessFound bool, rec SessionStateRecord, eligible bool, reason string) {
	if pid <= 0 {
		return false, false, SessionStateRecord{}, false, "pid_zero"
	}
	if !sessionProcessAliveFunc(pid) {
		return false, false, SessionStateRecord{}, false, "pid_dead"
	}
	rec, ok := readSessionStateRecordForPID(a.paths, pid)
	if !ok {
		return true, false, SessionStateRecord{}, false, "session_file_missing"
	}
	if !rec.SupportsManualSwitch {
		return true, true, rec, false, "legacy_supervisor_no_manual_switch"
	}
	if rawUpd := strings.TrimSpace(rec.UpdatedAt); rawUpd != "" {
		if ts, err := time.Parse(time.RFC3339Nano, rawUpd); err == nil {
			if age := time.Since(ts); age > supervisorSessionMaxAge {
				return true, true, rec, false, "session_state_stale"
			}
		} else if ts, err := time.Parse(time.RFC3339, rawUpd); err == nil {
			if age := time.Since(ts); age > supervisorSessionMaxAge {
				return true, true, rec, false, "session_state_stale"
			}
		}
	}
	return true, true, rec, true, "ok"
}

func (a *Application) dispatchURLCancel(opts extendedOptions, act hudipc.ClickAction) int {
	alive, sessFound, rec, eligible, supReason := a.inspectLiveSupervisorSessionForPID(act.SupervisorPID)
	checkOutcome := "eligible"
	if !eligible {
		checkOutcome = "ineligible"
	}
	a.logClickDebug(act.SupervisorPID, "url", "supervisor_check", checkOutcome, supReason, map[string]any{
		"action":                 "cancel",
		"alive":                  alive,
		"session_found":          sessFound,
		"supports_manual_switch": rec.SupportsManualSwitch,
		"session_account_key":    hudipc.AccountKey(rec.Account),
		"session_state":          rec.State,
		"account_key":            act.AccountKey,
	})
	if !eligible {
		a.logClickDebug(act.SupervisorPID, "url", "dispatch_cancel", "skipped", supReason, map[string]any{
			"account_key": act.AccountKey,
		})
		if opts.JSON {
			return a.extendedResult("_open-url", opts, map[string]any{"action": "cancel", "dispatched": false, "reason": "no_live_supervisor"}, nil)
		}
		return 0
	}
	req := hudipc.SwitchRequest{
		RequestID:   fmt.Sprintf("osc8-cancel-%d-%d", act.SupervisorPID, autoSwapNow().UnixNano()),
		Action:      "cancel",
		AccountKey:  act.AccountKey,
		Source:      "osc8",
		RequestedAt: isoTime(autoSwapNow().UTC()),
	}
	if err := hudipc.WriteSwitchRequest(a.paths.ConfigDir, act.SupervisorPID, req); err != nil {
		a.logClickDebug(act.SupervisorPID, "url", "dispatch_cancel", "error", err.Error(), map[string]any{
			"request_id":  req.RequestID,
			"account_key": act.AccountKey,
			"write_err":   err.Error(),
		})
		return a.extendedError("_open-url", opts, err)
	}
	sigErr := signalSupervisorManualSwitch(act.SupervisorPID)
	a.logClickDebug(act.SupervisorPID, "url", "dispatch_cancel", "ok", "", map[string]any{
		"request_id":  req.RequestID,
		"account_key": act.AccountKey,
		"signal_err":  errText(sigErr),
	})
	if opts.JSON {
		return a.extendedResult("_open-url", opts, map[string]any{"action": "cancel", "pid": act.SupervisorPID, "dispatched": true}, nil)
	}
	return 0
}

func (a *Application) dispatchURLSwitch(ctx context.Context, opts extendedOptions, act hudipc.ClickAction) int {
	targetEmail, targetAlias, ok := a.resolveAccountByKeyOrEmail("", act.AccountKey)
	if !ok || targetEmail == "" {
		a.logClickDebug(act.SupervisorPID, "url", "account_unresolved", "error", "account_key_not_found", map[string]any{
			"account_key": act.AccountKey,
		})
		return a.extendedError("_open-url", opts, errors.New("target account not found for key"))
	}

	alive, sessFound, rec, eligible, supReason := a.inspectLiveSupervisorSessionForPID(act.SupervisorPID)
	checkOutcome := "eligible"
	if !eligible {
		checkOutcome = "fallback_disk"
	}
	a.logClickDebug(act.SupervisorPID, "url", "supervisor_check", checkOutcome, supReason, map[string]any{
		"action":                 "switch",
		"alive":                  alive,
		"session_found":          sessFound,
		"supports_manual_switch": rec.SupportsManualSwitch,
		"session_account_key":    hudipc.AccountKey(rec.Account),
		"session_state":          rec.State,
		"account_key":            act.AccountKey,
		"target_alias":           targetAlias,
	})

	if eligible {
		return a.dispatchURLSupervisedSwitch(ctx, opts, act, targetEmail, targetAlias)
	}
	return a.dispatchURLDiskSwitch(ctx, opts, act, targetEmail, targetAlias, supReason)
}

func (a *Application) dispatchURLSupervisedSwitch(ctx context.Context, opts extendedOptions, act hudipc.ClickAction, targetEmail, targetAlias string) int {
	req := switchRequest{
		AccountKey:           act.AccountKey,
		Target:               targetEmail,
		Scope:                switchScopePID,
		TargetPID:            act.SupervisorPID,
		Source:               "osc8",
		ApplyDisk:            false,
		SkipDispatchDebugLog: true,
	}
	res, err := a.executeSwitch(ctx, req)
	if err != nil || (len(res.Tabs) > 0 && res.Tabs[0].Outcome == "failed") {
		errMsg := errText(err)
		if errMsg == "" && len(res.Tabs) > 0 {
			errMsg = res.Tabs[0].Reason
		}
		a.logClickDebug(act.SupervisorPID, "url", "dispatch_switch_supervised", "error", errMsg, map[string]any{
			"account_key": act.AccountKey,
			"alias":       targetAlias,
			"write_err":   errMsg,
		})
		return a.extendedError("_open-url", opts, errors.New(errMsg))
	}
	a.logClickDebug(act.SupervisorPID, "url", "dispatch_switch_supervised", "ok", "", map[string]any{
		"account_key": act.AccountKey,
		"alias":       targetAlias,
	})
	if opts.JSON {
		return a.extendedResult("_open-url", opts, map[string]any{
			"tabs":        res.Tabs,
			"mode":        "supervised",
			"pid":         act.SupervisorPID,
			"account_key": act.AccountKey,
			"alias":       targetAlias,
		}, nil)
	}
	return 0
}

func (a *Application) dispatchURLDiskSwitch(ctx context.Context, opts extendedOptions, act hudipc.ClickAction, targetEmail, targetAlias, supReason string) int {
	accounts, err := a.store.Load(false)
	if err != nil || accounts == nil {
		a.logClickDebug(act.SupervisorPID, "url", "dispatch_switch_disk", "error", "account_store_unavailable", map[string]any{
			"account_key": act.AccountKey,
			"alias":       targetAlias,
			"err":         errText(err),
		})
		return a.extendedError("_open-url", opts, errors.New("account store unavailable"))
	}
	settings, _ := a.loadSettings()
	req := switchRequest{
		AccountKey:      act.AccountKey,
		Target:          targetEmail,
		Scope:           switchScopeDisk,
		Source:          "osc8",
		RecordManual:    true,
		ApplyDisk:       true,
		RequireEligible: true,
	}
	plan, planErr := a.planSwitch(ctx, accounts, settings, req)
	if planErr != nil {
		reason := planErr.Error()
		switch {
		case strings.Contains(reason, "missing from store"):
			reason = "account_missing_from_store"
		case strings.Contains(reason, "re-authentication"):
			reason = "account_requires_reauth"
		case strings.Contains(reason, "ineligible"):
			reason = "account_ineligible"
		case strings.Contains(reason, "credential"):
			reason = "token_load_failed"
		}
		a.logClickDebug(act.SupervisorPID, "url", "dispatch_switch_disk", "error", reason, map[string]any{
			"account_key": act.AccountKey,
			"alias":       targetAlias,
		})
		return a.extendedError("_open-url", opts, planErr)
	}
	if _, execErr := a.executeSwitchPlan(ctx, accounts, settings, plan, req); execErr != nil {
		a.logClickDebug(act.SupervisorPID, "url", "dispatch_switch_disk", "error", "apply_credentials_failed", map[string]any{
			"account_key": act.AccountKey,
			"alias":       targetAlias,
			"apply_ok":    false,
		})
		return a.extendedError("_open-url", opts, fmt.Errorf("failed to switch disk credentials to %s", targetEmail))
	}
	a.logClickDebug(act.SupervisorPID, "url", "dispatch_switch_disk", "ok", supReason, map[string]any{
		"account_key": act.AccountKey,
		"alias":       targetAlias,
		"apply_ok":    true,
	})
	if opts.JSON {
		return a.extendedResult("_open-url", opts, map[string]any{
			"mode":        "disk",
			"account_key": act.AccountKey,
			"alias":       targetAlias,
		}, nil)
	}
	fmt.Fprintf(a.Out, "Switched active account to %s (%s). Restart agy or run inside agy-swap for live session swap.\n", cleanDisplayText(targetAlias), cleanDisplayText(targetEmail))
	return 0
}

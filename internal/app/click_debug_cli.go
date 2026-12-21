package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

type clickDebugSessionSnapshot struct {
	PID                  int    `json:"pid"`
	Account              string `json:"account,omitempty"`
	State                string `json:"state,omitempty"`
	TurnState            string `json:"turn_state,omitempty"`
	AutoSwapState        string `json:"autoswap_state,omitempty"`
	WaitReason           string `json:"wait_reason,omitempty"`
	CWD                  string `json:"cwd,omitempty"`
	SupportsManualSwitch bool   `json:"supports_manual_switch"`
	PendingSwitchEmail   string `json:"pending_switch_email,omitempty"`
	LastSwitchedEmail    string `json:"last_switched_email,omitempty"`
	UpdatedAt            string `json:"updated_at,omitempty"`
	HitMapExists         bool   `json:"hitmap_exists"`
	HitMapPath           string `json:"hitmap_path,omitempty"`
	HitMapAgeMs          int64  `json:"hitmap_age_ms,omitempty"`
	HitMapStale          bool   `json:"hitmap_stale"`
	HitMapTargets        int    `json:"hitmap_targets,omitempty"`
	HitMapWidth          int    `json:"hitmap_width,omitempty"`
}

type clickDebugSnapshot struct {
	LogPath           string                      `json:"log_path"`
	LogExists         bool                        `json:"log_exists"`
	LogBytes          int64                       `json:"log_bytes"`
	DebugEnabled      bool                        `json:"debug_enabled"`
	DebugVerbose      bool                        `json:"debug_verbose"`
	BinaryPath        string                      `json:"binary_path,omitempty"`
	BinaryMtime       string                      `json:"binary_mtime,omitempty"`
	ClickHandler      ClickHandlerInfo            `json:"click_handler"`
	HandlerMtime      string                      `json:"handler_mtime,omitempty"`
	ClickSecretExists bool                        `json:"click_secret_exists"`
	ClickSecretMode   string                      `json:"click_secret_mode,omitempty"`
	Env               map[string]string           `json:"env"`
	LiveSessions      []clickDebugSessionSnapshot `json:"live_sessions"`
	EventCount        int                         `json:"event_count"`
	Events            []hudipc.ClickDebugEvent    `json:"events"`
}

func (a *Application) cmdClickDebug(opts extendedOptions, positional []string) int {
	if opts.Clear {
		if len(positional) > 0 {
			return a.extendedError("click-debug", opts, errors.New("usage: agy-swap click-debug [--clear] [--limit N] [--pid N] [--stage COMPONENT] [--json]"))
		}
		logPath := hudipc.ClickDebugLogPath(a.paths.ConfigDir)
		if err := hudipc.ClearClickDebugLog(a.paths.ConfigDir); err != nil {
			return a.extendedError("click-debug", opts, err)
		}
		if opts.JSON {
			return a.extendedResult("click-debug", opts, map[string]any{
				"cleared":  true,
				"log_path": logPath,
			}, nil)
		}
		fmt.Fprintf(a.Out, "Cleared click debug log (%s).\n", logPath)
		return 0
	}

	limit := defaultLogsLimit
	if opts.LimitSet {
		limit = opts.Limit
	}
	if len(positional) > 1 {
		return a.extendedError("click-debug", opts, errors.New("usage: agy-swap click-debug [--clear] [--limit N] [--pid N] [--stage COMPONENT] [--json]"))
	}
	if len(positional) == 1 {
		n, err := strconv.Atoi(positional[0])
		if err != nil || n < 1 || n > 10000 {
			return a.extendedError("click-debug", opts, fmt.Errorf("invalid event count %q", positional[0]))
		}
		limit = n
	}

	snap, err := a.buildClickDebugSnapshot(opts.PID, opts.Stage, limit)
	if err != nil {
		return a.extendedError("click-debug", opts, err)
	}
	if opts.JSON {
		return a.extendedResult("click-debug", opts, snap, nil)
	}
	renderClickDebugSnapshot(a.Out, snap)
	return 0
}

func (a *Application) buildClickDebugSnapshot(filterPID int, filterStage string, limit int) (clickDebugSnapshot, error) {
	now := autoSwapNow()
	logPath := hudipc.ClickDebugLogPath(a.paths.ConfigDir)
	snap := clickDebugSnapshot{
		LogPath:      logPath,
		DebugEnabled: hudipc.ClickDebugEnabled(os.Getenv),
		DebugVerbose: hudipc.ClickDebugVerbose(os.Getenv),
		ClickHandler: InspectClickHandler(),
		Env:          collectClickDebugEnv(),
		LiveSessions: []clickDebugSessionSnapshot{},
		Events:       []hudipc.ClickDebugEvent{},
	}

	if logPath != "" {
		if info, statErr := os.Stat(logPath); statErr == nil && !info.IsDir() {
			snap.LogExists = true
			snap.LogBytes = info.Size()
		}
	}
	if exePath, exeErr := resolveSelfExecutablePath(); exeErr == nil && exePath != "" {
		snap.BinaryPath = exePath
		if info, statErr := os.Stat(exePath); statErr == nil {
			snap.BinaryMtime = info.ModTime().UTC().Format(time.RFC3339)
		}
	}
	snap.HandlerMtime = resolveClickHandlerMtime(snap.ClickHandler)
	if secPath := hudipc.ClickSecretPath(a.paths.ConfigDir); secPath != "" {
		if info, statErr := os.Stat(secPath); statErr == nil && !info.IsDir() {
			snap.ClickSecretExists = true
			snap.ClickSecretMode = fmt.Sprintf("%#o", info.Mode().Perm())
		}
	}

	hudStateDir := hudipc.ResolveHUDStateDir(os.Getenv)
	if liveRecs, liveErr := ReadLiveSessionStates(a.paths); liveErr == nil {
		snap.LiveSessions = make([]clickDebugSessionSnapshot, 0, len(liveRecs))
		for _, rec := range liveRecs {
			turnState, autoSwapState, waitReason := classifySessionStates(rec)
			sessSnap := clickDebugSessionSnapshot{
				PID:                  rec.PID,
				Account:              rec.Account,
				State:                rec.State,
				TurnState:            turnState,
				AutoSwapState:        autoSwapState,
				WaitReason:           waitReason,
				CWD:                  rec.CWD,
				SupportsManualSwitch: rec.SupportsManualSwitch,
				PendingSwitchEmail:   rec.PendingSwitchEmail,
				LastSwitchedEmail:    rec.LastSwitchedEmail,
				UpdatedAt:            rec.UpdatedAt,
				HitMapPath:           hudipc.HitMapPath(hudStateDir, rec.PID),
			}
			if hm, ok := hudipc.ReadHitMap(hudStateDir, rec.PID); ok {
				sessSnap.HitMapExists = true
				sessSnap.HitMapTargets = len(hm.Targets)
				sessSnap.HitMapWidth = hm.Width
				if hm.UpdatedAtMs > 0 {
					age := now.Sub(time.UnixMilli(hm.UpdatedAtMs))
					sessSnap.HitMapAgeMs = age.Milliseconds()
					sessSnap.HitMapStale = age > hitMapMaxAge || age < -time.Minute
				}
			}
			snap.LiveSessions = append(snap.LiveSessions, sessSnap)
		}
	}

	events, err := hudipc.ReadClickDebugEvents(a.paths.ConfigDir, hudipc.ClickDebugFilter{
		PID:       filterPID,
		Component: filterStage,
		Limit:     limit,
	})
	if err != nil {
		return clickDebugSnapshot{}, err
	}
	if events != nil {
		snap.Events = events
		snap.EventCount = len(events)
	}
	return snap, nil
}

// resolveClickHandlerMtime returns the UTC RFC3339 mtime of the handler's runnable binary,
// checking inside macOS .app bundles because reinstalling leaves the outer .app directory mtime stale.
func resolveClickHandlerMtime(info ClickHandlerInfo) string {
	if !info.Installed || strings.TrimSpace(info.Path) == "" {
		return ""
	}
	candidates := []string{info.Path}
	if strings.HasSuffix(strings.ToLower(info.Path), ".app") {
		candidates = []string{
			filepath.Join(info.Path, "Contents", "MacOS", "AgySwapHandler"),
			filepath.Join(info.Path, "Contents", "MacOS", "applet"),
			filepath.Join(info.Path, "Contents", "Info.plist"),
			info.Path,
		}
	}
	for _, candidate := range candidates {
		if st, err := os.Stat(candidate); err == nil {
			if candidate != info.Path && st.IsDir() {
				continue
			}
			return st.ModTime().UTC().Format(time.RFC3339)
		}
	}
	return ""
}

func collectClickDebugEnv() map[string]string {
	keys := []string{
		"AGY_SWAP_SUPERVISED",
		"AGY_SWAP_SUPERVISOR_PID",
		"TERM_PROGRAM",
		"TERM",
		"COLORTERM",
		"AGY_SWAP_CLICK_DEBUG",
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = strings.TrimSpace(os.Getenv(k))
	}
	return out
}

func renderClickDebugSnapshot(w io.Writer, snap clickDebugSnapshot) {
	if w == nil {
		return
	}
	fmt.Fprintln(w, "Click-to-Switch Diagnostic Snapshot")
	fmt.Fprintf(w, "  log      : %s (exists=%v, bytes=%d, enabled=%v, verbose=%v)\n",
		snap.LogPath, snap.LogExists, snap.LogBytes, snap.DebugEnabled, snap.DebugVerbose)
	if snap.BinaryPath != "" {
		fmt.Fprintf(w, "  binary   : %s (mtime=%s)\n", snap.BinaryPath, firstString(snap.BinaryMtime, "unknown"))
	}
	handlerState := "not installed"
	if snap.ClickHandler.Installed {
		handlerState = fmt.Sprintf("installed (%s · %s · mtime=%s)", snap.ClickHandler.Method, snap.ClickHandler.Path, firstString(snap.HandlerMtime, "unknown"))
	}
	fmt.Fprintf(w, "  handler  : %s\n", handlerState)
	fmt.Fprintf(w, "  secret   : exists=%v mode=%s\n", snap.ClickSecretExists, firstString(snap.ClickSecretMode, "-"))

	envKeys := make([]string, 0, len(snap.Env))
	for k := range snap.Env {
		envKeys = append(envKeys, k)
	}
	sort.Strings(envKeys)
	envParts := make([]string, 0, len(envKeys))
	for _, k := range envKeys {
		val := snap.Env[k]
		if val == "" {
			val = "<unset>"
		}
		envParts = append(envParts, k+"="+val)
	}
	fmt.Fprintf(w, "  env      : %s\n", strings.Join(envParts, " "))

	fmt.Fprintf(w, "\nLive Supervised Sessions (%d):\n", len(snap.LiveSessions))
	if len(snap.LiveSessions) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	for _, s := range snap.LiveSessions {
		capTag := "manual_switch=OK"
		if !s.SupportsManualSwitch {
			capTag = "LEGACY (restart tab)"
		}
		hmTag := "hitmap=MISSING"
		if s.HitMapExists {
			if s.HitMapStale {
				hmTag = fmt.Sprintf("hitmap=STALE (>60s) age=%dms targets=%d width=%d", s.HitMapAgeMs, s.HitMapTargets, s.HitMapWidth)
			} else {
				hmTag = fmt.Sprintf("hitmap=fresh age=%dms targets=%d width=%d", s.HitMapAgeMs, s.HitMapTargets, s.HitMapWidth)
			}
		}
		fmt.Fprintf(w, "  pid=%-6d  %-24s  state=%-7s  turn=%-12s  autoswap=%-16s  %s  %s  cwd=%s\n",
			s.PID, firstString(s.Account, "<unknown>"), firstString(s.State, "?"), firstString(s.TurnState, "unknown"), formatAutoSwapTag(s.AutoSwapState, s.WaitReason), capTag, hmTag, firstString(s.CWD, "-"))
	}

	fmt.Fprintf(w, "\nRecent Click Debug Events (%d):\n", len(snap.Events))
	if len(snap.Events) == 0 {
		fmt.Fprintln(w, "  No click debug events recorded yet.")
		return
	}
	for _, ev := range snap.Events {
		at := ev.At
		if parsed, err := parseUTC(ev.At); err == nil {
			at = parsed.Local().Format("2006-01-02 15:04:05.000")
		}
		var extras []string
		if ev.SupPID > 0 {
			extras = append(extras, fmt.Sprintf("sup=%d", ev.SupPID))
		}
		if ev.Outcome != "" {
			extras = append(extras, "outcome="+ev.Outcome)
		}
		if ev.Reason != "" {
			extras = append(extras, "reason="+ev.Reason)
		}
		if len(ev.Data) > 0 {
			if raw, mErr := json.Marshal(ev.Data); mErr == nil {
				extras = append(extras, string(raw))
			}
		}
		suffix := ""
		if len(extras) > 0 {
			suffix = "  " + strings.Join(extras, "  ")
		}
		fmt.Fprintf(w, "  %s  pid=%d  %s/%s%s\n", at, ev.PID, ev.Component, ev.Event, suffix)
	}
}

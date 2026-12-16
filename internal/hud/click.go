package hud

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

const (
	supervisorSwitchPulseTTL = 5 * time.Second
	supervisorStateFreshTTL  = 5 * time.Minute
	diskSwitchBannerTTL      = 8 * time.Second
	hitMapRefreshIntervalMs  = 30_000
)

var isSupervisorAncestor = hudipc.IsLiveSupervisorAncestor

type clickTargetSpec struct {
	kind   string
	email  string
	alias  string
	status string
}

type clickRuntime struct {
	stateDir              string
	swapDir               string
	supervisorPID         int
	envSupPIDRaw          string
	parsedEnvPID          int
	ancestorOK            bool
	sessionFound          bool
	sessionSupportsManual bool
	downgradeReason       string
	clickMode             ClickSwitchStyle
	colorEnabled          bool
	hasFleet              bool
	secretErr             string
	termProgram           string
	term                  string
	debugEnabled          bool
	debugVerbose          bool
	getenv                func(string) string
	now                   time.Time
	emitOSC8              bool
	writeHitMap           bool
	allowCooldown         bool
	secret                []byte
	bucket                int64
	targets               []clickTargetSpec
	pendingEmail          string
	pendingAlias          string
	lastSwitchedEmail     string
	justSwitched          bool
	blockedReason         string
	diskSwitchAlias       string
}

func newClickRuntime(
	swapInfo AgySwapInfo,
	stateDir string,
	now time.Time,
	getenv func(string) string,
	cfg UserConfig,
	colorEnabled bool,
) *clickRuntime {
	if cfg.HideAccount {
		return nil
	}
	swapDir := ResolveAgySwapDir(getenv)
	var (
		supPID       int
		envSupPIDRaw string
		parsedEnvPID int
		ancestorOK   bool
		downgradeWhy string
		termProgram  string
		term         string
		debugEnabled = hudipc.ClickDebugEnabled(getenv)
		debugVerbose = hudipc.ClickDebugVerbose(getenv)
	)
	if getenv != nil {
		termProgram = strings.TrimSpace(getenv("TERM_PROGRAM"))
		term = strings.TrimSpace(getenv("TERM"))
		envSupPIDRaw = strings.TrimSpace(getenv("AGY_SWAP_SUPERVISOR_PID"))
		if envSupPIDRaw == "" {
			downgradeWhy = "no_env_pid"
		} else if parsed, err := strconv.Atoi(envSupPIDRaw); err != nil || parsed <= 0 {
			downgradeWhy = "invalid_env_pid"
		} else {
			parsedEnvPID = parsed
			ancestorOK = isSupervisorAncestor(parsed)
			if ancestorOK {
				supPID = parsed
			} else {
				downgradeWhy = "ancestor_check_failed"
			}
		}
	} else {
		downgradeWhy = "no_env_pid"
	}

	var st hudipc.SessionHUDState
	var hasSess bool
	var sessSupportsManual bool
	if supPID > 0 && swapDir != "" {
		st, hasSess = hudipc.ReadSessionHUDState(swapDir, supPID)
		sessSupportsManual = st.SupportsManualSwitch
		if hasSess && !st.SupportsManualSwitch {
			supPID = 0
			downgradeWhy = "legacy_supervisor_no_manual_switch"
		}
	}

	mode := cfg.EffectiveClickSwitch()
	hasFleet := len(swapInfo.Fleet) > 0
	cr := &clickRuntime{
		stateDir:              stateDir,
		swapDir:               swapDir,
		supervisorPID:         supPID,
		envSupPIDRaw:          envSupPIDRaw,
		parsedEnvPID:          parsedEnvPID,
		ancestorOK:            ancestorOK,
		sessionFound:          hasSess,
		sessionSupportsManual: sessSupportsManual,
		downgradeReason:       downgradeWhy,
		clickMode:             mode,
		colorEnabled:          colorEnabled,
		hasFleet:              hasFleet,
		termProgram:           termProgram,
		term:                  term,
		debugEnabled:          debugEnabled,
		debugVerbose:          debugVerbose,
		getenv:                getenv,
		now:                   now,
		allowCooldown:         cfg.AllowCooldownClick,
		bucket:                hudipc.ClickWindowBucket(now),
	}

	if !cfg.HideSupervisorState && swapDir != "" {
		if supPID > 0 && hasSess {
			if st.PendingSwitchEmail != "" {
				if ts, hasTS := parseTimestamp(st.PendingSwitchAt); !hasTS || (now.Sub(ts) <= supervisorStateFreshTTL && ts.Sub(now) <= time.Minute) {
					cr.pendingEmail = strings.TrimSpace(st.PendingSwitchEmail)
					cr.pendingAlias = strings.TrimSpace(st.PendingSwitchAlias)
				}
			}
			if st.LastSwitchedEmail != "" && st.LastSwitchedAt != "" {
				if ts, hasTS := parseTimestamp(st.LastSwitchedAt); hasTS && now.Sub(ts) <= supervisorSwitchPulseTTL && ts.Sub(now) <= time.Minute {
					cr.lastSwitchedEmail = strings.TrimSpace(st.LastSwitchedEmail)
					cr.justSwitched = true
				}
			}
			if st.State == "blocked" && strings.TrimSpace(st.WaitReason) != "" {
				if ts, hasTS := parseTimestamp(st.UpdatedAt); !hasTS || now.Sub(ts) <= supervisorStateFreshTTL {
					cr.blockedReason = strings.TrimSpace(st.WaitReason)
				}
			}
		} else if supPID == 0 {
			if m, ok := hudipc.ReadLastDiskSwitch(swapDir, now, diskSwitchBannerTTL); ok {
				cr.diskSwitchAlias = strings.TrimSpace(m.Alias)
				if cr.diskSwitchAlias == "" {
					cr.diskSwitchAlias = "account"
				}
			}
		}
	}

	if hasFleet && mode != ClickSwitchOff {
		cr.emitOSC8 = colorEnabled && (mode == ClickSwitchAuto || mode == ClickSwitchOSC8)
		cr.writeHitMap = supPID > 0 && (mode == ClickSwitchAuto || mode == ClickSwitchPTY)
		if cr.emitOSC8 && swapDir != "" {
			sec, err := hudipc.LoadOrCreateClickSecret(swapDir)
			if err == nil && len(sec) >= 16 {
				cr.secret = sec
			} else {
				if err != nil {
					cr.secretErr = err.Error()
				} else {
					cr.secretErr = "short_click_secret"
				}
				cr.emitOSC8 = false
			}
		} else {
			if cr.emitOSC8 && swapDir == "" {
				cr.secretErr = "empty_swap_dir"
			}
			cr.emitOSC8 = false
		}
	}

	return cr
}

func (cr *clickRuntime) isPendingEmail(email string) bool {
	if cr == nil || cr.pendingEmail == "" || strings.TrimSpace(email) == "" {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(email), cr.pendingEmail)
}

func (cr *clickRuntime) justSwitchedActive(email string) bool {
	if cr == nil || !cr.justSwitched {
		return false
	}
	if cr.lastSwitchedEmail == "" || strings.TrimSpace(email) == "" {
		return cr.justSwitched
	}
	return strings.EqualFold(strings.TrimSpace(email), cr.lastSwitchedEmail)
}

func (cr *clickRuntime) isEligibleTarget(kind, status string) bool {
	if kind == "cancel_pending" {
		return true
	}
	switch status {
	case "ready", "partial":
		return true
	case "cooldown", "unavailable":
		return cr.allowCooldown
	default:
		return false
	}
}

func (cr *clickRuntime) wrapGroup(kind, email, alias, status string, g group) group {
	if cr == nil || (!cr.emitOSC8 && !cr.writeHitMap) || len(g) == 0 {
		return g
	}
	if !cr.isEligibleTarget(kind, status) {
		return g
	}
	key := hudipc.AccountKey(email)
	if key == "" {
		return g
	}
	action := "switch"
	if kind == "cancel_pending" {
		action = "cancel"
	}

	idx := len(cr.targets)
	cr.targets = append(cr.targets, clickTargetSpec{
		kind:   kind,
		email:  email,
		alias:  alias,
		status: status,
	})

	var uri string
	if cr.emitOSC8 && len(cr.secret) >= 16 {
		sig := hudipc.SignClickToken(cr.secret, action, key, cr.supervisorPID, cr.bucket)
		uri = hudipc.BuildClickURL(action, key, cr.supervisorPID, cr.bucket, sig)
	} else {
		uri = fmt.Sprintf("agy-swap://pty?i=%d", idx)
	}

	out := make(group, 0, len(g)+2)
	out = append(out, span{raw: "\x1b]8;id=as-" + strconv.Itoa(idx) + ";" + uri + "\x1b\\"})
	out = append(out, g...)
	out = append(out, span{raw: "\x1b]8;;\x1b\\"})
	return out
}

func (cr *clickRuntime) finalizeOutput(rendered string, cols int) string {
	if cr == nil || rendered == "" {
		return rendered
	}
	if !cr.emitOSC8 && !cr.writeHitMap {
		cr.maybeLogRenderState(cols, 0)
		return rendered
	}

	lines := strings.Split(rendered, "\n")
	targets, rowSigs, rowStartCols, rowSig := cr.collectHitTargets(lines)

	if cr.writeHitMap && cr.stateDir != "" && cr.supervisorPID > 0 {
		if len(targets) > 0 {
			hm := hudipc.HitMap{
				PID:           cr.supervisorPID,
				Width:         cols,
				TotalRows:     len(lines),
				RowSignature:  rowSig,
				RowSignatures: rowSigs,
				RowStartCols:  rowStartCols,
				UpdatedAtMs:   cr.now.UnixMilli(),
				Targets:       targets,
			}
			wrote, writeErr := writeHitMapIfChanged(cr.stateDir, hm)
			if cr.debugEnabled && (wrote || writeErr != nil) {
				cr.logHitMapWrite(hm, wrote, writeErr)
			}
		} else if p := hudipc.HitMapPath(cr.stateDir, cr.supervisorPID); p != "" {
			_, statErr := os.Stat(p)
			rmErr := os.Remove(p) // best-effort cleanup when no clickable fleet targets are visible
			if cr.debugEnabled && statErr == nil && rmErr == nil {
				hudipc.AppendClickDebugEventWithGetenv(cr.swapDir, hudipc.ClickDebugEvent{
					SupPID:    cr.supervisorPID,
					Component: "hud",
					Event:     "hitmap_removed",
					Outcome:   "ok",
					Reason:    "no_targets",
					Data: map[string]any{
						"state_dir": cr.stateDir,
						"width":     cols,
					},
				}, cr.getenv)
			}
		}
	}

	cr.maybeLogRenderState(cols, len(targets))

	if !cr.emitOSC8 {
		return stripOSC8Sequences(rendered)
	}
	return rendered
}

func summarizeHitTargets(targets []hudipc.HitTarget) []string {
	if len(targets) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(targets), 12))
	for _, tgt := range targets {
		if len(out) >= 12 {
			break
		}
		out = append(out, fmt.Sprintf("%s:%s@rfb%d[%d..%d]", tgt.Kind, tgt.Alias, tgt.RowFromBottom, tgt.StartCol, tgt.EndCol))
	}
	return out
}

func (cr *clickRuntime) logHitMapWrite(hm hudipc.HitMap, wrote bool, writeErr error) {
	if cr == nil || !cr.debugEnabled {
		return
	}
	ev := hudipc.ClickDebugEvent{
		SupPID:    cr.supervisorPID,
		Component: "hud",
		Event:     "hitmap_written",
		Outcome:   "ok",
		Data: map[string]any{
			"width":           hm.Width,
			"total_rows":      hm.TotalRows,
			"target_count":    len(hm.Targets),
			"targets_summary": summarizeHitTargets(hm.Targets),
			"row_signatures":  hm.RowSignatures,
			"row_start_cols":  hm.RowStartCols,
			"emit_osc8":       cr.emitOSC8,
			"click_mode":      string(cr.clickMode),
			"term_program":    cr.termProgram,
			"term":            cr.term,
			"state_dir":       cr.stateDir,
		},
	}
	if writeErr != nil {
		ev.Event = "hitmap_write_error"
		ev.Outcome = "error"
		ev.Reason = writeErr.Error()
	} else if !wrote {
		return
	}
	hudipc.AppendClickDebugEventWithGetenv(cr.swapDir, ev, cr.getenv)
}

func (cr *clickRuntime) maybeLogRenderState(cols, targetCount int) {
	if !cr.debugEnabled || cr.swapDir == "" || cr.stateDir == "" {
		return
	}
	if cr.envSupPIDRaw == "" && !cr.debugVerbose {
		return
	}
	if cr.supervisorPID > 0 && cr.writeHitMap && cr.emitOSC8 && !cr.debugVerbose {
		return
	}
	stampPID := max(0, cr.parsedEnvPID)
	stampPath := filepath.Join(cr.stateDir, fmt.Sprintf("click-hud-diag-%d.stamp", stampPID))
	fp := fmt.Sprintf("%s|%t|%t|%d|%d|%s", cr.downgradeReason, cr.emitOSC8, cr.writeHitMap, targetCount, cols, cr.secretErr)
	if prev, err := os.ReadFile(stampPath); err == nil && string(prev) == fp {
		if info, statErr := os.Stat(stampPath); statErr == nil {
			age := cr.now.Sub(info.ModTime())
			if age >= -time.Minute && age < 30*time.Second {
				return
			}
		}
	}
	_ = os.MkdirAll(cr.stateDir, 0o700)            // best-effort throttle stamp
	_ = os.WriteFile(stampPath, []byte(fp), 0o600) // best-effort throttle stamp

	outcome := "ok"
	if cr.supervisorPID == 0 || cr.downgradeReason != "" || (!cr.writeHitMap && !cr.emitOSC8) {
		outcome = "downgraded"
	}
	hudipc.AppendClickDebugEventWithGetenv(cr.swapDir, hudipc.ClickDebugEvent{
		SupPID:    cr.parsedEnvPID,
		Component: "hud",
		Event:     "render_state",
		Outcome:   outcome,
		Reason:    cr.downgradeReason,
		Data: map[string]any{
			"env_sup_pid":            cr.envSupPIDRaw,
			"ancestor_ok":            cr.ancestorOK,
			"session_found":          cr.sessionFound,
			"supports_manual_switch": cr.sessionSupportsManual,
			"emit_osc8":              cr.emitOSC8,
			"write_hitmap":           cr.writeHitMap,
			"click_mode":             string(cr.clickMode),
			"color_enabled":          cr.colorEnabled,
			"has_fleet":              cr.hasFleet,
			"secret_err":             cr.secretErr,
			"target_count":           targetCount,
			"cols":                   cols,
			"term_program":           cr.termProgram,
			"term":                   cr.term,
		},
	}, cr.getenv)
}

func rowAnchorSignature(plain string, maxCols int) (sig string, startCol int) {
	if maxCols <= 0 {
		return "", 0
	}
	i := 0
	for i < len(plain) {
		r, size := utf8.DecodeRuneInString(plain[i:])
		if r == ' ' {
			startCol += runeWidth(r)
			i += size
			continue
		}
		if r == '\t' {
			startCol++
			i += size
			continue
		}
		break
	}
	if i >= len(plain) {
		return "", 0
	}
	var b strings.Builder
	w := 0
	for i < len(plain) {
		r, size := utf8.DecodeRuneInString(plain[i:])
		rw := runeWidth(r)
		if w > 0 && w+rw > maxCols {
			break
		}
		b.WriteRune(r)
		w += rw
		i += size
	}
	sig = strings.TrimRight(b.String(), " \t")
	if sig == "" {
		return "", 0
	}
	return sig, startCol
}

func (cr *clickRuntime) collectHitTargets(lines []string) (hits []hudipc.HitTarget, rowSigs map[int]string, rowStartCols map[int]int, primarySig string) {
	totalRows := len(lines)
	bestRFB := -1

	for rowIdx, ln := range lines {
		if !strings.Contains(ln, "\x1b]8;") {
			continue
		}
		rfb := totalRows - 1 - rowIdx
		rowHits, sig, startCol := cr.collectRowHitTargets(ln, rfb)
		hits = append(hits, rowHits...)
		if sig != "" {
			if rowSigs == nil {
				rowSigs = make(map[int]string, 2)
				rowStartCols = make(map[int]int, 2)
			}
			rowSigs[rfb] = sig
			rowStartCols[rfb] = startCol
			if primarySig == "" || rfb == 0 || (bestRFB != 0 && rfb < bestRFB) {
				primarySig = sig
				bestRFB = rfb
			}
		}
	}
	return hits, rowSigs, rowStartCols, primarySig
}

func (cr *clickRuntime) collectRowHitTargets(ln string, rowFromBottom int) ([]hudipc.HitTarget, string, int) {
	var hits []hudipc.HitTarget
	col := 0
	openIdx := -1
	openStartCol := 0
	rowHadFleet := false
	var plain strings.Builder

	for i := 0; i < len(ln); {
		if end, isOSC, ok := scanEscapeSequence(ln, i); ok {
			if isOSC {
				openIdx, openStartCol, rowHadFleet = cr.handleOSC8HitSequence(ln[i:end], col, rowFromBottom, openIdx, openStartCol, rowHadFleet, &hits)
			}
			i = end
			continue
		}
		r, size := utf8.DecodeRuneInString(ln[i:])
		if r != 0 {
			plain.WriteRune(r)
			col += runeWidth(r)
		}
		i += size
	}
	if !rowHadFleet {
		return hits, "", 0
	}
	sig, startCol := rowAnchorSignature(plain.String(), 28)
	return hits, sig, startCol
}

func (cr *clickRuntime) handleOSC8HitSequence(
	seq string,
	col, rowFromBottom, openIdx, openStartCol int,
	rowHadFleet bool,
	hits *[]hudipc.HitTarget,
) (int, int, bool) {
	idx, isOpen, isClose := parseInternalOSC8(seq)
	if isOpen {
		return idx, col + 1, rowHadFleet
	}
	if !isClose || openIdx < 0 {
		return openIdx, openStartCol, rowHadFleet
	}
	if col >= openStartCol && openIdx < len(cr.targets) {
		spec := cr.targets[openIdx]
		*hits = append(*hits, hudipc.HitTarget{
			Kind:          spec.kind,
			AccountKey:    hudipc.AccountKey(spec.email),
			Alias:         spec.alias,
			Status:        spec.status,
			RowFromBottom: rowFromBottom,
			StartCol:      openStartCol,
			EndCol:        col,
		})
		if spec.kind == "account" || spec.kind == "cancel_pending" || spec.kind == "swap_ready" {
			rowHadFleet = true
		}
	}
	return -1, openStartCol, rowHadFleet
}

func parseInternalOSC8(seq string) (idx int, isOpen, isClose bool) {
	if !strings.HasPrefix(seq, "\x1b]8;") {
		return -1, false, false
	}
	body := strings.TrimPrefix(seq, "\x1b]8;")
	body = strings.TrimSuffix(body, "\x07")
	body = strings.TrimSuffix(body, "\x1b\\")
	semi := strings.IndexByte(body, ';')
	if semi < 0 {
		return -1, false, false
	}
	params := body[:semi]
	uri := body[semi+1:]
	if uri == "" {
		return -1, false, true
	}
	if !strings.HasPrefix(params, "id=as-") {
		return -1, false, false
	}
	parsed, err := strconv.Atoi(strings.TrimPrefix(params, "id=as-"))
	if err != nil || parsed < 0 {
		return -1, false, false
	}
	return parsed, true, false
}

func stripOSC8Sequences(s string) string {
	if !strings.Contains(s, "\x1b]8;") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if end, isOSC, ok := scanEscapeSequence(s, i); ok && isOSC && strings.HasPrefix(s[i:end], "\x1b]8;") {
			i = end
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func writeHitMapIfChanged(stateDir string, hm hudipc.HitMap) (bool, error) {
	if prev, ok := hudipc.ReadHitMap(stateDir, hm.PID); ok {
		if prev.Width == hm.Width &&
			prev.TotalRows == hm.TotalRows &&
			prev.RowSignature == hm.RowSignature &&
			reflect.DeepEqual(prev.RowSignatures, hm.RowSignatures) &&
			reflect.DeepEqual(prev.RowStartCols, hm.RowStartCols) &&
			reflect.DeepEqual(prev.Targets, hm.Targets) &&
			hm.UpdatedAtMs-prev.UpdatedAtMs < hitMapRefreshIntervalMs {
			return false, nil
		}
	}
	err := hudipc.WriteHitMap(stateDir, hm) // best-effort sidecar update; never fail HUD render
	return err == nil, err
}

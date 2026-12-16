package app

import (
	"bytes"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

const (
	hitMapMaxAge        = 60 * time.Second
	maxTrackedRowLines  = 256
	maxCSISeqParamBytes = 128
	maxSGRMouseSeqBytes = 32
)

func (s *screenTracker) setModeChangeHook(fn func(alt, m1000, m1002, m1003, m1006 bool, termRows int, csi string)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.onModeChange = fn
	s.mu.Unlock()
}

func (s *screenTracker) mouseSnapshot() (alt, m1000, m1002, m1003, m1006 bool, termRows int) {
	if s == nil {
		return false, false, false, false, false, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.altScreen, s.mouse1000, s.mouse1002, s.mouse1003, s.mouse1006, s.termRows
}

func (s *screenTracker) nearbyRowSnapshot(clickRow int) map[string]string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flushRowBufLocked()
	if len(s.rowLines) == 0 {
		return nil
	}
	rows := make([]int, 0, len(s.rowLines))
	for r, ln := range s.rowLines {
		if strings.TrimSpace(ln) != "" {
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		return nil
	}
	sort.Ints(rows)
	selected := make(map[int]bool)
	for r := clickRow - 2; r <= clickRow+2; r++ {
		if r > 0 && strings.TrimSpace(s.rowLines[r]) != "" {
			selected[r] = true
		}
	}
	start := max(0, len(rows)-4)
	for _, r := range rows[start:] {
		selected[r] = true
	}
	picked := make([]int, 0, len(selected))
	for r := range selected {
		picked = append(picked, r)
	}
	sort.Ints(picked)
	out := make(map[string]string, len(picked))
	for _, r := range picked {
		if cleaned := hudipc.SanitizeClickDebugString(s.rowLines[r], 120); cleaned != "" {
			out[fmt.Sprintf("row_%d", r)] = cleaned
		}
	}
	return out
}

func (s *screenTracker) setTermSize(rows, cols int) {
	if s == nil {
		return
	}
	_ = cols
	s.mu.Lock()
	defer s.mu.Unlock()
	if rows > 0 {
		s.termRows = rows
	}
}

func (s *screenTracker) mouseSGREnabled() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return (s.mouse1000 || s.mouse1002 || s.mouse1003) && s.mouse1006
}

func (s *screenTracker) isAltScreen() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.altScreen
}

func (s *screenTracker) ensureRowInitLocked() {
	if s.curRow <= 0 {
		s.curRow = 1
	}
	if s.rowLines == nil {
		s.rowLines = make(map[int]string)
	}
}

func (s *screenTracker) flushRowBufLocked() {
	if len(s.rowBuf) == 0 {
		return
	}
	s.ensureRowInitLocked()
	s.rowLines[s.curRow] += string(s.rowBuf)
	if len(s.rowLines[s.curRow]) > 2048 {
		s.rowLines[s.curRow] = s.rowLines[s.curRow][:2048]
	}
	s.rowBuf = s.rowBuf[:0]
}

func (s *screenTracker) setCursorPosLocked(row, col int) {
	s.flushRowBufLocked()
	if row < 1 {
		row = 1
	}
	if s.termRows > 0 && row > s.termRows {
		row = s.termRows
	}
	if row != s.curRow || col <= 1 {
		s.rowAtLineStart = true
	} else {
		s.rowAtLineStart = false
	}
	s.curRow = row
	if col > 1 {
		s.ensureRowInitLocked()
		if s.rowAtLineStart {
			s.rowLines[row] = ""
			s.rowAtLineStart = false
		}
		curW := visibleWidth(s.rowLines[row])
		if pad := col - 1 - curW; pad > 0 {
			if pad > 256 {
				pad = 256
			}
			s.rowBuf = append(s.rowBuf, bytes.Repeat([]byte{' '}, pad)...)
		}
	}
	if len(s.rowLines) > maxTrackedRowLines {
		s.rowLines = make(map[int]string)
	}
}

func (s *screenTracker) recordPrintableByteLocked(b byte) {
	s.ensureRowInitLocked()
	if b == '\r' {
		s.flushRowBufLocked()
		s.rowAtLineStart = true
		return
	}
	if b == '\n' {
		s.flushRowBufLocked()
		s.setCursorPosLocked(s.curRow+1, 1)
		return
	}
	if b < 0x20 || b == 0x7f {
		return
	}
	if s.rowAtLineStart {
		s.rowBuf = s.rowBuf[:0]
		s.rowLines[s.curRow] = ""
		s.rowAtLineStart = false
	}
	s.rowBuf = append(s.rowBuf, b)
}

func (s *screenTracker) handleCSILocked(final byte) (ptyModeChangeEvent, bool) {
	raw := string(s.csiBuf)
	s.csiBuf = s.csiBuf[:0]

	if strings.HasPrefix(raw, "?") && (final == 'h' || final == 'l') {
		prevAlt, prev1000, prev1002, prev1003, prev1006 := s.altScreen, s.mouse1000, s.mouse1002, s.mouse1003, s.mouse1006
		enabled := final == 'h'
		for _, tok := range strings.Split(raw[1:], ";") {
			switch tok {
			case "1049", "47", "1047":
				s.altScreen = enabled
				s.rowBuf = s.rowBuf[:0]
				s.rowLines = nil
				s.curRow = 1
				s.rowAtLineStart = true
			case "1000":
				s.mouse1000 = enabled
			case "1002":
				s.mouse1002 = enabled
			case "1003":
				s.mouse1003 = enabled
			case "1006":
				s.mouse1006 = enabled
			}
		}
		changed := prevAlt != s.altScreen || prev1000 != s.mouse1000 || prev1002 != s.mouse1002 || prev1003 != s.mouse1003 || prev1006 != s.mouse1006
		if changed {
			return ptyModeChangeEvent{
				alt:      s.altScreen,
				m1000:    s.mouse1000,
				m1002:    s.mouse1002,
				m1003:    s.mouse1003,
				m1006:    s.mouse1006,
				termRows: s.termRows,
				csi:      raw + string(final),
			}, true
		}
		return ptyModeChangeEvent{}, false
	}

	s.ensureRowInitLocked()
	switch final {
	case 'H', 'f':
		row, col := parseCSICursorPos(raw)
		s.setCursorPosLocked(row, col)
	case 'd':
		row := parseFirstCSIParam(raw, 1)
		s.setCursorPosLocked(row, 1)
	case 'G':
		col := parseFirstCSIParam(raw, 1)
		s.setCursorPosLocked(s.curRow, col)
	case 'C':
		n := parseFirstCSIParam(raw, 1)
		s.flushRowBufLocked()
		s.rowAtLineStart = false
		if n > 0 && n <= 256 {
			s.rowBuf = append(s.rowBuf, bytes.Repeat([]byte{' '}, n)...)
		}
	case 'A':
		n := parseFirstCSIParam(raw, 1)
		s.setCursorPosLocked(s.curRow-n, 1)
	case 'B':
		n := parseFirstCSIParam(raw, 1)
		s.setCursorPosLocked(s.curRow+n, 1)
	case 'K':
		mode := parseFirstCSIParam(raw, 0)
		switch mode {
		case 2:
			s.rowBuf = s.rowBuf[:0]
			s.rowLines[s.curRow] = ""
			s.rowAtLineStart = true
		case 0:
			if s.rowAtLineStart && len(s.rowBuf) == 0 {
				s.rowLines[s.curRow] = ""
			} else {
				s.flushRowBufLocked()
			}
		}
	case 'J':
		mode := parseFirstCSIParam(raw, 0)
		switch mode {
		case 2, 3:
			s.rowBuf = s.rowBuf[:0]
			s.rowLines = nil
			s.rowAtLineStart = true
		case 0:
			for r := range s.rowLines {
				if r > s.curRow {
					delete(s.rowLines, r)
				}
			}
			if s.rowAtLineStart && len(s.rowBuf) == 0 {
				delete(s.rowLines, s.curRow)
			}
		}
	}
	return ptyModeChangeEvent{}, false
}

func parseCSIParamAt(raw string, idx, fallback int) int {
	parts := strings.Split(raw, ";")
	if idx < 0 || idx >= len(parts) {
		return fallback
	}
	part := strings.TrimSpace(parts[idx])
	if part == "" {
		return fallback
	}
	v, err := strconv.Atoi(part)
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

func parseFirstCSIParam(raw string, fallback int) int {
	return parseCSIParamAt(raw, 0, fallback)
}

func parseCSICursorPos(raw string) (row, col int) {
	return parseCSIParamAt(raw, 0, 1), parseCSIParamAt(raw, 1, 1)
}

func (s *screenTracker) findBestRowWithSubstrLocked(sub string) (bestRow, matchIdx int) {
	if sub == "" || len(s.rowLines) == 0 {
		return 0, -1
	}
	for row, line := range s.rowLines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if idx := strings.Index(line, sub); idx >= 0 && row > bestRow {
			bestRow = row
			matchIdx = idx
		}
	}
	return bestRow, matchIdx
}

func (s *screenTracker) computeColOffsetLocked(row, matchIdx int, wantStartCol int, hasStartCol bool) int {
	if !hasStartCol || row <= 0 || matchIdx < 0 {
		return 0
	}
	delta := visibleWidth(s.rowLines[row][:matchIdx]) - wantStartCol
	if delta >= 0 && delta <= 8 {
		return delta
	}
	return 0
}

func (s *screenTracker) resolveFleetTargetRow(rowSignature string, rowFromBottom int) int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flushRowBufLocked()

	sig := strings.TrimSuffix(strings.TrimSpace(rowSignature), "…")
	if bestRow, _ := s.findBestRowWithSubstrLocked(sig); bestRow > 0 {
		return bestRow
	}

	if s.termRows > 0 && rowFromBottom >= 0 {
		row := s.termRows - rowFromBottom
		if row >= 1 {
			return row
		}
	}
	return 0
}

func (s *screenTracker) resolveHitTargetDetailed(hm hudipc.HitMap, tgt hudipc.HitTarget) (row, colOffset int, method string) {
	if s == nil {
		return 0, 0, "none"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flushRowBufLocked()

	sig := strings.TrimSuffix(strings.TrimSpace(hm.RowSignatures[tgt.RowFromBottom]), "…")
	sigMethod := "exact_row_sig"
	if sig == "" && len(hm.RowSignatures) == 0 && tgt.RowFromBottom == 0 {
		sig = strings.TrimSuffix(strings.TrimSpace(hm.RowSignature), "…")
		sigMethod = "legacy_row_sig"
	}
	if bestRow, matchIdx := s.findBestRowWithSubstrLocked(sig); bestRow > 0 {
		wantStartCol, hasStartCol := hm.RowStartCols[tgt.RowFromBottom]
		return bestRow, s.computeColOffsetLocked(bestRow, matchIdx, wantStartCol, hasStartCol), sigMethod
	}

	if len(hm.RowSignatures) > 0 {
		rfbs := make([]int, 0, len(hm.RowSignatures))
		for rfb := range hm.RowSignatures {
			rfbs = append(rfbs, rfb)
		}
		sort.Ints(rfbs)
		for _, refRFB := range rfbs {
			refSig := strings.TrimSuffix(strings.TrimSpace(hm.RowSignatures[refRFB]), "…")
			if refRow, refIdx := s.findBestRowWithSubstrLocked(refSig); refRow > 0 {
				derived := refRow + (refRFB - tgt.RowFromBottom)
				if derived >= 1 && (s.termRows <= 0 || derived <= s.termRows) {
					wantStartCol, hasStartCol := hm.RowStartCols[refRFB]
					return derived, s.computeColOffsetLocked(refRow, refIdx, wantStartCol, hasStartCol), "ref_row_sig"
				}
			}
		}
	}

	alias := strings.TrimSuffix(strings.TrimSpace(tgt.Alias), "…")
	if len([]rune(alias)) >= 3 {
		if bestRow, _ := s.findBestRowWithSubstrLocked(alias); bestRow > 0 {
			return bestRow, 0, "alias_fallback"
		}
	}

	if s.termRows > 0 && tgt.RowFromBottom >= 0 {
		row = s.termRows - tgt.RowFromBottom
		if row >= 1 {
			return row, 0, "term_rows_fallback"
		}
	}
	return 0, 0, "none"
}

type ptyClickFilter struct {
	mu       sync.Mutex
	screen   *screenTracker
	stateDir string
	swapDir  string
	pid      int
	now      func() time.Time
	clickCh  chan<- hudipc.SwitchRequest
	carry    []byte
	armed    *hudipc.HitTarget
}

func newPTYClickFilter(screen *screenTracker, stateDir, swapDir string, pid int, clickCh chan<- hudipc.SwitchRequest) *ptyClickFilter {
	return &ptyClickFilter{
		screen:   screen,
		stateDir: strings.TrimSpace(stateDir),
		swapDir:  strings.TrimSpace(swapDir),
		pid:      pid,
		now:      time.Now,
		clickCh:  clickCh,
	}
}

func (f *ptyClickFilter) nowTime() time.Time {
	if f != nil && f.now != nil {
		return f.now()
	}
	return time.Now()
}

func (f *ptyClickFilter) enabled() bool {
	return f != nil && f.screen != nil && f.stateDir != "" && f.pid > 0 && f.screen.mouseSGREnabled()
}

func (f *ptyClickFilter) disabledReason() string {
	switch {
	case f == nil:
		return "nil_filter"
	case f.screen == nil:
		return "missing_screen"
	case f.stateDir == "":
		return "missing_state_dir"
	case f.pid <= 0:
		return "invalid_pid"
	default:
		return "mouse_sgr_disabled"
	}
}

func (f *ptyClickFilter) logDebug(event, outcome, reason string, data map[string]any) {
	if f == nil || f.swapDir == "" {
		return
	}
	hudipc.AppendClickDebugEvent(f.swapDir, hudipc.ClickDebugEvent{
		SupPID:    f.pid,
		Component: "pty",
		Event:     event,
		Outcome:   outcome,
		Reason:    reason,
		Data:      data,
	})
}

func (f *ptyClickFilter) inspectDisabledMouse(p []byte) {
	if f == nil || f.swapDir == "" || len(p) < 4 {
		return
	}
	if !bytes.Contains(p, []byte("\x1b[<")) && !bytes.Contains(p, []byte("\x1b[M")) {
		return
	}
	alt, m1000, m1002, m1003, m1006, termRows := f.screen.mouseSnapshot()
	reason := f.disabledReason()
	for i := 0; i < len(p); {
		if p[i] != 0x1b {
			i++
			continue
		}
		if consumed, btn, col, row, press, complete, _ := parseSGRMouseSeq(p[i:]); complete {
			if btn < 64 && (btn&32) == 0 {
				f.logDebug("mouse_ignored_disabled", "passthrough", reason, map[string]any{
					"format":      "sgr",
					"btn":         btn,
					"col":         col,
					"row":         row,
					"press":       press,
					"alt_screen":  alt,
					"mouse1000":   m1000,
					"mouse1002":   m1002,
					"mouse1003":   m1003,
					"mouse1006":   m1006,
					"term_rows":   termRows,
					"seq_preview": hudipc.FormatEscapePreview(p[i:i+consumed], 64),
				})
			}
			i += consumed
			continue
		}
		if len(p[i:]) >= 6 && p[i+1] == '[' && p[i+2] == 'M' {
			btn := int(p[i+3]) - 32
			col := int(p[i+4]) - 32
			row := int(p[i+5]) - 32
			if btn >= 0 && btn < 64 && (btn&32) == 0 {
				f.logDebug("mouse_ignored_disabled", "passthrough", reason, map[string]any{
					"format":      "x10",
					"btn":         btn,
					"col":         col,
					"row":         row,
					"alt_screen":  alt,
					"mouse1000":   m1000,
					"mouse1002":   m1002,
					"mouse1003":   m1003,
					"mouse1006":   m1006,
					"term_rows":   termRows,
					"seq_preview": hudipc.FormatEscapePreview(p[i:i+6], 64),
				})
			}
			i += 6
			continue
		}
		i++
	}
}

func (f *ptyClickFilter) processInput(p []byte) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()

	if !f.enabled() {
		f.armed = nil
		f.inspectDisabledMouse(p)
		if len(f.carry) == 0 {
			return p
		}
		out := make([]byte, 0, len(f.carry)+len(p))
		out = append(out, f.carry...)
		out = append(out, p...)
		f.carry = nil
		return out
	}

	buf := p
	if len(f.carry) > 0 {
		buf = make([]byte, 0, len(f.carry)+len(p))
		buf = append(buf, f.carry...)
		buf = append(buf, p...)
		f.carry = nil
	}

	var out []byte
	for i := 0; i < len(buf); {
		if buf[i] != 0x1b {
			out = append(out, buf[i])
			i++
			continue
		}
		consumed, btn, col, row, press, complete, prefixMatch := parseSGRMouseSeq(buf[i:])
		if prefixMatch {
			f.carry = append(f.carry[:0], buf[i:]...)
			break
		}
		if !complete {
			if len(buf[i:]) >= 6 && buf[i+1] == '[' && buf[i+2] == 'M' {
				x10Btn := int(buf[i+3]) - 32
				if x10Btn >= 0 && x10Btn < 64 && (x10Btn&32) == 0 {
					alt, m1000, m1002, m1003, m1006, termRows := f.screen.mouseSnapshot()
					f.logDebug("x10_mouse_unsupported", "passthrough", "x10_encoding", map[string]any{
						"btn":         x10Btn,
						"col":         int(buf[i+4]) - 32,
						"row":         int(buf[i+5]) - 32,
						"alt_screen":  alt,
						"mouse1000":   m1000,
						"mouse1002":   m1002,
						"mouse1003":   m1003,
						"mouse1006":   m1006,
						"term_rows":   termRows,
						"seq_preview": hudipc.FormatEscapePreview(buf[i:i+6], 64),
					})
				}
			}
			out = append(out, buf[i])
			i++
			continue
		}
		seq := buf[i : i+consumed]
		i += consumed
		if f.handleSGRMouseEvent(btn, col, row, press) {
			continue
		}
		out = append(out, seq...)
	}
	return out
}

type ptyMatchDiag struct {
	reason           string
	adjCol           int
	wantRow          int
	colOffset        int
	matchMethod      string
	hitmapPath       string
	hitmapAgeMs      int64
	hitmapWidth      int
	hitmapTotalRows  int
	evaluatedTargets []map[string]any
}

func (f *ptyClickFilter) handleSGRMouseEvent(btn, col, row int, press bool) bool {
	if btn == 32 && f.armed != nil {
		return true
	}
	if btn != 0 {
		f.armed = nil
		if btn >= 0 && btn < 64 && (btn&32) == 0 {
			f.logDebug("mouse_non_left_btn", "passthrough", "non_zero_button", map[string]any{
				"btn":      btn,
				"base_btn": btn & 3,
				"shift":    (btn & 4) != 0,
				"alt":      (btn & 8) != 0,
				"ctrl":     (btn & 16) != 0,
				"col":      col,
				"row":      row,
				"press":    press,
			})
		}
		return false
	}
	if press {
		return f.handleSGRLeftPress(col, row)
	}
	return f.handleSGRLeftRelease(col, row)
}

func (f *ptyClickFilter) handleSGRLeftPress(col, row int) bool {
	tgt, matched, diag := f.matchHitTargetDetailed(col, row)
	if !matched {
		f.armed = nil
		alt, _, _, _, _, termRows := f.screen.mouseSnapshot()
		missData := map[string]any{
			"col":               col,
			"row":               row,
			"term_rows":         termRows,
			"alt_screen":        alt,
			"hitmap_path":       diag.hitmapPath,
			"hitmap_age_ms":     diag.hitmapAgeMs,
			"hitmap_max_age_ms": hitMapMaxAge.Milliseconds(),
			"hitmap_width":      diag.hitmapWidth,
			"hitmap_total_rows": diag.hitmapTotalRows,
			"evaluated_targets": diag.evaluatedTargets,
		}
		if hudipc.ClickDebugVerbose(os.Getenv) {
			missData["nearby_rows"] = f.screen.nearbyRowSnapshot(row)
		}
		f.logDebug("click_press_miss", "miss", diag.reason, missData)
		return false
	}
	copyTgt := tgt
	f.armed = &copyTgt
	f.logDebug("click_press_hit", "armed", diag.matchMethod, map[string]any{
		"col":               col,
		"row":               row,
		"adj_col":           diag.adjCol,
		"want_row":          diag.wantRow,
		"col_offset":        diag.colOffset,
		"match_method":      diag.matchMethod,
		"kind":              tgt.Kind,
		"account_key":       tgt.AccountKey,
		"alias":             tgt.Alias,
		"status":            tgt.Status,
		"start_col":         tgt.StartCol,
		"end_col":           tgt.EndCol,
		"hitmap_age_ms":     diag.hitmapAgeMs,
		"hitmap_width":      diag.hitmapWidth,
		"hitmap_total_rows": diag.hitmapTotalRows,
	})
	return true
}

func (f *ptyClickFilter) handleSGRLeftRelease(col, row int) bool {
	if f.armed == nil {
		tgt, matched, diag := f.matchHitTargetDetailed(col, row)
		f.logDebug("click_release_unarmed", "passthrough", diag.reason, map[string]any{
			"col":         col,
			"row":         row,
			"matched":     matched,
			"account_key": tgt.AccountKey,
			"kind":        tgt.Kind,
		})
		return false
	}
	armed := *f.armed
	f.armed = nil
	if tgt, matched, diag := f.matchHitTargetDetailed(col, row); matched && tgt.AccountKey == armed.AccountKey && tgt.Kind == armed.Kind {
		req, dispatched := f.emitTargetRequest(tgt)
		outcome := "ok"
		if !dispatched {
			outcome = "channel_full"
		}
		f.logDebug("click_dispatched", outcome, diag.matchMethod, map[string]any{
			"request_id":   req.RequestID,
			"action":       req.Action,
			"account_key":  req.AccountKey,
			"alias":        tgt.Alias,
			"col":          col,
			"row":          row,
			"match_method": diag.matchMethod,
		})
	} else {
		f.logDebug("click_release_mismatch", "swallowed_no_dispatch", diag.reason, map[string]any{
			"col":                 col,
			"row":                 row,
			"armed_account_key":   armed.AccountKey,
			"armed_kind":          armed.Kind,
			"release_matched":     matched,
			"release_account_key": tgt.AccountKey,
			"release_kind":        tgt.Kind,
		})
	}
	return true
}

func (f *ptyClickFilter) matchHitTargetDetailed(col, row int) (hudipc.HitTarget, bool, ptyMatchDiag) {
	hmPath := hudipc.HitMapPath(f.stateDir, f.pid)
	diag := ptyMatchDiag{hitmapPath: hmPath}

	hm, ok := hudipc.ReadHitMap(f.stateDir, f.pid)
	if !ok {
		diag.reason = "hitmap_missing"
		return hudipc.HitTarget{}, false, diag
	}
	diag.hitmapWidth = hm.Width
	diag.hitmapTotalRows = hm.TotalRows
	if hm.UpdatedAtMs > 0 {
		age := f.nowTime().Sub(time.UnixMilli(hm.UpdatedAtMs))
		diag.hitmapAgeMs = age.Milliseconds()
		if age > hitMapMaxAge || age < -time.Minute {
			diag.reason = "hitmap_stale"
			return hudipc.HitTarget{}, false, diag
		}
	}
	if len(hm.Targets) == 0 {
		diag.reason = "hitmap_empty"
		return hudipc.HitTarget{}, false, diag
	}
	for _, tgt := range hm.Targets {
		wantRow, colOffset, method := f.screen.resolveHitTargetDetailed(hm, tgt)
		adjCol := col - colOffset
		if len(diag.evaluatedTargets) < 8 {
			diag.evaluatedTargets = append(diag.evaluatedTargets, map[string]any{
				"kind":       tgt.Kind,
				"alias":      tgt.Alias,
				"rfb":        tgt.RowFromBottom,
				"want_row":   wantRow,
				"col_offset": colOffset,
				"method":     method,
				"start_col":  tgt.StartCol,
				"end_col":    tgt.EndCol,
			})
		}
		if wantRow > 0 && row == wantRow && adjCol >= tgt.StartCol && adjCol <= tgt.EndCol {
			diag.adjCol = adjCol
			diag.wantRow = wantRow
			diag.colOffset = colOffset
			diag.matchMethod = method
			return tgt, true, diag
		}
	}
	diag.reason = "no_target_match"
	return hudipc.HitTarget{}, false, diag
}

func (f *ptyClickFilter) emitTargetRequest(tgt hudipc.HitTarget) (hudipc.SwitchRequest, bool) {
	if f.clickCh == nil || tgt.AccountKey == "" {
		return hudipc.SwitchRequest{}, false
	}
	action := "switch"
	if tgt.Kind == "cancel_pending" {
		action = "cancel"
	}
	req := hudipc.SwitchRequest{
		RequestID:   fmt.Sprintf("pty-%d-%d", f.pid, f.nowTime().UnixNano()),
		Action:      action,
		AccountKey:  tgt.AccountKey,
		Source:      "pty",
		RequestedAt: isoTime(f.nowTime().UTC()),
	}
	select {
	case f.clickCh <- req:
		return req, true
	default:
		return req, false
	}
}

func parseSGRMouseSeq(buf []byte) (consumed, btn, col, row int, press, complete, prefixMatch bool) {
	// Never delay bare Escape or 2-byte CSI: only buffer once "\x1b[<" has begun.
	if len(buf) < 3 || !bytes.HasPrefix(buf, []byte("\x1b[<")) {
		return 0, 0, 0, 0, false, false, false
	}
	limit := min(len(buf), maxSGRMouseSeqBytes)
	for i := 3; i < limit; i++ {
		b := buf[i]
		if (b >= '0' && b <= '9') || b == ';' {
			continue
		}
		if b != 'M' && b != 'm' {
			return 0, 0, 0, 0, false, false, false
		}
		parts := strings.Split(string(buf[3:i]), ";")
		if len(parts) != 3 {
			return 0, 0, 0, 0, false, false, false
		}
		parsedBtn, err1 := strconv.Atoi(parts[0])
		parsedCol, err2 := strconv.Atoi(parts[1])
		parsedRow, err3 := strconv.Atoi(parts[2])
		if err1 != nil || err2 != nil || err3 != nil || parsedCol <= 0 || parsedRow <= 0 {
			return 0, 0, 0, 0, false, false, false
		}
		return i + 1, parsedBtn, parsedCol, parsedRow, b == 'M', true, false
	}
	if len(buf) >= maxSGRMouseSeqBytes {
		return 0, 0, 0, 0, false, false, false
	}
	return 0, 0, 0, 0, false, false, true
}

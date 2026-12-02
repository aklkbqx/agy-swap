package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

// The PTY bridge sits between the user's terminal and a supervised agy child.
// It forwards keystrokes and output unchanged, keeps a plain-text tail of what
// agy drew, and can type a command into agy's input box when the user is idle
// and the box is empty. Typing is verified by echo before Enter is pressed, so
// a command is never submitted half-typed or merged with the user's draft.

var (
	errInjectNotReady    = errors.New("agy input was not idle before the deadline")
	errInjectNoEcho      = errors.New("agy did not echo the injected command")
	errInjectInterrupted = errors.New("user input arrived while injecting")
	errInjectRaced       = errors.New("user input raced the injection")
)

// injectTiming bounds one injection attempt.
type injectTiming struct {
	Idle     time.Duration // quiet time required from both the user and agy
	Deadline time.Duration // how long to wait for an idle prompt
	Echo     time.Duration // how long to wait for agy to echo the text
	Poll     time.Duration
}

func defaultInjectTiming(cfg AutoSwapConfig) injectTiming {
	t := injectTiming{
		Idle:     time.Duration(cfg.IdleBeforeInjectMs) * time.Millisecond,
		Deadline: time.Duration(cfg.ReadinessDeadlineMs) * time.Millisecond,
		Echo:     2 * time.Second,
		Poll:     50 * time.Millisecond,
	}
	if t.Idle <= 0 {
		t.Idle = 1500 * time.Millisecond
	}
	if t.Deadline <= 0 {
		t.Deadline = 20 * time.Second
	}
	return t
}

// ptyTurnState reports whether the child's session log shows an in-flight turn.
type ptyTurnState uint8

const (
	ptyTurnUnknown ptyTurnState = iota
	ptyTurnIdle
	ptyTurnActive
)

// ptyBridge ties the screen view and the input path of one child together.
type ptyBridge struct {
	screen    *screenTracker
	input     *ptyInput
	turnMu    sync.RWMutex
	turnState func() ptyTurnState
	shutdown  func()
	once      sync.Once
}

func (b *ptyBridge) setTurnState(fn func() ptyTurnState) {
	if b == nil {
		return
	}
	b.turnMu.Lock()
	b.turnState = fn
	b.turnMu.Unlock()
}

func (b *ptyBridge) currentTurnState() ptyTurnState {
	if b == nil {
		return ptyTurnUnknown
	}
	b.turnMu.RLock()
	fn := b.turnState
	b.turnMu.RUnlock()
	if fn == nil {
		return ptyTurnUnknown
	}
	return fn()
}

func (b *ptyBridge) lastResetIn() time.Duration {
	if b == nil || b.screen == nil {
		return 0
	}
	return b.screen.lastResetIn()
}

// close releases the terminal and stops the relays. Safe to call twice.
func (b *ptyBridge) close() {
	if b == nil {
		return
	}
	b.once.Do(func() {
		if b.shutdown != nil {
			b.shutdown()
		}
	})
}

// inject types text into agy's input box and presses Enter once agy echoed it.
// It returns errInjectNotReady when the prompt never went idle (nothing was
// typed), errInjectNoEcho after clearing an untouched box, and
// errInjectInterrupted immediately without clearing when user input arrives.
func (b *ptyBridge) inject(ctx context.Context, text string, timing injectTiming) error {
	if timing.Poll <= 0 {
		timing.Poll = 50 * time.Millisecond
	}
	var deadline time.Time
	if timing.Deadline > 0 {
		deadline = time.Now().Add(timing.Deadline)
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if b.readyToType(timing.Idle) {
			err := b.typeAndSubmit(ctx, text, timing, deadline)
			if !errors.Is(err, errInjectRaced) {
				return err
			}
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return errInjectNotReady
		}
		if err := sleepCtx(ctx, timing.Poll); err != nil {
			return err
		}
	}
}

func (b *ptyBridge) readyToType(idle time.Duration) bool {
	if !b.input.idleFor(idle) || b.input.hasDraft() || b.screen.quietFor() < idle {
		return false
	}
	return b.screen.promptReadyForTurn(b.currentTurnState())
}

func (b *ptyBridge) typeAndSubmit(ctx context.Context, text string, timing injectTiming, overallDeadline time.Time) error {
	in := b.input
	in.mu.Lock()
	if !in.idleFor(timing.Idle) || in.hasDraft() || b.screen.quietFor() < timing.Idle || !b.screen.promptReadyForTurn(b.currentTurnState()) {
		in.mu.Unlock()
		return errInjectRaced
	}
	sentAt := time.Now().UnixNano()
	mark := b.screen.mark()
	_, err := in.dst.Write([]byte("\x15" + text))
	in.mu.Unlock()
	if err != nil {
		return err
	}

	want := stripSpace(text)
	echoDeadline := time.Now().Add(timing.Echo)
	boundedByOverall := false
	if !overallDeadline.IsZero() && overallDeadline.Before(echoDeadline) {
		echoDeadline = overallDeadline
		boundedByOverall = true
	}
	for {
		switch {
		case in.touchedSince(sentAt):
			return errInjectInterrupted
		case strings.Contains(stripSpace(b.screen.since(mark)), want):
			in.mu.Lock()
			defer in.mu.Unlock()
			if in.touchedSince(sentAt) {
				return errInjectInterrupted
			}
			_, err := in.dst.Write([]byte{'\r'})
			return err
		case time.Now().After(echoDeadline):
			if !in.clearBoxIfUntouched(sentAt) {
				return errInjectInterrupted
			}
			if boundedByOverall {
				return errInjectNotReady
			}
			return errInjectNoEcho
		}
		if err := sleepCtx(ctx, timing.Poll); err != nil {
			_ = in.clearBoxIfUntouched(sentAt)
			return err
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func stripSpace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

// ---------------------------------------------------------------------------
// User input

const maxDraftTrackedRunes = 8192

// ptyInput forwards user keystrokes to agy and estimates whether agy's input
// box holds a draft. The estimate errs towards "has draft": recalled history
// entries stay marked as drafts until cleared/submitted, and word/line kills
// and submit/clear keys reset it accurately.
type ptyInput struct {
	dst io.Writer
	mu  sync.Mutex // serialises every write to dst and the parser state

	lastUser atomic.Int64 // unix nanos of the last user keystroke
	pending  atomic.Int32 // user writes waiting for mu
	draft    atomic.Int64 // estimated characters in agy's input box

	chars       []bool // true=non-space rune, false=whitespace rune (no text retained)
	cursor      int
	recalled    bool // set on Up/Down history recall or buffer overflow
	atLineStart bool
	inPaste     bool
	carry       []byte
}

func newPTYInput(dst io.Writer) *ptyInput {
	return &ptyInput{dst: dst}
}

func (in *ptyInput) forwardUser(p []byte) error {
	in.pending.Add(1)
	defer in.pending.Add(-1)
	in.lastUser.Store(time.Now().UnixNano())
	in.mu.Lock()
	defer in.mu.Unlock()
	in.observe(p)
	_, err := in.dst.Write(p)
	in.lastUser.Store(time.Now().UnixNano())
	return err
}

func (in *ptyInput) hasDraft() bool { return in.draft.Load() > 0 }

func (in *ptyInput) idleFor(d time.Duration) bool {
	if in.pending.Load() > 0 {
		return false
	}
	last := in.lastUser.Load()
	return last == 0 || time.Since(time.Unix(0, last)) >= d
}

func (in *ptyInput) touchedSince(nanos int64) bool {
	return in.pending.Load() > 0 || in.lastUser.Load() > nanos
}

// clearBoxIfUntouched empties agy's input box (Ctrl+U) only if the user has
// not sent any keystrokes since sentAt. Returns false without writing when
// user input arrived.
func (in *ptyInput) clearBoxIfUntouched(sentAt int64) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.touchedSince(sentAt) {
		return false
	}
	_, _ = in.dst.Write([]byte{0x15})
	in.resetDraft()
	return true
}

var (
	pasteStart = []byte("\x1b[200~")
	pasteEnd   = []byte("\x1b[201~")
)

func (in *ptyInput) syncDraft() {
	n := int64(len(in.chars))
	if in.recalled && n == 0 {
		n = 1
	}
	in.draft.Store(n)
}

func (in *ptyInput) resetDraft() {
	in.chars = in.chars[:0]
	in.cursor = 0
	in.recalled = false
	in.atLineStart = false
	in.draft.Store(0)
}

func (in *ptyInput) insertChar(nonSpace bool) {
	if len(in.chars) >= maxDraftTrackedRunes {
		in.recalled = true
	} else {
		if in.cursor < 0 {
			in.cursor = 0
		}
		if in.cursor > len(in.chars) {
			in.cursor = len(in.chars)
		}
		in.chars = append(in.chars, false)
		copy(in.chars[in.cursor+1:], in.chars[in.cursor:])
		in.chars[in.cursor] = nonSpace
		in.cursor++
	}
	in.atLineStart = false
	in.syncDraft()
}

func (in *ptyInput) insertPasteBytes(p []byte) {
	for _, b := range p {
		if b == '\n' || b == ' ' || b == '\t' {
			in.insertChar(false)
		} else if b >= 0x20 && b != 0x7f && b&0xC0 != 0x80 {
			in.insertChar(true)
		}
	}
}

func (in *ptyInput) deleteBackward() {
	if in.cursor > 0 && in.cursor <= len(in.chars) {
		copy(in.chars[in.cursor-1:], in.chars[in.cursor:])
		in.chars = in.chars[:len(in.chars)-1]
		in.cursor--
	}
	in.atLineStart = false
	in.syncDraft()
}

func (in *ptyInput) deleteForward() {
	if in.cursor >= 0 && in.cursor < len(in.chars) {
		copy(in.chars[in.cursor:], in.chars[in.cursor+1:])
		in.chars = in.chars[:len(in.chars)-1]
	}
	in.syncDraft()
}

func (in *ptyInput) deletePrevWord() {
	if in.cursor <= 0 || in.cursor > len(in.chars) {
		in.syncDraft()
		return
	}
	end := in.cursor
	pos := end
	for pos > 0 && !in.chars[pos-1] {
		pos--
	}
	for pos > 0 && in.chars[pos-1] {
		pos--
	}
	if pos < end {
		copy(in.chars[pos:], in.chars[end:])
		in.chars = in.chars[:len(in.chars)-(end-pos)]
		in.cursor = pos
	}
	in.atLineStart = false
	in.syncDraft()
}

func (in *ptyInput) killToEnd() {
	if in.cursor >= 0 && in.cursor <= len(in.chars) {
		in.chars = in.chars[:in.cursor]
	}
	if in.recalled && in.atLineStart && in.cursor == 0 {
		in.recalled = false
	}
	in.syncDraft()
}

func (in *ptyInput) moveLeft() {
	if in.cursor > 0 {
		in.cursor--
	}
	in.atLineStart = false
}

func (in *ptyInput) moveRight() {
	if in.cursor < len(in.chars) {
		in.cursor++
	}
	in.atLineStart = false
}

func (in *ptyInput) moveStart() {
	in.cursor = 0
	in.atLineStart = true
}

func (in *ptyInput) moveEnd() {
	in.cursor = len(in.chars)
	in.atLineStart = false
}

func (in *ptyInput) recallHistory() {
	in.recalled = true
	in.atLineStart = false
	in.syncDraft()
}

// observe updates the draft estimate from one chunk of user bytes. Caller
// holds mu.
func (in *ptyInput) observe(p []byte) {
	data := p
	if len(in.carry) > 0 {
		combined := make([]byte, len(in.carry)+len(p))
		copy(combined, in.carry)
		copy(combined[len(in.carry):], p)
		data = combined
		in.carry = nil
	}
	for i := 0; i < len(data); {
		if in.inPaste {
			rest := data[i:]
			if j := bytes.Index(rest, pasteEnd); j >= 0 {
				in.insertPasteBytes(rest[:j])
				in.inPaste = false
				i += j + len(pasteEnd)
				continue
			}
			keep := partialSuffix(rest, pasteEnd)
			in.insertPasteBytes(rest[:len(rest)-keep])
			in.carry = append([]byte(nil), rest[len(rest)-keep:]...)
			return
		}
		b := data[i]
		switch {
		case b == 0x1b:
			n, ok := scanEscape(data[i:])
			if !ok {
				if len(p) == 1 && len(data) == 1 {
					// A bare Escape key press.
					return
				}
				in.carry = append([]byte(nil), data[i:]...)
				return
			}
			in.applyEscape(data[i : i+n])
			i += n
			continue
		case b == '\r' || b == 0x15 || b == 0x03:
			in.resetDraft()
		case b == 0x01: // Ctrl+A (line start)
			in.moveStart()
		case b == 0x05: // Ctrl+E (line end)
			in.moveEnd()
		case b == 0x0b: // Ctrl+K (kill to end of line)
			in.killToEnd()
		case b == 0x17: // Ctrl+W (delete previous word)
			in.deletePrevWord()
		case b == '\n' || b == '\t' || b == ' ':
			in.insertChar(false)
		case b == 0x7f || b == 0x08:
			in.deleteBackward()
		case b < 0x20:
		case b&0xC0 == 0x80: // UTF-8 continuation byte
		default:
			in.insertChar(true)
		}
		i++
	}
}

func (in *ptyInput) applyEscape(seq []byte) {
	if bytes.Equal(seq, pasteStart) {
		in.inPaste = true
		return
	}
	switch string(seq) {
	case "\x1b[A", "\x1b[B", "\x1bOA", "\x1bOB":
		in.recallHistory()
		return
	case "\x1b[D", "\x1bOD":
		in.moveLeft()
		return
	case "\x1b[C", "\x1bOC":
		in.moveRight()
		return
	case "\x1b[H", "\x1bOH", "\x1b[1~":
		in.moveStart()
		return
	case "\x1b[F", "\x1bOF", "\x1b[4~":
		in.moveEnd()
		return
	case "\x1b[3~":
		in.deleteForward()
		return
	}
	if len(seq) < 3 || seq[1] != '[' || seq[len(seq)-1] != 'u' {
		return
	}
	// kitty keyboard protocol: CSI code[:alt] ; mods[:event] ; text u
	fields := strings.Split(string(seq[2:len(seq)-1]), ";")
	code, err := strconv.Atoi(strings.SplitN(fields[0], ":", 2)[0])
	if err != nil {
		return
	}
	mods := 1
	if len(fields) > 1 {
		parts := strings.SplitN(fields[1], ":", 2)
		if v, err := strconv.Atoi(parts[0]); err == nil && v > 0 {
			mods = v
		}
		if len(parts) == 2 && parts[1] == "3" {
			return // key release
		}
	}
	m := mods - 1
	shift, alt, ctrl := m&1 != 0, m&2 != 0, m&4 != 0
	switch {
	case code == 13:
		if m == 0 {
			in.resetDraft()
		} else if shift && !ctrl && !alt {
			in.insertChar(false)
		}
	case ctrl && (code == 'u' || code == 'c'):
		in.resetDraft()
	case ctrl && code == 'w':
		in.deletePrevWord()
	case ctrl && code == 'k':
		in.killToEnd()
	case ctrl && code == 'a':
		in.moveStart()
	case ctrl && code == 'e':
		in.moveEnd()
	case code == 127 || code == 8:
		in.deleteBackward()
	case !ctrl && !alt && code >= 32 && code != 127 && (code < 57344 || code > 63743):
		in.insertChar(code != ' ')
	}
}

// scanEscape returns the length of the escape sequence at the start of data,
// or ok=false when data ends before the sequence does.
func scanEscape(data []byte) (n int, ok bool) {
	if len(data) < 2 {
		return 0, false
	}
	switch data[1] {
	case '[':
		for j := 2; j < len(data); j++ {
			if data[j] >= 0x40 && data[j] <= 0x7e {
				return j + 1, true
			}
			if j > 64 {
				return j + 1, true
			}
		}
		return 0, false
	case ']', 'P', '_', '^', 'X':
		for j := 2; j < len(data); j++ {
			if data[j] == 0x07 {
				return j + 1, true
			}
			if data[j] == 0x1b && j+1 < len(data) && data[j+1] == '\\' {
				return j + 2, true
			}
		}
		return 0, false
	case 'O':
		if len(data) < 3 {
			return 0, false
		}
		return 3, true
	default:
		return 2, true
	}
}

// partialSuffix returns the length of the longest suffix of data that is a
// proper prefix of marker.
func partialSuffix(data, marker []byte) int {
	for k := min(len(marker)-1, len(data)); k > 0; k-- {
		if bytes.Equal(data[len(data)-k:], marker[:k]) {
			return k
		}
	}
	return 0
}

// ---------------------------------------------------------------------------
// Screen

const screenTailMax = 32 << 10

type ansiState uint8

const (
	ansiGround ansiState = iota
	ansiEsc
	ansiCharset
	ansiCSI
	ansiString
	ansiStringEsc
)

// screenTracker keeps the newest text agy drew with escape sequences removed.
// Offsets returned by mark stay valid while the tail is trimmed.
type screenTracker struct {
	mu      sync.Mutex
	tail    []byte
	base    int64
	state   ansiState
	lastOut time.Time
}

func (s *screenTracker) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastOut = time.Now()
	for _, b := range p {
		switch s.state {
		case ansiGround:
			switch {
			case b == 0x1b:
				s.state = ansiEsc
			case b == '\n' || b == '\t' || (b >= 0x20 && b != 0x7f):
				s.tail = append(s.tail, b)
			}
		case ansiEsc:
			switch b {
			case '[':
				s.state = ansiCSI
			case ']', 'P', '_', '^', 'X':
				s.state = ansiString
			case '(', ')', '*', '+', '#', '%':
				s.state = ansiCharset
			default:
				s.state = ansiGround
			}
		case ansiCharset:
			s.state = ansiGround
		case ansiCSI:
			if b >= 0x40 && b <= 0x7e {
				s.state = ansiGround
			}
		case ansiString:
			switch b {
			case 0x07:
				s.state = ansiGround
			case 0x1b:
				s.state = ansiStringEsc
			}
		case ansiStringEsc:
			if b == '\\' {
				s.state = ansiGround
			} else {
				s.state = ansiString
			}
		}
	}
	if len(s.tail) > screenTailMax {
		drop := len(s.tail) - screenTailMax/2
		s.tail = append(s.tail[:0:0], s.tail[drop:]...)
		s.base += int64(drop)
	}
	return len(p), nil
}

func (s *screenTracker) mark() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.base + int64(len(s.tail))
}

func (s *screenTracker) since(mark int64) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	off := mark - s.base
	if off < 0 {
		off = 0
	}
	if off > int64(len(s.tail)) {
		return ""
	}
	return string(s.tail[off:])
}

func (s *screenTracker) quietFor() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastOut.IsZero() {
		return 0
	}
	return time.Since(s.lastOut)
}

var (
	agyIdleGlyph           = []byte("⬢")
	agyStatusWorkingMarker = []byte("⬢ WORKING")
	agyBusyMarkers         = [][]byte{[]byte("WORKING"), []byte("esc to cancel")}
	agyModalMarkers        = []string{
		"esc to cancel",
		"allow once",
		"allow always",
		"enter to select",
		"enter to confirm",
		"press enter to submit",
		"to navigate",
	}
)

func lastIndexASCIIFold(haystack []byte, lowerNeedle string) int {
	n := len(lowerNeedle)
	if n == 0 || len(haystack) < n {
		return -1
	}
	first := lowerNeedle[0]
	upper := first
	if first >= 'a' && first <= 'z' {
		upper = first - ('a' - 'A')
	}
	for start := len(haystack) - n; start >= 0; start-- {
		c := haystack[start]
		if c != first && c != upper {
			continue
		}
		matched := true
		for offset := 1; offset < n; offset++ {
			b := haystack[start+offset]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if b != lowerNeedle[offset] {
				matched = false
				break
			}
		}
		if matched {
			return start
		}
	}
	return -1
}

const screenResetScanWindow = 4096

// lastResetIn extracts the most recent "Resets in <dur>" duration from the
// newest plain-text screen output window, returning 0 when absent.
func (s *screenTracker) lastResetIn() time.Duration {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	window := s.tail
	if len(window) > screenResetScanWindow {
		window = window[len(window)-screenResetScanWindow:]
	}
	snapshot := string(window)
	s.mu.Unlock()
	return parseLastResetsInDuration(snapshot)
}

// promptReady reports whether agy's status bar was last drawn idle: the "⬢"
// glyph appears after every working and modal dialog marker.
func (s *screenTracker) promptReady() bool {
	return s.promptReadyForTurn(ptyTurnUnknown)
}

// promptReadyForTurn combines screen status/modal detection with an optional
// log-backed turn-idle signal. An active log turn always blocks readiness;
// a log-verified idle turn avoids false-busy stalls on plain code output
// containing "WORKING" while still blocking on status-bar busy or modal dialogs.
func (s *screenTracker) promptReadyForTurn(turn ptyTurnState) bool {
	if turn == ptyTurnActive {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	idle := bytes.LastIndex(s.tail, agyIdleGlyph)
	if idle < 0 {
		return false
	}
	for _, m := range agyModalMarkers {
		if lastIndexASCIIFold(s.tail, m) > idle {
			return false
		}
	}
	if turn == ptyTurnIdle {
		return bytes.LastIndex(s.tail, agyStatusWorkingMarker) < idle
	}
	for _, m := range agyBusyMarkers {
		if bytes.LastIndex(s.tail, m) > idle {
			return false
		}
	}
	return true
}

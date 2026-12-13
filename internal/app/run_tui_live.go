package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/term"
)

const defaultPromptResizeDebounce = 150 * time.Millisecond

var errInlinePromptNotTTY = errors.New("inline prompt requires an interactive terminal")

type inlineCardWriter struct {
	mu                 sync.Mutex
	w                  io.Writer
	interactive        bool
	isTTY              bool
	rawMode            bool
	altScreen          bool
	renderedLines      int
	renderedLineWidths []int
	termSizeFn         func() (int, int)
}

func newInlineCardWriter(w io.Writer, interactive bool) *inlineCardWriter {
	isTTY := writerTerminal(w)
	var sizeFn func() (int, int)
	if isTTY {
		sizeFn = func() (int, int) {
			return resolveRunTUISize(w)
		}
	}
	return &inlineCardWriter{
		w:           w,
		interactive: interactive,
		isTTY:       isTTY,
		termSizeFn:  sizeFn,
	}
}

func (c *inlineCardWriter) newlineLocked() string {
	if c.rawMode || c.isTTY {
		return "\r\n"
	}
	return "\n"
}

func (c *inlineCardWriter) clearUpRowsLocked() int {
	if c.renderedLines <= 0 {
		return 0
	}
	if c.termSizeFn == nil || len(c.renderedLineWidths) == 0 {
		return c.renderedLines
	}
	curCols, curRows := c.termSizeFn()
	if curCols <= 0 {
		return c.renderedLines
	}
	phys := 0
	for _, lw := range c.renderedLineWidths {
		if lw <= 0 {
			phys++
			continue
		}
		phys += maxInt(1, (lw+curCols-1)/curCols)
	}
	if phys <= 0 {
		phys = c.renderedLines
	}
	if curRows > 1 && phys > curRows-1 {
		phys = curRows - 1
	}
	return phys
}

func (c *inlineCardWriter) Render(lines []string) {
	if c == nil || c.w == nil || len(lines) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	nl := c.newlineLocked()
	if !c.interactive {
		_, _ = io.WriteString(c.w, strings.Join(lines, nl)+nl)
		return
	}
	var b strings.Builder
	b.WriteString("\x1b[?2026h")
	if c.altScreen {
		b.WriteString("\x1b[H\x1b[2J\x1b[?7l")
		for i, line := range lines {
			if i > 0 {
				b.WriteString(nl)
			}
			b.WriteString(line)
		}
		b.WriteString("\x1b[?7h\x1b[?2026l")
	} else {
		if up := c.clearUpRowsLocked(); up > 0 {
			fmt.Fprintf(&b, "\r\x1b[%dA\x1b[J", up)
		}
		b.WriteString("\x1b[?7l")
		for _, line := range lines {
			b.WriteString(line)
			b.WriteString(nl)
		}
		b.WriteString("\x1b[?7h\x1b[?2026l")
	}
	_, _ = io.WriteString(c.w, b.String())
	c.renderedLines = len(lines)
	c.renderedLineWidths = make([]int, len(lines))
	for i, line := range lines {
		c.renderedLineWidths[i] = visibleWidth(line)
	}
}

func (c *inlineCardWriter) clearLocked() {
	if c.altScreen || !c.interactive || c.renderedLines <= 0 {
		c.renderedLines = 0
		c.renderedLineWidths = nil
		return
	}
	if up := c.clearUpRowsLocked(); up > 0 {
		_, _ = fmt.Fprintf(c.w, "\r\x1b[%dA\x1b[J", up)
	}
	c.renderedLines = 0
	c.renderedLineWidths = nil
}

func (c *inlineCardWriter) Clear() {
	if c == nil || c.w == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clearLocked()
}

func (c *inlineCardWriter) Commit(receipt string) {
	if c == nil || c.w == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clearLocked()
	if receipt == "" {
		return
	}
	out := strings.ReplaceAll(receipt, "\r\n", "\n")
	if c.rawMode || c.isTTY {
		out = strings.ReplaceAll(out, "\n", "\r\n")
		if !strings.HasSuffix(out, "\r\n") {
			out += "\r\n"
		}
	} else if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	_, _ = io.WriteString(c.w, out)
}

type inlinePromptItem struct {
	ID       string
	Hotkey   string
	Disabled bool
}

type inlinePromptResult struct {
	Kind   string // "item", "hotkey", "timeout", "wake", "cancel"
	ItemID string
	Hotkey string
}

type inlinePromptConfig struct {
	In             io.Reader
	Out            io.Writer
	Interactive    bool
	AltScreen      bool
	Items          []inlinePromptItem
	DefaultIndex   int
	Timeout        time.Duration
	ResizeDebounce time.Duration
	WakeCheck      func() bool
	Hotkeys        map[string]string
	RenderFn       func(selectedIdx int, remaining time.Duration, width int) []string
	WidthFn        func() int
	TestKeyReader  func(io.Reader) (string, error)
}

func promptCountdownSeconds(rem time.Duration) int {
	if rem <= 0 {
		return 0
	}
	return maxInt(1, int((rem+time.Second-1)/time.Second))
}

func movePromptSelection(items []inlinePromptItem, cur, delta int) int {
	n := len(items)
	if n == 0 {
		return 0
	}
	if cur < 0 || cur >= n {
		cur = 0
	}
	step := 1
	if delta < 0 {
		step = -1
	}
	idx := cur
	for i := 0; i < n; i++ {
		idx = (idx + step + n) % n
		if !items[idx].Disabled {
			return idx
		}
	}
	return cur
}

func firstEnabledPromptIndex(items []inlinePromptItem, preferred int) int {
	if len(items) == 0 {
		return 0
	}
	if preferred >= 0 && preferred < len(items) && !items[preferred].Disabled {
		return preferred
	}
	for i, item := range items {
		if !item.Disabled {
			return i
		}
	}
	return maxInt(0, minInt(len(items)-1, preferred))
}

type promptResizeDebouncer struct {
	width        int
	pending      int
	hasPending   bool
	pendingSince time.Time
	debounce     time.Duration
}

func newPromptResizeDebouncer(initialWidth int, debounce time.Duration) *promptResizeDebouncer {
	if debounce <= 0 {
		debounce = defaultPromptResizeDebounce
	}
	return &promptResizeDebouncer{
		width:    initialWidth,
		debounce: debounce,
	}
}

func (d *promptResizeDebouncer) observe(curW int, now time.Time) bool {
	if curW == d.width {
		d.hasPending = false
		return false
	}
	if !d.hasPending || curW != d.pending {
		d.pending = curW
		d.hasPending = true
		d.pendingSince = now
		return false
	}
	if now.Sub(d.pendingSince) >= d.debounce {
		d.width = d.pending
		d.hasPending = false
		return true
	}
	return false
}

func (d *promptResizeDebouncer) set(w int) {
	d.width = w
	d.hasPending = false
}

func openInlinePromptSurface(cfg inlinePromptConfig, useRealRawTTY bool) (*inlineCardWriter, func(), error) {
	live := newInlineCardWriter(cfg.Out, cfg.Interactive)
	switch {
	case useRealRawTTY:
		inFile := cfg.In.(*os.File)
		fd := int(inFile.Fd())
		oldState, err := term.MakeRaw(fd)
		if err != nil {
			return nil, nil, errInlinePromptNotTTY
		}
		enableTUIRawOutput(cfg.Out)
		live.rawMode = true
		live.altScreen = true
		_, _ = io.WriteString(cfg.Out, "\x1b[?1049h\x1b[?25l\x1b[2J\x1b[H")
		cleanup := func() {
			live.Clear()
			_, _ = io.WriteString(cfg.Out, "\x1b[?7h\x1b[?1049l\x1b[?25h")
			live.rawMode = false
			live.altScreen = false
			_ = term.Restore(fd, oldState)
			ensureCookedTerminal(cfg.In, cfg.Out)
		}
		return live, cleanup, nil
	case cfg.AltScreen:
		live.rawMode = true
		live.altScreen = true
		_, _ = io.WriteString(cfg.Out, "\x1b[?1049h\x1b[?25l\x1b[2J\x1b[H")
		cleanup := func() {
			live.Clear()
			_, _ = io.WriteString(cfg.Out, "\x1b[?7h\x1b[?1049l\x1b[?25h")
		}
		return live, cleanup, nil
	default:
		return live, live.Clear, nil
	}
}

func runInlinePrompt(ctx context.Context, cfg inlinePromptConfig) (inlinePromptResult, error) {
	if err := ctx.Err(); err != nil {
		return inlinePromptResult{}, err
	}
	if cfg.RenderFn == nil {
		return inlinePromptResult{}, errors.New("inline prompt missing RenderFn")
	}

	useRealRawTTY := cfg.Interactive && cfg.TestKeyReader == nil && readerIsTerminalFile(cfg.In) && writerTerminal(cfg.Out)
	if cfg.TestKeyReader == nil && !useRealRawTTY {
		return inlinePromptResult{}, errInlinePromptNotTTY
	}

	live, closeSurface, surfErr := openInlinePromptSurface(cfg, useRealRawTTY)
	if surfErr != nil {
		return inlinePromptResult{}, surfErr
	}
	defer closeSurface()

	var resizeCh <-chan struct{}
	if useRealRawTTY {
		var stopResize func()
		resizeCh, stopResize = watchTerminalResize()
		defer stopResize()
	}

	selectedIdx := firstEnabledPromptIndex(cfg.Items, cfg.DefaultIndex)
	hasTimeout := cfg.Timeout > 0
	var deadline time.Time
	var timer *time.Timer
	var timeoutCh <-chan time.Time
	if hasTimeout {
		deadline = time.Now().Add(cfg.Timeout)
		timer = time.NewTimer(cfg.Timeout)
		defer timer.Stop()
		timeoutCh = timer.C
	}

	remNow := func() time.Duration {
		if !hasTimeout {
			return 0
		}
		if rem := time.Until(deadline); rem > 0 {
			return rem
		}
		return 0
	}

	readWidth := cfg.WidthFn
	if readWidth == nil {
		readWidth = func() int {
			return resolveRunTUIWidth(cfg.Out)
		}
	}
	debouncer := newPromptResizeDebouncer(readWidth(), cfg.ResizeDebounce)

	rem := remNow()
	lastSec := promptCountdownSeconds(rem)
	live.Render(cfg.RenderFn(selectedIdx, rem, debouncer.width))

	keyCh, stopKeys := startInlinePromptKeyReader(cfg.In, cfg.TestKeyReader)
	defer stopKeys()

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()

	var wakeTicker *time.Ticker
	var wakeCh <-chan time.Time
	if cfg.WakeCheck != nil {
		wakeInterval := promptWakePollInterval
		if wakeInterval <= 0 {
			wakeInterval = time.Second
		}
		wakeTicker = time.NewTicker(wakeInterval)
		defer wakeTicker.Stop()
		wakeCh = wakeTicker.C
	}

	for {
		select {
		case <-ctx.Done():
			return inlinePromptResult{}, ctx.Err()
		case <-timeoutCh:
			return inlinePromptResult{Kind: "timeout"}, nil
		case <-wakeCh:
			if cfg.WakeCheck != nil && cfg.WakeCheck() {
				return inlinePromptResult{Kind: "wake"}, nil
			}
		case <-resizeCh:
			if debouncer.observe(readWidth(), time.Now()) {
				live.Render(cfg.RenderFn(selectedIdx, remNow(), debouncer.width))
			}
		case <-tick.C:
			rem = remNow()
			if hasTimeout && rem <= 0 {
				return inlinePromptResult{Kind: "timeout"}, nil
			}
			curSec := promptCountdownSeconds(rem)
			widthChanged := debouncer.observe(readWidth(), time.Now())
			if (hasTimeout && curSec != lastSec) || widthChanged {
				lastSec = curSec
				live.Render(cfg.RenderFn(selectedIdx, rem, debouncer.width))
			}
		case ev := <-keyCh:
			if ev.err != nil {
				if errors.Is(ev.err, io.EOF) {
					return inlinePromptResult{Kind: "timeout"}, nil
				}
				return inlinePromptResult{}, ev.err
			}
			switch ev.key {
			case "":
				continue
			case "ctrl-c":
				return inlinePromptResult{}, context.Canceled
			case "esc":
				return inlinePromptResult{Kind: "cancel"}, nil
			case "up", "k", "shift-tab", "left":
				next := movePromptSelection(cfg.Items, selectedIdx, -1)
				if next != selectedIdx {
					selectedIdx = next
					debouncer.set(readWidth())
					live.Render(cfg.RenderFn(selectedIdx, remNow(), debouncer.width))
				}
			case "down", "j", "tab", "right":
				next := movePromptSelection(cfg.Items, selectedIdx, 1)
				if next != selectedIdx {
					selectedIdx = next
					debouncer.set(readWidth())
					live.Render(cfg.RenderFn(selectedIdx, remNow(), debouncer.width))
				}
			case "enter":
				if len(cfg.Items) > 0 && selectedIdx >= 0 && selectedIdx < len(cfg.Items) && !cfg.Items[selectedIdx].Disabled {
					return inlinePromptResult{Kind: "item", ItemID: cfg.Items[selectedIdx].ID}, nil
				}
			default:
				lower := strings.ToLower(strings.TrimSpace(ev.key))
				if lower == "" {
					continue
				}
				if canonical, ok := cfg.Hotkeys[lower]; ok {
					return inlinePromptResult{Kind: "hotkey", Hotkey: canonical}, nil
				}
				for _, item := range cfg.Items {
					if !item.Disabled && item.Hotkey != "" && strings.EqualFold(item.Hotkey, lower) {
						return inlinePromptResult{Kind: "item", ItemID: item.ID, Hotkey: lower}, nil
					}
				}
			}
		}
	}
}

type inlinePromptKeyEvent struct {
	key string
	err error
}

func startInlinePromptKeyReader(in io.Reader, customReader func(io.Reader) (string, error)) (<-chan inlinePromptKeyEvent, func()) {
	var paused atomic.Bool
	stopRead := make(chan struct{})
	keyDone := make(chan struct{})
	keyCh := make(chan inlinePromptKeyEvent, 4)

	keyFn := customReader
	if keyFn == nil {
		keyFn = func(r io.Reader) (string, error) {
			return readTerminalKeyPausedErr(r, &paused)
		}
	}

	go func() {
		defer close(keyDone)
		for {
			if paused.Load() {
				return
			}
			select {
			case <-stopRead:
				return
			default:
			}
			k, err := keyFn(in)
			if paused.Load() || errors.Is(err, errInputPaused) {
				return
			}
			select {
			case keyCh <- inlinePromptKeyEvent{key: k, err: err}:
			case <-stopRead:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	stop := func() {
		paused.Store(true)
		close(stopRead)
		if customReader == nil {
			<-keyDone
		}
	}
	return keyCh, stop
}

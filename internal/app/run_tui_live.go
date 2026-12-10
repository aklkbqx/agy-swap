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

var errInlinePromptNotTTY = errors.New("inline prompt requires an interactive terminal")

type inlineCardWriter struct {
	mu            sync.Mutex
	w             io.Writer
	interactive   bool
	rawMode       bool
	renderedLines int
}

func newInlineCardWriter(w io.Writer, interactive bool) *inlineCardWriter {
	return &inlineCardWriter{
		w:           w,
		interactive: interactive,
	}
}

func (c *inlineCardWriter) newlineLocked() string {
	if c.rawMode {
		return "\r\n"
	}
	return "\n"
}

func (c *inlineCardWriter) Render(lines []string) {
	if c == nil || c.w == nil || len(lines) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.interactive {
		_, _ = io.WriteString(c.w, strings.Join(lines, "\n")+"\n")
		return
	}
	var b strings.Builder
	b.WriteString("\x1b[?2026h")
	if c.renderedLines > 0 {
		fmt.Fprintf(&b, "\r\x1b[%dA\x1b[J", c.renderedLines)
	}
	nl := c.newlineLocked()
	for _, line := range lines {
		b.WriteString(line)
		b.WriteString(nl)
	}
	b.WriteString("\x1b[?2026l")
	_, _ = io.WriteString(c.w, b.String())
	c.renderedLines = len(lines)
}

func (c *inlineCardWriter) clearLocked() {
	if !c.interactive || c.renderedLines <= 0 {
		c.renderedLines = 0
		return
	}
	_, _ = fmt.Fprintf(c.w, "\r\x1b[%dA\x1b[J", c.renderedLines)
	c.renderedLines = 0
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
	if c.rawMode {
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
	In            io.Reader
	Out           io.Writer
	Interactive   bool
	Items         []inlinePromptItem
	DefaultIndex  int
	Timeout       time.Duration
	WakeCheck     func() bool
	Hotkeys       map[string]string
	RenderFn      func(selectedIdx int, remaining time.Duration, width int) []string
	TestKeyReader func(io.Reader) (string, error)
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

	live := newInlineCardWriter(cfg.Out, cfg.Interactive)
	if useRealRawTTY {
		inFile := cfg.In.(*os.File)
		fd := int(inFile.Fd())
		oldState, err := term.MakeRaw(fd)
		if err != nil {
			return inlinePromptResult{}, errInlinePromptNotTTY
		}
		live.rawMode = true
		_, _ = io.WriteString(cfg.Out, "\x1b[?25l")
		defer func() {
			live.Clear()
			_, _ = io.WriteString(cfg.Out, "\x1b[?25h")
			live.rawMode = false
			_ = term.Restore(fd, oldState)
		}()
	} else {
		defer live.Clear()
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

	width := resolveRunTUIWidth(cfg.Out)
	rem := remNow()
	lastSec := promptCountdownSeconds(rem)
	live.Render(cfg.RenderFn(selectedIdx, rem, width))

	var paused atomic.Bool
	stopRead := make(chan struct{})
	keyDone := make(chan struct{})
	type keyEvent struct {
		key string
		err error
	}
	keyCh := make(chan keyEvent, 4)

	keyFn := cfg.TestKeyReader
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
			k, err := keyFn(cfg.In)
			if paused.Load() {
				return
			}
			if errors.Is(err, errInputPaused) {
				return
			}
			select {
			case keyCh <- keyEvent{key: k, err: err}:
			case <-stopRead:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	defer func() {
		paused.Store(true)
		close(stopRead)
		if cfg.TestKeyReader == nil {
			<-keyDone
		}
	}()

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
		case <-tick.C:
			rem = remNow()
			if hasTimeout && rem <= 0 {
				return inlinePromptResult{Kind: "timeout"}, nil
			}
			curSec := promptCountdownSeconds(rem)
			curW := resolveRunTUIWidth(cfg.Out)
			if (hasTimeout && curSec != lastSec) || curW != width {
				lastSec = curSec
				width = curW
				live.Render(cfg.RenderFn(selectedIdx, rem, width))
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
					live.Render(cfg.RenderFn(selectedIdx, remNow(), resolveRunTUIWidth(cfg.Out)))
				}
			case "down", "j", "tab", "right":
				next := movePromptSelection(cfg.Items, selectedIdx, 1)
				if next != selectedIdx {
					selectedIdx = next
					live.Render(cfg.RenderFn(selectedIdx, remNow(), resolveRunTUIWidth(cfg.Out)))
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

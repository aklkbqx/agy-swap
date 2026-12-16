package hudstudio

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

const (
	enterAltScreen = "\x1b[?1049h\x1b[?25l"
	exitAltScreen  = "\x1b[?25h\x1b[?1049l"
	enableMouse    = "\x1b[?1000h\x1b[?1006h"
	disableMouse   = "\x1b[?1006l\x1b[?1000l"
)

// Run launches the full-screen interactive TUI Studio on a TTY and restores terminal state on exit.
func Run(opts Options) error {
	if opts.In == nil {
		opts.In = os.Stdin
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.InFD == 0 {
		if f, ok := opts.In.(*os.File); ok {
			opts.InFD = f.Fd()
		}
	}
	if opts.OutFD == 0 {
		if f, ok := opts.Out.(*os.File); ok {
			opts.OutFD = f.Fd()
		}
	}

	rawState, err := EnterRawMode(opts.InFD, opts.OutFD)
	if err != nil {
		return fmt.Errorf("enter raw mode: %w", err)
	}
	defer func() {
		if r := recover(); r != nil {
			restoreScreen(opts.Out, !opts.NoMouse)
			_ = rawState.Restore()
			panic(r)
		}
		restoreScreen(opts.Out, !opts.NoMouse)
		_ = rawState.Restore()
	}()

	cols, rows, err := GetSize(opts.OutFD)
	if err != nil || cols <= 0 || rows <= 0 {
		cols, rows = 100, 30
	}

	_, _ = io.WriteString(opts.Out, enterAltScreen)
	if !opts.NoMouse {
		_, _ = io.WriteString(opts.Out, enableMouse)
	}

	resizeCh := make(chan struct{}, 4)
	stopResize := WatchResize(opts.OutFD, func() {
		select {
		case resizeCh <- struct{}{}:
		default:
		}
	})
	defer stopResize()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	return runLoop(opts, cols, rows, resizeCh, sigCh)
}

func restoreScreen(out io.Writer, mouseEnabled bool) {
	if out == nil {
		return
	}
	if mouseEnabled {
		_, _ = io.WriteString(out, disableMouse)
	}
	_, _ = io.WriteString(out, exitAltScreen)
}

func runLoop(opts Options, initCols, initRows int, resizeCh <-chan struct{}, sigCh <-chan os.Signal) error {
	m := NewModel(opts, initCols, initRows)
	ir := StartInputReader(opts.In)
	defer ir.Stop()

	if _, err := io.WriteString(opts.Out, m.Render()); err != nil {
		return err
	}

	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-sigCh:
			return nil

		case ev, ok := <-ir.Events():
			if !ok {
				return nil
			}
			dirty := m.HandleEvent(ev)
			if m.shouldQuit {
				return nil
			}
			if dirty {
				if _, err := io.WriteString(opts.Out, m.Render()); err != nil {
					return err
				}
			}

		case <-resizeCh:
			if cols, rows, err := GetSize(opts.OutFD); err == nil && cols > 0 && rows > 0 {
				m.resize(cols, rows)
				m.needsFullClear = true
				if _, err := io.WriteString(opts.Out, m.Render()); err != nil {
					return err
				}
			}

		case <-ticker.C:
			if m.statusMsg != "" && !m.now().Before(m.statusExpires) {
				m.statusMsg = ""
				if _, err := io.WriteString(opts.Out, m.Render()); err != nil {
					return err
				}
			}
		}
	}
}

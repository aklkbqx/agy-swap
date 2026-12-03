//go:build !windows

package app

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// readPromptLineWithTimeout reads a line from in without leaking a goroutine
// blocked on os.Stdin when timeout or ctx expires.
func readPromptLineWithTimeout(ctx context.Context, in io.Reader, timeout time.Duration) (string, bool, error) {
	line, timedOut, _, err := readPromptLineWithWake(ctx, in, timeout, nil)
	return line, timedOut, err
}

// readPromptLineWithWake reads a line from in, polling wakeCheck periodically
// so an external pool change (e.g. newly added compatible account) can interrupt
// the interactive prompt cleanly.
func readPromptLineWithWake(ctx context.Context, in io.Reader, timeout time.Duration, wakeCheck func() bool) (string, bool, bool, error) {
	if in == nil {
		return "", true, false, nil
	}
	wakeInterval := promptWakePollInterval
	if wakeInterval <= 0 {
		wakeInterval = time.Second
	}
	f, ok := in.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		if ctx.Err() != nil {
			return "", false, false, ctx.Err()
		}
		if wakeCheck == nil {
			line, err := bufio.NewReader(in).ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return "", false, false, err
			}
			if errors.Is(err, io.EOF) && line == "" {
				return "", true, false, nil
			}
			return strings.TrimRight(line, "\r\n"), false, false, nil
		}
		if timeout <= 0 {
			return "", true, false, nil
		}
		type readRes struct {
			line string
			err  error
		}
		resCh := make(chan readRes, 1)
		go func() {
			line, err := bufio.NewReader(in).ReadString('\n')
			resCh <- readRes{line: line, err: err}
		}()
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		wakeTicker := time.NewTicker(wakeInterval)
		defer wakeTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return "", false, false, ctx.Err()
			case <-timer.C:
				return "", true, false, nil
			case <-wakeTicker.C:
				if wakeCheck() {
					return "", false, true, nil
				}
			case res := <-resCh:
				if res.err != nil && !errors.Is(res.err, io.EOF) {
					return "", false, false, res.err
				}
				if errors.Is(res.err, io.EOF) && res.line == "" {
					return "", true, false, nil
				}
				return strings.TrimRight(res.line, "\r\n"), false, false, nil
			}
		}
	}

	fd := int(f.Fd())
	deadline := time.Now().Add(timeout)
	lastWakeCheck := time.Now()
	pollStep := min(100*time.Millisecond, wakeInterval)
	pfd := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	var buf []byte
	tmp := make([]byte, 128)
	for {
		if ctx.Err() != nil {
			return "", false, false, ctx.Err()
		}
		if wakeCheck != nil && time.Since(lastWakeCheck) >= wakeInterval {
			lastWakeCheck = time.Now()
			if wakeCheck() {
				return "", false, true, nil
			}
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return "", true, false, nil
		}
		sliceMs := int(min(rem, pollStep).Milliseconds())
		if sliceMs < 1 {
			sliceMs = 1
		}
		pfd[0].Revents = 0
		n, err := unix.Poll(pfd, sliceMs)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return "", false, false, err
		}
		if n == 0 {
			continue
		}
		if pfd[0].Revents&unix.POLLIN == 0 {
			if pfd[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
				return "", true, false, nil
			}
			continue
		}
		read, err := unix.Read(fd, tmp)
		if err != nil {
			if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
				continue
			}
			return "", false, false, err
		}
		if read == 0 {
			return "", true, false, nil
		}
		buf = append(buf, tmp[:read]...)
		if idx := strings.IndexAny(string(buf), "\r\n"); idx >= 0 {
			return string(buf[:idx]), false, false, nil
		}
	}
}

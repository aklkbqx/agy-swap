//go:build windows

package app

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strings"
	"time"
)

type promptReadResult struct {
	line string
	err  error
}

func readPromptLineWithTimeout(ctx context.Context, in io.Reader, timeout time.Duration) (string, bool, error) {
	line, timedOut, _, err := readPromptLineWithWake(ctx, in, timeout, nil)
	return line, timedOut, err
}

func readPromptLineWithWake(ctx context.Context, in io.Reader, timeout time.Duration, wakeCheck func() bool) (string, bool, bool, error) {
	if in == nil {
		return "", true, false, nil
	}
	if ctx.Err() != nil {
		return "", false, false, ctx.Err()
	}
	if timeout <= 0 {
		return "", true, false, nil
	}
	resCh := make(chan promptReadResult, 1)
	go func() {
		line, err := bufio.NewReader(in).ReadString('\n')
		resCh <- promptReadResult{line: line, err: err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var wakeTicker *time.Ticker
	var wakeCh <-chan time.Time
	if wakeCheck != nil {
		interval := promptWakePollInterval
		if interval <= 0 {
			interval = time.Second
		}
		wakeTicker = time.NewTicker(interval)
		defer wakeTicker.Stop()
		wakeCh = wakeTicker.C
	}
	for {
		select {
		case <-ctx.Done():
			return "", false, false, ctx.Err()
		case <-timer.C:
			return "", true, false, nil
		case <-wakeCh:
			if wakeCheck != nil && wakeCheck() {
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

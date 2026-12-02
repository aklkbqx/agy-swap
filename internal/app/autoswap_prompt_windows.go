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
	if in == nil {
		return "", true, nil
	}
	if ctx.Err() != nil {
		return "", false, ctx.Err()
	}
	if timeout <= 0 {
		return "", true, nil
	}
	resCh := make(chan promptReadResult, 1)
	go func() {
		line, err := bufio.NewReader(in).ReadString('\n')
		resCh <- promptReadResult{line: line, err: err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return "", false, ctx.Err()
	case <-timer.C:
		return "", true, nil
	case res := <-resCh:
		if res.err != nil && !errors.Is(res.err, io.EOF) {
			return "", false, res.err
		}
		if errors.Is(res.err, io.EOF) && res.line == "" {
			return "", true, nil
		}
		return strings.TrimRight(res.line, "\r\n"), false, nil
	}
}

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
	if in == nil {
		return "", true, nil
	}
	f, ok := in.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		line, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", false, err
		}
		if errors.Is(err, io.EOF) && line == "" {
			return "", true, nil
		}
		return strings.TrimRight(line, "\r\n"), false, nil
	}

	fd := int(f.Fd())
	deadline := time.Now().Add(timeout)
	pfd := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	var buf []byte
	tmp := make([]byte, 128)
	for {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return "", true, nil
		}
		sliceMs := int(min(rem, 100*time.Millisecond).Milliseconds())
		if sliceMs < 1 {
			sliceMs = 1
		}
		pfd[0].Revents = 0
		n, err := unix.Poll(pfd, sliceMs)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return "", false, err
		}
		if n == 0 {
			continue
		}
		if pfd[0].Revents&unix.POLLIN == 0 {
			if pfd[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
				return "", true, nil
			}
			continue
		}
		read, err := unix.Read(fd, tmp)
		if err != nil {
			if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
				continue
			}
			return "", false, err
		}
		if read == 0 {
			return "", true, nil
		}
		buf = append(buf, tmp[:read]...)
		if idx := strings.IndexAny(string(buf), "\r\n"); idx >= 0 {
			return string(buf[:idx]), false, nil
		}
	}
}

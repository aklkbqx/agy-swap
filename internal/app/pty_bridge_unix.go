//go:build !windows

package app

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

const ptyOutputDrainWait = 300 * time.Millisecond

func newSessionStdinRelay(in io.Reader) *stdinRelay {
	f, ok := in.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		return nil
	}
	return startStdinRelay(int(f.Fd()), nil)
}

// suppressStdinEcho puts stdin into no-echo mode during supervisor wait/switch
// banners (keeping ISIG so Ctrl+C still cancels cleanly) and returns a restore func.
func suppressStdinEcho(in io.Reader) func() {
	f, ok := in.(*os.File)
	if !ok {
		return func() {}
	}
	fd := int(f.Fd())
	if !term.IsTerminal(fd) {
		return func() {}
	}
	orig, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return func() {}
	}
	saved := *orig
	noEcho := *orig
	noEcho.Lflag &^= unix.ECHO | unix.ECHONL
	if setErr := unix.IoctlSetTermios(fd, ioctlSetTermios, &noEcho); setErr != nil {
		return func() {}
	}
	return func() {
		_ = unix.IoctlSetTermios(fd, ioctlSetTermios, &saved)
	}
}

// startPTYChild starts cmd on a new pseudo-terminal, puts the user's terminal
// in raw mode, and relays keys and output between them.
func startPTYChild(cmd *exec.Cmd, stdin *os.File, out io.Writer) (*ptyBridge, *managedChildHandle, error) {
	return startPTYChildWithRelay(cmd, stdin, out, nil)
}

// startPTYChildWithRelay starts cmd on a pseudo-terminal and attaches input to
// relay when non-nil, reusing one stdin relay across supervised relaunches.
func startPTYChildWithRelay(cmd *exec.Cmd, stdin *os.File, out io.Writer, relay *stdinRelay) (*ptyBridge, *managedChildHandle, error) {
	if cmd.Stdin != nil || cmd.Stdout != nil || cmd.Stderr != nil || cmd.SysProcAttr != nil {
		return nil, nil, errors.New("pty child: command already has stdio or process attributes")
	}
	fd := int(stdin.Fd())
	oldState, err := term.MakeRaw(fd)
	if err != nil {
		return nil, nil, err
	}
	size, _ := pty.GetsizeFull(stdin)
	ptmx, err := pty.StartWithAttrs(cmd, size, &syscall.SysProcAttr{Setsid: true, Setctty: true})
	if err != nil {
		_ = term.Restore(fd, oldState)
		return nil, nil, err
	}

	screen := &screenTracker{}
	if size != nil && size.Rows > 0 {
		screen.setTermSize(int(size.Rows), int(size.Cols))
	}
	input := newPTYInput(ptmx)

	copyDone := make(chan struct{})
	go func() {
		defer close(copyDone)
		_, _ = io.Copy(io.MultiWriter(out, screen), ptmx)
	}()

	winch := make(chan os.Signal, 1)
	winchStop := make(chan struct{})
	winchDone := make(chan struct{})
	signal.Notify(winch, syscall.SIGWINCH)
	go func() {
		defer close(winchDone)
		for {
			select {
			case <-winchStop:
				return
			case <-winch:
				_ = pty.InheritSize(stdin, ptmx)
				if sz, szErr := pty.GetsizeFull(stdin); szErr == nil && sz != nil {
					screen.setTermSize(int(sz.Rows), int(sz.Cols))
				}
			}
		}
	}()

	var ownedRelay *stdinRelay
	if relay != nil {
		relay.setTarget(input)
	} else {
		ownedRelay = startStdinRelay(fd, input)
	}

	b := &ptyBridge{screen: screen, input: input}
	b.shutdown = func() {
		if relay != nil {
			relay.clearTarget(input)
		}
		signal.Stop(winch)
		close(winchStop)
		<-winchDone
		select {
		case <-copyDone:
		case <-time.After(ptyOutputDrainWait):
		}
		_ = ptmx.Close()
		select {
		case <-copyDone:
		case <-time.After(50 * time.Millisecond):
		}
		if ownedRelay != nil {
			ownedRelay.close()
		}
		_ = term.Restore(fd, oldState)
	}
	return b, &managedChildHandle{pgidMode: true}, nil
}

// stdinRelay copies the user's keystrokes into the currently active PTY target
// until closed. When no child target is attached, it parks on wake instead of polling.
type stdinRelay struct {
	fd       int
	target   atomic.Pointer[ptyInput]
	targetMu sync.Mutex
	parked   atomic.Bool
	wake     chan struct{}
	parkEvt  chan struct{}
	stop     chan struct{}
	done     chan struct{}
	once     sync.Once
}

func startStdinRelay(fd int, input *ptyInput) *stdinRelay {
	r := &stdinRelay{
		fd:      fd,
		wake:    make(chan struct{}, 1),
		parkEvt: make(chan struct{}, 1),
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	if input != nil {
		r.target.Store(input)
	}
	go r.run()
	return r
}

func (r *stdinRelay) setTarget(input *ptyInput) {
	if r == nil {
		return
	}
	r.target.Store(input)
	if input != nil {
		select {
		case r.wake <- struct{}{}:
		default:
		}
	}
}

func (r *stdinRelay) clearTarget(input *ptyInput) {
	if r == nil {
		return
	}
	r.targetMu.Lock()
	if input == nil {
		r.target.Store(nil)
	} else {
		r.target.CompareAndSwap(input, nil)
	}
	r.targetMu.Unlock()
}

func (r *stdinRelay) waitParked(timeout time.Duration) {
	if r == nil || r.parked.Load() {
		return
	}
	if timeout <= 0 {
		timeout = 250 * time.Millisecond
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for !r.parked.Load() {
		select {
		case <-r.done:
			return
		case <-r.parkEvt:
		case <-timer.C:
			return
		}
	}
}

func (r *stdinRelay) run() {
	defer close(r.done)
	buf := make([]byte, 4096)
	pfd := []unix.PollFd{{Fd: int32(r.fd), Events: unix.POLLIN}}
	for {
		if r.target.Load() == nil {
			r.parked.Store(true)
			select {
			case r.parkEvt <- struct{}{}:
			default:
			}
			select {
			case <-r.stop:
				return
			case <-r.wake:
				r.parked.Store(false)
				continue
			}
		}
		r.parked.Store(false)
		select {
		case <-r.stop:
			return
		default:
		}
		pfd[0].Revents = 0
		n, err := unix.Poll(pfd, 100)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return
		}
		if n == 0 || r.target.Load() == nil {
			continue
		}
		if pfd[0].Revents&unix.POLLIN == 0 {
			if pfd[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
				return
			}
			continue
		}
		select {
		case <-r.stop:
			return
		default:
		}
		read, err := unix.Read(r.fd, buf)
		if err != nil {
			if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
				continue
			}
			return
		}
		if read == 0 {
			return
		}
		r.targetMu.Lock()
		cur := r.target.Load()
		r.targetMu.Unlock()
		if cur != nil {
			if cur.forwardUser(buf[:read]) != nil {
				r.target.CompareAndSwap(cur, nil)
			}
		}
	}
}

func (r *stdinRelay) close() {
	if r == nil {
		return
	}
	r.once.Do(func() { close(r.stop) })
	<-r.done
}

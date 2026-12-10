//go:build darwin || freebsd || openbsd || netbsd || linux

package hudstudio

import (
	"os"
	"os/signal"
	"syscall"
	"unsafe"
)

// TermState holds saved terminal attributes so raw mode can be restored cleanly.
type TermState struct {
	fd      uintptr
	termios syscall.Termios
}

type winsize struct {
	Row    uint16
	Col    uint16
	Xpixel uint16
	Ypixel uint16
}

// IsTTY reports whether fd refers to an interactive terminal device.
func IsTTY(fd uintptr) bool {
	_, err := getTermios(fd)
	return err == nil
}

// EnterRawMode switches inFD into raw input mode and returns a state handle for Restore.
func EnterRawMode(inFD, _ uintptr) (*TermState, error) {
	orig, err := getTermios(inFD)
	if err != nil {
		return nil, err
	}
	raw := orig
	raw.Iflag &^= syscall.BRKINT | syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	raw.Oflag &^= syscall.OPOST
	raw.Cflag |= syscall.CS8
	raw.Lflag &^= syscall.ECHO | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	raw.Cc[syscall.VMIN] = 1
	raw.Cc[syscall.VTIME] = 0

	if err := setTermios(inFD, &raw); err != nil {
		return nil, err
	}
	return &TermState{fd: inFD, termios: orig}, nil
}

// Restore reverts the terminal back to its original attributes.
func (s *TermState) Restore() error {
	if s == nil {
		return nil
	}
	return setTermios(s.fd, &s.termios)
}

// GetSize returns the terminal width (cols) and height (rows) for fd.
func GetSize(fd uintptr) (cols, rows int, err error) {
	var ws winsize
	_, _, errno := syscall.Syscall(
		syscall.SYS_IOCTL,
		fd,
		uintptr(syscall.TIOCGWINSZ),
		uintptr(unsafe.Pointer(&ws)),
	)
	if errno != 0 {
		return 0, 0, errno
	}
	return int(ws.Col), int(ws.Row), nil
}

// WatchResize invokes onResize whenever the terminal emits SIGWINCH until stop is called.
func WatchResize(_ uintptr, onResize func()) (stop func()) {
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, syscall.SIGWINCH)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-ch:
				if onResize != nil {
					onResize()
				}
			}
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
	}
}

func getTermios(fd uintptr) (syscall.Termios, error) {
	var t syscall.Termios
	_, _, errno := syscall.Syscall(
		syscall.SYS_IOCTL,
		fd,
		uintptr(ioctlGetTermios),
		uintptr(unsafe.Pointer(&t)),
	)
	if errno != 0 {
		return t, errno
	}
	return t, nil
}

func setTermios(fd uintptr, t *syscall.Termios) error {
	_, _, errno := syscall.Syscall(
		syscall.SYS_IOCTL,
		fd,
		uintptr(ioctlSetTermios),
		uintptr(unsafe.Pointer(t)),
	)
	if errno != 0 {
		return errno
	}
	return nil
}

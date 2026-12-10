//go:build darwin || freebsd || openbsd || netbsd

package hudstudio

import "syscall"

const (
	ioctlGetTermios = syscall.TIOCGETA
	ioctlSetTermios = syscall.TIOCSETA
)

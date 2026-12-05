//go:build !windows

package store

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

type posixFileLock struct{ file *os.File }

func flockRetry(fd int, how int) error {
	for {
		err := unix.Flock(fd, how)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return err
	}
}

func openLockFile(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err == nil {
		return file, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := EnsurePrivateDir(filepathDir(path)); err != nil {
		return nil, err
	}
	file, err = os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	_ = file.Chmod(0o600)
	return file, nil
}

// AcquireFileLock obtains an exclusive POSIX advisory lock on the target file.
func AcquireFileLock(path string) (FileLock, error) {
	file, err := openLockFile(path)
	if err != nil {
		return nil, err
	}
	if err := flockRetry(int(file.Fd()), unix.LOCK_EX); err != nil {
		_ = file.Close()
		return nil, err
	}
	return &posixFileLock{file: file}, nil
}

// TryAcquireFileLock attempts to obtain an exclusive non-blocking POSIX advisory lock.
func TryAcquireFileLock(path string) (FileLock, error) {
	file, err := openLockFile(path)
	if err != nil {
		return nil, err
	}
	if err := flockRetry(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, ErrLockBusy
		}
		return nil, err
	}
	return &posixFileLock{file: file}, nil
}

func (l *posixFileLock) Close() error {
	_ = unix.Flock(int(l.file.Fd()), unix.LOCK_UN)
	return l.file.Close()
}

func filepathDir(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' {
			if i == 0 {
				return "/"
			}
			return path[:i]
		}
	}
	return "."
}

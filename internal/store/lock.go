package store

import (
	"errors"
	"io"
)

// ErrLockBusy is returned by TryAcquireFileLock when another process or caller
// currently holds the advisory file lock.
var ErrLockBusy = errors.New("file lock busy")

// FileLock represents an advisory lock held on a specific file path.
type FileLock interface {
	io.Closer
}

//go:build unix

package wal

import (
	"errors"
	"os"
	"syscall"
)

// dirLock is the lock on the LOCK file of a data directory, held while the log is open.
type dirLock struct {
	f *os.File
}

// acquireLock creates the lock file if needed and takes an exclusive lock on it without
// waiting. It returns errLockHeld when another open, in this or another process, holds it.
func acquireLock(path string) (*dirLock, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o666)
	if err != nil {
		return nil, err
	}
	for {
		// The lock belongs to this open of the file, so a second open by the same process is
		// refused as well.
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errLockHeld
		}
		return nil, &os.PathError{Op: "flock", Path: path, Err: err}
	}
	return &dirLock{f: f}, nil
}

// release gives the lock back.
func (l *dirLock) release() {
	// Closing the file releases the lock as well.
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	_ = l.f.Close()
}

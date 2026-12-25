//go:build windows

package wal

import (
	"errors"
	"os"
	"syscall"
)

// errSharingViolation is ERROR_SHARING_VIOLATION: the file is open elsewhere in a way that does
// not allow this open.
const errSharingViolation = syscall.Errno(32)

// dirLock is the lock on the LOCK file of a data directory, held while the log is open.
type dirLock struct {
	h syscall.Handle
}

// acquireLock creates the lock file if needed and opens it without sharing, so that any other
// open of it, in this or another process, fails while this one lasts. It returns errLockHeld
// when another open holds it.
func acquireLock(path string) (*dirLock, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		if errors.Is(err, errSharingViolation) {
			return nil, errLockHeld
		}
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return &dirLock{h: h}, nil
}

// release gives the lock back.
func (l *dirLock) release() {
	_ = syscall.CloseHandle(l.h)
}

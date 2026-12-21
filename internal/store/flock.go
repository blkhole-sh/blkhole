package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// ErrProcessLocked is returned when another blkhole process already holds blkhole.lock.
var ErrProcessLocked = errors.New("blkhole process lock is already held by another process")

// ProcessLock holds an exclusive advisory flock on blkhole.lock.
type ProcessLock struct {
	file *os.File
}

// AcquireProcessLock acquires a non-blocking exclusive flock on path.
// It returns ErrProcessLocked immediately if another process holds the lock.
func AcquireProcessLock(path string) (*ProcessLock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create lock directory: %w", err)
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file %q: %w", path, err)
	}

	// Try non-blocking exclusive lock; close file immediately on contention.
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrProcessLocked
		}
		return nil, fmt.Errorf("lock %q: %w", path, err)
	}

	return &ProcessLock{file: f}, nil
}

// Release unlocks and closes the underlying lock file. Safe to call more than once.
func (l *ProcessLock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	f := l.file
	l.file = nil
	unlockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	closeErr := f.Close()
	return errors.Join(unlockErr, closeErr)
}

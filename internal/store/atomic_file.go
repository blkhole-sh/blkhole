package store

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// ErrDirSync indicates that the atomic rename succeeded on disk, but syncing
// the parent directory for crash durability failed. Callers must not treat
// this as an unchanged-file failure.
var ErrDirSync = errors.New("parent directory sync failed after rename")

// WriteFileAtomic writes data to a temporary sibling file, fsyncs it, sets perm,
// atomically renames it over path, and syncs the parent directory so concurrent
// readers never observe partial files and renames survive crashes.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create parent dir %q: %w", dir, err)
	}

	// Create a hidden temp file in the same directory so os.Rename stays on one filesystem.
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return fmt.Errorf("generate temp suffix: %w", err)
	}
	tmpPath := filepath.Join(dir, "."+filepath.Base(path)+".tmp."+hex.EncodeToString(suffix))

	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return fmt.Errorf("create temp file %q: %w", tmpPath, err)
	}

	// Clean up the temp file if any step prior to Rename fails.
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	// Write full payload, flush to disk, and enforce final permissions before swap.
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write temp file %q: %w", tmpPath, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync temp file %q: %w", tmpPath, err)
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return fmt.Errorf("chmod temp file %q: %w", tmpPath, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp file %q: %w", tmpPath, err)
	}

	// Atomically replace target path.
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename %q -> %q: %w", tmpPath, path, err)
	}
	cleanup = false

	// Flush parent directory metadata so the rename persists across power loss.
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("%w (%q): %w", ErrDirSync, dir, err)
	}
	return nil
}

// syncDir opens dir and calls Sync to persist directory entry updates.
// Filesystems that do not support directory fsync (EINVAL/ENOTSUP/EOPNOTSUPP)
// are treated as a no-op.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		if errors.Is(syncErr, syscall.EINVAL) || errors.Is(syncErr, syscall.ENOTSUP) || errors.Is(syncErr, syscall.EOPNOTSUPP) {
			return closeErr
		}
		return syncErr
	}
	return closeErr
}

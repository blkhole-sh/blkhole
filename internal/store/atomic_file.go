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

// ErrDirSync signals that the atomic rename succeeded, but syncing the parent directory failed.
var ErrDirSync = errors.New("parent directory sync failed after rename")

// WriteFileAtomic writes data to a sibling temp file, fsyncs, renames over path, and syncs the parent dir.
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

// WriteFileAtomicInRoot atomically writes name inside dir using os.OpenRoot so
// escaping symlinks or path traversal outside dir are blocked at the OS layer.
func WriteFileAtomicInRoot(dir, name string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create dir %q: %w", dir, err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open root %q: %w", dir, err)
	}
	defer root.Close()

	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return fmt.Errorf("generate temp suffix: %w", err)
	}
	tmpName := "." + name + ".tmp." + hex.EncodeToString(suffix)

	f, err := root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return fmt.Errorf("create temp file %q in %q: %w", tmpName, dir, err)
	}

	cleanup := true
	defer func() {
		if cleanup {
			_ = root.Remove(tmpName)
		}
	}()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write temp file %q: %w", tmpName, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync temp file %q: %w", tmpName, err)
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return fmt.Errorf("chmod temp file %q: %w", tmpName, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp file %q: %w", tmpName, err)
	}

	if err := root.Rename(tmpName, name); err != nil {
		return fmt.Errorf("rename %q -> %q in %q: %w", tmpName, name, dir, err)
	}
	cleanup = false

	if err := syncDir(dir); err != nil {
		return fmt.Errorf("%w (%q): %w", ErrDirSync, dir, err)
	}
	return nil
}

// backupFileInRoot creates a hidden hardlink backup of name inside dir using os.OpenRoot
// so rollback can restore the original inode by atomic rename without allocating new blocks.
func backupFileInRoot(dir, name string) (backupName string, hadFile bool, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("open root %q: %w", dir, err)
	}
	defer root.Close()

	if _, err := root.Stat(name); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("stat %q in %q: %w", name, dir, err)
	}

	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return "", false, fmt.Errorf("generate backup suffix: %w", err)
	}
	backupName = "." + name + ".bak." + hex.EncodeToString(suffix)
	if err := root.Link(name, backupName); err != nil {
		return "", false, fmt.Errorf("link backup %q -> %q in %q: %w", name, backupName, dir, err)
	}
	return backupName, true, nil
}

// restoreBackupInRoot atomically renames backupName back over name inside dir.
func restoreBackupInRoot(dir, backupName, name string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open root %q: %w", dir, err)
	}
	defer root.Close()

	if err := root.Rename(backupName, name); err != nil {
		return fmt.Errorf("restore backup %q -> %q in %q: %w", backupName, name, dir, err)
	}
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("%w (%q): %w", ErrDirSync, dir, err)
	}
	return nil
}

// removeFileInRoot removes name inside dir using os.OpenRoot, ignoring missing dir/file.
func removeFileInRoot(dir, name string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer root.Close()
	if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// removeDirAtomic moves dir to a hidden sibling name before recursive removal so a crash
// mid-deletion never leaves a visible partial directory behind.
func removeDirAtomic(dir string) error {
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}

	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return os.RemoveAll(dir)
	}
	parent := filepath.Dir(dir)
	trash := filepath.Join(parent, "."+filepath.Base(dir)+".deleting-"+hex.EncodeToString(suffix))
	if err := os.Rename(dir, trash); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return os.RemoveAll(dir)
	}
	_ = syncDir(parent)
	return os.RemoveAll(trash)
}

// syncDir fsyncs a directory, ignoring filesystems that do not support directory sync.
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

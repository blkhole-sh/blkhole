package querylog

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const dayLayout = "2006-01-02"

// CompactAndPrune compacts completed previous-day batch folders into single
// daily YYYY-MM-DD.parquet files and deletes files older than log_retention_days.
func (e *Engine) CompactAndPrune() error {
	entries, err := os.ReadDir(e.logsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read logs directory %q: %w", e.logsDir, err)
	}

	var errs []error
	for _, de := range entries {
		name := de.Name()
		if !de.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		if err := e.CompactAndPruneUser(name); err != nil {
			errs = append(errs, fmt.Errorf("user %q: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// CompactAndPruneUser compacts completed past days and applies retention pruning
// for a single user under that user's log lock.
func (e *Engine) CompactAndPruneUser(username string) error {
	userMu := e.userLock(username)
	userMu.Lock()
	defer userMu.Unlock()

	userDir := filepath.Join(e.logsDir, username)
	nowUTC := e.now().UTC()
	today := nowUTC.Format(dayLayout)

	var errs []error
	if err := compactUserLocked(userDir, today); err != nil {
		errs = append(errs, err)
	}
	if retentionDays := e.retentionDays(); retentionDays > 0 {
		cutoff := nowUTC.AddDate(0, 0, -retentionDays).Format(dayLayout)
		if err := pruneUserLocked(userDir, cutoff); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// compactUserLocked merges every completed previous-day batch directory under
// userDir into a single atomic YYYY-MM-DD.parquet file before removing the directory.
func compactUserLocked(userDir, today string) error {
	entries, err := os.ReadDir(userDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read user log dir %q: %w", userDir, err)
	}

	for _, de := range entries {
		if !de.IsDir() {
			continue
		}
		day := de.Name()
		if !isValidDayName(day) || day >= today {
			continue
		}

		batchDir := filepath.Join(userDir, day)
		compactedPath := filepath.Join(userDir, day+".parquet")

		// Collect rows from all batch files in chronological filename order.
		batchFiles, err := listParquetInDir(batchDir)
		if err != nil {
			return err
		}
		if len(batchFiles) == 0 {
			_ = os.RemoveAll(batchDir)
			continue
		}

		var merged []Entry
		// If a compacted file for this day already exists (e.g. late batch or prior retry),
		// preserve its rows before appending the new batches.
		if _, statErr := os.Stat(compactedPath); statErr == nil {
			existing, err := readParquetEntries(compactedPath)
			if err != nil {
				return fmt.Errorf("read existing compacted file %q: %w", compactedPath, err)
			}
			merged = append(merged, existing...)
		}

		for _, bf := range batchFiles {
			rows, err := readParquetEntries(bf)
			if err != nil {
				return fmt.Errorf("read batch file %q: %w", bf, err)
			}
			merged = append(merged, rows...)
		}

		if len(merged) > 0 {
			slices.SortStableFunc(merged, func(a, b Entry) int {
				if a.TS < b.TS {
					return -1
				}
				if a.TS > b.TS {
					return 1
				}
				return 0
			})
			// Atomic rename guarantees compactedPath is complete before removing batchDir.
			if err := writeParquetAtomic(compactedPath, merged); err != nil {
				return fmt.Errorf("write compacted file %q: %w", compactedPath, err)
			}
		}

		if err := os.RemoveAll(batchDir); err != nil {
			return fmt.Errorf("remove compacted batch dir %q: %w", batchDir, err)
		}
	}
	return nil
}

// pruneUserLocked removes compacted daily files and stale batch directories
// whose YYYY-MM-DD date is strictly older than cutoff.
func pruneUserLocked(userDir, cutoff string) error {
	entries, err := os.ReadDir(userDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read user log dir %q: %w", userDir, err)
	}

	var errs []error
	for _, de := range entries {
		name := de.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}

		if de.IsDir() {
			if isValidDayName(name) && name < cutoff {
				if err := os.RemoveAll(filepath.Join(userDir, name)); err != nil {
					errs = append(errs, err)
				}
			}
			continue
		}

		if strings.HasSuffix(name, ".parquet") {
			day := strings.TrimSuffix(name, ".parquet")
			if isValidDayName(day) && day < cutoff {
				if err := os.Remove(filepath.Join(userDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
					errs = append(errs, err)
				}
			}
		}
	}
	return errors.Join(errs...)
}

// isValidDayName reports whether s is a canonical YYYY-MM-DD calendar date string.
func isValidDayName(s string) bool {
	if len(s) != len(dayLayout) {
		return false
	}
	parsed, err := time.Parse(dayLayout, s)
	return err == nil && parsed.Format(dayLayout) == s
}

// listParquetInDir returns sorted paths of non-hidden *.parquet files inside dir.
func listParquetInDir(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read batch dir %q: %w", dir, err)
	}
	var paths []string
	for _, de := range entries {
		name := de.Name()
		if de.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".parquet") {
			continue
		}
		paths = append(paths, filepath.Join(dir, name))
	}
	slices.Sort(paths)
	return paths, nil
}

package querylog

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/parquet-go/parquet-go"
)

const (
	dayLayout = "2006-01-02"
	// compactedBatchesMetaKey records the comma-separated batch basenames already
	// merged into a daily YYYY-MM-DD.parquet file so a crash or RemoveAll failure
	// after atomic rename never replays or duplicates source rows.
	compactedBatchesMetaKey = "blkhole.compacted_batches"
	// staleTempFileAge bounds how old an abandoned hidden .blkhole-*.parquet.tmp
	// file must be before maintenance removes it.
	staleTempFileAge = time.Hour
)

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
	// Sweep abandoned temp files left behind by crashed writes or compactions.
	cleanStaleTempFilesLocked(userDir, nowUTC)
	return errors.Join(errs...)
}

// compactUserLocked merges every completed previous-day batch directory under
// userDir into a single atomic YYYY-MM-DD.parquet file before removing the directory.
// Source batch filenames are recorded in Parquet KeyValue metadata so retries
// after a crash or RemoveAll failure never append already-compacted batches twice.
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

		var (
			merged        []Entry
			alreadyMerged = make(map[string]struct{})
		)
		// If a compacted file for this day already exists (e.g. late batch or prior retry),
		// preserve its rows and record which batch filenames it already incorporates.
		_, statErr := os.Stat(compactedPath)
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return fmt.Errorf("stat compacted file %q: %w", compactedPath, statErr)
		}
		if statErr == nil {
			existing, metaSet, err := readParquetWithCompactedMeta(compactedPath)
			if err != nil {
				return fmt.Errorf("read existing compacted file %q: %w", compactedPath, err)
			}
			merged = append(merged, existing...)
			for name := range metaSet {
				alreadyMerged[name] = struct{}{}
			}
		}

		// Read only batches not already recorded in compactedPath's metadata.
		newBatchCount := 0
		for _, bf := range batchFiles {
			base := filepath.Base(bf)
			if _, done := alreadyMerged[base]; done {
				continue
			}
			rows, err := readParquetEntries(bf)
			if err != nil {
				return fmt.Errorf("read batch file %q: %w", bf, err)
			}
			merged = append(merged, rows...)
			alreadyMerged[base] = struct{}{}
			newBatchCount++
		}

		// Rewrite compactedPath only when there are genuinely new unmerged batches.
		if newBatchCount > 0 && len(merged) > 0 {
			slices.SortStableFunc(merged, func(a, b Entry) int {
				if a.TS < b.TS {
					return -1
				}
				if a.TS > b.TS {
					return 1
				}
				return 0
			})
			batchNames := make([]string, 0, len(alreadyMerged))
			for name := range alreadyMerged {
				batchNames = append(batchNames, name)
			}
			slices.Sort(batchNames)

			// Atomic rename commits both rows and compacted-batch manifest together.
			if err := writeParquetAtomic(
				compactedPath,
				merged,
				parquet.KeyValueMetadata(compactedBatchesMetaKey, strings.Join(batchNames, ",")),
			); err != nil {
				return fmt.Errorf("write compacted file %q: %w", compactedPath, err)
			}
		}

		if err := os.RemoveAll(batchDir); err != nil {
			return fmt.Errorf("remove compacted batch dir %q: %w", batchDir, err)
		}
	}
	return nil
}

// cleanStaleTempFilesLocked removes abandoned hidden .blkhole-*.parquet.tmp
// files older than staleTempFileAge from userDir and its day subdirectories.
func cleanStaleTempFilesLocked(userDir string, now time.Time) {
	cutoff := now.Add(-staleTempFileAge)
	sweepDir := func(dir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, de := range entries {
			name := de.Name()
			if de.IsDir() || !strings.HasPrefix(name, ".blkhole-") || !strings.HasSuffix(name, ".parquet.tmp") {
				continue
			}
			info, err := de.Info()
			if err != nil || info.ModTime().After(cutoff) {
				continue
			}
			_ = os.Remove(filepath.Join(dir, name))
		}
	}

	sweepDir(userDir)
	entries, err := os.ReadDir(userDir)
	if err != nil {
		return
	}
	for _, de := range entries {
		if de.IsDir() && isValidDayName(de.Name()) {
			sweepDir(filepath.Join(userDir, de.Name()))
		}
	}
}

// readCompactedBatchSet reads only the Parquet footer metadata of compactedPath
// and returns the set of source batch basenames already merged into it.
func readCompactedBatchSet(compactedPath string) map[string]struct{} {
	f, err := os.Open(compactedPath)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil
	}
	pf, err := parquet.OpenFile(f, info.Size())
	if err != nil {
		return nil
	}
	raw, ok := pf.Lookup(compactedBatchesMetaKey)
	if !ok || raw == "" {
		return nil
	}
	out := make(map[string]struct{})
	for _, name := range strings.Split(raw, ",") {
		if name != "" {
			out[name] = struct{}{}
		}
	}
	return out
}

// readParquetWithCompactedMeta reads all rows and the compacted-batch manifest
// metadata from a daily Parquet file.
func readParquetWithCompactedMeta(path string) ([]Entry, map[string]struct{}, error) {
	rows, err := readParquetEntries(path)
	if err != nil {
		return nil, nil, err
	}
	return rows, readCompactedBatchSet(path), nil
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

package querylog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/parquet-go/parquet-go"
)

const (
	// DefaultLogsLimit is used by GetLogs when Limit is omitted.
	DefaultLogsLimit = 100
	// MaxLogsLimit caps GetLogs and GetStats results to protect memory and agent context.
	MaxLogsLimit = 500
	// DefaultStatsLimit is used by GetStats when Limit is omitted.
	DefaultStatsLimit = 50
)

// LogFilter narrows Pure-Go GetLogs queries across a user's Parquet files.
type LogFilter struct {
	Device  string
	Domain  string
	Blocked *bool
	From    *time.Time
	To      *time.Time
	Limit   int
}

// StatsOptions controls Pure-Go GetStats aggregations.
type StatsOptions struct {
	GroupBy     string // "domain", "device", "hour", or "day"
	Device      string
	From        *time.Time
	To          *time.Time
	BlockedOnly bool
	Limit       int
	Timezone    string
}

// StatsBucket holds aggregated query counts for one group key.
type StatsBucket struct {
	Key     string `json:"key"`
	Total   int64  `json:"total"`
	Blocked int64  `json:"blocked"`
	Allowed int64  `json:"allowed"`
}

// StatsResult summarizes Pure-Go GetStats aggregation output.
type StatsResult struct {
	GroupBy      string        `json:"group_by"`
	Timezone     string        `json:"timezone"`
	TotalQueries int64         `json:"total_queries"`
	BlockedTotal int64         `json:"blocked_total"`
	Buckets      []StatsBucket `json:"buckets"`
}

// GetLogs flushes pending logs for username and returns up to Limit matching
// entries ordered newest-first across both compacted daily and live batch files.
func (e *Engine) GetLogs(username string, filter LogFilter) ([]Entry, error) {
	if err := e.FlushUser(username); err != nil {
		return nil, err
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = DefaultLogsLimit
	}
	if limit > MaxLogsLimit {
		limit = MaxLogsLimit
	}

	deviceFilter := strings.TrimSpace(filter.Device)
	domainFilter := strings.ToLower(strings.TrimSpace(filter.Domain))
	fromUnix, hasFrom := timePtrFromUnix(filter.From)
	toUnix, hasTo := timePtrToUnix(filter.To)

	userMu := e.userLock(username)
	userMu.Lock()
	defer userMu.Unlock()

	files, err := listUserParquetFiles(filepath.Join(e.logsDir, username), filter.From, filter.To)
	if err != nil {
		return nil, err
	}

	var matched []Entry
	for _, f := range files {
		if err := scanParquetFile(f, func(entry Entry) {
			if hasFrom && entry.TS < fromUnix {
				return
			}
			if hasTo && entry.TS > toUnix {
				return
			}
			if deviceFilter != "" && entry.Device != deviceFilter {
				return
			}
			if domainFilter != "" && !strings.Contains(strings.ToLower(entry.Domain), domainFilter) {
				return
			}
			if filter.Blocked != nil && entry.Blocked != *filter.Blocked {
				return
			}
			matched = append(matched, entry)
		}); err != nil {
			return nil, err
		}
	}

	// Order newest-first with deterministic tie-breaking on domain/device.
	slices.SortStableFunc(matched, func(a, b Entry) int {
		if a.TS > b.TS {
			return -1
		}
		if a.TS < b.TS {
			return 1
		}
		if cmp := strings.Compare(a.Domain, b.Domain); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Device, b.Device)
	})

	if len(matched) > limit {
		matched = matched[:limit]
	}
	if matched == nil {
		matched = []Entry{}
	}
	return matched, nil
}

// GetStats flushes pending logs for username and aggregates query counts by
// domain, device, hour, or day using the user's configured IANA timezone.
func (e *Engine) GetStats(username string, opts StatsOptions) (*StatsResult, error) {
	groupBy := strings.ToLower(strings.TrimSpace(opts.GroupBy))
	switch groupBy {
	case "domain", "device", "hour", "day":
	default:
		return nil, fmt.Errorf("invalid group_by %q (expected domain, device, hour, or day)", opts.GroupBy)
	}

	if err := e.FlushUser(username); err != nil {
		return nil, err
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultStatsLimit
	}
	if limit > MaxLogsLimit {
		limit = MaxLogsLimit
	}

	// Resolve user's timezone for hour/day bucketing, falling back cleanly to UTC.
	tzName := strings.TrimSpace(opts.Timezone)
	if tzName == "" {
		tzName = e.userTimezone(username)
	}
	if tzName == "" {
		tzName = "UTC"
	}
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		return nil, fmt.Errorf("invalid timezone %q: %w", tzName, err)
	}

	deviceFilter := strings.TrimSpace(opts.Device)
	fromUnix, hasFrom := timePtrFromUnix(opts.From)
	toUnix, hasTo := timePtrToUnix(opts.To)

	userMu := e.userLock(username)
	userMu.Lock()
	defer userMu.Unlock()

	files, err := listUserParquetFiles(filepath.Join(e.logsDir, username), opts.From, opts.To)
	if err != nil {
		return nil, err
	}

	agg := make(map[string]*StatsBucket)
	var totalQueries, blockedTotal int64

	for _, f := range files {
		if err := scanParquetFile(f, func(entry Entry) {
			if hasFrom && entry.TS < fromUnix {
				return
			}
			if hasTo && entry.TS > toUnix {
				return
			}
			if deviceFilter != "" && entry.Device != deviceFilter {
				return
			}
			if opts.BlockedOnly && !entry.Blocked {
				return
			}

			totalQueries++
			if entry.Blocked {
				blockedTotal++
			}

			var key string
			switch groupBy {
			case "domain":
				key = entry.Domain
			case "device":
				key = entry.Device
			case "hour":
				key = time.Unix(entry.TS, 0).In(loc).Format("2006-01-02 15:00")
			case "day":
				key = time.Unix(entry.TS, 0).In(loc).Format("2006-01-02")
			}

			bucket, exists := agg[key]
			if !exists {
				bucket = &StatsBucket{Key: key}
				agg[key] = bucket
			}
			bucket.Total++
			if entry.Blocked {
				bucket.Blocked++
			} else {
				bucket.Allowed++
			}
		}); err != nil {
			return nil, err
		}
	}

	buckets := make([]StatsBucket, 0, len(agg))
	for _, b := range agg {
		buckets = append(buckets, *b)
	}

	// Time buckets sort chronologically (keeping the most recent Limit buckets if capped);
	// domain/device buckets sort by descending volume with deterministic key tie-break.
	if groupBy == "hour" || groupBy == "day" {
		slices.SortFunc(buckets, func(a, b StatsBucket) int {
			return strings.Compare(a.Key, b.Key)
		})
		if len(buckets) > limit {
			buckets = buckets[len(buckets)-limit:]
		}
	} else {
		slices.SortFunc(buckets, func(a, b StatsBucket) int {
			if a.Total > b.Total {
				return -1
			}
			if a.Total < b.Total {
				return 1
			}
			return strings.Compare(a.Key, b.Key)
		})
		if len(buckets) > limit {
			buckets = buckets[:limit]
		}
	}

	return &StatsResult{
		GroupBy:      groupBy,
		Timezone:     tzName,
		TotalQueries: totalQueries,
		BlockedTotal: blockedTotal,
		Buckets:      buckets,
	}, nil
}

// ExportParquet flushes pending logs for username and writes a single merged,
// ZSTD-compressed Parquet file covering [from, to] to w while honoring ctx
// cancellation during scanning, sorting, and encoding.
func (e *Engine) ExportParquet(ctx context.Context, w io.Writer, username string, from, to *time.Time) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := e.FlushUser(username); err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	fromUnix, hasFrom := timePtrFromUnix(from)
	toUnix, hasTo := timePtrToUnix(to)

	// Read and merge matching rows under userMu so compaction/deletion cannot race,
	// checking ctx cancellation between files and chunks so userMu is released promptly.
	userMu := e.userLock(username)
	userMu.Lock()
	files, err := listUserParquetFiles(filepath.Join(e.logsDir, username), from, to)
	if err != nil {
		userMu.Unlock()
		return 0, err
	}

	var rows []Entry
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			userMu.Unlock()
			return 0, err
		}
		if err := scanParquetFileCtx(ctx, f, func(entry Entry) {
			if hasFrom && entry.TS < fromUnix {
				return
			}
			if hasTo && entry.TS > toUnix {
				return
			}
			rows = append(rows, entry)
		}); err != nil {
			userMu.Unlock()
			return 0, err
		}
	}
	userMu.Unlock()

	if err := ctx.Err(); err != nil {
		return 0, err
	}

	slices.SortStableFunc(rows, func(a, b Entry) int {
		if a.TS < b.TS {
			return -1
		}
		if a.TS > b.TS {
			return 1
		}
		return 0
	})

	if err := ctx.Err(); err != nil {
		return 0, err
	}

	// Stream a valid Parquet document (including schema footer even when 0 rows match).
	pw := parquet.NewGenericWriter[Entry](w, parquet.Compression(&parquet.Zstd))
	if len(rows) > 0 {
		if _, err := pw.Write(rows); err != nil {
			_ = pw.Close()
			return 0, fmt.Errorf("write export parquet rows: %w", err)
		}
	}
	if err := pw.Close(); err != nil {
		return 0, fmt.Errorf("finalize export parquet: %w", err)
	}
	return len(rows), nil
}

// listUserParquetFiles discovers all compacted YYYY-MM-DD.parquet files and
// live YYYY-MM-DD/*.parquet batch files for a user, skipping days strictly
// outside [from, to] and excluding batch files already recorded in a
// co-existing daily file's compacted-batch metadata (crash recovery safety).
func listUserParquetFiles(userDir string, from, to *time.Time) ([]string, error) {
	entries, err := os.ReadDir(userDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read user log dir %q: %w", userDir, err)
	}

	var fromDay, toDay string
	if fromUnix, hasFrom := timePtrFromUnix(from); hasFrom {
		fromDay = time.Unix(fromUnix, 0).UTC().Format(dayLayout)
	}
	if toUnix, hasTo := timePtrToUnix(to); hasTo {
		toDay = time.Unix(toUnix, 0).UTC().Format(dayLayout)
	}

	// Track which days have compacted YYYY-MM-DD.parquet files so we can skip
	// any uncleaned batch files already merged into that daily file.
	compactedDays := make(map[string]string)
	var batchDirs []string

	var files []string
	for _, de := range entries {
		name := de.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}

		if de.IsDir() {
			if !isValidDayName(name) {
				continue
			}
			if fromDay != "" && name < fromDay {
				continue
			}
			if toDay != "" && name > toDay {
				continue
			}
			batchDirs = append(batchDirs, name)
			continue
		}

		if strings.HasSuffix(name, ".parquet") {
			day := strings.TrimSuffix(name, ".parquet")
			if !isValidDayName(day) {
				continue
			}
			if fromDay != "" && day < fromDay {
				continue
			}
			if toDay != "" && day > toDay {
				continue
			}
			p := filepath.Join(userDir, name)
			compactedDays[day] = p
			files = append(files, p)
		}
	}

	for _, day := range batchDirs {
		batchFiles, err := listParquetInDir(filepath.Join(userDir, day))
		if err != nil {
			return nil, err
		}
		var alreadyMerged map[string]struct{}
		if compactedPath, hasCompacted := compactedDays[day]; hasCompacted {
			alreadyMerged = readCompactedBatchSet(compactedPath)
		}
		for _, bf := range batchFiles {
			if _, done := alreadyMerged[filepath.Base(bf)]; done {
				continue
			}
			files = append(files, bf)
		}
	}

	slices.Sort(files)
	return files, nil
}

// readParquetEntries reads all Entry rows from a Parquet file.
func readParquetEntries(path string) ([]Entry, error) {
	var out []Entry
	if err := scanParquetFile(path, func(e Entry) {
		out = append(out, e)
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// scanParquetFile streams Entry rows from path in fixed chunks to keep memory
// usage bounded even on large compacted daily files.
func scanParquetFile(path string, fn func(Entry)) error {
	return scanParquetFileCtx(context.Background(), path, fn)
}

// scanParquetFileCtx streams Entry rows from path in fixed chunks, stopping
// promptly if ctx is canceled.
func scanParquetFileCtx(ctx context.Context, path string, fn func(Entry)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("open parquet %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	reader := parquet.NewGenericReader[Entry](f)
	defer func() { _ = reader.Close() }()

	buf := make([]Entry, 1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := reader.Read(buf)
		for i := 0; i < n; i++ {
			fn(buf[i])
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("read parquet %q: %w", path, err)
		}
	}
}

// timePtrFromUnix converts an optional inclusive lower bound into whole Unix
// seconds, rounding fractional sub-second bounds UP so rows preceding the
// requested timestamp are never included.
func timePtrFromUnix(t *time.Time) (int64, bool) {
	if t == nil {
		return 0, false
	}
	sec := t.Unix()
	if t.Nanosecond() > 0 {
		sec++
	}
	return sec, true
}

// timePtrToUnix converts an optional inclusive upper bound into whole Unix seconds.
func timePtrToUnix(t *time.Time) (int64, bool) {
	if t == nil {
		return 0, false
	}
	return t.Unix(), true
}

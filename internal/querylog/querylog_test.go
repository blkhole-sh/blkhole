package querylog

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parquet-go/parquet-go"
)

func TestEngineNonBlockingEnqueueAndGracefulDrain(t *testing.T) {
	logsDir := t.TempDir()
	fixed := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)

	// Tiny queue without Start verifies Enqueue never blocks when full.
	tiny := NewEngine(Options{
		LogsDir:   logsDir,
		QueueSize: 2,
		Now:       func() time.Time { return fixed },
	})
	for i := 0; i < 10; i++ {
		tiny.Enqueue("ari", 0, "macbook", "example.com", false, "", "", "")
	}
	if tiny.DroppedCount() != 8 {
		t.Fatalf("DroppedCount = %d, want 8", tiny.DroppedCount())
	}

	// Normal Start -> Enqueue -> Stop drains every accepted entry cleanly to Parquet.
	eng := NewEngine(Options{
		LogsDir:       t.TempDir(),
		FlushInterval: time.Hour,
		MaxBatchSize:  500,
		QueueSize:     256,
		Now:           func() time.Time { return fixed },
	})
	eng.Start(context.Background())
	for i := 0; i < 40; i++ {
		eng.Enqueue("ari", 0, "iphone", "tracker.example", i%2 == 0, "ads", "baseline", "tracker.example")
	}
	eng.Stop()

	// Verify the written file on disk is readable by standard parquet-go reader.
	dayDir := filepath.Join(eng.LogsDir(), "ari", "2026-12-21")
	files, err := listParquetInDir(dayDir)
	if err != nil || len(files) == 0 {
		t.Fatalf("expected flushed parquet file in %q, files=%v err=%v", dayDir, files, err)
	}
	rows, err := parquet.ReadFile[Entry](files[0])
	if err != nil {
		t.Fatalf("parquet.ReadFile: %v", err)
	}
	if len(rows) != 40 {
		t.Fatalf("flushed row count = %d, want 40", len(rows))
	}
}

func TestEngineFlushUserAndDeletedUserSkipped(t *testing.T) {
	var exists atomic.Bool
	exists.Store(true)

	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	eng := NewEngine(Options{
		LogsDir:       t.TempDir(),
		FlushInterval: time.Hour,
		UserExists:    func(u string) bool { return u == "ari" && exists.Load() },
		Now:           func() time.Time { return now },
	})

	// Freshly enqueued entries become immediately visible via GetLogs (from the in-memory buffer without flushing to disk).
	eng.Enqueue("ari", 0, "macbook", "ads.example", true, "ads", "baseline", "ads.example")
	eng.Enqueue("ari", 0, "macbook", "docs.example", false, "", "", "")

	got, err := eng.GetLogs("ari", LogFilter{})
	if err != nil {
		t.Fatalf("GetLogs: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("GetLogs len = %d, want 2", len(got))
	}

	// Once the user is marked deleted, flushing must skip creating/writing files.
	exists.Store(false)
	if err := eng.DeleteUserLogs("ari"); err != nil {
		t.Fatalf("DeleteUserLogs: %v", err)
	}
	eng.Enqueue("ari", 0, "macbook", "after-delete.example", true, "ads", "baseline", "after-delete.example")
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatalf("FlushUser deleted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(eng.LogsDir(), "ari")); !os.IsNotExist(err) {
		t.Fatalf("expected deleted user logs dir to remain absent, stat err=%v", err)
	}
}

func TestEngineDailyCompactionAndRetention(t *testing.T) {
	var nowMu sync.Mutex
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	setNow := func(ts time.Time) {
		nowMu.Lock()
		now = ts
		nowMu.Unlock()
	}

	retention := 3
	eng := NewEngine(Options{
		LogsDir:       t.TempDir(),
		FlushInterval: time.Hour,
		RetentionDays: func() int { return retention },
		Now:           getNow,
	})

	// Day 1 (2026-12-16): 1 batch (will be pruned when retention=3 and today=2026-12-21).
	setNow(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	eng.Enqueue("ari", 0, "macbook", "old.example", true, "ads", "baseline", "old.example")
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatal(err)
	}

	// Day 2 (2026-12-20): 2 separate batch files (will be compacted into 2026-12-20.parquet).
	setNow(time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC))
	eng.Enqueue("ari", 0, "macbook", "day2-a.example", true, "ads", "baseline", "day2-a.example")
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatal(err)
	}
	setNow(time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC))
	eng.Enqueue("ari", 0, "iphone", "day2-b.example", false, "", "", "")
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatal(err)
	}

	// Today (2026-12-21): live batch folder (compacted into 2026-12-21.parquet during hourly runs).
	setNow(time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC))
	eng.Enqueue("ari", 0, "iphone", "today.example", false, "", "", "")
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatal(err)
	}

	// Future day (2026-12-22): strictly after today (day > today) must NOT be compacted yet.
	userDir := filepath.Join(eng.LogsDir(), "ari")
	futureEntry := Entry{TS: time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC).Unix(), Device: "iphone", Domain: "future.example"}
	if err := writeParquetAtomic(filepath.Join(userDir, "2026-12-22", "1001.parquet"), []Entry{futureEntry}); err != nil {
		t.Fatal(err)
	}

	// First test with retention=0 (unlimited): 2026-12-16, 2026-12-20, and today (2026-12-21) compacted; 2026-12-22 untouched.
	retention = 0
	if err := eng.CompactAndPrune(); err != nil {
		t.Fatalf("CompactAndPrune unlimited: %v", err)
	}
	if _, err := os.Stat(filepath.Join(userDir, "2026-12-16.parquet")); err != nil {
		t.Fatalf("expected 2026-12-16.parquet retained when retention=0: %v", err)
	}
	if _, err := os.Stat(filepath.Join(userDir, "2026-12-20.parquet")); err != nil {
		t.Fatalf("expected 2026-12-20.parquet compacted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(userDir, "2026-12-20")); !os.IsNotExist(err) {
		t.Fatalf("expected 2026-12-20 batch dir removed after compaction, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(userDir, "2026-12-21.parquet")); err != nil {
		t.Fatalf("expected today's 2026-12-21.parquet compacted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(userDir, "2026-12-21")); !os.IsNotExist(err) {
		t.Fatalf("expected today's 2026-12-21 batch dir removed after compaction, err=%v", err)
	}
	if info, err := os.Stat(filepath.Join(userDir, "2026-12-22")); err != nil || !info.IsDir() {
		t.Fatalf("expected future 2026-12-22 batch dir untouched, err=%v", err)
	}

	// Verify compacted 2026-12-20.parquet contains both rows without loss or duplication.
	compactedRows, err := parquet.ReadFile[Entry](filepath.Join(userDir, "2026-12-20.parquet"))
	if err != nil {
		t.Fatalf("read compacted file: %v", err)
	}
	if len(compactedRows) != 2 {
		t.Fatalf("compacted row count = %d, want 2", len(compactedRows))
	}

	// Now enforce retention=3 days (cutoff = 2026-12-18): 2026-12-16.parquet must be pruned.
	retention = 3
	if err := eng.CompactAndPrune(); err != nil {
		t.Fatalf("CompactAndPrune retention=3: %v", err)
	}
	if _, err := os.Stat(filepath.Join(userDir, "2026-12-16.parquet")); !os.IsNotExist(err) {
		t.Fatalf("expected 2026-12-16.parquet pruned, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(userDir, "2026-12-20.parquet")); err != nil {
		t.Fatalf("expected 2026-12-20.parquet kept, err=%v", err)
	}
}

func TestEngineGetLogsGetStatsTimezoneAndExport(t *testing.T) {
	var now time.Time
	eng := NewEngine(Options{
		LogsDir:       t.TempDir(),
		FlushInterval: time.Hour,
		UserTimezone:  func(string) string { return "Europe/Berlin" },
		Now:           func() time.Time { return now },
	})

	// Write yesterday's logs and compact them, then write today's live logs.
	// 2026-12-20 23:30 UTC == 2026-12-21 00:30 Europe/Berlin (UTC+1)!
	now = time.Date(2026, 12, 20, 23, 30, 0, 0, time.UTC)
	eng.Enqueue("ari", 0, "macbook", "ads.example.com", true, "ads", "baseline", "example.com")
	eng.Enqueue("ari", 0, "macbook", "ads.example.com", true, "ads", "baseline", "example.com")
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatal(err)
	}

	now = time.Date(2026, 12, 21, 10, 15, 0, 0, time.UTC)
	if err := eng.CompactAndPrune(); err != nil {
		t.Fatal(err)
	}
	eng.Enqueue("ari", 0, "iphone", "news.example.com", false, "", "", "")
	eng.Enqueue("ari", 0, "iphone", "tracker.ads.net", true, "trackers", "schedule:focus", "ads.net")

	// GetLogs across compacted + live batch files, newest-first.
	all, err := eng.GetLogs("ari", LogFilter{})
	if err != nil {
		t.Fatalf("GetLogs all: %v", err)
	}
	if len(all) != 4 {
		t.Fatalf("GetLogs len = %d, want 4", len(all))
	}
	if all[0].TS < all[len(all)-1].TS {
		t.Fatalf("expected newest-first ordering: %+v", all)
	}

	// Filter by device + domain substring + blocked=true.
	blockedTrue := true
	filtered, err := eng.GetLogs("ari", LogFilter{
		Device:  "iphone",
		Domain:  "ADS",
		Blocked: &blockedTrue,
	})
	if err != nil {
		t.Fatalf("GetLogs filtered: %v", err)
	}
	if len(filtered) != 1 || filtered[0].Domain != "tracker.ads.net" {
		t.Fatalf("unexpected filtered logs: %+v", filtered)
	}

	// GetStats by day in Europe/Berlin: all 4 queries fall on 2026-12-21 in Berlin time!
	dayStats, err := eng.GetStats("ari", StatsOptions{GroupBy: "day"})
	if err != nil {
		t.Fatalf("GetStats day: %v", err)
	}
	if dayStats.Timezone != "Europe/Berlin" || dayStats.TotalQueries != 4 || dayStats.BlockedTotal != 3 {
		t.Fatalf("unexpected dayStats summary: %+v", dayStats)
	}
	if len(dayStats.Buckets) != 1 || dayStats.Buckets[0].Key != "2026-12-21" || dayStats.Buckets[0].Total != 4 {
		t.Fatalf("expected all 4 queries in 2026-12-21 Berlin bucket, got %+v", dayStats.Buckets)
	}

	// GetStats by hour in Europe/Berlin: 00:00 (2 queries) and 11:00 (2 queries).
	hourStats, err := eng.GetStats("ari", StatsOptions{GroupBy: "hour"})
	if err != nil {
		t.Fatalf("GetStats hour: %v", err)
	}
	if len(hourStats.Buckets) != 2 || hourStats.Buckets[0].Key != "2026-12-21 00:00" || hourStats.Buckets[1].Key != "2026-12-21 11:00" {
		t.Fatalf("unexpected hour buckets: %+v", hourStats.Buckets)
	}

	// GetStats by domain with blocked_only=true.
	domStats, err := eng.GetStats("ari", StatsOptions{GroupBy: "domain", BlockedOnly: true})
	if err != nil {
		t.Fatalf("GetStats domain: %v", err)
	}
	if len(domStats.Buckets) != 2 || domStats.Buckets[0].Key != "ads.example.com" || domStats.Buckets[0].Blocked != 2 {
		t.Fatalf("unexpected domain stats: %+v", domStats.Buckets)
	}

	// ExportParquet merges compacted + live files into one readable Parquet stream.
	var buf bytes.Buffer
	count, err := eng.ExportParquet(t.Context(), &buf, "ari", nil, nil)
	if err != nil {
		t.Fatalf("ExportParquet: %v", err)
	}
	if count != 4 {
		t.Fatalf("ExportParquet count = %d, want 4", count)
	}
	reader := parquet.NewGenericReader[Entry](bytes.NewReader(buf.Bytes()))
	defer func() { _ = reader.Close() }()
	exported := make([]Entry, 10)
	n, _ := reader.Read(exported)
	if n != 4 {
		t.Fatalf("exported parquet readable rows = %d, want 4", n)
	}

	// Canceled context aborts ExportParquet promptly.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	var canceledBuf bytes.Buffer
	if _, err := eng.ExportParquet(canceledCtx, &canceledBuf, "ari", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("ExportParquet(canceled) = %v, want context.Canceled", err)
	}
}

func TestEngineDeleteUserLogsUnderConcurrentTraffic(t *testing.T) {
	eng := NewEngine(Options{
		LogsDir:       t.TempDir(),
		FlushInterval: 10 * time.Millisecond,
		MaxBatchSize:  20,
	})
	eng.Start(context.Background())

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Concurrent DNS query writers.
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					eng.Enqueue("ari", 0, "macbook", "example.com", false, "", "", "")
				}
			}
		}()
	}

	// Concurrent reader + deleter.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			_, _ = eng.GetLogs("ari", LogFilter{Limit: 10})
			_ = eng.DeleteUserLogs("ari")
			time.Sleep(2 * time.Millisecond)
		}
	}()

	time.Sleep(50 * time.Millisecond)
	close(stop)
	wg.Wait()
	eng.Stop()

	// Final delete leaves zero logs cleanly.
	if err := eng.DeleteUserLogs("ari"); err != nil {
		t.Fatalf("final DeleteUserLogs: %v", err)
	}
	got, err := eng.GetLogs("ari", LogFilter{})
	if err != nil {
		t.Fatalf("GetLogs after delete: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 logs after delete, got %d", len(got))
	}
}

func TestEngineFractionalFromLowerBoundNotRoundedDown(t *testing.T) {
	var now time.Time
	eng := NewEngine(Options{
		LogsDir:       t.TempDir(),
		FlushInterval: time.Hour,
		Now:           func() time.Time { return now },
	})

	now = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng.Enqueue("ari", 0, "macbook", "before.example", true, "ads", "baseline", "before.example")
	now = time.Date(2026, 12, 21, 12, 0, 1, 0, time.UTC)
	eng.Enqueue("ari", 0, "macbook", "after.example", true, "ads", "baseline", "after.example")

	// Fractional lower bound 12:00:00.500Z must NOT include 12:00:00Z.
	from := time.Date(2026, 12, 21, 12, 0, 0, 500_000_000, time.UTC)
	to := time.Date(2026, 12, 21, 12, 0, 1, 500_000_000, time.UTC)

	logs, err := eng.GetLogs("ari", LogFilter{From: &from, To: &to})
	if err != nil {
		t.Fatalf("GetLogs: %v", err)
	}
	if len(logs) != 1 || logs[0].Domain != "after.example" {
		t.Fatalf("GetLogs fractional from = %+v, want only after.example", logs)
	}

	stats, err := eng.GetStats("ari", StatsOptions{GroupBy: "domain", From: &from, To: &to})
	if err != nil {
		t.Fatalf("GetStats: %v", err)
	}
	if stats.TotalQueries != 1 {
		t.Fatalf("GetStats TotalQueries = %d, want 1", stats.TotalQueries)
	}

	var buf bytes.Buffer
	exported, err := eng.ExportParquet(t.Context(), &buf, "ari", &from, &to)
	if err != nil || exported != 1 {
		t.Fatalf("ExportParquet = (%d, %v), want (1, nil)", exported, err)
	}
}

func TestEngineFlushRetainsOnlyUnwrittenDaysOnPartialFailure(t *testing.T) {
	var now time.Time
	logsDir := t.TempDir()
	eng := NewEngine(Options{
		LogsDir:       logsDir,
		FlushInterval: time.Hour,
		Now:           func() time.Time { return now },
	})

	// Enqueue entries on two separate UTC days.
	now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	eng.Enqueue("ari", 0, "macbook", "day1.example", false, "", "", "")
	now = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng.Enqueue("ari", 0, "macbook", "day2.example", true, "ads", "baseline", "day2.example")

	// Block only day2's directory by placing a regular file where logs/ari/2026-12-21 should be.
	userDir := filepath.Join(logsDir, "ari")
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatal(err)
	}
	blockerFile := filepath.Join(userDir, "2026-12-21")
	if err := os.WriteFile(blockerFile, []byte("block-mkdir"), 0o600); err != nil {
		t.Fatal(err)
	}

	// First flush succeeds for day1 and fails for day2, retaining ONLY day2 in memory.
	if err := eng.FlushUser("ari"); err == nil {
		t.Fatal("expected FlushUser error when day2 directory is blocked")
	}

	// Remove the blocker file and flush again: day2 is written, day1 is NOT duplicated.
	if err := os.Remove(blockerFile); err != nil {
		t.Fatal(err)
	}
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatalf("retry FlushUser: %v", err)
	}

	got, err := eng.GetLogs("ari", LogFilter{})
	if err != nil {
		t.Fatalf("GetLogs: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("GetLogs len = %d, want 2 (no loss and no duplication): %+v", len(got), got)
	}
}

func TestEngineCompactionCrashRecoveryAndStaleTempCleanup(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng := NewEngine(Options{
		LogsDir:       t.TempDir(),
		FlushInterval: time.Hour,
		RetentionDays: func() int { return 90 },
		Now:           func() time.Time { return now },
	})

	// Simulate an interrupted compaction where 2026-12-20.parquet was atomically
	// written with metadata recording batch1.parquet, but batchDir was not removed yet.
	userDir := filepath.Join(eng.LogsDir(), "ari")
	batchDir := filepath.Join(userDir, "2026-12-20")
	entry1 := Entry{TS: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC).Unix(), Device: "macbook", Domain: "same.example", Blocked: true}
	entryLate := Entry{TS: time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC).Unix(), Device: "macbook", Domain: "same.example", Blocked: true}

	if err := writeParquetAtomic(filepath.Join(batchDir, "1001.parquet"), []Entry{entry1}); err != nil {
		t.Fatal(err)
	}
	if err := writeParquetAtomic(
		filepath.Join(userDir, "2026-12-20.parquet"),
		[]Entry{entry1},
		parquet.KeyValueMetadata(compactedBatchesMetaKey, "1001.parquet"),
	); err != nil {
		t.Fatal(err)
	}

	// 1. Even before compaction retries, GetLogs must skip already-merged 1001.parquet (no duplicate!).
	got, err := eng.GetLogs("ari", LogFilter{})
	if err != nil || len(got) != 1 {
		t.Fatalf("GetLogs before retry = (%d, %v), want (1, nil)", len(got), err)
	}

	// 2. Add a genuine late-arriving batch (1002.parquet) with an identical DNS query row,
	//    plus one stale abandoned temp file (> 2h old) and one fresh temp file.
	if err := writeParquetAtomic(filepath.Join(batchDir, "1002.parquet"), []Entry{entryLate}); err != nil {
		t.Fatal(err)
	}
	staleTmp := filepath.Join(userDir, ".blkhole-stale.parquet.tmp")
	freshTmp := filepath.Join(userDir, ".blkhole-fresh.parquet.tmp")
	if err := os.WriteFile(staleTmp, []byte("abandoned"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := now.Add(-2 * time.Hour)
	if err := os.Chtimes(staleTmp, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(freshTmp, []byte("active"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(freshTmp, now, now); err != nil {
		t.Fatal(err)
	}

	// 3. CompactAndPrune merges only 1002.parquet (total 2 rows, NOT 3!), removes batchDir,
	//    and sweeps only the stale temp file.
	if err := eng.CompactAndPrune(); err != nil {
		t.Fatalf("CompactAndPrune: %v", err)
	}
	rows, err := parquet.ReadFile[Entry](filepath.Join(userDir, "2026-12-20.parquet"))
	if err != nil {
		t.Fatalf("read compacted daily file: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("compacted row count = %d, want 2 (1001 not replayed, 1002 merged)", len(rows))
	}
	if _, err := os.Stat(staleTmp); !os.IsNotExist(err) {
		t.Fatalf("expected stale temp file removed, err=%v", err)
	}
	if _, err := os.Stat(freshTmp); err != nil {
		t.Fatalf("expected fresh temp file kept, err=%v", err)
	}
}

// legacyEntry represents the pre-#223 4-column Parquet row schema.
type legacyEntry struct {
	TS      int64  `parquet:"ts"`
	Device  string `parquet:"device"`
	Domain  string `parquet:"domain"`
	Blocked bool   `parquet:"blocked"`
}

func writeLegacyParquet(t *testing.T, targetPath string, rows []legacyEntry) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	pw := parquet.NewGenericWriter[legacyEntry](f, parquet.Compression(&parquet.Zstd))
	if _, err := pw.Write(rows); err != nil {
		_ = pw.Close()
		_ = f.Close()
		t.Fatal(err)
	}
	if err := pw.Close(); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestEngineLegacyMixedAndNewParquetSchema(t *testing.T) {
	dayOld := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	dayNow := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	readExported := func(t *testing.T, eng *Engine) []Entry {
		t.Helper()
		var buf bytes.Buffer
		n, err := eng.ExportParquet(t.Context(), &buf, "ari", nil, nil)
		if err != nil {
			t.Fatalf("ExportParquet: %v", err)
		}
		reader := parquet.NewGenericReader[Entry](bytes.NewReader(buf.Bytes()))
		defer func() { _ = reader.Close() }()
		out := make([]Entry, n+4)
		gotN, _ := reader.Read(out)
		if gotN != n {
			t.Fatalf("exported readable rows = %d, want %d", gotN, n)
		}
		return out[:gotN]
	}

	// (a) Legacy 4-column Parquet files only.
	t.Run("legacy_only", func(t *testing.T) {
		logsDir := t.TempDir()
		eng := NewEngine(Options{
			LogsDir: logsDir,
			Now:     func() time.Time { return dayNow },
		})
		writeLegacyParquet(t, filepath.Join(logsDir, "ari", "2026-12-20", "1001.parquet"), []legacyEntry{
			{TS: dayOld.Unix(), Device: "macbook", Domain: "legacy-blocked.example", Blocked: true},
			{TS: dayOld.Add(time.Second).Unix(), Device: "macbook", Domain: "legacy-ok.example", Blocked: false},
		})

		logs, err := eng.GetLogs("ari", LogFilter{})
		if err != nil || len(logs) != 2 {
			t.Fatalf("GetLogs legacy = (%+v, %v), want 2 rows", logs, err)
		}
		for _, row := range logs {
			if row.List != "" || row.Source != "" || row.Rule != "" {
				t.Fatalf("legacy row should decode empty rule fields, got %+v", row)
			}
		}
		stats, err := eng.GetStats("ari", StatsOptions{GroupBy: "domain"})
		if err != nil || stats.TotalQueries != 2 || stats.BlockedTotal != 1 {
			t.Fatalf("GetStats legacy = (%+v, %v)", stats, err)
		}
		if exported := readExported(t, eng); len(exported) != 2 {
			t.Fatalf("ExportParquet legacy len = %d, want 2", len(exported))
		}
		if err := eng.CompactAndPrune(); err != nil {
			t.Fatalf("CompactAndPrune legacy: %v", err)
		}
		compacted, err := eng.GetLogs("ari", LogFilter{})
		if err != nil || len(compacted) != 2 {
			t.Fatalf("GetLogs after legacy compaction = (%+v, %v)", compacted, err)
		}
	})

	// (b) Mixed legacy 4-column + new 7-column Parquet files (same day + across days).
	t.Run("mixed_legacy_and_new", func(t *testing.T) {
		var now time.Time
		logsDir := t.TempDir()
		eng := NewEngine(Options{
			LogsDir: logsDir,
			Now:     func() time.Time { return now },
		})
		writeLegacyParquet(t, filepath.Join(logsDir, "ari", "2026-12-20", "1001.parquet"), []legacyEntry{
			{TS: dayOld.Unix(), Device: "macbook", Domain: "legacy.example", Blocked: true},
		})
		now = dayOld.Add(time.Minute)
		eng.Enqueue("ari", 0, "macbook", "m.youtube.com", true, "deep-work", "schedule:focus", "youtube.com")
		if err := eng.FlushUser("ari"); err != nil {
			t.Fatal(err)
		}
		now = dayNow
		eng.Enqueue("ari", 0, "iphone", "music.youtube.com", false, "deep-work", "schedule:focus", "music.youtube.com")
		eng.Enqueue("ari", 0, "iphone", "plain.example", false, "", "", "")

		verify := func(phase string) {
			t.Helper()
			logs, err := eng.GetLogs("ari", LogFilter{})
			if err != nil || len(logs) != 4 {
				t.Fatalf("%s GetLogs = (%+v, %v), want 4", phase, logs, err)
			}
			byDomain := make(map[string]Entry, len(logs))
			for _, e := range logs {
				byDomain[e.Domain] = e
			}
			if e := byDomain["legacy.example"]; !e.Blocked || e.List != "" || e.Source != "" || e.Rule != "" {
				t.Fatalf("%s legacy row = %+v", phase, e)
			}
			if e := byDomain["m.youtube.com"]; !e.Blocked || e.List != "deep-work" || e.Source != "schedule:focus" || e.Rule != "youtube.com" {
				t.Fatalf("%s blocked new row = %+v", phase, e)
			}
			if e := byDomain["music.youtube.com"]; e.Blocked || e.List != "deep-work" || e.Source != "schedule:focus" || e.Rule != "music.youtube.com" {
				t.Fatalf("%s allow-rule row = %+v", phase, e)
			}
			if e, ok := byDomain["plain.example"]; !ok || e.Blocked || e.List != "" || e.Source != "" || e.Rule != "" {
				t.Fatalf("%s unmatched allowed row = (%+v, ok=%v)", phase, e, ok)
			}
			stats, err := eng.GetStats("ari", StatsOptions{GroupBy: "device"})
			if err != nil || stats.TotalQueries != 4 || stats.BlockedTotal != 2 {
				t.Fatalf("%s GetStats = (%+v, %v)", phase, stats, err)
			}
			if exported := readExported(t, eng); len(exported) != 4 {
				t.Fatalf("%s ExportParquet len = %d, want 4", phase, len(exported))
			}
		}

		verify("before_compact")
		if err := eng.CompactAndPrune(); err != nil {
			t.Fatalf("CompactAndPrune mixed: %v", err)
		}
		verify("after_compact")
	})

	// (c) New 7-column Parquet files only.
	t.Run("new_only", func(t *testing.T) {
		var now time.Time
		eng := NewEngine(Options{
			LogsDir: t.TempDir(),
			Now:     func() time.Time { return now },
		})
		now = dayOld
		eng.Enqueue("ari", 0, "macbook", "ads.example", true, "ads", "baseline", "ads.example")
		eng.Enqueue("ari", 0, "macbook", "ok.example", false, "", "", "")
		if err := eng.FlushUser("ari"); err != nil {
			t.Fatal(err)
		}
		now = dayNow
		if err := eng.CompactAndPrune(); err != nil {
			t.Fatalf("CompactAndPrune new: %v", err)
		}
		exported := readExported(t, eng)
		if len(exported) != 2 {
			t.Fatalf("ExportParquet new len = %d, want 2", len(exported))
		}
		if exported[0].List != "ads" || exported[0].Source != "baseline" || exported[0].Rule != "ads.example" {
			t.Fatalf("new blocked row = %+v", exported[0])
		}
		if exported[1].List != "" || exported[1].Source != "" || exported[1].Rule != "" {
			t.Fatalf("new unmatched row = %+v", exported[1])
		}
	})
}

func TestEngineRepeatedSameDayCompactionAndDefaultFlushInterval(t *testing.T) {
	if DefaultFlushInterval != 5*time.Minute {
		t.Fatalf("DefaultFlushInterval = %s, want 5m", DefaultFlushInterval)
	}

	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	eng := NewEngine(Options{
		LogsDir: t.TempDir(),
		Now:     func() time.Time { return now },
	})
	if eng.flushInterval != 5*time.Minute {
		t.Fatalf("default engine flushInterval = %s, want 5m", eng.flushInterval)
	}

	userDir := filepath.Join(eng.LogsDir(), "ari")
	dailyPath := filepath.Join(userDir, "2026-12-21.parquet")
	batchDir := filepath.Join(userDir, "2026-12-21")

	// Round 1: flush batch 1 on today and compact into 2026-12-21.parquet.
	eng.Enqueue("ari", 0, "macbook", "hour1.example", true, "ads", "baseline", "hour1.example")
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatal(err)
	}
	if err := eng.CompactAndPrune(); err != nil {
		t.Fatalf("round 1 CompactAndPrune: %v", err)
	}
	if _, err := os.Stat(batchDir); !os.IsNotExist(err) {
		t.Fatalf("expected batchDir removed after round 1, err=%v", err)
	}

	// Round 2: new batch arrives later on the same UTC day; readable before and after compaction without duplicates.
	now = now.Add(time.Hour)
	eng.Enqueue("ari", 0, "iphone", "hour2.example", false, "", "", "")
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatal(err)
	}
	beforeRound2, err := eng.GetLogs("ari", LogFilter{})
	if err != nil || len(beforeRound2) != 2 {
		t.Fatalf("GetLogs between same-day compactions = (%d, %v), want 2", len(beforeRound2), err)
	}
	if err := eng.CompactAndPrune(); err != nil {
		t.Fatalf("round 2 CompactAndPrune: %v", err)
	}
	if _, err := os.Stat(batchDir); !os.IsNotExist(err) {
		t.Fatalf("expected batchDir removed after round 2, err=%v", err)
	}

	// Round 3: third batch arrives later on the same day and merges cleanly with rounds 1 & 2.
	now = now.Add(time.Hour)
	eng.Enqueue("ari", 0, "macbook", "hour3.example", true, "deep-work", "schedule:focus", "hour3.example")
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatal(err)
	}
	if err := eng.CompactAndPrune(); err != nil {
		t.Fatalf("round 3 CompactAndPrune: %v", err)
	}
	if _, err := os.Stat(batchDir); !os.IsNotExist(err) {
		t.Fatalf("expected batchDir removed after round 3, err=%v", err)
	}

	rows, err := parquet.ReadFile[Entry](dailyPath)
	if err != nil {
		t.Fatalf("read daily compacted file: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("daily compacted row count = %d, want 3: %+v", len(rows), rows)
	}
	if rows[0].Domain != "hour1.example" || rows[1].Domain != "hour2.example" || rows[2].Domain != "hour3.example" {
		t.Fatalf("unexpected row ordering/content after repeated compaction: %+v", rows)
	}
}

func TestEnginePureGoReadsDoNotFlushToDisk(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	eng := NewEngine(Options{
		LogsDir:       t.TempDir(),
		FlushInterval: time.Hour,
		Now:           func() time.Time { return now },
	})

	userDir := filepath.Join(eng.LogsDir(), "ari")

	// 1. Live buffered entries only (nothing on disk yet): GetLogs, GetStats, ExportParquet see them without writing files.
	eng.Enqueue("ari", 0, "macbook", "live-blocked.example", true, "ads", "baseline", "live-blocked.example")
	now = now.Add(time.Second)
	eng.Enqueue("ari", 0, "iphone", "live-ok.example", false, "", "", "")

	logs, err := eng.GetLogs("ari", LogFilter{})
	if err != nil || len(logs) != 2 {
		t.Fatalf("GetLogs live-only = (%d, %v), want 2", len(logs), err)
	}
	stats, err := eng.GetStats("ari", StatsOptions{GroupBy: "device"})
	if err != nil || stats.TotalQueries != 2 || stats.BlockedTotal != 1 {
		t.Fatalf("GetStats live-only = (%+v, %v)", stats, err)
	}
	var exportBuf bytes.Buffer
	exportedCount, err := eng.ExportParquet(t.Context(), &exportBuf, "ari", nil, nil)
	if err != nil || exportedCount != 2 {
		t.Fatalf("ExportParquet live-only = (%d, %v), want 2", exportedCount, err)
	}
	if _, err := os.Stat(userDir); !os.IsNotExist(err) {
		t.Fatalf("expected no user log dir on disk after pure-Go reads, stat err=%v", err)
	}

	// 2. Flush current entries to disk and compact, then enqueue a third live entry and re-read.
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatal(err)
	}
	if err := eng.CompactAndPrune(); err != nil {
		t.Fatal(err)
	}
	filesBefore, err := listUserParquetFiles(userDir, nil, nil)
	if err != nil || len(filesBefore) != 1 {
		t.Fatalf("filesBefore = (%v, %v), want 1 compacted file", filesBefore, err)
	}

	now = now.Add(time.Second)
	eng.Enqueue("ari", 0, "macbook", "live-after-compact.example", true, "ads", "baseline", "live-after-compact.example")

	logs, err = eng.GetLogs("ari", LogFilter{})
	if err != nil || len(logs) != 3 || logs[0].Domain != "live-after-compact.example" {
		t.Fatalf("GetLogs disk+buffer = (%+v, %v), want 3 newest-first", logs, err)
	}
	stats, err = eng.GetStats("ari", StatsOptions{GroupBy: "domain"})
	if err != nil || stats.TotalQueries != 3 || stats.BlockedTotal != 2 {
		t.Fatalf("GetStats disk+buffer = (%+v, %v)", stats, err)
	}
	exportBuf.Reset()
	exportedCount, err = eng.ExportParquet(t.Context(), &exportBuf, "ari", nil, nil)
	if err != nil || exportedCount != 3 {
		t.Fatalf("ExportParquet disk+buffer = (%d, %v), want 3", exportedCount, err)
	}

	filesAfter, err := listUserParquetFiles(userDir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(filesAfter) != len(filesBefore) || filesAfter[0] != filesBefore[0] {
		t.Fatalf("pure-Go reads created unexpected disk files: before=%v after=%v", filesBefore, filesAfter)
	}

	// 3. Stop() still drains and flushes the remaining buffered entry to disk.
	eng.Stop()
	filesFinal, err := listUserParquetFiles(userDir, nil, nil)
	if err != nil || len(filesFinal) != 2 {
		t.Fatalf("expected Stop() to flush buffered entry to disk, files=%v err=%v", filesFinal, err)
	}
}

func TestReadCompactedBatchSetPropagatesErrors(t *testing.T) {
	dir := t.TempDir()

	// Missing file and corrupt Parquet file must return errors instead of nil.
	if _, err := readCompactedBatchSet(filepath.Join(dir, "missing.parquet")); err == nil {
		t.Fatal("expected error for missing compacted file")
	}
	corrupt := filepath.Join(dir, "corrupt.parquet")
	if err := os.WriteFile(corrupt, []byte("not-parquet"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readCompactedBatchSet(corrupt); err == nil {
		t.Fatal("expected error for corrupt compacted file")
	}

	// Valid Parquet file without manifest key returns (nil, nil).
	noMeta := filepath.Join(dir, "nometa.parquet")
	if err := writeParquetAtomic(noMeta, []Entry{{TS: 1, Device: "d", Domain: "a.example"}}); err != nil {
		t.Fatal(err)
	}
	set, err := readCompactedBatchSet(noMeta)
	if err != nil || set != nil {
		t.Fatalf("readCompactedBatchSet(noMeta) = (%v, %v), want (nil, nil)", set, err)
	}
}

func TestSnapshotDrainNotifiesWorkerAtMaxBatchSize(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	logsDir := t.TempDir()
	eng := NewEngine(Options{
		LogsDir:             logsDir,
		FlushInterval:       time.Hour,
		MaintenanceInterval: time.Hour,
		MaxBatchSize:        2,
		Now:                 func() time.Time { return now },
	})

	// Enqueue MaxBatchSize entries and drain them via GetLogs before Start().
	eng.Enqueue("ari", 0, "iphone", "one.example", false, "", "", "")
	eng.Enqueue("ari", 0, "iphone", "two.example", true, "ads", "baseline", "two.example")
	logs, err := eng.GetLogs("ari", LogFilter{})
	if err != nil || len(logs) != 2 {
		t.Fatalf("GetLogs = (%d, %v), want 2", len(logs), err)
	}

	userDir := filepath.Join(logsDir, "ari")
	files, err := listUserParquetFiles(userDir, nil, nil)
	if err != nil || len(files) != 0 {
		t.Fatalf("expected 0 files before worker starts, got (%v, %v)", files, err)
	}

	// Starting the worker must consume the queued flushNotifyCh signal and persist the batch.
	eng.Start(t.Context())
	defer eng.Stop()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		files, err = listUserParquetFiles(userDir, nil, nil)
		if err == nil && len(files) == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("worker did not flush full buffer after snapshot drain, files=%v err=%v", files, err)
}

func TestEngineAccountGenerationPreventsUsernameReuseLeak(t *testing.T) {
	var liveGen atomic.Uint64
	liveGen.Store(1)

	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	logsDir := t.TempDir()
	eng := NewEngine(Options{
		LogsDir:       logsDir,
		FlushInterval: time.Hour,
		UserExists:    func(u string) bool { return u == "ari" && liveGen.Load() != 0 },
		UserAccountGen: func(u string) uint64 {
			if u != "ari" {
				return 0
			}
			return liveGen.Load()
		},
		Now: func() time.Time { return now },
	})

	// 1. Account 1 (gen=1) logs an entry and is then deleted.
	eng.Enqueue("ari", 1, "old-mac", "gen1-before-delete.example", true, "ads", "baseline", "ads.example")
	liveGen.Store(0)
	if err := eng.DeleteUserLogs("ari"); err != nil {
		t.Fatalf("DeleteUserLogs: %v", err)
	}

	// Late in-flight resolver holding Account 1's snapshot enqueues after delete and after reuse.
	eng.Enqueue("ari", 1, "old-mac", "gen1-late-after-delete.example", true, "ads", "baseline", "ads.example")

	// Account 2 registers the same username (gen=2).
	liveGen.Store(2)
	eng.Enqueue("ari", 1, "old-mac", "gen1-late-after-reuse.example", false, "", "", "")

	// None of Account 1's late entries may appear in GetLogs, GetStats, ExportParquet, or on disk.
	gotLogs, err := eng.GetLogs("ari", LogFilter{})
	if err != nil || len(gotLogs) != 0 {
		t.Fatalf("GetLogs after reuse = (%+v, %v), want empty", gotLogs, err)
	}
	gotStats, err := eng.GetStats("ari", StatsOptions{GroupBy: "domain"})
	if err != nil || gotStats.TotalQueries != 0 {
		t.Fatalf("GetStats after reuse = (%+v, %v), want 0 total", gotStats, err)
	}
	var exportBuf bytes.Buffer
	exported, err := eng.ExportParquet(t.Context(), &exportBuf, "ari", nil, nil)
	if err != nil || exported != 0 {
		t.Fatalf("ExportParquet after reuse = (%d, %v), want 0", exported, err)
	}
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatalf("FlushUser: %v", err)
	}
	if _, err := os.Stat(filepath.Join(logsDir, "ari")); !os.IsNotExist(err) {
		t.Fatalf("expected logs/ari absent when only stale gen1 events arrived, err=%v", err)
	}

	// 2. Even if an older-generation entry is already buffered in RAM when the username is reused,
	// snapshot/read/export/flush must filter it out and only expose/persist the active generation.
	liveGen.Store(2)
	eng.Enqueue("ari", 2, "gen2-mac", "gen2-buffered.example", false, "", "", "")
	if logs, err := eng.GetLogs("ari", LogFilter{}); err != nil || len(logs) != 1 {
		t.Fatalf("seed gen2 buffer: (%+v, %v)", logs, err)
	}

	// Advance directly to gen=3 without calling DeleteUserLogs to test in-buffer generation filtering.
	liveGen.Store(3)
	eng.Enqueue("ari", 3, "gen3-phone", "gen3-fresh.example", true, "ads", "baseline", "ads.example")

	gotLogs, err = eng.GetLogs("ari", LogFilter{})
	if err != nil || len(gotLogs) != 1 || gotLogs[0].Domain != "gen3-fresh.example" {
		t.Fatalf("GetLogs(gen3) = (%+v, %v), want only gen3-fresh.example", gotLogs, err)
	}
	gotStats, err = eng.GetStats("ari", StatsOptions{GroupBy: "domain"})
	if err != nil || gotStats.TotalQueries != 1 || len(gotStats.Buckets) != 1 || gotStats.Buckets[0].Key != "gen3-fresh.example" {
		t.Fatalf("GetStats(gen3) = (%+v, %v), want only gen3-fresh.example", gotStats, err)
	}
	exportBuf.Reset()
	exported, err = eng.ExportParquet(t.Context(), &exportBuf, "ari", nil, nil)
	if err != nil || exported != 1 {
		t.Fatalf("ExportParquet(gen3) = (%d, %v), want 1", exported, err)
	}
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatalf("FlushUser(gen3): %v", err)
	}
	// Verify disk files contain only gen3-fresh.example (not gen2-buffered.example).
	files, err := listUserParquetFiles(filepath.Join(logsDir, "ari"), nil, nil)
	if err != nil || len(files) != 1 {
		t.Fatalf("listUserParquetFiles = (%v, %v), want 1 file", files, err)
	}
	diskRows, err := readParquetEntries(files[0])
	if err != nil || len(diskRows) != 1 || diskRows[0].Domain != "gen3-fresh.example" {
		t.Fatalf("diskRows = (%+v, %v), want only gen3-fresh.example", diskRows, err)
	}
}

package querylog

import (
	"bytes"
	"context"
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
		tiny.Enqueue("ari", "macbook", "example.com", false)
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
		eng.Enqueue("ari", "iphone", "tracker.example", i%2 == 0)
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

	// Freshly enqueued entries become immediately visible via GetLogs (which calls FlushUser).
	eng.Enqueue("ari", "macbook", "ads.example", true)
	eng.Enqueue("ari", "macbook", "docs.example", false)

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
	eng.Enqueue("ari", "macbook", "after-delete.example", true)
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
	eng.Enqueue("ari", "macbook", "old.example", true)
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatal(err)
	}

	// Day 2 (2026-12-20): 2 separate batch files (will be compacted into 2026-12-20.parquet).
	setNow(time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC))
	eng.Enqueue("ari", "macbook", "day2-a.example", true)
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatal(err)
	}
	setNow(time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC))
	eng.Enqueue("ari", "iphone", "day2-b.example", false)
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatal(err)
	}

	// Today (2026-12-21): live batch folder (must NOT be compacted yet).
	setNow(time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC))
	eng.Enqueue("ari", "iphone", "today.example", false)
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatal(err)
	}

	// First test with retention=0 (unlimited): 2026-12-16 compacted and kept, 2026-12-20 compacted, 2026-12-21 untouched.
	retention = 0
	if err := eng.CompactAndPrune(); err != nil {
		t.Fatalf("CompactAndPrune unlimited: %v", err)
	}
	userDir := filepath.Join(eng.LogsDir(), "ari")
	if _, err := os.Stat(filepath.Join(userDir, "2026-12-16.parquet")); err != nil {
		t.Fatalf("expected 2026-12-16.parquet retained when retention=0: %v", err)
	}
	if _, err := os.Stat(filepath.Join(userDir, "2026-12-20.parquet")); err != nil {
		t.Fatalf("expected 2026-12-20.parquet compacted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(userDir, "2026-12-20")); !os.IsNotExist(err) {
		t.Fatalf("expected 2026-12-20 batch dir removed after compaction, err=%v", err)
	}
	if info, err := os.Stat(filepath.Join(userDir, "2026-12-21")); err != nil || !info.IsDir() {
		t.Fatalf("expected today's 2026-12-21 batch dir untouched, err=%v", err)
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
	eng.Enqueue("ari", "macbook", "ads.example.com", true)
	eng.Enqueue("ari", "macbook", "ads.example.com", true)
	if err := eng.FlushUser("ari"); err != nil {
		t.Fatal(err)
	}

	now = time.Date(2026, 12, 21, 10, 15, 0, 0, time.UTC)
	if err := eng.CompactAndPrune(); err != nil {
		t.Fatal(err)
	}
	eng.Enqueue("ari", "iphone", "news.example.com", false)
	eng.Enqueue("ari", "iphone", "tracker.ads.net", true)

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
	count, err := eng.ExportParquet(&buf, "ari", nil, nil)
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
					eng.Enqueue("ari", "macbook", "example.com", false)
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

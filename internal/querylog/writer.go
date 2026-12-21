// Package querylog implements blkhole's Pure-Go Parquet query log storage engine,
// non-blocking DNS write batching, daily compaction, retention pruning, and readers.
package querylog

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/parquet-go/parquet-go"
)

const (
	// DefaultFlushInterval controls how frequently pending per-user batches flush to disk.
	DefaultFlushInterval = 30 * time.Second
	// DefaultMaxBatchSize triggers an immediate flush when a user accumulates this many entries.
	DefaultMaxBatchSize = 500
	// DefaultQueueSize bounds the non-blocking channel between DNS resolution and the writer.
	DefaultQueueSize = 8192
	// DefaultMaintenanceInterval controls periodic background compaction and retention sweeps.
	DefaultMaintenanceInterval = time.Hour
)

// Entry is the Parquet row schema stored per DNS query.
// Column names match the DuckDB logs view schema (ts, device, domain, blocked).
type Entry struct {
	TS      int64  `parquet:"ts" json:"ts"`
	Device  string `parquet:"device" json:"device"`
	Domain  string `parquet:"domain" json:"domain"`
	Blocked bool   `parquet:"blocked" json:"blocked"`
}

// Options configures the Parquet query log Engine.
type Options struct {
	LogsDir             string
	FlushInterval       time.Duration
	MaxBatchSize        int
	QueueSize           int
	MaintenanceInterval time.Duration
	UserExists          func(username string) bool
	RetentionDays       func() int
	UserTimezone        func(username string) string
	Now                 func() time.Time
}

type queuedEvent struct {
	username string
	entry    Entry
}

// Engine buffers DNS query events off the resolver hotpath, writes atomic
// Parquet batches per user, compacts completed days, enforces retention, and
// serves Pure-Go log/stats queries and Parquet exports.
type Engine struct {
	logsDir             string
	flushInterval       time.Duration
	maxBatchSize        int
	maintenanceInterval time.Duration
	userExists          func(string) bool
	retentionDays       func() int
	userTimezone        func(string) string
	now                 func() time.Time

	ch      chan queuedEvent
	dropped atomic.Int64

	bufMu   sync.Mutex
	buffers map[string][]Entry

	userLocksMu sync.Mutex
	userLocks   map[string]*sync.Mutex

	lastNano atomic.Int64

	lifecycleMu sync.Mutex
	started     bool
	stopCh      chan struct{}
	doneCh      chan struct{}
}

// NewEngine creates a configured Parquet query log Engine.
func NewEngine(opts Options) *Engine {
	if opts.FlushInterval <= 0 {
		opts.FlushInterval = DefaultFlushInterval
	}
	if opts.MaxBatchSize <= 0 {
		opts.MaxBatchSize = DefaultMaxBatchSize
	}
	if opts.QueueSize <= 0 {
		opts.QueueSize = DefaultQueueSize
	}
	if opts.MaintenanceInterval <= 0 {
		opts.MaintenanceInterval = DefaultMaintenanceInterval
	}
	if opts.UserExists == nil {
		opts.UserExists = func(string) bool { return true }
	}
	if opts.RetentionDays == nil {
		opts.RetentionDays = func() int { return 90 }
	}
	if opts.UserTimezone == nil {
		opts.UserTimezone = func(string) string { return "UTC" }
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}

	return &Engine{
		logsDir:             opts.LogsDir,
		flushInterval:       opts.FlushInterval,
		maxBatchSize:        opts.MaxBatchSize,
		maintenanceInterval: opts.MaintenanceInterval,
		userExists:          opts.UserExists,
		retentionDays:       opts.RetentionDays,
		userTimezone:        opts.UserTimezone,
		now:                 opts.Now,
		ch:                  make(chan queuedEvent, opts.QueueSize),
		buffers:             make(map[string][]Entry),
		userLocks:           make(map[string]*sync.Mutex),
	}
}

// LogsDir returns the root directory containing per-user Parquet logs.
func (e *Engine) LogsDir() string { return e.logsDir }

// DroppedCount returns the number of DNS query log events dropped because the
// non-blocking queue was full under burst traffic.
func (e *Engine) DroppedCount() int64 { return e.dropped.Load() }

// Enqueue submits a DNS query log event without ever blocking the caller.
// Implements services.QueryLogSink.
func (e *Engine) Enqueue(username, device, domain string, blocked bool) {
	if username == "" || domain == "" {
		return
	}
	ev := queuedEvent{
		username: username,
		entry: Entry{
			TS:      e.now().Unix(),
			Device:  device,
			Domain:  domain,
			Blocked: blocked,
		},
	}
	select {
	case e.ch <- ev:
	default:
		e.dropped.Add(1)
	}
}

// Start launches the background batching, periodic flush, and maintenance worker.
func (e *Engine) Start(ctx context.Context) {
	e.lifecycleMu.Lock()
	if e.started {
		e.lifecycleMu.Unlock()
		return
	}
	e.started = true
	e.stopCh = make(chan struct{})
	e.doneCh = make(chan struct{})
	stopCh := e.stopCh
	doneCh := e.doneCh
	e.lifecycleMu.Unlock()

	go e.run(ctx, stopCh, doneCh)
}

// Stop signals the background worker to drain all queued entries, flush every
// user's pending batch to Parquet, and waits until flushing completes.
func (e *Engine) Stop() {
	e.lifecycleMu.Lock()
	if !e.started {
		e.lifecycleMu.Unlock()
		// Even if Start was never called, drain and flush any buffered entries cleanly.
		_ = e.FlushAll()
		return
	}
	stopCh := e.stopCh
	doneCh := e.doneCh
	e.started = false
	close(stopCh)
	e.lifecycleMu.Unlock()

	<-doneCh
}

// run drives background event ingestion, periodic flushes, and daily maintenance.
func (e *Engine) run(ctx context.Context, stopCh <-chan struct{}, doneCh chan<- struct{}) {
	defer close(doneCh)

	flushTicker := time.NewTicker(e.flushInterval)
	defer flushTicker.Stop()

	maintTicker := time.NewTicker(e.maintenanceInterval)
	defer maintTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			if err := e.FlushAll(); err != nil {
				log.Printf("querylog: final flush error: %v", err)
			}
			return
		case <-stopCh:
			if err := e.FlushAll(); err != nil {
				log.Printf("querylog: shutdown flush error: %v", err)
			}
			return
		case ev := <-e.ch:
			// Append incoming event and flush immediately once this user hits MaxBatchSize.
			shouldFlush := false
			e.bufMu.Lock()
			e.buffers[ev.username] = append(e.buffers[ev.username], ev.entry)
			if len(e.buffers[ev.username]) >= e.maxBatchSize {
				shouldFlush = true
			}
			e.bufMu.Unlock()

			if shouldFlush {
				if err := e.FlushUser(ev.username); err != nil {
					log.Printf("querylog: batch flush for %q failed: %v", ev.username, err)
				}
			}
		case <-flushTicker.C:
			if err := e.FlushAll(); err != nil {
				log.Printf("querylog: periodic flush error: %v", err)
			}
		case <-maintTicker.C:
			if err := e.CompactAndPrune(); err != nil {
				log.Printf("querylog: maintenance error: %v", err)
			}
		}
	}
}

// FlushUser drains currently queued events and synchronously flushes any
// pending batch for username to atomic Parquet files on disk.
func (e *Engine) FlushUser(username string) error {
	if username == "" {
		return nil
	}

	// Drain queued events into per-user maps, then detach only this user's slice.
	e.bufMu.Lock()
	e.drainQueueLocked()
	entries := e.buffers[username]
	delete(e.buffers, username)
	e.bufMu.Unlock()

	if len(entries) == 0 {
		return nil
	}
	return e.writeUserBatch(username, entries)
}

// FlushAll drains the queue and flushes pending batches for all users.
func (e *Engine) FlushAll() error {
	e.bufMu.Lock()
	e.drainQueueLocked()
	pending := e.buffers
	e.buffers = make(map[string][]Entry)
	e.bufMu.Unlock()

	var firstErr error
	for username, entries := range pending {
		if len(entries) == 0 {
			continue
		}
		if err := e.writeUserBatch(username, entries); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// DeleteUserLogs discards any buffered entries for username and removes
// logs/<username>/ atomically under that user's log lock.
func (e *Engine) DeleteUserLogs(username string) error {
	if username == "" {
		return nil
	}

	userMu := e.userLock(username)
	userMu.Lock()
	defer userMu.Unlock()

	// Drain already-queued entries so none remain in the channel for this user, then drop them.
	e.bufMu.Lock()
	e.drainQueueLocked()
	delete(e.buffers, username)
	e.bufMu.Unlock()

	return os.RemoveAll(filepath.Join(e.logsDir, username))
}

// drainQueueLocked moves all currently buffered channel items into e.buffers.
// Caller must hold e.bufMu.
func (e *Engine) drainQueueLocked() {
	for {
		select {
		case ev := <-e.ch:
			e.buffers[ev.username] = append(e.buffers[ev.username], ev.entry)
		default:
			return
		}
	}
}

// writeUserBatch persists entries for username grouped by UTC calendar day into
// atomic Parquet batch files under logs/<username>/YYYY-MM-DD/<unix_nano>.parquet.
func (e *Engine) writeUserBatch(username string, entries []Entry) error {
	userMu := e.userLock(username)
	userMu.Lock()
	defer userMu.Unlock()

	// Never recreate log directories for users that have already been deleted.
	if !e.userExists(username) {
		return nil
	}

	// Group rows by UTC date so each file lives in the matching YYYY-MM-DD folder.
	byDay := make(map[string][]Entry)
	for _, entry := range entries {
		day := time.Unix(entry.TS, 0).UTC().Format("2006-01-02")
		byDay[day] = append(byDay[day], entry)
	}

	for day, dayEntries := range byDay {
		filename := fmt.Sprintf("%d.parquet", e.nextNano())
		targetPath := filepath.Join(e.logsDir, username, day, filename)
		if err := writeParquetAtomic(targetPath, dayEntries); err != nil {
			return fmt.Errorf("write query log batch %q: %w", targetPath, err)
		}
	}
	return nil
}

// userLock returns the dedicated mutex serializing disk operations for username.
func (e *Engine) userLock(username string) *sync.Mutex {
	e.userLocksMu.Lock()
	defer e.userLocksMu.Unlock()
	mu, ok := e.userLocks[username]
	if !ok {
		mu = &sync.Mutex{}
		e.userLocks[username] = mu
	}
	return mu
}

// nextNano returns a strictly monotonically increasing nanosecond timestamp so
// rapid consecutive flushes (or frozen clocks in tests) never collide on filenames.
func (e *Engine) nextNano() int64 {
	nowNano := e.now().UnixNano()
	for {
		prev := e.lastNano.Load()
		next := nowNano
		if next <= prev {
			next = prev + 1
		}
		if e.lastNano.CompareAndSwap(prev, next) {
			return next
		}
	}
}

// writeParquetAtomic writes entries as a ZSTD-compressed Parquet file via
// temp-file + fsync + os.Rename so readers never observe partial files.
func writeParquetAtomic(targetPath string, entries []Entry) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create directory %q: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".blkhole-*.parquet.tmp")
	if err != nil {
		return fmt.Errorf("create temp parquet file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp parquet file: %w", err)
	}

	// Write rows using ZSTD compression and flush Parquet footer before fsync.
	pw := parquet.NewGenericWriter[Entry](tmp, parquet.Compression(&parquet.Zstd))
	if len(entries) > 0 {
		if _, err := pw.Write(entries); err != nil {
			_ = pw.Close()
			_ = tmp.Close()
			return fmt.Errorf("write parquet rows: %w", err)
		}
	}
	if err := pw.Close(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("close parquet writer: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync parquet file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp parquet file: %w", err)
	}

	if err := os.Rename(tmpPath, targetPath); err != nil {
		return fmt.Errorf("rename parquet file: %w", err)
	}
	cleanup = false
	return nil
}

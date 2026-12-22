// Package querylog implements blkhole's Pure-Go Parquet query log storage engine,
// non-blocking DNS write batching, daily compaction, retention pruning, and readers.
package querylog

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	DuckDBPath          string
	SQLTimeout          time.Duration
	MaxConcurrentSQL    int
	UserExists          func(username string) bool
	RetentionDays       func() int
	UserTimezone        func(username string) string
	Now                 func() time.Time
}

type queuedEvent struct {
	username string
	gen      uint64
	entry    Entry
}

// userLogState serializes disk operations and tracks clear/acceptance
// generations for a single user without ever blocking DNS Enqueue calls.
type userLogState struct {
	mu        sync.Mutex
	clearGen  atomic.Uint64
	accepted  atomic.Uint64
	processed atomic.Uint64
}

// Engine buffers DNS query events off the resolver hotpath, writes atomic
// Parquet batches per user, compacts completed days, enforces retention, and
// serves Pure-Go log/stats queries and Parquet exports.
//
// Lock ordering invariant (strictly acyclic):
//   - userLocksMu and enqMu are leaf locks (never acquire another lock).
//   - userLogState.mu -> bufMu (never reversed).
type Engine struct {
	logsDir             string
	flushInterval       time.Duration
	maxBatchSize        int
	maintenanceInterval time.Duration
	duckDBPath          string
	sqlTimeout          time.Duration
	sqlSem              chan struct{}
	userExists          func(string) bool
	retentionDays       func() int
	userTimezone        func(string) string
	now                 func() time.Time

	enqMu   sync.Mutex
	ch      chan queuedEvent
	dropped atomic.Int64

	bufMu   sync.Mutex
	buffers map[string][]Entry

	userLocksMu sync.RWMutex
	userStates  map[string]*userLogState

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
	if opts.SQLTimeout <= 0 {
		opts.SQLTimeout = DefaultSQLTimeout
	}
	if opts.MaxConcurrentSQL <= 0 {
		opts.MaxConcurrentSQL = DefaultMaxConcurrentSQL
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
		duckDBPath:          opts.DuckDBPath,
		sqlTimeout:          opts.SQLTimeout,
		sqlSem:              make(chan struct{}, opts.MaxConcurrentSQL),
		userExists:          opts.UserExists,
		retentionDays:       opts.RetentionDays,
		userTimezone:        opts.UserTimezone,
		now:                 opts.Now,
		ch:                  make(chan queuedEvent, opts.QueueSize),
		buffers:             make(map[string][]Entry),
		userStates:          make(map[string]*userLogState),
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
	us := e.userState(username)

	// Guard the non-blocking send + accepted counter with enqMu so accepted
	// never trails behind a channel item observed by the worker.
	e.enqMu.Lock()
	ev := queuedEvent{
		username: username,
		gen:      us.clearGen.Load(),
		entry: Entry{
			TS:      e.now().Unix(),
			Device:  device,
			Domain:  domain,
			Blocked: blocked,
		},
	}
	select {
	case e.ch <- ev:
		us.accepted.Add(1)
	default:
		e.dropped.Add(1)
	}
	e.enqMu.Unlock()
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
			// Append incoming event (unless invalidated by a newer DeleteUserLogs)
			// and flush immediately once this user hits MaxBatchSize.
			shouldFlush := false
			e.bufMu.Lock()
			e.bufferEventLocked(ev)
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

// FlushUser waits for all events accepted for username prior to entry, drains
// queued events, and synchronously flushes username's pending batch to Parquet
// while holding username's disk lock so neither DeleteUserLogs nor readers can
// race with a detached batch.
func (e *Engine) FlushUser(username string) error {
	if username == "" {
		return nil
	}

	us := e.userState(username)
	us.mu.Lock()
	defer us.mu.Unlock()

	return e.flushUserLocked(username, us)
}

// flushUserLocked drains accepted events for username and persists them while
// the caller holds us.mu. Any unwritten day batches on write failure are
// retained in e.buffers for retry on the next flush.
func (e *Engine) flushUserLocked(username string, us *userLogState) error {
	// Wait until every event accepted before this call has moved from e.ch
	// (including any event popped by run()) into e.buffers.
	e.waitAndDrainUser(us)

	e.bufMu.Lock()
	startGen := us.clearGen.Load()
	entries := e.buffers[username]
	delete(e.buffers, username)
	e.bufMu.Unlock()

	if len(entries) == 0 {
		return nil
	}

	unwritten, err := e.writeUserBatchLocked(username, entries)
	if len(unwritten) > 0 {
		// Re-queue only unwritten day entries (bounded to prevent unbounded growth
		// on persistent disk errors) unless DeleteUserLogs invalidated this generation.
		e.bufMu.Lock()
		if us.clearGen.Load() == startGen {
			combined := append(unwritten, e.buffers[username]...)
			maxRetain := max(e.maxBatchSize*4, 2000)
			if len(combined) > maxRetain {
				combined = combined[len(combined)-maxRetain:]
			}
			e.buffers[username] = combined
		}
		e.bufMu.Unlock()
	}
	return err
}

// FlushAll drains the queue and flushes pending batches for every user,
// acquiring each user's disk lock before detaching their buffer so concurrent
// DeleteUserLogs or readers never observe detached in-flight batches.
func (e *Engine) FlushAll() error {
	// Snapshot all known users and drain any currently queued channel items first.
	e.bufMu.Lock()
	e.drainQueueLocked()
	users := make([]string, 0, len(e.buffers))
	for username, entries := range e.buffers {
		if len(entries) > 0 {
			users = append(users, username)
		}
	}
	e.bufMu.Unlock()

	// Also include any user that has accepted events currently in flight in run().
	e.userLocksMu.RLock()
	for username, us := range e.userStates {
		if us.accepted.Load() > us.processed.Load() && !slices.Contains(users, username) {
			users = append(users, username)
		}
	}
	e.userLocksMu.RUnlock()

	slices.Sort(users)

	var firstErr error
	for _, username := range users {
		if err := e.FlushUser(username); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// DeleteUserLogs invalidates all queued, in-flight, and buffered entries for
// username and removes logs/<username>/ atomically under that user's log lock.
func (e *Engine) DeleteUserLogs(username string) error {
	if username == "" {
		return nil
	}

	us := e.userState(username)
	us.mu.Lock()
	defer us.mu.Unlock()

	// Advance clearGen BEFORE draining so any event accepted prior to this call
	// (including one currently popped by run() before bufMu.Lock) is discarded.
	us.clearGen.Add(1)
	e.waitAndDrainUser(us)

	e.bufMu.Lock()
	delete(e.buffers, username)
	e.bufMu.Unlock()

	return os.RemoveAll(filepath.Join(e.logsDir, username))
}

// waitAndDrainUser drains e.ch under bufMu and yields briefly until every event
// accepted for us prior to entry has been processed (either buffered or discarded).
func (e *Engine) waitAndDrainUser(us *userLogState) {
	target := us.accepted.Load()
	for {
		e.bufMu.Lock()
		e.drainQueueLocked()
		e.bufMu.Unlock()

		if us.processed.Load() >= target {
			return
		}
		runtime.Gosched()
	}
}

// bufferEventLocked appends ev to e.buffers if its clear generation is still
// current, and advances the user's processed sequence counter.
// Caller must hold e.bufMu.
func (e *Engine) bufferEventLocked(ev queuedEvent) {
	us := e.userState(ev.username)
	if ev.gen == us.clearGen.Load() {
		e.buffers[ev.username] = append(e.buffers[ev.username], ev.entry)
	}
	us.processed.Add(1)
}

// drainQueueLocked moves all currently buffered channel items into e.buffers.
// Caller must hold e.bufMu.
func (e *Engine) drainQueueLocked() {
	for {
		select {
		case ev := <-e.ch:
			e.bufferEventLocked(ev)
		default:
			return
		}
	}
}

// writeUserBatchLocked persists entries for username grouped by UTC calendar day
// into atomic Parquet batch files under logs/<username>/YYYY-MM-DD/<unix_nano>.parquet.
// Caller must hold us.mu. Returns any entries belonging to days whose write failed
// so callers can retain only unwritten entries without duplicating successful days.
func (e *Engine) writeUserBatchLocked(username string, entries []Entry) ([]Entry, error) {
	// Never recreate log directories for users that have already been deleted.
	if !e.userExists(username) {
		return nil, nil
	}

	// Group rows by UTC date so each file lives in the matching YYYY-MM-DD folder.
	byDay := make(map[string][]Entry)
	for _, entry := range entries {
		day := time.Unix(entry.TS, 0).UTC().Format("2006-01-02")
		byDay[day] = append(byDay[day], entry)
	}
	days := make([]string, 0, len(byDay))
	for day := range byDay {
		days = append(days, day)
	}
	slices.Sort(days)

	var (
		unwritten []Entry
		firstErr  error
	)
	for _, day := range days {
		dayEntries := byDay[day]
		filename := fmt.Sprintf("%d.parquet", e.nextNano())
		targetPath := filepath.Join(e.logsDir, username, day, filename)
		if err := writeParquetAtomic(targetPath, dayEntries); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("write query log batch %q: %w", targetPath, err)
			}
			unwritten = append(unwritten, dayEntries...)
		}
	}
	return unwritten, firstErr
}

// userState returns the per-user synchronization and generation state for username.
func (e *Engine) userState(username string) *userLogState {
	e.userLocksMu.RLock()
	us, ok := e.userStates[username]
	e.userLocksMu.RUnlock()
	if ok {
		return us
	}

	e.userLocksMu.Lock()
	defer e.userLocksMu.Unlock()
	if us, ok = e.userStates[username]; ok {
		return us
	}
	us = &userLogState{}
	e.userStates[username] = us
	return us
}

// userLock returns the dedicated mutex serializing disk operations for username.
func (e *Engine) userLock(username string) *sync.Mutex {
	return &e.userState(username).mu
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
func writeParquetAtomic(targetPath string, entries []Entry, extraOpts ...parquet.WriterOption) error {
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
	writerOpts := make([]parquet.WriterOption, 0, 1+len(extraOpts))
	writerOpts = append(writerOpts, parquet.Compression(&parquet.Zstd))
	writerOpts = append(writerOpts, extraOpts...)

	pw := parquet.NewGenericWriter[Entry](tmp, writerOpts...)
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

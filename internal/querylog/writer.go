// Package querylog implements Parquet query log batching, compaction, retention, and readers.
package querylog

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/parquet-go/parquet-go"
)

const (
	// DefaultFlushInterval controls how frequently pending per-user batches flush to disk.
	DefaultFlushInterval = 5 * time.Minute
	// DefaultMaxBatchSize triggers an immediate flush when a user accumulates this many entries.
	DefaultMaxBatchSize = 500
	// DefaultQueueSize bounds the non-blocking channel between DNS resolution and the writer.
	DefaultQueueSize = 8192
	// DefaultMaintenanceInterval controls periodic background compaction and retention sweeps.
	DefaultMaintenanceInterval = time.Hour
)

// Entry is the Parquet row schema stored per DNS query (matches DuckDB logs view).
type Entry struct {
	TS      int64  `parquet:"ts" json:"ts"`
	Device  string `parquet:"device" json:"device"`
	Domain  string `parquet:"domain" json:"domain"`
	Blocked bool   `parquet:"blocked" json:"blocked"`
	List    string `parquet:"list,optional" json:"list,omitempty"`
	Source  string `parquet:"source,optional" json:"source,omitempty"`
	Rule    string `parquet:"rule,optional" json:"rule,omitempty"`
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
	UserAccountGen      func(username string) uint64
	RetentionDays       func() int
	UserTimezone        func(username string) string
	Now                 func() time.Time
}

type queuedEvent struct {
	username   string
	gen        uint64
	accountGen uint64
	entry      Entry
}

type bufferedEntry struct {
	accountGen uint64
	entry      Entry
}

// userLogState serializes disk operations and tracks clear generations for one user.
type userLogState struct {
	mu        sync.Mutex
	clearGen  atomic.Uint64
	accepted  atomic.Uint64
	processed atomic.Uint64
}

// Engine buffers DNS queries off the hotpath, writes Parquet batches, and serves log queries.
// Lock order: userLogState.mu -> bufMu; userLocksMu and enqMu are leaf locks.
type Engine struct {
	logsDir             string
	flushInterval       time.Duration
	maxBatchSize        int
	maintenanceInterval time.Duration
	duckDBPath          string
	sqlTimeout          time.Duration
	sqlSem              chan struct{}
	userExists          func(string) bool
	userAccountGen      func(string) uint64
	retentionDays       func() int
	userTimezone        func(string) string
	now                 func() time.Time

	enqMu         sync.Mutex
	ch            chan queuedEvent
	flushNotifyCh chan struct{}
	dropped       atomic.Int64

	bufMu   sync.Mutex
	buffers map[string][]bufferedEntry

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
		userAccountGen:      opts.UserAccountGen,
		retentionDays:       opts.RetentionDays,
		userTimezone:        opts.UserTimezone,
		now:                 opts.Now,
		ch:                  make(chan queuedEvent, opts.QueueSize),
		flushNotifyCh:       make(chan struct{}, 1),
		buffers:             make(map[string][]bufferedEntry),
		userStates:          make(map[string]*userLogState),
	}
}

// LogsDir returns the root directory containing per-user Parquet logs.
func (e *Engine) LogsDir() string { return e.logsDir }

// DroppedCount returns the number of events dropped when the queue was full.
func (e *Engine) DroppedCount() int64 { return e.dropped.Load() }

// accountGenMatches reports whether accountGen matches the active account instance for username.
// An accountGen of 0 or unset UserAccountGen disables generation checks for standalone tests.
func (e *Engine) accountGenMatches(username string, accountGen uint64) bool {
	if accountGen == 0 || e.userAccountGen == nil {
		return true
	}
	return e.userAccountGen(username) == accountGen
}

// Enqueue submits a query log event without blocking (implements services.QueryLogSink).
func (e *Engine) Enqueue(username string, accountGen uint64, device, domain string, blocked bool, list, source, rule string) {
	if username == "" || domain == "" {
		return
	}
	if !e.accountGenMatches(username, accountGen) {
		return
	}
	us := e.userState(username)

	// Serialize send + accepted increment so accepted never trails queued items.
	e.enqMu.Lock()
	ev := queuedEvent{
		username:   username,
		gen:        us.clearGen.Load(),
		accountGen: accountGen,
		entry: Entry{
			TS:      e.now().Unix(),
			Device:  device,
			Domain:  domain,
			Blocked: blocked,
			List:    list,
			Source:  source,
			Rule:    rule,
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

// Stop drains queued entries, flushes all users to Parquet, and waits for shutdown.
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

// run drives background event ingestion and periodic flushes while running maintenance in a
// separate goroutine so hourly compaction never stalls channel ingestion for other accounts.
func (e *Engine) run(ctx context.Context, stopCh <-chan struct{}, doneCh chan<- struct{}) {
	defer close(doneCh)

	maintDone := make(chan struct{})
	go func() {
		defer close(maintDone)
		maintTicker := time.NewTicker(e.maintenanceInterval)
		defer maintTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopCh:
				return
			case <-maintTicker.C:
				if err := e.CompactAndPrune(); err != nil {
					log.Printf("querylog: maintenance error: %v", err)
				}
			}
		}
	}()
	defer func() { <-maintDone }()

	flushTicker := time.NewTicker(e.flushInterval)
	defer flushTicker.Stop()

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
			// Buffer incoming event and flush if user reaches MaxBatchSize.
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
		case <-e.flushNotifyCh:
			e.flushFullBuffers()
		case <-flushTicker.C:
			if err := e.FlushAll(); err != nil {
				log.Printf("querylog: periodic flush error: %v", err)
			}
		}
	}
}

// flushFullBuffers flushes any user whose in-memory buffer has reached maxBatchSize.
func (e *Engine) flushFullBuffers() {
	var ready []string
	e.bufMu.Lock()
	for username, entries := range e.buffers {
		if len(entries) >= e.maxBatchSize {
			ready = append(ready, username)
		}
	}
	e.bufMu.Unlock()

	for _, username := range ready {
		if err := e.FlushUser(username); err != nil {
			log.Printf("querylog: batch flush for %q failed: %v", username, err)
		}
	}
}

// FlushUser drains and persists pending entries for username under its disk lock.
func (e *Engine) FlushUser(username string) error {
	if username == "" {
		return nil
	}

	us := e.userState(username)
	us.mu.Lock()
	defer us.mu.Unlock()

	return e.flushUserIfPendingLocked(username, us)
}

// snapshotUserBufferLocked drains accepted channel events and returns a copy of
// live buffered entries without writing to disk (caller holds us.mu).
func (e *Engine) snapshotUserBufferLocked(username string, us *userLogState) []Entry {
	if username == "" {
		return nil
	}
	e.waitAndDrainUser(us)

	e.bufMu.Lock()
	raw := slices.Clone(e.buffers[username])
	shouldNotify := len(raw) >= e.maxBatchSize
	e.bufMu.Unlock()

	if shouldNotify {
		select {
		case e.flushNotifyCh <- struct{}{}:
		default:
		}
	}
	return e.filterLiveEntries(username, raw)
}

// filterLiveEntries drops buffered entries belonging to a superseded or deleted account generation.
func (e *Engine) filterLiveEntries(username string, raw []bufferedEntry) []Entry {
	if len(raw) == 0 {
		return nil
	}
	var liveGen uint64
	if e.userAccountGen != nil {
		liveGen = e.userAccountGen(username)
	}
	out := make([]Entry, 0, len(raw))
	for _, be := range raw {
		if be.accountGen != 0 && e.userAccountGen != nil && be.accountGen != liveGen {
			continue
		}
		out = append(out, be.entry)
	}
	return out
}

// flushUserIfPendingLocked drains accepted events and writes a batch file to disk
// only when pending buffered entries exist (caller holds us.mu).
func (e *Engine) flushUserIfPendingLocked(username string, us *userLogState) error {
	if username == "" {
		return nil
	}
	// Wait until all previously accepted events for this user are drained into e.buffers.
	e.waitAndDrainUser(us)

	e.bufMu.Lock()
	entries := e.buffers[username]
	if len(entries) == 0 {
		e.bufMu.Unlock()
		return nil
	}
	startGen := us.clearGen.Load()
	delete(e.buffers, username)
	e.bufMu.Unlock()

	unwritten, err := e.writeUserBatchLocked(username, entries)
	if len(unwritten) > 0 {
		// Retain unwritten day entries (bounded) unless DeleteUserLogs advanced clearGen.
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

// FlushAll drains the queue and flushes pending batches for every user.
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

// DeleteUserLogs drops queued/buffered entries and removes logs/<username>/.
func (e *Engine) DeleteUserLogs(username string) error {
	if username == "" {
		return nil
	}

	us := e.userState(username)
	us.mu.Lock()
	defer us.mu.Unlock()

	// Bump clearGen before draining so prior in-flight events are discarded.
	us.clearGen.Add(1)
	e.waitAndDrainUser(us)

	e.bufMu.Lock()
	delete(e.buffers, username)
	e.bufMu.Unlock()

	return os.RemoveAll(filepath.Join(e.logsDir, username))
}

// waitAndDrainUser drains e.ch until every previously accepted event for us is processed.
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

// bufferEventLocked appends ev if its clearGen and accountGen are still current (caller holds e.bufMu).
func (e *Engine) bufferEventLocked(ev queuedEvent) {
	us := e.userState(ev.username)
	if ev.gen == us.clearGen.Load() && e.accountGenMatches(ev.username, ev.accountGen) {
		e.buffers[ev.username] = append(e.buffers[ev.username], bufferedEntry{
			accountGen: ev.accountGen,
			entry:      ev.entry,
		})
	}
	us.processed.Add(1)
}

// drainQueueLocked moves queued channel events into e.buffers (caller holds e.bufMu).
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

// writeUserBatchLocked writes entries grouped by UTC day (caller holds us.mu), returning unwritten entries on error.
func (e *Engine) writeUserBatchLocked(username string, entries []bufferedEntry) ([]bufferedEntry, error) {
	// Never recreate log directories for users that have already been deleted.
	if !e.userExists(username) {
		return nil, nil
	}
	var liveGen uint64
	if e.userAccountGen != nil {
		liveGen = e.userAccountGen(username)
	}

	// Group live rows by UTC date so each file lives in the matching YYYY-MM-DD folder.
	byDay := make(map[string][]bufferedEntry)
	for _, be := range entries {
		if be.accountGen != 0 && e.userAccountGen != nil && be.accountGen != liveGen {
			continue
		}
		day := time.Unix(be.entry.TS, 0).UTC().Format("2006-01-02")
		byDay[day] = append(byDay[day], be)
	}
	if len(byDay) == 0 {
		return nil, nil
	}
	days := make([]string, 0, len(byDay))
	for day := range byDay {
		days = append(days, day)
	}
	slices.Sort(days)

	var (
		unwritten []bufferedEntry
		firstErr  error
	)
	for _, day := range days {
		dayBuffered := byDay[day]
		dayEntries := make([]Entry, len(dayBuffered))
		for i, be := range dayBuffered {
			dayEntries[i] = be.entry
		}
		filename := fmt.Sprintf("%d.parquet", e.nextNano())
		targetPath := filepath.Join(e.logsDir, username, day, filename)
		if err := writeParquetAtomic(targetPath, dayEntries); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("write query log batch %q: %w", targetPath, err)
			}
			unwritten = append(unwritten, dayBuffered...)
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

// nextNano returns a strictly monotonic nanosecond timestamp for batch filenames.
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

// writeParquetAtomic writes entries as ZSTD-compressed Parquet via temp file, fsync, and rename.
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
	if err := syncDir(filepath.Dir(targetPath)); err != nil {
		return fmt.Errorf("sync parquet dir: %w", err)
	}
	return nil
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

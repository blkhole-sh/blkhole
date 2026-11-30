package services

import (
	"log"
	"sync"
	"time"

	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
)

// QueryLogBuffer accepts DNS query log entries and flushes them to the repo in batches.
type QueryLogBuffer struct {
	mu   sync.RWMutex
	ch   chan model.QueryLog
	done chan struct{}
	repo repos.QueryLogRepo
}

func NewQueryLogBuffer(repo repos.QueryLogRepo) *QueryLogBuffer {
	return &QueryLogBuffer{ch: make(chan model.QueryLog, 1000), done: make(chan struct{}), repo: repo}
}

// Enqueue never waits for SQLite or a free slot. Entries after Stop are dropped.
func (b *QueryLogBuffer) Enqueue(deviceHash, domain string, blocked bool) {
	if !b.mu.TryRLock() {
		return
	}
	defer b.mu.RUnlock()
	select {
	case b.ch <- model.QueryLog{DeviceHash: deviceHash, Domain: domain, Blocked: blocked, Timestamp: time.Now().Unix()}:
	default:
	}
}

// Start flushes every 50 entries or two seconds, whichever comes first.
func (b *QueryLogBuffer) Start() {
	ch := b.ch
	go func() {
		defer close(b.done)
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		batch := make([]model.QueryLog, 0, 50)
		flush := func() {
			if len(batch) == 0 {
				return
			}
			if err := b.repo.InsertBatch(batch); err != nil {
				log.Printf("querylog: failed to insert batch of %d: %v", len(batch), err)
			}
			batch = batch[:0]
		}
		for {
			select {
			case e, ok := <-ch:
				if !ok {
					flush()
					return
				}
				batch = append(batch, e)
				if len(batch) == cap(batch) {
					flush()
				}
			case <-ticker.C:
				flush()
			}
		}
	}()
}

// Stop drains all accepted entries and waits for the final flush to finish.
func (b *QueryLogBuffer) Stop() {
	b.mu.Lock()
	close(b.ch)
	b.ch = nil
	b.mu.Unlock()
	<-b.done
}

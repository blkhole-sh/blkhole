// Package services provides business logic services for the blkhole DNS blocker application.
package services

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/blkhole-sh/blkhole/internal/cache"
	"github.com/blkhole-sh/blkhole/internal/repos"
)

// ErrDNSReloadPending indicates that the previous snapshot is still active and a retry is scheduled.
var ErrDNSReloadPending = errors.New("DNS cache reload pending")

// ContentBlocker defines the interface for content blocking operations
type ContentBlocker interface {
	Init() error
	// Reload publishes synchronously. If publication fails and will be retried,
	// the error wraps both ErrDNSReloadPending and the underlying read error.
	Reload() error
	IsBlocked(domain string, deviceHash string) (bool, error)
}

// ManagedContentBlocker is the server-owned blocker, stopped before SQLite closes.
type ManagedContentBlocker interface {
	ContentBlocker
	Stop()
}

type contentBlockerSnapshot struct {
	domainCache   cache.DomainCache
	deviceCache   cache.DeviceCache
	scheduleCache cache.ScheduleCache
}

// contentBlocker implements the ContentBlocker interface
type contentBlocker struct {
	devices     repos.DeviceRepo
	rules       repos.RuleRepo
	schedules   repos.ScheduleRepo
	domains     repos.DomainRepo
	deviceCache cache.DeviceCache
	caches      atomic.Pointer[contentBlockerSnapshot]
	reloadMu    sync.Mutex  // Serialize snapshot builds so an older build cannot publish last.
	retry       *time.Timer // Protected by reloadMu, as is stopped.
	stopped     bool
}

// NewContentBlocker creates a new ContentBlocker instance
func NewContentBlocker(devices repos.DeviceRepo, rules repos.RuleRepo, schedules repos.ScheduleRepo, domains repos.DomainRepo, deviceCache cache.DeviceCache) ManagedContentBlocker {
	cb := &contentBlocker{
		devices:     devices,
		rules:       rules,
		schedules:   schedules,
		domains:     domains,
		deviceCache: deviceCache,
	}
	cb.caches.Store(&contentBlockerSnapshot{
		domainCache:   cache.NewDomainCache(),
		deviceCache:   deviceCache,
		scheduleCache: cache.NewScheduleCache(),
	})
	return cb
}

func (cb *contentBlocker) currentCaches() *contentBlockerSnapshot {
	if caches := cb.caches.Load(); caches != nil {
		return caches
	}
	return &contentBlockerSnapshot{
		domainCache:   cache.NewDomainCache(),
		deviceCache:   cache.NewDeviceCache(),
		scheduleCache: cache.NewScheduleCache(),
	}
}

func (cb *contentBlocker) buildCacheSnapshot() (*contentBlockerSnapshot, error) {
	domains, err := cb.domains.FindAll()
	if err != nil {
		return nil, fmt.Errorf("failed to load domains: %w", err)
	}
	rules, err := cb.rules.FindAll()
	if err != nil {
		return nil, fmt.Errorf("failed to load rules: %w", err)
	}
	domainCache := cache.NewDomainCache()
	domainCache.Load(domains, rules, normalizeListDomain)

	schedules, err := cb.schedules.FindAllRows()
	if err != nil {
		return nil, fmt.Errorf("failed to load schedules: %w", err)
	}
	scheduleRules, err := cb.schedules.FindScheduleRule()
	if err != nil {
		return nil, fmt.Errorf("failed to load schedule rules: %w", err)
	}
	scheduleLists, err := cb.schedules.FindScheduleList()
	if err != nil {
		return nil, fmt.Errorf("failed to load schedule lists: %w", err)
	}
	listRules, err := cb.schedules.FindListRule()
	if err != nil {
		return nil, fmt.Errorf("failed to load list rules: %w", err)
	}
	scheduleCache := cache.NewScheduleCache()
	scheduleCache.Load(schedules, scheduleRules, scheduleLists, listRules)

	devices, err := cb.devices.FindAllRows()
	if err != nil {
		return nil, fmt.Errorf("failed to load devices: %w", err)
	}
	deviceSchedules, err := cb.devices.FindDeviceSchedule()
	if err != nil {
		return nil, fmt.Errorf("failed to load device schedules: %w", err)
	}
	deviceCache := cache.NewDeviceCache()
	deviceCache.Load(devices, deviceSchedules)
	cb.deviceCache.Load(devices, deviceSchedules)

	return &contentBlockerSnapshot{
		domainCache:   domainCache,
		deviceCache:   deviceCache,
		scheduleCache: scheduleCache,
	}, nil
}

// Init is fail-fast: startup cannot serve until a complete snapshot exists.
func (cb *contentBlocker) Init() error { return cb.load(false) }

func (cb *contentBlocker) Reload() error { return cb.load(true) }

func (cb *contentBlocker) load(retryOnError bool) error {
	cb.reloadMu.Lock()
	defer cb.reloadMu.Unlock()
	if cb.stopped {
		return errors.New("content blocker stopped")
	}
	if err := cb.publishLocked(); err != nil {
		if !retryOnError {
			return err
		}
		if cb.retry == nil {
			cb.scheduleRetryLocked(time.Second)
		}
		return fmt.Errorf("%w: %w", ErrDNSReloadPending, err)
	}
	cb.cancelRetryLocked()
	return nil
}

func (cb *contentBlocker) publishLocked() error {
	caches, err := cb.buildCacheSnapshot()
	if err != nil {
		return err
	}
	cb.caches.Store(caches)
	return nil
}

func (cb *contentBlocker) scheduleRetryLocked(delay time.Duration) {
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		cb.reloadMu.Lock()
		defer cb.reloadMu.Unlock()
		// A synchronous publication or Stop may have canceled this timer
		// after it fired but before the callback acquired the lock.
		if cb.retry != timer {
			return
		}
		cb.retry = nil
		if err := cb.publishLocked(); err != nil {
			next := min(2*delay, time.Minute)
			log.Printf("DNS cache reload failed, retrying in %s: %v", next, err)
			cb.scheduleRetryLocked(next)
		}
	})
	cb.retry = timer
}

func (cb *contentBlocker) cancelRetryLocked() {
	if cb.retry != nil {
		cb.retry.Stop()
		cb.retry = nil
	}
}

// Stop waits for in-flight publication and prevents further database reads.
func (cb *contentBlocker) Stop() {
	cb.reloadMu.Lock()
	defer cb.reloadMu.Unlock()
	cb.stopped = true
	cb.cancelRetryLocked()
}

// IsBlocked checks if a given domain is blocked
func (cb *contentBlocker) IsBlocked(domain, deviceHash string) (bool, error) {
	// Normalize domain input
	domain = strings.ToLower(strings.TrimSuffix(domain, "."))
	domain = strings.TrimSuffix(domain, ".localdomain")

	// Validate domain format
	if !validDNSName(domain, true) {
		return false, fmt.Errorf("invalid domain format: %s", domain)
	}

	// 1. Resolve device ID
	caches := cb.currentCaches()

	deviceID, ok := caches.deviceCache.GetDeviceID(deviceHash)
	if !ok {
		// Unknown devices are not blocked
		return false, nil
	}

	// 2. Get schedules for device and filter for currently active ones
	scheduleIDs := caches.deviceCache.GetSchedules(deviceID)
	if len(scheduleIDs) == 0 {
		return false, nil
	}

	// Filter to only schedules that are active right now
	activeScheduleIDs := caches.scheduleCache.FilterActiveSchedules(scheduleIDs)
	if len(activeScheduleIDs) == 0 {
		return false, nil
	}

	return caches.domainCache.IsBlocked(domain, func(ruleID int) bool {
		return caches.scheduleCache.HasRule(activeScheduleIDs, ruleID)
	}), nil
}

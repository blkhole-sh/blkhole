// Package services provides DNS resolution, lock-free content blocking, Root CA,
// and blocklist loading for blkhole.
package services

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/store"
)

// ErrDNSReloadPending indicates that the previous snapshot is still active after a reload failure.
var ErrDNSReloadPending = errors.New("DNS cache reload pending")

// ContentBlocker provides lock-free DNS filtering snapshots and live domain diagnostics.
type ContentBlocker interface {
	Init(ctx context.Context) error
	Reload(ctx context.Context) error
	Snapshot() *RuntimeSnapshot
	IsBlocked(domain, deviceHash string) (bool, error)
	CheckDomain(username, domain, deviceName string) ([]DomainCheckResult, error)
}

// ManagedContentBlocker extends ContentBlocker with background remote-list refresh lifecycle.
type ManagedContentBlocker interface {
	ContentBlocker
	StartRefreshLoop(ctx context.Context)
	RefreshRemoteLists(ctx context.Context) error
	Stop()
}

type contentBlocker struct {
	store    *store.Store
	loader   *ListLoader
	now      func() time.Time
	snapshot atomic.Pointer[RuntimeSnapshot]

	// remoteMu protects cached remote URL rules so Reload never holds store locks during HTTP I/O.
	remoteMu    sync.RWMutex
	remoteCache map[string][]ListRule

	// reloadMu serializes snapshot compilation and publication so an older build cannot publish last.
	reloadMu sync.Mutex
	stopped  bool
	cancel   context.CancelFunc
	done     chan struct{}
}

// NewContentBlocker creates a YAML-backed, lock-free ContentBlocker.
func NewContentBlocker(st *store.Store, loader *ListLoader) ManagedContentBlocker {
	if loader == nil {
		loader = NewListLoader()
	}
	cb := &contentBlocker{
		store:       st,
		loader:      loader,
		now:         time.Now,
		remoteCache: make(map[string][]ListRule),
	}
	upstream := config.DefaultUpstream
	if st != nil {
		upstream = st.GlobalConfig().Settings.EffectiveUpstream()
	}
	cb.snapshot.Store(NewEmptySnapshot(upstream))
	return cb
}

// Snapshot returns the currently active immutable RuntimeSnapshot without locking.
func (cb *contentBlocker) Snapshot() *RuntimeSnapshot {
	if snap := cb.snapshot.Load(); snap != nil {
		return snap
	}
	return NewEmptySnapshot(config.DefaultUpstream)
}

// IsBlocked evaluates domain for deviceHash against the active lock-free snapshot.
func (cb *contentBlocker) IsBlocked(domain, deviceHash string) (bool, error) {
	if _, ok := config.NormalizeDomain(domain); !ok {
		return false, fmt.Errorf("invalid domain format: %s", domain)
	}
	dec, _, ok := cb.Snapshot().Evaluate(domain, deviceHash, cb.now())
	if !ok {
		return false, nil
	}
	return dec.Blocked, nil
}

// CheckDomain evaluates domain live for username (on one device or all devices)
// and returns the winning list/baseline/schedule reason.
func (cb *contentBlocker) CheckDomain(username, domain, deviceName string) ([]DomainCheckResult, error) {
	return cb.Snapshot().CheckDomain(username, domain, deviceName, cb.now())
}

// Init loads all initial blocklists and publishes the first DNS snapshot.
func (cb *contentBlocker) Init(ctx context.Context) error {
	return cb.rebuild(ctx, false)
}

// Reload compiles and atomically publishes a fresh snapshot from Store state.
// Uncached remote URLs are fetched off-lock; cached remote URLs are reused until RefreshRemoteLists.
func (cb *contentBlocker) Reload(ctx context.Context) error {
	return cb.rebuild(ctx, false)
}

// RefreshRemoteLists re-fetches all active remote blocklist URLs off-lock, preserving
// previously cached rules for any URL that fails transiently, then publishes a new snapshot.
func (cb *contentBlocker) RefreshRemoteLists(ctx context.Context) error {
	return cb.rebuild(ctx, true)
}

// StartRefreshLoop periodically refreshes remote blocklists according to settings.list_refresh.
func (cb *contentBlocker) StartRefreshLoop(ctx context.Context) {
	cb.reloadMu.Lock()
	if cb.stopped || cb.done != nil {
		cb.reloadMu.Unlock()
		return
	}
	loopCtx, cancel := context.WithCancel(ctx)
	cb.cancel = cancel
	cb.done = make(chan struct{})
	done := cb.done
	cb.reloadMu.Unlock()

	go func() {
		defer close(done)
		for {
			interval := config.DefaultListRefresh
			if cb.store != nil {
				interval = cb.store.GlobalConfig().Settings.EffectiveListRefresh()
			}
			timer := time.NewTimer(interval)
			select {
			case <-loopCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
				if err := cb.RefreshRemoteLists(loopCtx); err != nil && !errors.Is(err, context.Canceled) {
					log.Printf("contentblocker: periodic list refresh failed: %v", err)
				}
			}
		}
	}()
}

// Stop stops any background refresh loop and prevents further snapshot publications.
func (cb *contentBlocker) Stop() {
	cb.reloadMu.Lock()
	cb.stopped = true
	cancel := cb.cancel
	done := cb.done
	cb.reloadMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// rebuild gathers store state, fetches needed remote lists off-lock, compiles all
// global/user lists into immutable radix trees, and atomically publishes the snapshot.
func (cb *contentBlocker) rebuild(ctx context.Context, forceRefreshRemote bool) error {
	if cb.store == nil {
		return errors.New("store is nil")
	}

	// 1. Read cloned config + users snapshot from Store (never hold locks during HTTP I/O).
	global := cb.store.GlobalConfig()
	users := cb.store.SnapshotUsers()
	cfgDir := filepath.Dir(cb.store.Paths().ConfigPath)

	// 2. Identify all unique remote HTTPS URLs referenced by config.yml or any user.
	remoteURLs := collectRemoteURLs(global, users)
	fetched := cb.fetchRemoteURLs(ctx, remoteURLs, forceRefreshRemote)

	// 3. Serialize snapshot compilation & atomic publication under reloadMu.
	cb.reloadMu.Lock()
	defer cb.reloadMu.Unlock()
	if cb.stopped {
		return errors.New("content blocker stopped")
	}

	// 4. Compile shared global lists once so all inheriting users share the same radix trees.
	globalCompiled := make(map[string]*CompiledList, len(global.Lists))
	for name, def := range global.Lists {
		rules := cb.resolveListRules(ctx, name, def, cfgDir, true, fetched)
		globalCompiled[name] = CompileList(name, rules)
	}

	// 5. Compile per-user effective baseline, schedules, and device map.
	snap := &RuntimeSnapshot{
		Upstream:        global.Settings.EffectiveUpstream(),
		ByDeviceHash:    make(map[string]*CompiledDevice),
		ByUser:          make(map[string]*CompiledUser, len(users)),
		GlobalListCount: len(globalCompiled),
	}

	for _, u := range users {
		// Merge shared global CompiledLists with user overrides/additions.
		userCompiled := make(map[string]*CompiledList, len(globalCompiled)+len(u.Config.Lists))
		maps.Copy(userCompiled, globalCompiled)
		for name, def := range u.Config.Lists {
			rules := cb.resolveListRules(ctx, name, def, cfgDir, false, fetched)
			userCompiled[name] = CompileList(name, rules)
		}

		// Resolve user's effective baseline list pointers.
		effBaselineNames := config.EffectiveBaseline(global, u.Config)
		baselineLists := make([]*CompiledList, 0, len(effBaselineNames))
		for _, listName := range effBaselineNames {
			if cl, ok := userCompiled[listName]; ok {
				baselineLists = append(baselineLists, cl)
			}
		}

		// Load user's IANA timezone (fallback UTC if somehow invalid).
		loc, err := time.LoadLocation(u.Config.Settings.EffectiveTimezone())
		if err != nil {
			loc = time.UTC
		}

		// Pre-compile enabled schedules sorted by name for deterministic diagnostics.
		schedNames := make([]string, 0, len(u.Config.Schedules))
		for sName := range u.Config.Schedules {
			schedNames = append(schedNames, sName)
		}
		slices.Sort(schedNames)

		type userSched struct {
			targets config.DeviceTargets
			sched   CompiledSchedule
		}
		compiledScheds := make([]userSched, 0, len(schedNames))
		for _, sName := range schedNames {
			sDef := u.Config.Schedules[sName]
			if !sDef.IsEnabled() {
				continue
			}
			when, err := config.ParseWhen(sDef.When)
			if err != nil {
				log.Printf("contentblocker: skipping invalid schedule %s/%s: %v", u.Username, sName, err)
				continue
			}
			sLists := make([]*CompiledList, 0, len(sDef.Lists))
			for _, lName := range sDef.Lists {
				if cl, ok := userCompiled[lName]; ok {
					sLists = append(sLists, cl)
				}
			}
			compiledScheds = append(compiledScheds, userSched{
				targets: sDef.Devices,
				sched: CompiledSchedule{
					Name:  sName,
					When:  when,
					Lists: sLists,
				},
			})
		}

		// Build CompiledDevice entries indexed by both device name and DNS device hash.
		cUser := &CompiledUser{
			Username: u.Username,
			Devices:  make(map[string]*CompiledDevice, len(u.Config.Devices)),
		}
		for devName := range u.Config.Devices {
			devHash := ""
			if u.Auth != nil {
				devHash = u.Auth.Devices[devName]
			}
			if devHash == "" {
				continue
			}
			devScheds := make([]CompiledSchedule, 0, len(compiledScheds))
			for _, us := range compiledScheds {
				if us.targets.All || slices.Contains(us.targets.Names, devName) {
					devScheds = append(devScheds, us.sched)
				}
			}
			cDev := &CompiledDevice{
				Username:   u.Username,
				DeviceName: devName,
				DeviceHash: devHash,
				Timezone:   loc,
				Logging:    u.Config.Settings.LoggingEnabled(),
				Baseline:   baselineLists,
				Schedules:  devScheds,
			}
			cUser.Devices[devName] = cDev
			snap.ByDeviceHash[devHash] = cDev
		}
		snap.ByUser[u.Username] = cUser
	}

	// 6. Publish the new immutable snapshot atomically.
	cb.snapshot.Store(snap)
	return nil
}

// collectRemoteURLs returns the deduplicated set of remote HTTPS blocklist URLs
// referenced by config.yml and all users.
func collectRemoteURLs(global *config.GlobalConfig, users []store.UserSnapshot) []string {
	seen := make(map[string]struct{})
	add := func(def config.ListDef) {
		if config.IsRemoteSource(def.Source) {
			seen[def.Source] = struct{}{}
		}
	}
	if global != nil {
		for _, def := range global.Lists {
			add(def)
		}
	}
	for _, u := range users {
		for _, def := range u.Config.Lists {
			add(def)
		}
	}
	out := make([]string, 0, len(seen))
	for u := range seen {
		out = append(out, u)
	}
	slices.Sort(out)
	return out
}

// fetchRemoteURLs downloads uncached (or all when forceRefresh=true) remote URLs
// off-lock and updates remoteCache, keeping previous cached rules on transient errors.
func (cb *contentBlocker) fetchRemoteURLs(ctx context.Context, urls []string, forceRefresh bool) map[string][]ListRule {
	// Snapshot existing cache entries first.
	cb.remoteMu.RLock()
	result := make(map[string][]ListRule, len(urls))
	var toFetch []string
	for _, u := range urls {
		if cached, ok := cb.remoteCache[u]; ok && !forceRefresh {
			result[u] = cached
		} else {
			if ok {
				// Keep fallback rules ready in case the refresh request fails.
				result[u] = cached
			}
			toFetch = append(toFetch, u)
		}
	}
	cb.remoteMu.RUnlock()

	if len(toFetch) == 0 {
		return result
	}

	// Fetch missing/stale URLs concurrently off-lock.
	type fetchOutcome struct {
		url   string
		rules []ListRule
		err   error
	}
	outcomes := make([]fetchOutcome, len(toFetch))
	var wg sync.WaitGroup
	for i, u := range toFetch {
		wg.Add(1)
		go func(idx int, rawURL string) {
			defer wg.Done()
			rules, err := cb.loader.LoadListDef(ctx, config.ListDef{Source: rawURL}, "", false)
			outcomes[idx] = fetchOutcome{url: rawURL, rules: rules, err: err}
		}(i, u)
	}
	wg.Wait()

	// Commit successful fetches into remoteCache; log warnings and preserve old cache on failure.
	cb.remoteMu.Lock()
	for _, o := range outcomes {
		if o.err != nil {
			log.Printf("contentblocker: failed to fetch remote list %q (keeping previous cache if any): %v", o.url, o.err)
			continue
		}
		cb.remoteCache[o.url] = o.rules
		result[o.url] = o.rules
	}
	// Prune obsolete URLs no longer referenced by any config.
	activeSet := make(map[string]struct{}, len(urls))
	for _, u := range urls {
		activeSet[u] = struct{}{}
	}
	for cachedURL := range cb.remoteCache {
		if _, active := activeSet[cachedURL]; !active {
			delete(cb.remoteCache, cachedURL)
		}
	}
	cb.remoteMu.Unlock()

	return result
}

// resolveListRules combines a ListDef's remote/local source rules with its inline block/allow rules.
func (cb *contentBlocker) resolveListRules(
	ctx context.Context,
	name string,
	def config.ListDef,
	cfgDir string,
	allowLocal bool,
	remoteRules map[string][]ListRule,
) []ListRule {
	var rules []ListRule

	// Load source rules: from pre-fetched remote cache or live local admin file.
	if def.Source != "" {
		if config.IsRemoteSource(def.Source) {
			rules = append(rules, remoteRules[def.Source]...)
		} else if allowLocal {
			localRules, err := cb.loader.LoadListDef(ctx, config.ListDef{Source: def.Source}, cfgDir, true)
			if err != nil {
				log.Printf("contentblocker: failed to load local list %q (%s): %v", name, def.Source, err)
			} else {
				rules = append(rules, localRules...)
			}
		}
	}

	// Append inline block and allow domains.
	for _, raw := range def.Block {
		if domain, ok := config.NormalizeDomain(raw); ok {
			rules = append(rules, ListRule{Domain: domain, Allowed: false})
		}
	}
	for _, raw := range def.Allow {
		if domain, ok := config.NormalizeDomain(raw); ok {
			rules = append(rules, ListRule{Domain: domain, Allowed: true})
		}
	}
	return rules
}

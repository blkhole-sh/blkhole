// Package services provides DNS resolution, lock-free content blocking, Root CA, and list loading.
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

	// Protects cached remote URL rules and fetch generations so HTTP I/O stays off-lock.
	remoteMu       sync.RWMutex
	remoteCache    map[string][]ListRule
	remoteFetchSeq map[string]uint64
	fetchCounter   atomic.Uint64

	// Serializes store re-reads, compilation, and atomic snapshot publication.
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
		store:          st,
		loader:         loader,
		now:            time.Now,
		remoteCache:    make(map[string][]ListRule),
		remoteFetchSeq: make(map[string]uint64),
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

// CheckDomain evaluates domain for username (one or all devices) and returns winning rules.
func (cb *contentBlocker) CheckDomain(username, domain, deviceName string) ([]DomainCheckResult, error) {
	return cb.Snapshot().CheckDomain(username, domain, deviceName, cb.now())
}

// Init loads all initial blocklists and publishes the first DNS snapshot.
func (cb *contentBlocker) Init(ctx context.Context) error {
	return cb.rebuild(ctx, false)
}

// Reload compiles and atomically publishes a fresh snapshot using cached remote lists.
func (cb *contentBlocker) Reload(ctx context.Context) error {
	return cb.rebuild(ctx, false)
}

// RefreshRemoteLists re-fetches all active remote URLs off-lock and publishes a new snapshot.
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

// rebuild fetches remote lists off-lock, re-reads fresh store state under reloadMu, and publishes a new snapshot.
func (cb *contentBlocker) rebuild(ctx context.Context, forceRefreshRemote bool) error {
	if cb.store == nil {
		return errors.New("store is nil")
	}
	cfgDir := filepath.Dir(cb.store.Paths().ConfigPath)
	tried := make(map[string]struct{})

	// Pre-fetch remote URLs off-lock so network I/O never blocks store mutations.
	initialURLs := collectRemoteURLs(cb.store.GlobalConfig(), cb.store.SnapshotUsers())
	for _, u := range initialURLs {
		tried[u] = struct{}{}
	}
	cb.fetchRemoteURLs(ctx, initialURLs, forceRefreshRemote)

	// Re-snapshot store under reloadMu; fetch newly-added remote URLs off-lock (up to 2 catch-up passes).
	var (
		global  *config.GlobalConfig
		users   []store.UserSnapshot
		fetched map[string][]ListRule
	)
	for attempt := 0; ; attempt++ {
		cb.reloadMu.Lock()
		if cb.stopped {
			cb.reloadMu.Unlock()
			return errors.New("content blocker stopped")
		}

		// Re-read fresh config and users under reloadMu so older rebuilds never overwrite revocations.
		global = cb.store.GlobalConfig()
		users = cb.store.SnapshotUsers()
		activeURLs := collectRemoteURLs(global, users)

		var missing []string
		fetched, missing = cb.snapshotRemoteCache(activeURLs, tried)
		if len(missing) > 0 && attempt < 2 {
			for _, u := range missing {
				tried[u] = struct{}{}
			}
			cb.reloadMu.Unlock()
			cb.fetchRemoteURLs(ctx, missing, false)
			continue
		}

		// Prune obsolete cache entries under reloadMu against the fresh active URL set.
		cb.pruneRemoteCache(activeURLs)
		break
	}
	defer cb.reloadMu.Unlock()

	// Compile shared global lists once so inheriting users share the same radix trees.
	globalCompiled := make(map[string]*CompiledList, len(global.Lists))
	for name, def := range global.Lists {
		rules := cb.resolveListRules(ctx, name, def, listSourceAdminLocal, cfgDir, fetched)
		globalCompiled[name] = CompileList(name, rules)
	}

	// Compile per-user effective baseline, schedules, and device map.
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
		userListsDir := cb.store.Paths().UserListsDir(u.Username)
		for name, def := range u.Config.Lists {
			rules := cb.resolveListRules(ctx, name, def, listSourceUserLocal, userListsDir, fetched)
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
				AccountGen: u.AccountGen,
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

	// Publish the new immutable snapshot atomically.
	cb.snapshot.Store(snap)
	return nil
}

// collectRemoteURLs returns deduplicated remote HTTPS blocklist URLs from global and user configs.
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

// fetchRemoteURLs downloads uncached or refreshed remote URLs off-lock using monotonic generations.
func (cb *contentBlocker) fetchRemoteURLs(ctx context.Context, urls []string, forceRefresh bool) {
	if len(urls) == 0 {
		return
	}

	// Determine which URLs need fetching without holding remoteMu during HTTP I/O.
	cb.remoteMu.RLock()
	var toFetch []string
	for _, u := range urls {
		if _, ok := cb.remoteCache[u]; !ok || forceRefresh {
			toFetch = append(toFetch, u)
		}
	}
	cb.remoteMu.RUnlock()

	if len(toFetch) == 0 {
		return
	}

	// Assign a monotonic generation before HTTP I/O so older fetches cannot overwrite newer ones.
	seq := cb.fetchCounter.Add(1)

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

	// Commit successful fetches into remoteCache if still the latest generation for each URL.
	cb.remoteMu.Lock()
	for _, o := range outcomes {
		if o.err != nil {
			log.Printf("contentblocker: failed to fetch remote list %q (keeping previous cache if any): %v", o.url, o.err)
			continue
		}
		if seq >= cb.remoteFetchSeq[o.url] {
			cb.remoteCache[o.url] = o.rules
			cb.remoteFetchSeq[o.url] = seq
		}
	}
	cb.remoteMu.Unlock()
}

// snapshotRemoteCache returns cached rules for activeURLs and any untried missing URLs.
func (cb *contentBlocker) snapshotRemoteCache(activeURLs []string, tried map[string]struct{}) (map[string][]ListRule, []string) {
	cb.remoteMu.RLock()
	defer cb.remoteMu.RUnlock()

	result := make(map[string][]ListRule, len(activeURLs))
	var missing []string
	for _, u := range activeURLs {
		if cached, ok := cb.remoteCache[u]; ok {
			result[u] = cached
			continue
		}
		if _, alreadyTried := tried[u]; !alreadyTried {
			missing = append(missing, u)
		}
	}
	return result, missing
}

// pruneRemoteCache removes cached remote URLs that are no longer referenced by any active config.
func (cb *contentBlocker) pruneRemoteCache(activeURLs []string) {
	activeSet := make(map[string]struct{}, len(activeURLs))
	for _, u := range activeURLs {
		activeSet[u] = struct{}{}
	}

	cb.remoteMu.Lock()
	for cachedURL := range cb.remoteCache {
		if _, active := activeSet[cachedURL]; !active {
			delete(cb.remoteCache, cachedURL)
			delete(cb.remoteFetchSeq, cachedURL)
		}
	}
	cb.remoteMu.Unlock()
}

type listSourceMode int

const (
	listSourceRemoteOnly listSourceMode = iota
	listSourceAdminLocal
	listSourceUserLocal
)

// resolveListRules combines a ListDef's remote/local source rules with its inline block/allow rules.
func (cb *contentBlocker) resolveListRules(
	ctx context.Context,
	name string,
	def config.ListDef,
	mode listSourceMode,
	baseDir string,
	remoteRules map[string][]ListRule,
) []ListRule {
	var rules []ListRule

	// Load source rules according to mode: Remote HTTPS, Admin-Local, or User-Local (os.OpenRoot + YAML).
	if def.Source != "" {
		switch {
		case config.IsRemoteSource(def.Source):
			rules = append(rules, remoteRules[def.Source]...)
		case mode == listSourceAdminLocal:
			localRules, err := cb.loader.LoadListDef(ctx, config.ListDef{Source: def.Source}, baseDir, true)
			if err != nil {
				log.Printf("contentblocker: failed to load local list %q (%s): %v", name, def.Source, err)
			} else {
				rules = append(rules, localRules...)
			}
		case mode == listSourceUserLocal:
			localRules, err := LoadUserListFile(baseDir, def.Source)
			if err != nil {
				log.Printf("contentblocker: failed to load user list %q (%s): %v", name, def.Source, err)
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

package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/fsnotify/fsnotify"
)

// DefaultWatchDebounce coalesces rapid editor save events (e.g. Helix/Vim rename).
const DefaultWatchDebounce = 200 * time.Millisecond

// Watcher monitors config/config.yml, global local lists, config/users/<name>/config.yml,
// and config/users/<name>/lists/*.yml via directory watches.
type Watcher struct {
	store    *Store
	fsw      *fsnotify.Watcher
	debounce time.Duration

	mu          sync.Mutex
	watchedDirs map[string]struct{}
	// Maps missing target dirs to their nearest existing watched ancestor.
	pendingDirs map[string]string
	localFiles  map[string]struct{}
	localHashes map[string][sha256.Size]byte
	globalHash  [sha256.Size]byte
	closed      bool
	done        chan struct{}
	cancel      context.CancelFunc
	onReloadErr func(path string, err error)
}

// NewWatcher creates a directory watcher bound to store (default debounce 200ms).
func NewWatcher(store *Store, debounce time.Duration) (*Watcher, error) {
	if debounce <= 0 {
		debounce = DefaultWatchDebounce
	}
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	w := &Watcher{
		store:       store,
		fsw:         fsw,
		debounce:    debounce,
		watchedDirs: make(map[string]struct{}),
		pendingDirs: make(map[string]string),
		localFiles:  make(map[string]struct{}),
		localHashes: make(map[string][sha256.Size]byte),
		done:        make(chan struct{}),
	}

	// Snapshot initial content hash of config.yml so unchanged sibling events are ignored.
	if h, ok := hashFile(store.paths.ConfigPath); ok {
		w.globalHash = h
	}

	// Register initial directory watches.
	if _, _, _, err := w.syncWatchDirs(true); err != nil {
		_ = fsw.Close()
		return nil, err
	}

	// Reconcile user list files edited between initial snapshot build and watch registration.
	userListsChanged := false
	for _, u := range store.ListUsers() {
		if store.SyncUserListHashes(u.Username) {
			userListsChanged = true
		}
	}
	if userListsChanged {
		store.notifyChange()
	}
	return w, nil
}

// Start runs the debounced watch loop until ctx is cancelled or Close is called.
func (w *Watcher) Start(ctx context.Context) {
	runCtx, cancel := context.WithCancel(ctx)
	w.mu.Lock()
	w.cancel = cancel
	w.mu.Unlock()

	go w.loop(runCtx)
}

// Close stops the watcher and waits for its background goroutine to exit.
func (w *Watcher) Close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	cancel := w.cancel
	w.mu.Unlock()

	if cancel != nil {
		cancel()
		<-w.done
	}
	return w.fsw.Close()
}

// loop processes debounced fsnotify events, directory lifecycle changes, and overflow recovery.
func (w *Watcher) loop(ctx context.Context) {
	defer close(w.done)

	var (
		timer          *time.Timer
		timerC         <-chan time.Time
		checkConfigDir bool
		checkLocalDirs = make(map[string]struct{})
		checkUsersDir  bool
		resyncWatches  bool
		dirtyUsers     = make(map[string]struct{})
		dirtyUserLists = make(map[string]struct{})
	)

	// Schedule or extend the debounce timer whenever a relevant filesystem event arrives.
	armTimer := func() {
		if timer == nil {
			timer = time.NewTimer(w.debounce)
			timerC = timer.C
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(w.debounce)
		timerC = timer.C
	}

	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	cfgPath := filepath.Clean(w.store.paths.ConfigPath)
	cfgDir := filepath.Dir(cfgPath)
	usersDir := filepath.Clean(w.store.paths.UsersDir)

	for {
		select {
		case <-ctx.Done():
			return

		case ev, ok := <-w.fsw.Events:
			if !ok {
				return
			}
			// Only react to write/create/rename/remove operations.
			if ev.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename|fsnotify.Remove) == 0 {
				continue
			}

			cleanPath := filepath.Clean(ev.Name)
			evDir := filepath.Dir(cleanPath)
			base := filepath.Base(cleanPath)

			// Drop cached watch if a watched directory itself was removed or renamed.
			if ev.Op&(fsnotify.Remove|fsnotify.Rename) != 0 && w.invalidateWatchedDir(cleanPath) {
				resyncWatches = true
				armTimer()
			}

			// Re-sync watches when a pending ancestor sees a new entry.
			if ev.Op&(fsnotify.Create|fsnotify.Rename) != 0 && w.isPendingAncestor(evDir) {
				resyncWatches = true
				armTimer()
			}

			// Mark config dir dirty on direct edits or hidden atomic-rename temp files.
			if evDir == cfgDir && (cleanPath == cfgPath || strings.HasPrefix(base, ".")) {
				checkConfigDir = true
				armTimer()
			}

			if w.hasLocalListInDir(evDir) {
				checkLocalDirs[evDir] = struct{}{}
				armTimer()
			}

			if evDir == usersDir {
				// Detect added, renamed, or removed user directories under config/users/.
				if !strings.HasPrefix(base, ".") && ev.Op&(fsnotify.Create|fsnotify.Rename|fsnotify.Remove) != 0 {
					resyncWatches = true
					armTimer()
				}
			} else if filepath.Dir(evDir) == usersDir {
				// React to config.yml, atomic-rename temp files, and lists/ dir lifecycle in config/users/<name>/.
				username := filepath.Base(evDir)
				if !strings.HasPrefix(username, ".") && base != "auth.yml" && !strings.HasPrefix(base, ".auth.yml") {
					if base == "lists" && ev.Op&(fsnotify.Create|fsnotify.Rename|fsnotify.Remove) != 0 {
						resyncWatches = true
						dirtyUserLists[username] = struct{}{}
						armTimer()
					} else if base == "config.yml" || strings.HasPrefix(base, ".") {
						dirtyUsers[username] = struct{}{}
						armTimer()
					}
				}
			} else if filepath.Base(evDir) == "lists" && filepath.Dir(filepath.Dir(evDir)) == usersDir {
				// React to YAML list edits and atomic-rename temp files inside config/users/<name>/lists/.
				username := filepath.Base(filepath.Dir(evDir))
				if !strings.HasPrefix(username, ".") && (strings.HasSuffix(base, ".yml") || strings.HasPrefix(base, ".")) {
					dirtyUserLists[username] = struct{}{}
					armTimer()
				}
			}

		case err, ok := <-w.fsw.Errors:
			if !ok {
				return
			}
			log.Printf("watcher: fsnotify error: %v", err)
			if errors.Is(err, fsnotify.ErrEventOverflow) {
				// Kernel dropped events; reconcile config, local lists, users, and watches.
				checkConfigDir = true
				checkUsersDir = true
				resyncWatches = true
				for _, dir := range w.trackedLocalDirs() {
					checkLocalDirs[dir] = struct{}{}
				}
				armTimer()
			}

		case <-timerC:
			timerC = nil

			// Reload config.yml if its digest changed; commit hash only on success.
			globalReloaded := false
			if checkConfigDir {
				checkConfigDir = false
				if candidateHash, changed := w.checkGlobalHashChanged(cfgPath); changed {
					if err := w.store.ReloadConfig(); err != nil {
						w.reportErr(cfgPath, err)
					} else {
						w.commitGlobalHash(candidateHash)
						globalReloaded = true
						resyncWatches = true
					}
				}
			}

			// Refresh directory watches after config or directory lifecycle changes.
			if resyncWatches {
				resyncWatches = false
				newLocalDirs, newUsers, newUserLists, err := w.syncWatchDirs(false)
				if err != nil {
					log.Printf("watcher: failed to update watched directories: %v", err)
					resyncWatches = true
				}
				for _, dir := range newLocalDirs {
					checkLocalDirs[dir] = struct{}{}
				}
				for _, u := range newUsers {
					dirtyUsers[u] = struct{}{}
				}
				for _, u := range newUserLists {
					dirtyUserLists[u] = struct{}{}
				}
			}

			// Check global local list files for changes.
			localChanged := false
			for dir := range checkLocalDirs {
				delete(checkLocalDirs, dir)
				if w.checkLocalListChangesInDir(dir) {
					localChanged = true
				}
			}

			// Check dirty users (or all users after overflow recovery).
			if checkUsersDir {
				checkUsersDir = false
				for _, u := range w.store.ListUsers() {
					dirtyUsers[u.Username] = struct{}{}
					dirtyUserLists[u.Username] = struct{}{}
				}
			}
			userReloaded := false
			for username := range dirtyUsers {
				delete(dirtyUsers, username)
				reloaded, err := w.store.ReloadUserFromDisk(username)
				if err != nil && !errors.Is(err, ErrUserNotFound) {
					w.reportErr(w.store.paths.UserConfigPath(username), err)
				} else if reloaded {
					userReloaded = true
				}
			}

			// Check dirty user list directories for external YAML list changes (deduped via store hashes).
			userListsChanged := false
			for username := range dirtyUserLists {
				delete(dirtyUserLists, username)
				if w.store.SyncUserListHashes(username) {
					userListsChanged = true
				}
			}

			if userListsChanged || (localChanged && !globalReloaded && !userReloaded) {
				w.store.notifyChange()
			}
		}
	}
}

// checkGlobalHashChanged reports whether cfgPath differs from the last committed globalHash.
func (w *Watcher) checkGlobalHashChanged(cfgPath string) ([sha256.Size]byte, bool) {
	h, ok := hashFile(cfgPath)
	if !ok {
		return [sha256.Size]byte{}, false
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if h == w.globalHash {
		return [sha256.Size]byte{}, false
	}
	return h, true
}

// commitGlobalHash records h as the last successfully reloaded config.yml digest.
func (w *Watcher) commitGlobalHash(h [sha256.Size]byte) {
	w.mu.Lock()
	w.globalHash = h
	w.mu.Unlock()
}

// invalidateWatchedDir drops dir from watchedDirs after removal or rename.
func (w *Watcher) invalidateWatchedDir(dir string) bool {
	w.mu.Lock()
	_, tracked := w.watchedDirs[dir]
	if tracked {
		delete(w.watchedDirs, dir)
		_ = w.fsw.Remove(dir)
	}
	w.mu.Unlock()
	return tracked
}

// isPendingAncestor reports whether dir is watched as an ancestor of a missing target directory.
func (w *Watcher) isPendingAncestor(dir string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, anc := range w.pendingDirs {
		if anc == dir {
			return true
		}
	}
	return false
}

// trackedLocalDirs returns all parent directories of tracked local list files.
func (w *Watcher) trackedLocalDirs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	seen := make(map[string]struct{}, len(w.localFiles))
	dirs := make([]string, 0, len(w.localFiles))
	for f := range w.localFiles {
		d := filepath.Dir(f)
		if _, ok := seen[d]; !ok {
			seen[d] = struct{}{}
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// hasLocalListInDir reports whether any tracked local list resides directly in dir.
func (w *Watcher) hasLocalListInDir(dir string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for f := range w.localFiles {
		if filepath.Dir(f) == dir {
			return true
		}
	}
	return false
}

// checkLocalListChangesInDir reports whether any tracked local list in dir changed on disk.
func (w *Watcher) checkLocalListChangesInDir(dir string) bool {
	// Snapshot target file paths under lock so disk reads happen without holding w.mu.
	w.mu.Lock()
	var targets []string
	for f := range w.localFiles {
		if filepath.Dir(f) == dir {
			targets = append(targets, f)
		}
	}
	w.mu.Unlock()

	// Compare each file's current SHA-256 against its last recorded hash.
	changed := false
	for _, f := range targets {
		h, ok := hashFile(f)
		if !ok {
			continue
		}
		w.mu.Lock()
		prev, had := w.localHashes[f]
		if !had || prev != h {
			w.localHashes[f] = h
			changed = true
		}
		w.mu.Unlock()
	}
	return changed
}

// reportErr logs a reload failure and invokes the optional test hook.
func (w *Watcher) reportErr(path string, err error) {
	log.Printf("watcher: reload failed for %q (keeping previous valid state): %v", path, err)
	w.mu.Lock()
	cb := w.onReloadErr
	w.mu.Unlock()
	if cb != nil {
		cb(path, err)
	}
}

// syncWatchDirs reconciles fsnotify watches for config/config.yml, config/users/, per-user dirs, user lists/ dirs, and local list dirs.
func (w *Watcher) syncWatchDirs(seedInitial bool) ([]string, []string, []string, error) {
	desiredDirs := make(map[string]struct{})
	pendingDirs := make(map[string]string)
	desiredFiles := make(map[string]struct{})
	localTargetDirs := make(map[string]struct{})
	userTargetDirs := make(map[string]string)
	userListTargetDirs := make(map[string]string)

	cfgDir := filepath.Clean(filepath.Dir(w.store.paths.ConfigPath))
	usersDir := filepath.Clean(w.store.paths.UsersDir)

	registerTarget := func(targetDir string) {
		if info, err := os.Stat(targetDir); err == nil && info.IsDir() {
			desiredDirs[targetDir] = struct{}{}
			return
		}
		if anc, ok := nearestExistingDir(targetDir); ok {
			desiredDirs[anc] = struct{}{}
			pendingDirs[targetDir] = anc
		}
	}

	registerTarget(cfgDir)
	registerTarget(usersDir)

	// Watch every existing config/users/<name>/ and config/users/<name>/lists/ directory (from disk and active store users).
	registerUser := func(username string) {
		uDir := filepath.Clean(w.store.paths.UserDir(username))
		if _, exists := userTargetDirs[uDir]; !exists {
			userTargetDirs[uDir] = username
			registerTarget(uDir)
		}
		uListsDir := filepath.Clean(w.store.paths.UserListsDir(username))
		if _, exists := userListTargetDirs[uListsDir]; !exists {
			userListTargetDirs[uListsDir] = username
			registerTarget(uListsDir)
		}
	}
	if entries, err := os.ReadDir(usersDir); err == nil {
		for _, de := range entries {
			name := de.Name()
			if !de.IsDir() || strings.HasPrefix(name, ".") {
				continue
			}
			registerUser(name)
		}
	}
	for _, u := range w.store.ListUsers() {
		registerUser(u.Username)
	}

	// Collect parent directories of all local list files referenced in config.yml.
	global := w.store.GlobalConfig()
	if global != nil {
		for _, list := range global.Lists {
			if !config.IsLocalSource(list.Source) {
				continue
			}
			p := list.Source
			if !filepath.IsAbs(p) {
				p = filepath.Join(cfgDir, p)
			}
			cleanFile := filepath.Clean(p)
			desiredFiles[cleanFile] = struct{}{}
			dir := filepath.Dir(cleanFile)
			localTargetDirs[dir] = struct{}{}
			registerTarget(dir)
		}
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	// Drop cached watches whose underlying directory disappeared before re-adding.
	for dir := range w.watchedDirs {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			_ = w.fsw.Remove(dir)
			delete(w.watchedDirs, dir)
		}
	}

	// Add newly needed directories (and track newly-appeared local-list, user, and user-list dirs).
	var newlyWatchedLocalDirs []string
	var newlyWatchedUsers []string
	var newlyWatchedUserLists []string
	var firstErr error
	for dir := range desiredDirs {
		if _, exists := w.watchedDirs[dir]; exists {
			continue
		}
		if err := w.fsw.Add(dir); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		w.watchedDirs[dir] = struct{}{}
		if _, isLocal := localTargetDirs[dir]; isLocal {
			newlyWatchedLocalDirs = append(newlyWatchedLocalDirs, dir)
		}
		if username, isUser := userTargetDirs[dir]; isUser {
			newlyWatchedUsers = append(newlyWatchedUsers, username)
		}
		if username, isUserList := userListTargetDirs[dir]; isUserList {
			newlyWatchedUserLists = append(newlyWatchedUserLists, username)
		}
	}

	// Remove directories no longer needed.
	for dir := range w.watchedDirs {
		if _, keep := desiredDirs[dir]; keep {
			continue
		}
		_ = w.fsw.Remove(dir)
		delete(w.watchedDirs, dir)
	}

	// Maintain local file hash cache for tracked files.
	for f := range w.localHashes {
		if _, keep := desiredFiles[f]; !keep {
			delete(w.localHashes, f)
		}
	}
	for f := range desiredFiles {
		if _, exists := w.localHashes[f]; !exists {
			// Skip seeding hashes for newly-appeared dirs on runtime resyncs so changes trigger reload.
			if !seedInitial && containsString(newlyWatchedLocalDirs, filepath.Dir(f)) {
				continue
			}
			if h, ok := hashFile(f); ok {
				w.localHashes[f] = h
			}
		}
	}

	w.localFiles = desiredFiles
	w.pendingDirs = pendingDirs
	return newlyWatchedLocalDirs, newlyWatchedUsers, newlyWatchedUserLists, firstErr
}

// nearestExistingDir walks upward from dir until it finds an existing directory.
func nearestExistingDir(dir string) (string, bool) {
	cur := filepath.Clean(dir)
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			if info, err := os.Stat(cur); err == nil && info.IsDir() {
				return cur, true
			}
			return "", false
		}
		cur = parent
		if info, err := os.Stat(cur); err == nil && info.IsDir() {
			return cur, true
		}
	}
}

// containsString reports whether target is present in list.
func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

// hashFile returns the SHA-256 digest of path, or ok=false if the file cannot be read.
func hashFile(path string) ([sha256.Size]byte, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return [sha256.Size]byte{}, false
	}
	return sha256.Sum256(data), true
}

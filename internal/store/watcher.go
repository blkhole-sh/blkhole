package store

import (
	"context"
	"crypto/sha256"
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

// Watcher monitors config.yml, referenced local list files, and users/<name>.yml
// via directory-level fsnotify watches so atomic editor renames are always observed
// on both Linux (inotify) and macOS (kqueue).
type Watcher struct {
	store    *Store
	fsw      *fsnotify.Watcher
	debounce time.Duration

	mu          sync.Mutex
	watchedDirs map[string]struct{}
	localFiles  map[string]struct{}
	localHashes map[string][sha256.Size]byte
	globalHash  [sha256.Size]byte
	closed      bool
	done        chan struct{}
	cancel      context.CancelFunc
	onReloadErr func(path string, err error)
}

// NewWatcher creates a directory watcher bound to store.
// Pass debounce <= 0 to use DefaultWatchDebounce (200 ms).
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
		localFiles:  make(map[string]struct{}),
		localHashes: make(map[string][sha256.Size]byte),
		done:        make(chan struct{}),
	}

	// Snapshot initial content hash of config.yml so unchanged sibling events are ignored.
	if h, ok := hashFile(store.paths.ConfigPath); ok {
		w.globalHash = h
	}

	// Register initial watches for config.yml dir, users/ dir, and local list dirs.
	if err := w.syncWatchDirs(); err != nil {
		_ = fsw.Close()
		return nil, err
	}
	return w, nil
}

// Start runs the debounced event loop in a background goroutine until ctx is
// cancelled or Close is called.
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

func (w *Watcher) loop(ctx context.Context) {
	defer close(w.done)

	var (
		timer          *time.Timer
		timerC         <-chan time.Time
		checkConfigDir bool
		checkLocalDirs = make(map[string]struct{})
		checkUsersDir  bool
		dirtyUsers     = make(map[string]struct{})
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

			// On macOS kqueue, atomic editor saves (tmp -> target rename) can report the
			// event only on the hidden temp file. Mark the parent scope dirty and verify
			// actual target file hashes once the debounce timer fires.
			if evDir == cfgDir && (cleanPath == cfgPath || strings.HasPrefix(base, ".")) {
				checkConfigDir = true
				armTimer()
			}

			if w.hasLocalListInDir(evDir) {
				checkLocalDirs[evDir] = struct{}{}
				armTimer()
			}

			if evDir == usersDir {
				if strings.HasPrefix(base, ".") {
					checkUsersDir = true
					armTimer()
				} else if strings.HasSuffix(base, ".yml") && !strings.HasSuffix(base, ".auth.yml") {
					dirtyUsers[strings.TrimSuffix(base, ".yml")] = struct{}{}
					armTimer()
				}
			}

		case err, ok := <-w.fsw.Errors:
			if !ok {
				return
			}
			log.Printf("watcher: fsnotify error: %v", err)

		case <-timerC:
			timerC = nil

			// 1. Check whether config.yml actually changed on disk before reloading.
			globalReloaded := false
			if checkConfigDir {
				checkConfigDir = false
				if changed := w.checkAndUpdateGlobalHash(cfgPath); changed {
					globalReloaded = true
					if err := w.store.ReloadConfig(); err != nil {
						w.reportErr(cfgPath, err)
					} else if err := w.syncWatchDirs(); err != nil {
						log.Printf("watcher: failed to update watched directories: %v", err)
					}
				}
			}

			// 2. Check tracked local list files for content changes (skip if global reload already notified).
			localChanged := false
			for dir := range checkLocalDirs {
				delete(checkLocalDirs, dir)
				if w.checkLocalListChangesInDir(dir) {
					localChanged = true
				}
			}
			if localChanged && !globalReloaded {
				w.store.notifyChange()
			}

			// 3. When a hidden temp file was renamed in users/, inspect all active users;
			// ReloadUserFromDisk skips self-writes immediately via SHA-256 comparison.
			if checkUsersDir {
				checkUsersDir = false
				for _, u := range w.store.ListUsers() {
					dirtyUsers[u.Username] = struct{}{}
				}
			}
			for username := range dirtyUsers {
				delete(dirtyUsers, username)
				if _, err := w.store.ReloadUserFromDisk(username); err != nil {
					w.reportErr(w.store.paths.UserConfigPath(username), err)
				}
			}
		}
	}
}

// checkAndUpdateGlobalHash hashes cfgPath on disk and reports whether its
// contents changed since the last observed hash, updating globalHash when changed.
func (w *Watcher) checkAndUpdateGlobalHash(cfgPath string) bool {
	h, ok := hashFile(cfgPath)
	if !ok {
		return false
	}

	// Skip reload when a sibling temp-file event left config.yml unchanged.
	w.mu.Lock()
	defer w.mu.Unlock()
	if h == w.globalHash {
		return false
	}
	w.globalHash = h
	return true
}

// hasLocalListInDir reports whether any local blocklist file referenced by
// config.yml resides directly inside dir.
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

// checkLocalListChangesInDir hashes every tracked local blocklist file inside
// dir and reports whether at least one file's content changed since last check.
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
		if w.localHashes[f] != h {
			w.localHashes[f] = h
			changed = true
		}
		w.mu.Unlock()
	}
	return changed
}

// reportErr logs a reload failure while leaving the last valid state active,
// and forwards the error to the optional test hook when configured.
func (w *Watcher) reportErr(path string, err error) {
	log.Printf("watcher: reload failed for %q (keeping previous valid state): %v", path, err)
	w.mu.Lock()
	cb := w.onReloadErr
	w.mu.Unlock()
	if cb != nil {
		cb(path, err)
	}
}

// syncWatchDirs ensures the directories for config.yml, users/, and all local
// list files declared in config.yml are registered with fsnotify.
func (w *Watcher) syncWatchDirs() error {
	desiredDirs := make(map[string]struct{})
	desiredFiles := make(map[string]struct{})

	cfgDir := filepath.Clean(filepath.Dir(w.store.paths.ConfigPath))
	desiredDirs[cfgDir] = struct{}{}
	desiredDirs[filepath.Clean(w.store.paths.UsersDir)] = struct{}{}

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
			if info, err := os.Stat(dir); err == nil && info.IsDir() {
				desiredDirs[dir] = struct{}{}
			}
		}
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	// Add newly needed directories.
	for dir := range desiredDirs {
		if _, exists := w.watchedDirs[dir]; exists {
			continue
		}
		if err := w.fsw.Add(dir); err != nil {
			return err
		}
		w.watchedDirs[dir] = struct{}{}
	}

	// Remove directories no longer referenced by config.yml.
	for dir := range w.watchedDirs {
		if _, keep := desiredDirs[dir]; keep {
			continue
		}
		_ = w.fsw.Remove(dir)
		delete(w.watchedDirs, dir)
	}

	// Seed content hashes for newly tracked local list files and drop removed ones.
	for f := range w.localHashes {
		if _, keep := desiredFiles[f]; !keep {
			delete(w.localHashes, f)
		}
	}
	for f := range desiredFiles {
		if _, exists := w.localHashes[f]; !exists {
			if h, ok := hashFile(f); ok {
				w.localHashes[f] = h
			}
		}
	}

	w.localFiles = desiredFiles
	return nil
}

// hashFile returns the SHA-256 digest of path, or ok=false if the file cannot be read.
func hashFile(path string) ([sha256.Size]byte, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return [sha256.Size]byte{}, false
	}
	return sha256.Sum256(data), true
}

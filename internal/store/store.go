package store

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
)

var (
	ErrUserNotFound       = errors.New("user not found")
	ErrUserExists         = errors.New("user already exists")
	ErrDeviceNotFound     = errors.New("device not found")
	ErrDeviceExists       = errors.New("device already exists")
	ErrInviteInvalid      = errors.New("invite is invalid or expired")
	ErrPasskeyNotFound    = errors.New("passkey not found")
	ErrLastPasskey        = errors.New("cannot remove the last remaining passkey")
	ErrDeletionInProgress = errors.New("user deletion is already in progress")
)

// Options controls Store initialization and lifecycle callbacks.
type Options struct {
	// AutoSeedConfig writes DefaultConfigYAML() when config.yml does not exist yet.
	AutoSeedConfig bool
	// LookupEnv overrides os.LookupEnv for BLKHOLE_* env vars (primarily for tests).
	LookupEnv func(string) (string, bool)
	// OnChange is invoked serialized under rebuildMu after any persisted config/user change.
	OnChange func()
	// OnUserDeleted is invoked when a user is deleted and before registering a fresh account for a username so log buffers can drop entries.
	OnUserDeleted func(username string)
	// Now overrides time.Now for deterministic expiry tests.
	Now func() time.Time
}

// UserSummary is a read-only overview of a user for CLI/status output.
type UserSummary struct {
	Username string `json:"username"`
	Devices  int    `json:"devices"`
	Passkeys int    `json:"passkeys"`
	Logging  bool   `json:"logging"`
}

// UserSnapshot bundles cloned config and auth state for a single user.
type UserSnapshot struct {
	Username   string
	AccountGen uint64
	Config     *config.UserConfig
	Auth       *config.UserAuth
}

const maxUserListFileBytes = 16 << 20

type userEntry struct {
	mu             sync.Mutex
	gen            uint64
	username       string
	cfg            *config.UserConfig
	auth           *config.UserAuth
	lastConfigHash [sha256.Size]byte
	lastListHashes map[string][sha256.Size]byte
	deleting       atomic.Bool
	deleted        bool
	cleaning       bool
}

// Store manages single-writer YAML persistence and in-memory state.
// Lock order: entry.mu -> configMu.RLock; configMu/invitesMu/usersMu are leaf locks; rebuildMu is never held under entry.mu.
type Store struct {
	paths         Paths
	lookupEnv     func(string) (string, bool)
	now           func() time.Time
	onChange      func()
	onUserDeleted func(string)

	configMu   sync.RWMutex
	global     *config.GlobalConfig
	lastReload time.Time

	invitesMu sync.Mutex
	invites   map[string]Invite
	dlTokens  map[string]DownloadToken

	usersMu     sync.RWMutex
	users       map[string]*userEntry
	nextUserGen atomic.Uint64

	oauthRotatedMu      sync.Mutex
	oauthRotated        map[[sha256.Size]byte]rotatedRefreshRef
	oauthPendingRevoked map[string]struct{}

	rebuildMu sync.Mutex
}

// Open initializes data directories and loads config/config.yml and all users.
func Open(paths Paths, opts Options) (*Store, error) {
	if opts.LookupEnv == nil {
		opts.LookupEnv = os.LookupEnv
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}

	// Fail fast on legacy top-level layout before creating directories or auto-seeding config/config.yml.
	if err := DetectLegacyLayout(paths); err != nil {
		return nil, err
	}

	// Ensure core runtime directories exist.
	for _, dir := range []string{paths.DataDir, paths.ConfigDir, paths.UsersDir, paths.LogsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create directory %q: %w", dir, err)
		}
	}

	s := &Store{
		paths:               paths,
		lookupEnv:           opts.LookupEnv,
		now:                 opts.Now,
		onChange:            opts.OnChange,
		onUserDeleted:       opts.OnUserDeleted,
		invites:             make(map[string]Invite),
		dlTokens:            make(map[string]DownloadToken),
		users:               make(map[string]*userEntry),
		oauthRotated:        make(map[[sha256.Size]byte]rotatedRefreshRef),
		oauthPendingRevoked: make(map[string]struct{}),
	}

	// Load global config.yml (or seed default starter config on first run).
	global, err := s.loadGlobalFromDisk(true, opts.AutoSeedConfig)
	if err != nil {
		return nil, err
	}
	s.global = global
	s.lastReload = s.now()

	// Load every existing config/users/<name>/{config.yml,auth.yml} pair.
	if err := s.loadAllUsersFromDisk(global); err != nil {
		return nil, err
	}

	return s, nil
}

// Paths returns the resolved filesystem paths managed by this store.
func (s *Store) Paths() Paths { return s.paths }

// SetOnChange registers or replaces the serialized snapshot-rebuild callback.
func (s *Store) SetOnChange(fn func()) {
	s.rebuildMu.Lock()
	s.onChange = fn
	s.rebuildMu.Unlock()
}

// SetOnUserDeleted registers a hook invoked on user deletion, reset --all, and fresh registration log cleanup.
func (s *Store) SetOnUserDeleted(fn func(string)) {
	s.rebuildMu.Lock()
	s.onUserDeleted = fn
	s.rebuildMu.Unlock()
}

// GlobalConfig returns a deep clone of the current config.yml.
func (s *Store) GlobalConfig() *config.GlobalConfig {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	return cloneGlobalConfig(s.global)
}

// LastReload returns the timestamp of the last successful config load/reload.
func (s *Store) LastReload() time.Time {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	return s.lastReload
}

// ReloadConfig reloads and validates config.yml, keeping the previous config on error.
func (s *Store) ReloadConfig() error {
	global, err := s.loadGlobalFromDisk(false, false)
	if err != nil {
		return err
	}

	// Verify every active user config remains valid against the candidate global config.
	for _, u := range s.SnapshotUsers() {
		if err := config.ValidateUserConfig(u.Config, global); err != nil {
			return fmt.Errorf("reload config invalidates user %q: %w", u.Username, err)
		}
	}

	// Swap global config atomically before publishing a new snapshot.
	s.configMu.Lock()
	s.global = global
	s.lastReload = s.now()
	s.configMu.Unlock()

	s.notifyChange()
	return nil
}

// ReloadUserFromDisk reloads config/users/<name>/config.yml after external edits, skipping self-writes via hash.
func (s *Store) ReloadUserFromDisk(username string) (bool, error) {
	entry, ok := s.lookupEntry(username)
	if !ok {
		return false, ErrUserNotFound
	}

	entry.mu.Lock()
	if entry.deleted || entry.deleting.Load() {
		entry.mu.Unlock()
		return false, ErrUserNotFound
	}

	// Read and hash under entry.mu so bytes stay consistent with lastConfigHash.
	data, err := os.ReadFile(s.paths.UserConfigPath(username))
	if err != nil {
		entry.mu.Unlock()
		return false, err
	}
	sum := sha256.Sum256(data)
	if sum == entry.lastConfigHash {
		entry.mu.Unlock()
		return false, nil
	}

	// Parse and validate against the current global config before mutating state.
	parsed, err := config.ParseUserConfig(data)
	if err != nil {
		entry.mu.Unlock()
		return false, fmt.Errorf("parse config/users/%s/config.yml: %w", username, err)
	}
	global := s.GlobalConfig()
	if err := config.ValidateUserConfig(parsed, global); err != nil {
		entry.mu.Unlock()
		return false, fmt.Errorf("validate config/users/%s/config.yml: %w", username, err)
	}

	// Sync device hashes in auth.yml if the admin manually added or removed devices.
	nextAuth := cloneUserAuth(entry.auth)
	authChanged, err := syncAuthDevices(nextAuth, parsed.Devices)
	if err != nil {
		entry.mu.Unlock()
		return false, err
	}
	if authChanged {
		if err := s.writeUserAuthLocked(username, nextAuth); err != nil {
			entry.mu.Unlock()
			return false, err
		}
		entry.auth = nextAuth
	}

	entry.cfg = parsed
	entry.lastConfigHash = sum
	s.seedUserListHashesLocked(entry)
	entry.mu.Unlock()

	s.notifyChange()
	return true, nil
}

// SnapshotUsers returns cloned UserConfig + UserAuth for every active user.
func (s *Store) SnapshotUsers() []UserSnapshot {
	s.usersMu.RLock()
	entries := make([]*userEntry, 0, len(s.users))
	for _, e := range s.users {
		entries = append(entries, e)
	}
	s.usersMu.RUnlock()

	out := make([]UserSnapshot, 0, len(entries))
	for _, e := range entries {
		e.mu.Lock()
		if !e.deleted {
			out = append(out, UserSnapshot{
				Username:   e.username,
				AccountGen: e.gen,
				Config:     cloneUserConfig(e.cfg),
				Auth:       s.filterPendingRevokedGrants(e.username, cloneUserAuth(e.auth)),
			})
		}
		e.mu.Unlock()
	}
	slices.SortFunc(out, func(a, b UserSnapshot) int { return strings.Compare(a.Username, b.Username) })
	return out
}

// ListUsers returns sorted summary records for all registered users.
func (s *Store) ListUsers() []UserSummary {
	snaps := s.SnapshotUsers()
	out := make([]UserSummary, 0, len(snaps))
	for _, u := range snaps {
		out = append(out, UserSummary{
			Username: u.Username,
			Devices:  len(u.Config.Devices),
			Passkeys: len(u.Auth.WebAuthn.Passkeys),
			Logging:  u.Config.Settings.LoggingEnabled(),
		})
	}
	return out
}

// UserExists reports whether a registered user with username exists.
func (s *Store) UserExists(username string) bool {
	_, ok := s.lookupEntry(username)
	return ok
}

// UserAccountGen returns the active account generation for username, or 0 if not active.
func (s *Store) UserAccountGen(username string) uint64 {
	entry, ok := s.lookupEntry(username)
	if !ok {
		return 0
	}
	return entry.gen
}

// GetUser returns deep clones of a user's config and auth records.
func (s *Store) GetUser(username string) (*config.UserConfig, *config.UserAuth, error) {
	entry, ok := s.lookupEntry(username)
	if !ok {
		return nil, nil, ErrUserNotFound
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.deleted {
		return nil, nil, ErrUserNotFound
	}
	return cloneUserConfig(entry.cfg), s.filterPendingRevokedGrants(username, cloneUserAuth(entry.auth)), nil
}

// UpdateUserConfig mutates, validates, and atomically persists users/<username>.yml.
func (s *Store) UpdateUserConfig(username string, mutate func(*config.UserConfig) error) error {
	entry, ok := s.lookupEntry(username)
	if !ok {
		return ErrUserNotFound
	}

	entry.mu.Lock()
	if entry.deleted {
		entry.mu.Unlock()
		return ErrUserNotFound
	}

	// Mutate a clone so failed validation never corrupts in-memory state.
	candidate := cloneUserConfig(entry.cfg)
	if err := mutate(candidate); err != nil {
		entry.mu.Unlock()
		return err
	}
	// Device hashes live in auth.yml; only AddDevice and RemoveDevice keep them in sync.
	if !maps.Equal(candidate.Devices, entry.cfg.Devices) {
		entry.mu.Unlock()
		return fmt.Errorf("devices must be modified via AddDevice or RemoveDevice")
	}
	global := s.GlobalConfig()
	normalizeUserListSources(candidate)
	if err := config.ValidateUserConfig(candidate, global); err != nil {
		entry.mu.Unlock()
		return err
	}

	// Persist atomically before committing to memory.
	hash, err := s.writeUserConfigLocked(username, candidate)
	if err != nil {
		entry.mu.Unlock()
		return err
	}
	entry.cfg = candidate
	entry.lastConfigHash = hash
	entry.mu.Unlock()

	s.notifyChange()
	return nil
}

// SetUserList atomically creates or replaces a user list under entry.mu.
// When fileRules != nil, it writes config/users/<username>/lists/<name>.yml (0600)
// confined via os.OpenRoot, references ./lists/<name>.yml in config.yml, and rolls
// back on error. When fileRules == nil, it cleans up any previously managed file
// that is no longer referenced by any list in config.yml.
func (s *Store) SetUserList(username, name string, def config.ListDef, fileRules *config.ListFile) error {
	if err := config.ValidateListName(name); err != nil {
		return err
	}
	entry, ok := s.lookupEntry(username)
	if !ok {
		return ErrUserNotFound
	}

	entry.mu.Lock()
	if entry.deleted {
		entry.mu.Unlock()
		return ErrUserNotFound
	}

	candidate := cloneUserConfig(entry.cfg)
	prevDef, hadPrev := candidate.Lists[name]
	if candidate.Lists == nil {
		candidate.Lists = make(map[string]config.ListDef)
	}

	var (
		fileData []byte
		filename string
	)
	if fileRules != nil {
		if err := config.ValidateListFile(fileRules); err != nil {
			entry.mu.Unlock()
			return err
		}
		var err error
		fileData, err = config.MarshalListFile(fileRules)
		if err != nil {
			entry.mu.Unlock()
			return fmt.Errorf("marshal config/users/%s/lists/%s.yml: %w", username, name, err)
		}
		if int64(len(fileData)) > maxUserListFileBytes {
			entry.mu.Unlock()
			return fmt.Errorf("list file %q exceeds maximum size of %d bytes", name+".yml", maxUserListFileBytes)
		}
		filename = name + ".yml"
		// Refuse overwriting a file referenced by another list in the same account.
		for otherName, otherDef := range entry.cfg.Lists {
			if otherName == name {
				continue
			}
			if otherFile, ok := config.ParseUserListSource(otherDef.Source); ok && otherFile == filename {
				entry.mu.Unlock()
				return fmt.Errorf("list file %q is already referenced by list %q", config.UserListSource(name), otherName)
			}
		}
		candidate.Lists[name] = config.ListDef{
			Source: config.UserListSource(name),
			Block:  slices.Clone(def.Block),
			Allow:  slices.Clone(def.Allow),
		}
	} else {
		candidate.Lists[name] = config.ListDef{
			Source: strings.TrimSpace(def.Source),
			Block:  slices.Clone(def.Block),
			Allow:  slices.Clone(def.Allow),
		}
	}

	normalizeUserListSources(candidate)
	if err := config.ValidateUserConfig(candidate, s.GlobalConfig()); err != nil {
		entry.mu.Unlock()
		return err
	}

	listsDir := s.paths.UserListsDir(username)
	var dirSyncErr, cleanupErr error

	if fileRules != nil {
		// Retain a confined hardlink backup of the original inode until config.yml commits so
		// rollback restores by rename without needing new disk blocks.
		backupName, hadPrevFile, backupErr := backupFileInRoot(listsDir, filename)
		if backupErr != nil {
			entry.mu.Unlock()
			return fmt.Errorf("backup existing list file %q: %w", filename, backupErr)
		}

		if err := WriteFileAtomicInRoot(listsDir, filename, fileData, 0o600); err != nil {
			if !errors.Is(err, ErrDirSync) {
				if hadPrevFile {
					_ = removeFileInRoot(listsDir, backupName)
				}
				entry.mu.Unlock()
				return err
			}
			dirSyncErr = err
		}

		cfgHash, cfgErr := s.writeUserConfigLocked(username, candidate)
		if cfgErr != nil && !errors.Is(cfgErr, ErrDirSync) {
			var rollbackErr error
			if hadPrevFile {
				rollbackErr = restoreBackupInRoot(listsDir, backupName, filename)
			} else {
				rollbackErr = removeFileInRoot(listsDir, filename)
			}
			entry.mu.Unlock()
			return errors.Join(cfgErr, rollbackErr)
		}
		if cfgErr != nil {
			dirSyncErr = errors.Join(dirSyncErr, cfgErr)
		}
		if hadPrevFile {
			cleanupErr = errors.Join(cleanupErr, removeFileInRoot(listsDir, backupName))
		}

		entry.cfg = candidate
		entry.lastConfigHash = cfgHash
		if entry.lastListHashes == nil {
			entry.lastListHashes = make(map[string][sha256.Size]byte)
		}
		entry.lastListHashes[filename] = sha256.Sum256(fileData)

		// Clean up a differently named previous list file if no longer referenced.
		if hadPrev {
			if prevFile, ok := config.ParseUserListSource(prevDef.Source); ok && prevFile != filename && !isUserListFileReferenced(candidate, prevFile) {
				if rmErr := removeFileInRoot(listsDir, prevFile); rmErr != nil {
					cleanupErr = errors.Join(cleanupErr, rmErr)
				}
				delete(entry.lastListHashes, prevFile)
			}
		}
	} else {
		cfgHash, cfgErr := s.writeUserConfigLocked(username, candidate)
		if cfgErr != nil && !errors.Is(cfgErr, ErrDirSync) {
			entry.mu.Unlock()
			return cfgErr
		}
		dirSyncErr = cfgErr

		entry.cfg = candidate
		entry.lastConfigHash = cfgHash

		// Clean up previously managed YAML file if no longer referenced by any list.
		if hadPrev {
			if prevFile, ok := config.ParseUserListSource(prevDef.Source); ok && !isUserListFileReferenced(candidate, prevFile) {
				if rmErr := removeFileInRoot(listsDir, prevFile); rmErr != nil {
					cleanupErr = errors.Join(cleanupErr, rmErr)
				}
				delete(entry.lastListHashes, prevFile)
			}
		}
	}

	entry.mu.Unlock()
	s.notifyChange()
	return errors.Join(dirSyncErr, cleanupErr)
}

// DeleteUserList removes a user list from config.yml and cleans up its managed
// lists/<name>.yml file when unreferenced. Refuses deletion if referenced by
// baseline or any schedule.
func (s *Store) DeleteUserList(username, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("list name is required")
	}
	entry, ok := s.lookupEntry(username)
	if !ok {
		return ErrUserNotFound
	}

	entry.mu.Lock()
	if entry.deleted {
		entry.mu.Unlock()
		return ErrUserNotFound
	}

	prevDef, exists := entry.cfg.Lists[name]
	if !exists {
		entry.mu.Unlock()
		return fmt.Errorf("user list %q not found", name)
	}
	if entry.cfg.Baseline != nil && slices.Contains(*entry.cfg.Baseline, name) {
		entry.mu.Unlock()
		return fmt.Errorf("cannot delete list %q: still referenced by baseline (update baseline first)", name)
	}
	for schedName, sched := range entry.cfg.Schedules {
		if slices.Contains(sched.Lists, name) {
			entry.mu.Unlock()
			return fmt.Errorf("cannot delete list %q: still referenced by schedule %q (update or delete the schedule first)", name, schedName)
		}
	}

	candidate := cloneUserConfig(entry.cfg)
	delete(candidate.Lists, name)
	normalizeUserListSources(candidate)
	if err := config.ValidateUserConfig(candidate, s.GlobalConfig()); err != nil {
		entry.mu.Unlock()
		return err
	}

	cfgHash, cfgErr := s.writeUserConfigLocked(username, candidate)
	if cfgErr != nil && !errors.Is(cfgErr, ErrDirSync) {
		entry.mu.Unlock()
		return cfgErr
	}

	entry.cfg = candidate
	entry.lastConfigHash = cfgHash

	var rmErr error
	if prevFile, ok := config.ParseUserListSource(prevDef.Source); ok && !isUserListFileReferenced(candidate, prevFile) {
		rmErr = removeFileInRoot(s.paths.UserListsDir(username), prevFile)
		delete(entry.lastListHashes, prevFile)
	}

	entry.mu.Unlock()
	s.notifyChange()
	return errors.Join(cfgErr, rmErr)
}

// GetUserWithListFiles returns a cloned UserConfig and parsed YAML files for all
// user-local list sources read atomically under the same entry lock.
func (s *Store) GetUserWithListFiles(username string) (*config.UserConfig, map[string]*config.ListFile, error) {
	entry, exists := s.lookupEntry(username)
	if !exists {
		return nil, nil, ErrUserNotFound
	}

	entry.mu.Lock()
	if entry.deleted {
		entry.mu.Unlock()
		return nil, nil, ErrUserNotFound
	}
	cfg := cloneUserConfig(entry.cfg)
	listsDir := s.paths.UserListsDir(username)
	rawFiles := make(map[string][]byte)
	for name, def := range cfg.Lists {
		filename, ok := config.ParseUserListSource(strings.TrimSpace(def.Source))
		if !ok {
			continue
		}
		if data, found, err := readFileInRoot(listsDir, filename, maxUserListFileBytes); err == nil && found {
			rawFiles[name] = data
		}
	}
	entry.mu.Unlock()

	parsed := make(map[string]*config.ListFile, len(rawFiles))
	for name, data := range rawFiles {
		if lf, err := config.ParseListFile(data); err == nil && lf != nil {
			parsed[name] = lf
		}
	}
	return cfg, parsed, nil
}

// ReadUserListFile reads and parses a user-scoped YAML list file confined to
// config/users/<username>/lists/ via os.OpenRoot.
func (s *Store) ReadUserListFile(username, source string) (*config.ListFile, error) {
	filename, ok := config.ParseUserListSource(strings.TrimSpace(source))
	if !ok {
		return nil, fmt.Errorf("invalid user list source %q", source)
	}
	entry, exists := s.lookupEntry(username)
	if !exists {
		return nil, ErrUserNotFound
	}

	entry.mu.Lock()
	if entry.deleted {
		entry.mu.Unlock()
		return nil, ErrUserNotFound
	}
	data, found, err := readFileInRoot(s.paths.UserListsDir(username), filename, maxUserListFileBytes)
	entry.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, os.ErrNotExist
	}
	return config.ParseListFile(data)
}

// SyncUserListHashes compares referenced config/users/<username>/lists/*.yml files
// against their last recorded SHA-256 digests and reports whether any changed externally.
func (s *Store) SyncUserListHashes(username string) bool {
	entry, ok := s.lookupEntry(username)
	if !ok {
		return false
	}

	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.deleted || entry.deleting.Load() {
		return false
	}
	return s.reconcileUserListHashesLocked(entry)
}

func (s *Store) seedUserListHashesLocked(entry *userEntry) {
	_ = s.reconcileUserListHashesLocked(entry)
}

func (s *Store) reconcileUserListHashesLocked(entry *userEntry) bool {
	referenced := referencedUserListFiles(entry.cfg)
	if entry.lastListHashes == nil {
		entry.lastListHashes = make(map[string][sha256.Size]byte)
	}

	// Drop digests for files no longer referenced by this user's config.
	for fn := range entry.lastListHashes {
		if _, keep := referenced[fn]; !keep {
			delete(entry.lastListHashes, fn)
		}
	}
	if len(referenced) == 0 {
		return false
	}

	listsDir := s.paths.UserListsDir(entry.username)
	root, err := os.OpenRoot(listsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			changed := false
			for fn := range referenced {
				if _, had := entry.lastListHashes[fn]; had {
					delete(entry.lastListHashes, fn)
					changed = true
				}
			}
			return changed
		}
		return false
	}
	defer root.Close()

	changed := false
	for fn := range referenced {
		f, err := root.Open(fn)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if _, had := entry.lastListHashes[fn]; had {
					delete(entry.lastListHashes, fn)
					changed = true
				}
			}
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(f, maxUserListFileBytes+1))
		_ = f.Close()
		if readErr != nil || len(data) > maxUserListFileBytes {
			continue
		}
		sum := sha256.Sum256(data)
		if prev, had := entry.lastListHashes[fn]; !had || prev != sum {
			entry.lastListHashes[fn] = sum
			changed = true
		}
	}
	return changed
}

func normalizeUserListSources(cfg *config.UserConfig) {
	if cfg == nil {
		return
	}
	for k, def := range cfg.Lists {
		if fn, ok := config.ParseUserListSource(def.Source); ok {
			def.Source = "./lists/" + fn
			cfg.Lists[k] = def
		}
	}
}

func referencedUserListFiles(cfg *config.UserConfig) map[string]struct{} {
	out := make(map[string]struct{})
	if cfg == nil {
		return out
	}
	for _, def := range cfg.Lists {
		if fn, ok := config.ParseUserListSource(def.Source); ok {
			out[fn] = struct{}{}
		}
	}
	return out
}

func isUserListFileReferenced(cfg *config.UserConfig, filename string) bool {
	_, ok := referencedUserListFiles(cfg)[filename]
	return ok
}

func readFileInRoot(dir, name string, maxBytes int64) ([]byte, bool, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer root.Close()

	f, err := root.Open(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(data)) > maxBytes {
		return nil, false, fmt.Errorf("file %q exceeds maximum size (%d bytes)", name, maxBytes)
	}
	return data, true, nil
}

// AddDevice adds a device to users/<username>.yml and generates its DNS hash in auth.yml.
func (s *Store) AddDevice(username, deviceName string, osVal config.OS) (string, error) {
	if err := config.ValidateDeviceName(deviceName); err != nil {
		return "", err
	}
	if err := config.ValidateOS(osVal); err != nil {
		return "", err
	}

	entry, ok := s.lookupEntry(username)
	if !ok {
		return "", ErrUserNotFound
	}

	entry.mu.Lock()
	if entry.deleted {
		entry.mu.Unlock()
		return "", ErrUserNotFound
	}
	if _, exists := entry.cfg.Devices[deviceName]; exists {
		entry.mu.Unlock()
		return "", ErrDeviceExists
	}

	// Prepare cloned config and auth records with a fresh device hash.
	devHash, err := generateDeviceHash()
	if err != nil {
		entry.mu.Unlock()
		return "", err
	}
	nextCfg := cloneUserConfig(entry.cfg)
	if nextCfg.Devices == nil {
		nextCfg.Devices = make(map[string]config.OS)
	}
	nextCfg.Devices[deviceName] = osVal

	nextAuth := cloneUserAuth(entry.auth)
	if nextAuth.Devices == nil {
		nextAuth.Devices = make(map[string]string)
	}
	nextAuth.Devices[deviceName] = devHash

	// Validate and write both files atomically before updating RAM.
	if err := config.ValidateUserConfig(nextCfg, s.GlobalConfig()); err != nil {
		entry.mu.Unlock()
		return "", err
	}
	if err := s.writeUserAuthLocked(username, nextAuth); err != nil {
		entry.mu.Unlock()
		return "", err
	}
	cfgHash, err := s.writeUserConfigLocked(username, nextCfg)
	if err != nil {
		// Roll back auth.yml on partial failure so files stay consistent, surfacing any rollback error.
		if rbErr := s.writeUserAuthLocked(username, entry.auth); rbErr != nil {
			err = errors.Join(err, fmt.Errorf("rollback config/users/%s/auth.yml: %w", username, rbErr))
		}
		entry.mu.Unlock()
		return "", err
	}

	entry.auth = nextAuth
	entry.cfg = nextCfg
	entry.lastConfigHash = cfgHash
	entry.mu.Unlock()

	s.notifyChange()
	return devHash, nil
}

// RemoveDevice removes a device from auth.yml, users/<username>.yml, and explicit schedules.
func (s *Store) RemoveDevice(username, deviceName string) error {
	entry, ok := s.lookupEntry(username)
	if !ok {
		return ErrUserNotFound
	}

	entry.mu.Lock()
	if entry.deleted {
		entry.mu.Unlock()
		return ErrUserNotFound
	}
	if _, exists := entry.cfg.Devices[deviceName]; !exists {
		entry.mu.Unlock()
		return ErrDeviceNotFound
	}

	nextCfg := cloneUserConfig(entry.cfg)
	delete(nextCfg.Devices, deviceName)

	// Strip the removed device from explicit schedule device lists; delete schedules left with no devices.
	for schedName, sched := range nextCfg.Schedules {
		if sched.Devices.All {
			continue
		}
		filtered := slices.DeleteFunc(slices.Clone(sched.Devices.Names), func(d string) bool {
			return d == deviceName
		})
		if len(filtered) == 0 {
			delete(nextCfg.Schedules, schedName)
		} else {
			sched.Devices.Names = filtered
			nextCfg.Schedules[schedName] = sched
		}
	}

	nextAuth := cloneUserAuth(entry.auth)
	delete(nextAuth.Devices, deviceName)

	// Persist config before auth so startup cleanup drops an orphaned hash rather than rotating a live device hash.
	if err := config.ValidateUserConfig(nextCfg, s.GlobalConfig()); err != nil {
		entry.mu.Unlock()
		return err
	}
	cfgHash, err := s.writeUserConfigLocked(username, nextCfg)
	if err != nil {
		entry.mu.Unlock()
		return err
	}
	if err := s.writeUserAuthLocked(username, nextAuth); err != nil {
		if _, rbErr := s.writeUserConfigLocked(username, entry.cfg); rbErr != nil {
			err = errors.Join(err, fmt.Errorf("rollback config/users/%s/config.yml: %w", username, rbErr))
		}
		entry.mu.Unlock()
		return err
	}

	entry.auth = nextAuth
	entry.cfg = nextCfg
	entry.lastConfigHash = cfgHash
	entry.mu.Unlock()

	s.notifyChange()
	return nil
}

// UpdateAuth mutates a user's auth record atomically under entry.mu.
func (s *Store) UpdateAuth(username string, mutate func(*config.UserAuth) error) error {
	entry, ok := s.lookupEntry(username)
	if !ok {
		return ErrUserNotFound
	}

	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.deleted || entry.deleting.Load() {
		return ErrUserNotFound
	}

	nextAuth := cloneUserAuth(entry.auth)
	if err := mutate(nextAuth); err != nil {
		return err
	}
	if err := s.writeUserAuthLocked(username, nextAuth); err != nil {
		if !errors.Is(err, ErrDirSync) {
			return err
		}
		// Atomic rename already committed on disk; keep in-memory state consistent.
		entry.auth = nextAuth
		return err
	}
	entry.auth = nextAuth
	return nil
}

// UpdatePasskeys mutates a user's WebAuthn credentials atomically on disk.
func (s *Store) UpdatePasskeys(username string, mutate func(*config.WebAuthnAuth) error) error {
	return s.UpdateAuth(username, func(auth *config.UserAuth) error {
		return mutate(&auth.WebAuthn)
	})
}

// RemovePasskey deletes a passkey by ID, refusing to delete the last remaining passkey.
func (s *Store) RemovePasskey(username, credentialID string) error {
	return s.UpdatePasskeys(username, func(wa *config.WebAuthnAuth) error {
		idx := slices.IndexFunc(wa.Passkeys, func(pk config.PasskeyRecord) bool {
			return pk.ID == credentialID
		})
		if idx < 0 {
			return ErrPasskeyNotFound
		}
		if len(wa.Passkeys) <= 1 {
			return ErrLastPasskey
		}
		wa.Passkeys = slices.Delete(wa.Passkeys, idx, idx+1)
		return nil
	})
}

// RegenerateMCPToken replaces a user's MCP bearer token hash and returns the plaintext token once.
func (s *Store) RegenerateMCPToken(username string) (string, error) {
	entry, ok := s.lookupEntry(username)
	if !ok {
		return "", ErrUserNotFound
	}

	plaintext, err := generateMCPToken()
	if err != nil {
		return "", err
	}

	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.deleted {
		return "", ErrUserNotFound
	}

	nextAuth := cloneUserAuth(entry.auth)
	nextAuth.MCPToken = HashMCPToken(plaintext)
	if err := s.writeUserAuthLocked(username, nextAuth); err != nil {
		return "", err
	}
	entry.auth = nextAuth
	return plaintext, nil
}

// AuthenticateMCPToken verifies a bearer token in constant time and returns the matching username.
func (s *Store) AuthenticateMCPToken(plaintext string) (string, bool) {
	if strings.TrimSpace(plaintext) == "" {
		return "", false
	}
	target := sha256.Sum256([]byte(plaintext))

	// Snapshot entries briefly under usersMu, then compare hashes across all users without short-circuiting.
	s.usersMu.RLock()
	entries := make([]*userEntry, 0, len(s.users))
	for _, e := range s.users {
		entries = append(entries, e)
	}
	s.usersMu.RUnlock()

	var matchedUser string
	matched := 0
	for _, e := range entries {
		e.mu.Lock()
		deleted := e.deleted
		stored := e.auth.MCPToken
		username := e.username
		e.mu.Unlock()

		if deleted {
			continue
		}
		digest, ok := parseMCPTokenDigest(stored)
		if !ok {
			continue
		}
		if subtle.ConstantTimeCompare(target[:], digest) == 1 {
			matchedUser = username
			matched = 1
		}
	}
	return matchedUser, matched == 1
}

// CreateInvite creates a RAM-only single-use invite or recovery link.
func (s *Store) CreateInvite(mode InviteMode, username string, ttl time.Duration) (Invite, error) {
	if ttl <= 0 {
		ttl = s.GlobalConfig().Settings.EffectiveInviteTTL()
	}

	// Validate username for the invite mode and capture account generation for recovery links.
	var accountGen uint64
	switch mode {
	case InviteNew:
		if username != "" {
			if err := config.ValidateUsername(username); err != nil {
				return Invite{}, err
			}
			if s.isUsernameReserved(username) {
				return Invite{}, ErrUserExists
			}
		}
	case InviteResetAuth:
		if username == "" {
			return Invite{}, fmt.Errorf("username is required for %s", mode)
		}
		entry, ok := s.lookupEntry(username)
		if !ok {
			return Invite{}, ErrUserNotFound
		}
		accountGen = entry.gen
	case InviteResetAll:
		return Invite{}, fmt.Errorf("cannot create %s invite directly; use ResetUserAll", mode)
	default:
		return Invite{}, fmt.Errorf("unsupported invite mode %q", mode)
	}

	hash, err := generateShortHash()
	if err != nil {
		return Invite{}, err
	}

	now := s.now()
	inv := Invite{
		Hash:       hash,
		Mode:       mode,
		Username:   username,
		CreatedAt:  now,
		ExpiresAt:  now.Add(ttl),
		accountGen: accountGen,
	}

	s.invitesMu.Lock()
	s.pruneExpiredInvitesLocked(now)
	s.invites[hash] = inv
	s.invitesMu.Unlock()

	return inv, nil
}

// PeekInvite returns an active invite without consuming it.
func (s *Store) PeekInvite(hash string) (Invite, bool) {
	now := s.now()
	s.invitesMu.Lock()
	defer s.invitesMu.Unlock()
	s.pruneExpiredInvitesLocked(now)
	inv, ok := s.invites[hash]
	return inv, ok
}

// ListInvites returns all currently unexpired RAM invites sorted by creation time.
func (s *Store) ListInvites() []Invite {
	now := s.now()
	s.invitesMu.Lock()
	s.pruneExpiredInvitesLocked(now)
	out := make([]Invite, 0, len(s.invites))
	for _, inv := range s.invites {
		out = append(out, inv)
	}
	s.invitesMu.Unlock()

	slices.SortFunc(out, func(a, b Invite) int {
		if a.CreatedAt.Before(b.CreatedAt) {
			return -1
		}
		if a.CreatedAt.After(b.CreatedAt) {
			return 1
		}
		return strings.Compare(a.Hash, b.Hash)
	})
	return out
}

// CompleteInviteRegistration consumes an invite, enrolls the passkey, and returns a new MCP token.
func (s *Store) CompleteInviteRegistration(hash, chosenUsername, webauthnUserID string, passkey config.PasskeyRecord) (username string, mcpToken string, err error) {
	// Pop invite atomically so concurrent redemptions allow only one winner.
	now := s.now()
	s.invitesMu.Lock()
	s.pruneExpiredInvitesLocked(now)
	inv, ok := s.invites[hash]
	if !ok {
		s.invitesMu.Unlock()
		return "", "", ErrInviteInvalid
	}
	delete(s.invites, hash)
	s.invitesMu.Unlock()

	// Helper to restore the invite if validation or username collision fails before commit.
	restoreInvite := func() {
		s.invitesMu.Lock()
		if s.now().Before(inv.ExpiresAt) {
			s.invites[inv.Hash] = inv
		}
		s.invitesMu.Unlock()
	}

	// Determine and validate the target username.
	targetUser := inv.Username
	if targetUser == "" {
		targetUser = strings.TrimSpace(chosenUsername)
	}
	if err := config.ValidateUsername(targetUser); err != nil {
		restoreInvite()
		return "", "", err
	}

	// Generate fresh MCP token and WebAuthn handle if needed.
	mcpToken, err = generateMCPToken()
	if err != nil {
		restoreInvite()
		return "", "", err
	}
	if webauthnUserID == "" {
		webauthnUserID, err = generateWebAuthnUserID()
		if err != nil {
			restoreInvite()
			return "", "", err
		}
	}

	// Handle recovery (reset --auth), preserving devices and checking account generation.
	if inv.Mode == InviteResetAuth {
		entry, exists := s.lookupEntry(targetUser)
		if !exists {
			// Original account is gone; do not restore the stale recovery link.
			return "", "", ErrInviteInvalid
		}
		entry.mu.Lock()
		if entry.deleted || entry.deleting.Load() || entry.gen != inv.accountGen {
			entry.mu.Unlock()
			// Username now belongs to a different account instance; invalidate link permanently.
			return "", "", ErrInviteInvalid
		}
		nextAuth := cloneUserAuth(entry.auth)
		nextAuth.AuthRevision++
		nextAuth.MCPToken = HashMCPToken(mcpToken)
		if nextAuth.WebAuthn.UserID == "" {
			nextAuth.WebAuthn.UserID = webauthnUserID
		}
		nextAuth.WebAuthn.Passkeys = []config.PasskeyRecord{passkey}
		nextAuth.OAuth.Grants = nil

		writeErr := s.writeUserAuthLocked(targetUser, nextAuth)
		if writeErr != nil && !errors.Is(writeErr, ErrDirSync) {
			entry.mu.Unlock()
			restoreInvite()
			return "", "", writeErr
		}
		entry.auth = nextAuth
		entry.mu.Unlock()

		// Retire other recovery links for this account.
		s.invalidateRecoveryInvites(targetUser)
		if writeErr != nil {
			// Rename already succeeded; return credentials alongside ErrDirSync.
			return targetUser, mcpToken, writeErr
		}
		return targetUser, mcpToken, nil
	}

	// Handle new user creation by reserving the username under usersMu while holding entry.mu.
	loggingTrue := true
	newCfg := &config.UserConfig{
		Settings: config.UserSettings{
			Timezone: config.DefaultTimezone,
			Logging:  &loggingTrue,
		},
	}
	newAuth := &config.UserAuth{
		AuthRevision: 1,
		MCPToken:     HashMCPToken(mcpToken),
		WebAuthn: config.WebAuthnAuth{
			UserID:   webauthnUserID,
			Passkeys: []config.PasskeyRecord{passkey},
		},
	}

	// Snapshot cleanup hook before locking newEntry.mu (rebuildMu is never acquired under entry.mu).
	s.rebuildMu.Lock()
	delHook := s.onUserDeleted
	s.rebuildMu.Unlock()

	newEntry := &userEntry{
		gen:      s.nextUserGen.Add(1),
		username: targetUser,
		cfg:      newCfg,
		auth:     newAuth,
	}
	// Lock newEntry before inserting into s.users so no concurrent caller observes half-written state.
	newEntry.mu.Lock()

	s.usersMu.Lock()
	if _, exists := s.users[targetUser]; exists {
		s.usersMu.Unlock()
		newEntry.mu.Unlock()
		restoreInvite()
		return "", "", ErrUserExists
	}
	s.users[targetUser] = newEntry
	s.usersMu.Unlock()

	// Drop any orphaned in-memory query log buffers and on-disk logs/<name>/ before creating the new account.
	if delHook != nil {
		delHook(targetUser)
	}
	if err := os.RemoveAll(s.paths.UserLogsDir(targetUser)); err != nil {
		s.rollbackNewUser(targetUser, newEntry)
		restoreInvite()
		return "", "", fmt.Errorf("clean orphaned logs for %q: %w", targetUser, err)
	}

	// Stage auth.yml (0600) + config.yml (0600) in a hidden sibling directory and rename atomically
	// into config/users/<name>/ so an interrupted registration never leaves a visible partial account.
	if err := os.MkdirAll(s.paths.UsersDir, 0o755); err != nil {
		s.rollbackNewUser(targetUser, newEntry)
		restoreInvite()
		return "", "", fmt.Errorf("create users directory %q: %w", s.paths.UsersDir, err)
	}
	stagingDir, err := os.MkdirTemp(s.paths.UsersDir, "."+targetUser+".tmp-")
	if err != nil {
		s.rollbackNewUser(targetUser, newEntry)
		restoreInvite()
		return "", "", fmt.Errorf("create staging directory for %q: %w", targetUser, err)
	}
	rollbackStage := func() {
		_ = os.RemoveAll(stagingDir)
		s.rollbackNewUser(targetUser, newEntry)
		restoreInvite()
	}
	if err := os.Chmod(stagingDir, 0o755); err != nil {
		rollbackStage()
		return "", "", fmt.Errorf("chmod staging directory %q: %w", stagingDir, err)
	}

	authData, err := config.MarshalUserAuth(newAuth)
	if err != nil {
		rollbackStage()
		return "", "", fmt.Errorf("marshal config/users/%s/auth.yml: %w", targetUser, err)
	}
	cfgData, err := config.MarshalUserConfig(newCfg)
	if err != nil {
		rollbackStage()
		return "", "", fmt.Errorf("marshal config/users/%s/config.yml: %w", targetUser, err)
	}
	cfgHash := sha256.Sum256(cfgData)

	var dirSyncErr error
	if err := WriteFileAtomic(filepath.Join(stagingDir, "auth.yml"), authData, 0o600); err != nil {
		if !errors.Is(err, ErrDirSync) {
			rollbackStage()
			return "", "", err
		}
		dirSyncErr = err
	}
	if err := WriteFileAtomic(filepath.Join(stagingDir, "config.yml"), cfgData, 0o600); err != nil {
		if !errors.Is(err, ErrDirSync) {
			rollbackStage()
			return "", "", err
		}
		dirSyncErr = errors.Join(dirSyncErr, err)
	}

	userDir := s.paths.UserDir(targetUser)
	if err := os.Rename(stagingDir, userDir); err != nil {
		rollbackStage()
		return "", "", fmt.Errorf("publish user directory %q: %w", userDir, err)
	}
	if err := syncDir(s.paths.UsersDir); err != nil {
		dirSyncErr = errors.Join(dirSyncErr, fmt.Errorf("%w (%q): %w", ErrDirSync, s.paths.UsersDir, err))
	}
	newEntry.lastConfigHash = cfgHash
	newEntry.mu.Unlock()

	s.notifyChange()
	if dirSyncErr != nil {
		return targetUser, mcpToken, dirSyncErr
	}
	return targetUser, mcpToken, nil
}

func (s *Store) rollbackNewUser(username string, entry *userEntry) {
	entry.deleted = true
	s.usersMu.Lock()
	if s.users[username] == entry {
		delete(s.users, username)
	}
	s.usersMu.Unlock()
	entry.mu.Unlock()
}

// ResetUserAuth clears passkeys and MCP token, advances AuthRevision, and issues a recovery invite.
func (s *Store) ResetUserAuth(username string, ttl time.Duration) (Invite, error) {
	entry, ok := s.lookupEntry(username)
	if !ok {
		return Invite{}, ErrUserNotFound
	}

	entry.mu.Lock()
	if entry.deleted || entry.deleting.Load() {
		entry.mu.Unlock()
		return Invite{}, ErrUserNotFound
	}
	nextAuth := cloneUserAuth(entry.auth)
	nextAuth.AuthRevision++
	nextAuth.MCPToken = ""
	nextAuth.WebAuthn.Passkeys = nil
	nextAuth.OAuth.Grants = nil
	if err := s.writeUserAuthLocked(username, nextAuth); err != nil && !errors.Is(err, ErrDirSync) {
		entry.mu.Unlock()
		return Invite{}, err
	}
	entry.auth = nextAuth
	entry.mu.Unlock()

	// Retire any previously issued recovery links before issuing the replacement.
	s.purgeOAuthStateForUser(username)
	s.invalidateRecoveryInvites(username)
	return s.CreateInvite(InviteResetAuth, username, ttl)
}

// ResetUserAll deletes the user's state and creates a fresh named invite.
func (s *Store) ResetUserAll(username string, ttl time.Duration) (Invite, error) {
	if !s.UserExists(username) {
		return Invite{}, ErrUserNotFound
	}
	if err := s.DeleteUser(username); err != nil {
		return Invite{}, err
	}
	return s.CreateInvite(InviteNew, username, ttl)
}

// DeleteUser removes a user's config, auth, and logs while keeping the username reserved until cleanup succeeds.
func (s *Store) DeleteUser(username string) error {
	return s.deleteUser(username, "")
}

// DeleteUserIfMatch deletes username only if its active WebAuthn user_id matches expectedUserID.
func (s *Store) DeleteUserIfMatch(username, expectedUserID string) error {
	if strings.TrimSpace(expectedUserID) == "" {
		return ErrUserNotFound
	}
	return s.deleteUser(username, expectedUserID)
}

func (s *Store) deleteUser(username, expectedUserID string) error {
	// Look up the user entry (including failed deletions for retry).
	s.usersMu.RLock()
	entry, ok := s.users[username]
	s.usersMu.RUnlock()
	if !ok {
		return ErrUserNotFound
	}

	// Claim exclusive cleanup ownership under entry.mu.
	entry.mu.Lock()
	if expectedUserID != "" {
		if entry.deleted || entry.deleting.Load() || entry.auth == nil || entry.auth.WebAuthn.UserID != expectedUserID {
			entry.mu.Unlock()
			return ErrUserNotFound
		}
	}
	if entry.cleaning {
		entry.mu.Unlock()
		return ErrDeletionInProgress
	}
	entry.deleting.Store(true)
	entry.deleted = true
	entry.cleaning = true
	entry.mu.Unlock()

	// Invalidate open invites and in-memory OAuth replay state bound to this user.
	s.purgeOAuthStateForUser(username)
	s.invalidateUserInvites(username)

	// Publish updated DNS snapshot immediately.
	s.notifyChange()

	// Drop buffered query log entries before removing files from disk.
	s.rebuildMu.Lock()
	delHook := s.onUserDeleted
	s.rebuildMu.Unlock()
	if delHook != nil {
		delHook(username)
	}

	// Remove user directory (config, auth, lists) and log directory while keeping the username reserved.
	// Rename config/users/<name>/ to a hidden sibling before recursive removal so a crash mid-delete
	// never leaves a visible partial user directory that would block subsequent Store.Open calls.
	var errs []error
	if err := removeDirAtomic(s.paths.UserDir(username)); err != nil {
		errs = append(errs, err)
	}
	if err := os.RemoveAll(s.paths.UserLogsDir(username)); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		// Release cleanup claim while keeping entry reserved for retry.
		entry.mu.Lock()
		entry.cleaning = false
		entry.mu.Unlock()
		return errors.Join(errs...)
	}

	// Release the username after all on-disk files are removed.
	s.usersMu.Lock()
	if s.users[username] == entry {
		delete(s.users, username)
	}
	s.usersMu.Unlock()

	entry.mu.Lock()
	entry.cleaning = false
	entry.mu.Unlock()
	return nil
}

// CreateDownloadToken creates a 5-minute RAM token for /d/<token> bound to the account and device hash.
func (s *Store) CreateDownloadToken(username, deviceName string, ttl time.Duration) (DownloadToken, error) {
	if ttl <= 0 {
		ttl = DefaultDownloadTokenTTL
	}
	entry, ok := s.lookupEntry(username)
	if !ok {
		return DownloadToken{}, ErrUserNotFound
	}

	entry.mu.Lock()
	if entry.deleted || entry.deleting.Load() {
		entry.mu.Unlock()
		return DownloadToken{}, ErrUserNotFound
	}
	if _, exists := entry.cfg.Devices[deviceName]; !exists {
		entry.mu.Unlock()
		return DownloadToken{}, ErrDeviceNotFound
	}
	devHash := entry.auth.Devices[deviceName]
	accountGen := entry.gen
	entry.mu.Unlock()

	if devHash == "" {
		return DownloadToken{}, ErrDeviceNotFound
	}

	tok, err := generateShortHash()
	if err != nil {
		return DownloadToken{}, err
	}

	now := s.now()
	dl := DownloadToken{
		Token:      tok,
		Username:   username,
		DeviceName: deviceName,
		DeviceHash: devHash,
		CreatedAt:  now,
		ExpiresAt:  now.Add(ttl),
		accountGen: accountGen,
	}

	s.invitesMu.Lock()
	s.pruneExpiredDownloadTokensLocked(now)
	s.dlTokens[tok] = dl
	s.invitesMu.Unlock()

	return dl, nil
}

// LookupDownloadToken returns an unexpired /d/<token> entry without consuming it.
func (s *Store) LookupDownloadToken(token string) (DownloadToken, bool) {
	now := s.now()
	s.invitesMu.Lock()
	defer s.invitesMu.Unlock()
	s.pruneExpiredDownloadTokensLocked(now)
	dl, ok := s.dlTokens[token]
	return dl, ok
}

// ResolveDownloadToken validates a /d/<token> without consuming it and checks account and device liveness.
func (s *Store) ResolveDownloadToken(token string) (username, deviceName, deviceHash string, ok bool) {
	dl, found := s.LookupDownloadToken(token)
	if !found || dl.DeviceHash == "" {
		return "", "", "", false
	}

	entry, exists := s.lookupEntry(dl.Username)
	if !exists {
		return "", "", "", false
	}

	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.deleted || entry.deleting.Load() || entry.gen != dl.accountGen {
		return "", "", "", false
	}
	if _, devExists := entry.cfg.Devices[dl.DeviceName]; !devExists {
		return "", "", "", false
	}
	if entry.auth == nil || entry.auth.Devices[dl.DeviceName] != dl.DeviceHash {
		return "", "", "", false
	}
	return dl.Username, dl.DeviceName, dl.DeviceHash, true
}

// lookupEntry returns the active userEntry for username.
func (s *Store) lookupEntry(username string) (*userEntry, bool) {
	s.usersMu.RLock()
	e, ok := s.users[username]
	s.usersMu.RUnlock()
	if !ok || e.deleting.Load() {
		return nil, false
	}
	return e, true
}

// isUsernameReserved reports whether username is active or still being cleaned up.
func (s *Store) isUsernameReserved(username string) bool {
	s.usersMu.RLock()
	_, exists := s.users[username]
	s.usersMu.RUnlock()
	return exists
}

// invalidateUserInvites removes any pending invites bound to username.
func (s *Store) invalidateUserInvites(username string) {
	s.invitesMu.Lock()
	for h, inv := range s.invites {
		if inv.Username == username {
			delete(s.invites, h)
		}
	}
	s.invitesMu.Unlock()
}

// invalidateRecoveryInvites removes any pending auth-reset recovery links for username.
func (s *Store) invalidateRecoveryInvites(username string) {
	s.invitesMu.Lock()
	for h, inv := range s.invites {
		if inv.Mode == InviteResetAuth && inv.Username == username {
			delete(s.invites, h)
		}
	}
	s.invitesMu.Unlock()
}

func (s *Store) notifyChange() {
	s.rebuildMu.Lock()
	defer s.rebuildMu.Unlock()
	if s.onChange != nil {
		s.onChange()
	}
}

func (s *Store) pruneExpiredInvitesLocked(now time.Time) {
	for k, inv := range s.invites {
		if !now.Before(inv.ExpiresAt) {
			delete(s.invites, k)
		}
	}
}

func (s *Store) pruneExpiredDownloadTokensLocked(now time.Time) {
	for k, dl := range s.dlTokens {
		if !now.Before(dl.ExpiresAt) {
			delete(s.dlTokens, k)
		}
	}
}

func (s *Store) writeUserConfigLocked(username string, cfg *config.UserConfig) ([sha256.Size]byte, error) {
	data, err := config.MarshalUserConfig(cfg)
	if err != nil {
		return [sha256.Size]byte{}, fmt.Errorf("marshal config/users/%s/config.yml: %w", username, err)
	}
	sum := sha256.Sum256(data)
	if err := WriteFileAtomic(s.paths.UserConfigPath(username), data, 0o600); err != nil {
		if errors.Is(err, ErrDirSync) {
			// Rename already succeeded on disk; return the written hash alongside ErrDirSync.
			return sum, err
		}
		return [sha256.Size]byte{}, err
	}
	return sum, nil
}

func (s *Store) writeUserAuthLocked(username string, auth *config.UserAuth) error {
	data, err := config.MarshalUserAuth(auth)
	if err != nil {
		return fmt.Errorf("marshal config/users/%s/auth.yml: %w", username, err)
	}
	return WriteFileAtomic(s.paths.UserAuthPath(username), data, 0o600)
}

func (s *Store) loadGlobalFromDisk(allowMissingDefault, autoSeed bool) (*config.GlobalConfig, error) {
	data, err := os.ReadFile(s.paths.ConfigPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) || !allowMissingDefault {
			return nil, fmt.Errorf("read %q: %w", s.paths.ConfigPath, err)
		}
		// Start cleanly with the curated seed config when config.yml does not exist yet.
		cfg := config.DefaultGlobalConfig()
		if autoSeed {
			if writeErr := WriteFileAtomic(s.paths.ConfigPath, config.DefaultConfigYAML(), 0o644); writeErr != nil {
				// Read-only mount or restricted parent directory: log and continue with in-memory defaults.
				log.Printf("store: could not write starter config.yml at %q (continuing with defaults): %v", s.paths.ConfigPath, writeErr)
			}
		}
		if err := cfg.Settings.ApplyEnvOverrides(s.lookupEnv); err != nil {
			return nil, err
		}
		if err := config.ValidateGlobalConfig(cfg); err != nil {
			return nil, err
		}
		return cfg, nil
	}

	cfg, err := config.ParseGlobalConfig(data)
	if err != nil {
		return nil, fmt.Errorf("parse %q: %w", s.paths.ConfigPath, err)
	}
	if err := cfg.Settings.ApplyEnvOverrides(s.lookupEnv); err != nil {
		return nil, err
	}
	if err := config.ValidateGlobalConfig(cfg); err != nil {
		return nil, fmt.Errorf("validate %q: %w", s.paths.ConfigPath, err)
	}
	return cfg, nil
}

func (s *Store) loadAllUsersFromDisk(global *config.GlobalConfig) error {
	entries, err := os.ReadDir(s.paths.UsersDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read users directory %q: %w", s.paths.UsersDir, err)
	}

	for _, de := range entries {
		name := de.Name()
		// Each user lives in its own config/users/<name>/ directory; skip dotfiles and stray files.
		if !de.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}

		username := name
		if err := config.ValidateUsernameFormat(username); err != nil {
			return fmt.Errorf("invalid user directory %q: %w", name, err)
		}

		// Parse and validate config/users/<name>/config.yml.
		cfgData, err := os.ReadFile(s.paths.UserConfigPath(username))
		if err != nil {
			return fmt.Errorf("read config/users/%s/config.yml: %w", username, err)
		}
		userCfg, err := config.ParseUserConfig(cfgData)
		if err != nil {
			return fmt.Errorf("parse config/users/%s/config.yml: %w", username, err)
		}
		if err := config.ValidateUserConfig(userCfg, global); err != nil {
			return fmt.Errorf("validate config/users/%s/config.yml: %w", username, err)
		}

		// Load companion config/users/<name>/auth.yml (or initialize empty if missing).
		authPath := s.paths.UserAuthPath(username)
		var userAuth *config.UserAuth
		if authData, err := os.ReadFile(authPath); err == nil {
			userAuth, err = config.ParseUserAuth(authData)
			if err != nil {
				return fmt.Errorf("parse config/users/%s/auth.yml: %w", username, err)
			}
		} else if errors.Is(err, os.ErrNotExist) {
			userAuth = &config.UserAuth{}
		} else {
			return fmt.Errorf("read config/users/%s/auth.yml: %w", username, err)
		}

		// Ensure every device declared in config/users/<name>/config.yml has a hash in auth.yml.
		changed, err := syncAuthDevices(userAuth, userCfg.Devices)
		if err != nil {
			return err
		}
		if changed {
			if err := s.writeUserAuthLocked(username, userAuth); err != nil {
				return err
			}
		}

		entry := &userEntry{
			gen:            s.nextUserGen.Add(1),
			username:       username,
			cfg:            userCfg,
			auth:           userAuth,
			lastConfigHash: sha256.Sum256(cfgData),
			lastListHashes: make(map[string][sha256.Size]byte),
		}
		s.seedUserListHashesLocked(entry)
		s.users[username] = entry
	}

	return nil
}

// syncAuthDevices reconciles auth.Devices hashes with config/users/<name>/config.yml devices.
func syncAuthDevices(auth *config.UserAuth, devices map[string]config.OS) (bool, error) {
	changed := false
	if len(devices) > 0 && auth.Devices == nil {
		auth.Devices = make(map[string]string, len(devices))
	}

	// Remove hashes for devices no longer present in config/users/<name>/config.yml.
	for name := range auth.Devices {
		if _, exists := devices[name]; !exists {
			delete(auth.Devices, name)
			changed = true
		}
	}

	// Generate fresh hashes for devices added externally to config/users/<name>/config.yml.
	for name := range devices {
		if auth.Devices[name] == "" {
			h, err := generateDeviceHash()
			if err != nil {
				return false, err
			}
			auth.Devices[name] = h
			changed = true
		}
	}

	return changed, nil
}

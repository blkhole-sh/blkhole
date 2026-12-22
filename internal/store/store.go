package store

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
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
	// OnUserDeleted is invoked after a user is removed from memory so log buffers can drop entries.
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
	Username string
	Config   *config.UserConfig
	Auth     *config.UserAuth
}

type userEntry struct {
	mu             sync.Mutex
	gen            uint64
	username       string
	cfg            *config.UserConfig
	auth           *config.UserAuth
	lastConfigHash [sha256.Size]byte
	deleting       atomic.Bool
	deleted        bool
	cleaning       bool
}

// Store is the single-writer YAML state engine for blkhole.
//
// Lock ordering invariant (strictly acyclic):
//   - configMu, invitesMu, and usersMu are leaf locks (never acquire another lock).
//   - entry.mu may acquire configMu.RLock() for validation, never another entry.mu or rebuildMu.
//   - rebuildMu is acquired only after releasing entry.mu; OnChange may call read accessors.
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

	rebuildMu sync.Mutex
}

// Open initializes the data directories, loads (or seeds) config.yml, and loads
// all existing user config/auth pairs from users/.
func Open(paths Paths, opts Options) (*Store, error) {
	if opts.LookupEnv == nil {
		opts.LookupEnv = os.LookupEnv
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}

	// Ensure core runtime directories exist.
	for _, dir := range []string{paths.DataDir, paths.UsersDir, paths.LogsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create directory %q: %w", dir, err)
		}
	}

	s := &Store{
		paths:         paths,
		lookupEnv:     opts.LookupEnv,
		now:           opts.Now,
		onChange:      opts.OnChange,
		onUserDeleted: opts.OnUserDeleted,
		invites:       make(map[string]Invite),
		dlTokens:      make(map[string]DownloadToken),
		users:         make(map[string]*userEntry),
	}

	// Load global config.yml (or seed default starter config on first run).
	global, err := s.loadGlobalFromDisk(true, opts.AutoSeedConfig)
	if err != nil {
		return nil, err
	}
	s.global = global
	s.lastReload = s.now()

	// Load every existing users/<name>.yml + users/<name>.auth.yml pair.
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

// SetOnUserDeleted registers a hook invoked when a user is deleted or reset --all.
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

// ReloadConfig re-reads and validates config.yml from disk. On any parse,
// read, or user-compatibility validation error, the previous valid GlobalConfig
// remains active without advancing LastReload.
func (s *Store) ReloadConfig() error {
	global, err := s.loadGlobalFromDisk(false, false)
	if err != nil {
		return err
	}

	// Verify that every active user config remains valid against the candidate
	// global config so ReloadConfig cannot accept a config that would fail on restart.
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

// ReloadUserFromDisk reloads users/<name>.yml after an external admin edit.
// Self-writes are skipped via SHA-256 hash comparison to prevent reload loops.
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

	// Read and hash under entry.mu so bytes always match the committed lastConfigHash
	// and cannot race with an in-process AddDevice/RemoveDevice write.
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
		return false, fmt.Errorf("parse users/%s.yml: %w", username, err)
	}
	global := s.GlobalConfig()
	if err := config.ValidateUserConfig(parsed, global); err != nil {
		entry.mu.Unlock()
		return false, fmt.Errorf("validate users/%s.yml: %w", username, err)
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
				Username: e.username,
				Config:   cloneUserConfig(e.cfg),
				Auth:     cloneUserAuth(e.auth),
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
	return cloneUserConfig(entry.cfg), cloneUserAuth(entry.auth), nil
}

// UpdateUserConfig applies mutate to a clone of users/<username>.yml, validates
// it against the current global config, writes atomically, and notifies listeners.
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

// AddDevice adds a new device to users/<username>.yml and generates its random
// DNS endpoint hash in users/<username>.auth.yml atomically.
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
			err = errors.Join(err, fmt.Errorf("rollback users/%s.auth.yml: %w", username, rbErr))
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

// RemoveDevice deletes a device from users/<username>.auth.yml and users/<username>.yml
// and strips references to it from any explicit schedule device lists.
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

	// Persist config before auth: if interrupted between renames, startup's
	// syncAuthDevices cleans up the orphaned auth hash instead of regenerating
	// a brand-new DNS endpoint hash for a still-configured device.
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
			err = errors.Join(err, fmt.Errorf("rollback users/%s.yml: %w", username, rbErr))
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

// RegenerateMCPToken replaces a user's MCP bearer token hash and returns the
// new plaintext token once.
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

// AuthenticateMCPToken verifies a plaintext bearer token in constant time across
// all registered users and returns the matching username.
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

	// Validate username semantics according to invite mode and capture account
	// generation for recovery invites so a link can never target a replacement account.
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

// PeekInvite returns an active invite without consuming it (so cancelling
// WebAuthn registration allows the user to retry).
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

// CompleteInviteRegistration atomically consumes an invite, creates or recovers
// the user account with the newly registered passkey, generates a fresh MCP
// bearer token, persists YAML files atomically, and returns the plaintext MCP token.
func (s *Store) CompleteInviteRegistration(hash, chosenUsername, webauthnUserID string, passkey config.PasskeyRecord) (username string, mcpToken string, err error) {
	// 1. Atomically pop the invite under invitesMu so double-redemption allows only one winner.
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

	// 2. Determine and validate the target username.
	targetUser := inv.Username
	if targetUser == "" {
		targetUser = strings.TrimSpace(chosenUsername)
	}
	if err := config.ValidateUsername(targetUser); err != nil {
		restoreInvite()
		return "", "", err
	}

	// 3. Generate the user's fresh MCP bearer token and WebAuthn handle (if needed).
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

	// 4a. Recovery flow (reset --auth): preserve existing devices, WebAuthn user_id,
	// and users/<name>.yml, strictly verifying the account generation matches the
	// account instance the recovery link was issued for.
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

		writeErr := s.writeUserAuthLocked(targetUser, nextAuth)
		if writeErr != nil && !errors.Is(writeErr, ErrDirSync) {
			entry.mu.Unlock()
			restoreInvite()
			return "", "", writeErr
		}
		entry.auth = nextAuth
		entry.mu.Unlock()

		// Retire any other outstanding recovery links for this account so an
		// earlier link cannot overwrite the newly enrolled credentials.
		s.invalidateRecoveryInvites(targetUser)
		if writeErr != nil {
			// Rename already succeeded on disk; keep invite consumed and return
			// the issued credentials alongside ErrDirSync so callers do not lose the MCP token.
			return targetUser, mcpToken, writeErr
		}
		return targetUser, mcpToken, nil
	}

	// 4b. New user (or reset --all): atomically reserve username in usersMu while holding entry.mu.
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

	// Remove any orphaned logs/<name>/ directory left behind by an interrupted
	// deletion before a server restart so a new account cannot inherit old logs.
	if err := os.RemoveAll(s.paths.UserLogsDir(targetUser)); err != nil {
		s.rollbackNewUser(targetUser, newEntry)
		restoreInvite()
		return "", "", fmt.Errorf("clean orphaned logs for %q: %w", targetUser, err)
	}

	// Persist both YAML files atomically; roll back map reservation on pre-rename
	// disk errors, but treat post-rename ErrDirSync as committed so disk and RAM agree.
	var dirSyncErr error
	if err := s.writeUserAuthLocked(targetUser, newAuth); err != nil {
		if !errors.Is(err, ErrDirSync) {
			s.rollbackNewUser(targetUser, newEntry)
			restoreInvite()
			return "", "", err
		}
		dirSyncErr = err
	}
	cfgHash, err := s.writeUserConfigLocked(targetUser, newCfg)
	if err != nil {
		if !errors.Is(err, ErrDirSync) {
			_ = os.Remove(s.paths.UserAuthPath(targetUser))
			s.rollbackNewUser(targetUser, newEntry)
			restoreInvite()
			return "", "", err
		}
		dirSyncErr = errors.Join(dirSyncErr, err)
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

// ResetUserAuth clears a user's passkeys and MCP token while advancing
// AuthRevision (permanently invalidating existing sessions and pending
// passkey-add ceremonies), retires any earlier recovery links, preserves
// device hashes, WebAuthn user_id, and users/<name>.yml, then issues a fresh
// recovery invite.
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
	if err := s.writeUserAuthLocked(username, nextAuth); err != nil && !errors.Is(err, ErrDirSync) {
		entry.mu.Unlock()
		return Invite{}, err
	}
	entry.auth = nextAuth
	entry.mu.Unlock()

	// Retire any previously issued recovery links before issuing the replacement.
	s.invalidateRecoveryInvites(username)
	return s.CreateInvite(InviteResetAuth, username, ttl)
}

// ResetUserAll deletes the user's config, auth, and logs, then creates a fresh
// named invite so the user can re-register from scratch.
func (s *Store) ResetUserAll(username string, ttl time.Duration) (Invite, error) {
	if !s.UserExists(username) {
		return Invite{}, ErrUserNotFound
	}
	if err := s.DeleteUser(username); err != nil {
		return Invite{}, err
	}
	return s.CreateInvite(InviteNew, username, ttl)
}

// DeleteUser marks a user as deleting (immediately excluding them from DNS
// snapshots, lookups, and auth while keeping the username reserved in s.users
// until disk cleanup succeeds), invalidates open recovery invites, notifies the
// log-deletion hook, and removes users/<name>.yml, users/<name>.auth.yml, and
// logs/<name>/. Only one caller may own disk cleanup at a time; if cleanup fails,
// the reserved deletion record stays in s.users so DeleteUser can be safely
// retried without a replacement account colliding on the same paths.
func (s *Store) DeleteUser(username string) error {
	return s.deleteUser(username, "")
}

// DeleteUserIfMatch deletes username only if the active account's WebAuthn
// user_id matches expectedUserID, preventing a verified self-service assertion
// from deleting a replacement account created under the same username.
func (s *Store) DeleteUserIfMatch(username, expectedUserID string) error {
	if strings.TrimSpace(expectedUserID) == "" {
		return ErrUserNotFound
	}
	return s.deleteUser(username, expectedUserID)
}

func (s *Store) deleteUser(username, expectedUserID string) error {
	// 1. Locate user entry (including an in-progress/failed deletion for operator retry).
	s.usersMu.RLock()
	entry, ok := s.users[username]
	s.usersMu.RUnlock()
	if !ok {
		return ErrUserNotFound
	}

	// 2. Claim exclusive cleanup ownership under entry.mu so concurrent browser
	//    and admin deletions can never both remove username-scoped files or race
	//    with a successor account.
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

	// 3. Invalidate any open recovery invites bound to this user.
	s.invalidateUserInvites(username)

	// 4. Publish updated DNS snapshot immediately (all device hashes now return REFUSED).
	s.notifyChange()

	// 5. Notify log engine to drop buffered entries before removing files from disk.
	s.rebuildMu.Lock()
	delHook := s.onUserDeleted
	s.rebuildMu.Unlock()
	if delHook != nil {
		delHook(username)
	}

	// 6. Remove config, auth, and log directory from disk while the username remains reserved.
	var errs []error
	for _, p := range []string{s.paths.UserConfigPath(username), s.paths.UserAuthPath(username)} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if err := os.RemoveAll(s.paths.UserLogsDir(username)); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		// Release cleanup claim while keeping entry reserved so an operator can retry.
		entry.mu.Lock()
		entry.cleaning = false
		entry.mu.Unlock()
		return errors.Join(errs...)
	}

	// 7. Release the username only after all on-disk state has been removed cleanly.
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

// CreateDownloadToken creates a 5-minute RAM-only token for /d/<token> downloads,
// bound to the specific account instance and device hash so deleting and
// recreating a device or account with the same name cannot hijack the link.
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

// ResolveDownloadToken validates an unexpired /d/<token> without consuming it
// and verifies that both the owning account instance and the original device
// hash are still active.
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

// lookupEntry returns the active userEntry for username, excluding entries
// currently being deleted.
func (s *Store) lookupEntry(username string) (*userEntry, bool) {
	s.usersMu.RLock()
	e, ok := s.users[username]
	s.usersMu.RUnlock()
	if !ok || e.deleting.Load() {
		return nil, false
	}
	return e, true
}

// isUsernameReserved reports whether username is currently occupied by an
// active user or a deletion whose filesystem cleanup has not finished yet.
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
		return [sha256.Size]byte{}, fmt.Errorf("marshal users/%s.yml: %w", username, err)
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
		return fmt.Errorf("marshal users/%s.auth.yml: %w", username, err)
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
		// Skip subdirectories, temp files, and auth files (loaded alongside their <name>.yml).
		if de.IsDir() || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".auth.yml") || !strings.HasSuffix(name, ".yml") {
			continue
		}

		username := strings.TrimSuffix(name, ".yml")
		if err := config.ValidateUsername(username); err != nil {
			return fmt.Errorf("invalid user filename %q: %w", name, err)
		}

		// Parse and validate users/<name>.yml.
		cfgData, err := os.ReadFile(filepath.Join(s.paths.UsersDir, name))
		if err != nil {
			return fmt.Errorf("read users/%s: %w", name, err)
		}
		userCfg, err := config.ParseUserConfig(cfgData)
		if err != nil {
			return fmt.Errorf("parse users/%s: %w", name, err)
		}
		if err := config.ValidateUserConfig(userCfg, global); err != nil {
			return fmt.Errorf("validate users/%s: %w", name, err)
		}

		// Load companion users/<name>.auth.yml (or initialize empty if missing).
		authPath := s.paths.UserAuthPath(username)
		var userAuth *config.UserAuth
		if authData, err := os.ReadFile(authPath); err == nil {
			userAuth, err = config.ParseUserAuth(authData)
			if err != nil {
				return fmt.Errorf("parse users/%s.auth.yml: %w", username, err)
			}
		} else if errors.Is(err, os.ErrNotExist) {
			userAuth = &config.UserAuth{}
		} else {
			return fmt.Errorf("read users/%s.auth.yml: %w", username, err)
		}

		// Ensure every device declared in users/<name>.yml has a hash in auth.yml.
		changed, err := syncAuthDevices(userAuth, userCfg.Devices)
		if err != nil {
			return err
		}
		if changed {
			if err := s.writeUserAuthLocked(username, userAuth); err != nil {
				return err
			}
		}

		s.users[username] = &userEntry{
			gen:            s.nextUserGen.Add(1),
			username:       username,
			cfg:            userCfg,
			auth:           userAuth,
			lastConfigHash: sha256.Sum256(cfgData),
		}
	}

	return nil
}

// syncAuthDevices reconciles auth.Devices with the devices map in users/<name>.yml,
// generating hashes for newly added devices and dropping hashes for removed ones.
func syncAuthDevices(auth *config.UserAuth, devices map[string]config.OS) (bool, error) {
	changed := false
	if len(devices) > 0 && auth.Devices == nil {
		auth.Devices = make(map[string]string, len(devices))
	}

	// Remove hashes for devices no longer present in users/<name>.yml.
	for name := range auth.Devices {
		if _, exists := devices[name]; !exists {
			delete(auth.Devices, name)
			changed = true
		}
	}

	// Generate fresh hashes for devices added externally to users/<name>.yml.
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

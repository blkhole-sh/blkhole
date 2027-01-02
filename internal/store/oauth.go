package store

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
)

const (
	// maxUserOAuthGrants bounds persistent OAuth grants per user in auth.yml.
	maxUserOAuthGrants = 50
	// maxPersistedRotatedHashes bounds per-grant rotated refresh token hashes persisted in auth.yml.
	maxPersistedRotatedHashes = 32
	// maxRotatedRefreshHashes bounds in-memory multi-hop refresh replay tracking beyond the persisted window.
	maxRotatedRefreshHashes = 4096
)

var (
	ErrOAuthGrantNotFound  = errors.New("oauth grant not found")
	ErrOAuthGrantExpired   = errors.New("oauth grant is expired")
	ErrOAuthClientMismatch = errors.New("oauth client mismatch")
	ErrOAuthReplay         = errors.New("oauth refresh token replay detected")
	ErrOAuthSessionStale   = errors.New("oauth account session is no longer valid")
)

type rotatedRefreshRef struct {
	username  string
	grantID   string
	clientID  string
	rotatedAt time.Time
}

func oauthGrantKey(username, grantID string) string {
	return username + "\x00" + grantID
}

// AddOAuthGrant persists a new OAuth grant in config/users/<username>/auth.yml,
// atomically verifying expectedUserID and expectedAuthRevision under entry.mu.
func (s *Store) AddOAuthGrant(username, expectedUserID string, expectedAuthRevision uint64, grant config.OAuthGrant) error {
	now := s.now().UTC()
	return s.UpdateAuth(username, func(auth *config.UserAuth) error {
		if len(auth.WebAuthn.Passkeys) == 0 || auth.WebAuthn.UserID == "" {
			return ErrOAuthSessionStale
		}
		if auth.WebAuthn.UserID != expectedUserID || auth.AuthRevision != expectedAuthRevision {
			return ErrOAuthSessionStale
		}
		// Prune expired or pending-revoked grants before appending.
		auth.OAuth.Grants = slices.DeleteFunc(auth.OAuth.Grants, func(g config.OAuthGrant) bool {
			if s.isGrantPendingRevoked(username, g.ID) {
				return true
			}
			return !g.ExpiresAt.IsZero() && !now.Before(g.ExpiresAt)
		})
		// Cap grants per user by evicting oldest if full.
		for len(auth.OAuth.Grants) >= maxUserOAuthGrants {
			auth.OAuth.Grants = auth.OAuth.Grants[1:]
		}
		auth.OAuth.Grants = append(auth.OAuth.Grants, grant)
		return nil
	})
}

// RevokeOAuthGrant removes a single OAuth grant by ID from config/users/<username>/auth.yml.
func (s *Store) RevokeOAuthGrant(username, grantID string) error {
	if strings.TrimSpace(grantID) == "" {
		return ErrOAuthGrantNotFound
	}
	err := s.UpdateAuth(username, func(auth *config.UserAuth) error {
		idx := slices.IndexFunc(auth.OAuth.Grants, func(g config.OAuthGrant) bool {
			return g.ID == grantID
		})
		if idx < 0 {
			return ErrOAuthGrantNotFound
		}
		auth.OAuth.Grants = slices.Delete(auth.OAuth.Grants, idx, idx+1)
		return nil
	})
	if err == nil || errors.Is(err, ErrDirSync) {
		s.clearGrantReplayState(username, grantID)
	}
	return err
}

// RotateOAuthRefreshToken finds a refresh token in constant time across all users,
// verifies client_id and expiry, and atomically rotates refresh_token_hash.
// Replaying an already-rotated token from the matching client revokes the affected
// grant and returns ErrOAuthReplay (joining any persistence error if disk write fails).
func (s *Store) RotateOAuthRefreshToken(
	clientID, oldRefreshToken, newRefreshToken string,
	newExpiresAt time.Time,
) (string, *config.UserAuth, config.OAuthGrant, error) {
	if strings.TrimSpace(oldRefreshToken) == "" || strings.TrimSpace(newRefreshToken) == "" || strings.TrimSpace(clientID) == "" {
		return "", nil, config.OAuthGrant{}, ErrOAuthGrantNotFound
	}

	target := sha256.Sum256([]byte(oldRefreshToken))
	now := s.now().UTC()

	// Snapshot entries briefly under usersMu, then scan every grant in constant time.
	s.usersMu.RLock()
	entries := make([]*userEntry, 0, len(s.users))
	for _, e := range s.users {
		entries = append(entries, e)
	}
	s.usersMu.RUnlock()

	var (
		activeEntry   *userEntry
		activeGrantID string
		prevEntry     *userEntry
		prevGrantID   string
	)
	for _, e := range entries {
		e.mu.Lock()
		deleted := e.deleted || e.deleting.Load()
		var grants []config.OAuthGrant
		if !deleted && e.auth != nil {
			grants = make([]config.OAuthGrant, len(e.auth.OAuth.Grants))
			for i, g := range e.auth.OAuth.Grants {
				g.RotatedRefreshTokenHashes = slices.Clone(g.RotatedRefreshTokenHashes)
				grants[i] = g
			}
		}
		e.mu.Unlock()

		for _, g := range grants {
			if digest, ok := parseMCPTokenDigest(g.RefreshTokenHash); ok {
				if subtle.ConstantTimeCompare(target[:], digest) == 1 {
					activeEntry = e
					activeGrantID = g.ID
				}
			}
			if matchesAnyTokenDigest(target, g.RotatedRefreshTokenHashes) {
				prevEntry = e
				prevGrantID = g.ID
			}
		}
	}

	// Branch A: active refresh token matched.
	if activeEntry != nil {
		activeEntry.mu.Lock()
		if activeEntry.deleted || activeEntry.deleting.Load() || activeEntry.auth == nil || len(activeEntry.auth.WebAuthn.Passkeys) == 0 {
			activeEntry.mu.Unlock()
			return "", nil, config.OAuthGrant{}, ErrOAuthGrantNotFound
		}

		idx := slices.IndexFunc(activeEntry.auth.OAuth.Grants, func(g config.OAuthGrant) bool {
			return g.ID == activeGrantID
		})
		if idx < 0 {
			activeEntry.mu.Unlock()
			return "", nil, config.OAuthGrant{}, ErrOAuthGrantNotFound
		}

		curGrant := activeEntry.auth.OAuth.Grants[idx]
		// Validate client binding BEFORE any state mutation or replay revocation.
		if curGrant.ClientID != clientID {
			activeEntry.mu.Unlock()
			return "", nil, config.OAuthGrant{}, ErrOAuthClientMismatch
		}

		// If a prior replay marked this grant pending-revoked (disk write previously failed),
		// retry committing revocation and refuse token issuance.
		if s.isGrantPendingRevoked(activeEntry.username, activeGrantID) {
			err := s.revokeGrantOnReplayLocked(activeEntry, idx, activeGrantID)
			return "", nil, config.OAuthGrant{}, err
		}

		curDigest, curOK := parseMCPTokenDigest(curGrant.RefreshTokenHash)
		if !curOK || subtle.ConstantTimeCompare(target[:], curDigest) != 1 {
			// Concurrent rotation beat us: if target is now in rotated history, revoke the grant.
			if matchesAnyTokenDigest(target, curGrant.RotatedRefreshTokenHashes) {
				err := s.revokeGrantOnReplayLocked(activeEntry, idx, activeGrantID)
				return "", nil, config.OAuthGrant{}, err
			}
			activeEntry.mu.Unlock()
			return "", nil, config.OAuthGrant{}, ErrOAuthGrantNotFound
		}

		if !curGrant.ExpiresAt.IsZero() && !now.Before(curGrant.ExpiresAt) {
			nextAuth := cloneUserAuth(activeEntry.auth)
			nextAuth.OAuth.Grants = slices.Delete(nextAuth.OAuth.Grants, idx, idx+1)
			username := activeEntry.username
			if err := s.writeUserAuthLocked(username, nextAuth); err == nil || errors.Is(err, ErrDirSync) {
				activeEntry.auth = nextAuth
				activeEntry.mu.Unlock()
				s.clearGrantReplayState(username, activeGrantID)
				return "", nil, config.OAuthGrant{}, ErrOAuthGrantExpired
			}
			activeEntry.mu.Unlock()
			return "", nil, config.OAuthGrant{}, ErrOAuthGrantExpired
		}

		nextAuth := cloneUserAuth(activeEntry.auth)
		updated := nextAuth.OAuth.Grants[idx]
		updated.RotatedRefreshTokenHashes = appendBoundedHash(updated.RotatedRefreshTokenHashes, updated.RefreshTokenHash, maxPersistedRotatedHashes)
		updated.RefreshTokenHash = HashMCPToken(newRefreshToken)
		updated.LastUsedAt = now
		updated.ExpiresAt = newExpiresAt.UTC()
		nextAuth.OAuth.Grants[idx] = updated

		writeErr := s.writeUserAuthLocked(activeEntry.username, nextAuth)
		if writeErr != nil && !errors.Is(writeErr, ErrDirSync) {
			activeEntry.mu.Unlock()
			return "", nil, config.OAuthGrant{}, writeErr
		}
		activeEntry.auth = nextAuth
		username := activeEntry.username
		authSnap := s.filterPendingRevokedGrants(username, cloneUserAuth(nextAuth))
		activeEntry.mu.Unlock()

		s.recordRotatedRefreshHash(target, username, updated.ID, updated.ClientID, now)
		if writeErr != nil {
			return username, authSnap, updated, writeErr
		}
		return username, authSnap, updated, nil
	}

	// Branch B: persisted rotated hash matched on disk.
	if prevEntry != nil {
		prevEntry.mu.Lock()
		if prevEntry.deleted || prevEntry.deleting.Load() || prevEntry.auth == nil {
			prevEntry.mu.Unlock()
			return "", nil, config.OAuthGrant{}, ErrOAuthGrantNotFound
		}
		idx := slices.IndexFunc(prevEntry.auth.OAuth.Grants, func(g config.OAuthGrant) bool {
			return g.ID == prevGrantID
		})
		if idx < 0 {
			prevEntry.mu.Unlock()
			return "", nil, config.OAuthGrant{}, ErrOAuthGrantNotFound
		}
		curGrant := prevEntry.auth.OAuth.Grants[idx]
		if curGrant.ClientID != clientID {
			prevEntry.mu.Unlock()
			return "", nil, config.OAuthGrant{}, ErrOAuthClientMismatch
		}
		if !matchesAnyTokenDigest(target, curGrant.RotatedRefreshTokenHashes) {
			prevEntry.mu.Unlock()
			return "", nil, config.OAuthGrant{}, ErrOAuthGrantNotFound
		}
		err := s.revokeGrantOnReplayLocked(prevEntry, idx, prevGrantID)
		return "", nil, config.OAuthGrant{}, err
	}

	// Branch C: in-memory multi-hop replay check beyond the persisted rotated-hash window.
	if ref, ok := s.lookupRotatedRefreshHash(target); ok {
		if ref.clientID != clientID {
			return "", nil, config.OAuthGrant{}, ErrOAuthClientMismatch
		}
		entry, exists := s.lookupEntry(ref.username)
		if !exists {
			s.clearGrantReplayState(ref.username, ref.grantID)
			return "", nil, config.OAuthGrant{}, ErrOAuthReplay
		}
		entry.mu.Lock()
		if entry.deleted || entry.deleting.Load() || entry.auth == nil {
			entry.mu.Unlock()
			s.clearGrantReplayState(ref.username, ref.grantID)
			return "", nil, config.OAuthGrant{}, ErrOAuthReplay
		}
		idx := slices.IndexFunc(entry.auth.OAuth.Grants, func(g config.OAuthGrant) bool {
			return g.ID == ref.grantID
		})
		if idx < 0 {
			entry.mu.Unlock()
			s.clearGrantReplayState(ref.username, ref.grantID)
			return "", nil, config.OAuthGrant{}, ErrOAuthReplay
		}
		if entry.auth.OAuth.Grants[idx].ClientID != clientID {
			entry.mu.Unlock()
			return "", nil, config.OAuthGrant{}, ErrOAuthClientMismatch
		}
		err := s.revokeGrantOnReplayLocked(entry, idx, ref.grantID)
		return "", nil, config.OAuthGrant{}, err
	}

	return "", nil, config.OAuthGrant{}, ErrOAuthGrantNotFound
}

// revokeGrantOnReplayLocked deletes grants[idx] on disk and unlocks entry.mu.
// If disk persistence fails, it marks the grant pending-revoked in memory (making it
// immediately unusable) while preserving entry.auth and replay history until commit succeeds.
func (s *Store) revokeGrantOnReplayLocked(entry *userEntry, idx int, grantID string) error {
	username := entry.username
	nextAuth := cloneUserAuth(entry.auth)
	nextAuth.OAuth.Grants = slices.Delete(nextAuth.OAuth.Grants, idx, idx+1)

	writeErr := s.writeUserAuthLocked(username, nextAuth)
	if writeErr == nil || errors.Is(writeErr, ErrDirSync) {
		entry.auth = nextAuth
		entry.mu.Unlock()
		s.clearGrantReplayState(username, grantID)
		return ErrOAuthReplay
	}

	// Persistence failed: immediately block the compromised grant in memory and retain replay evidence.
	entry.mu.Unlock()
	s.markGrantPendingRevoked(username, grantID)
	return errors.Join(ErrOAuthReplay, writeErr)
}

func matchesAnyTokenDigest(target [sha256.Size]byte, hashes []string) bool {
	matched := 0
	for _, h := range hashes {
		if digest, ok := parseMCPTokenDigest(h); ok {
			if subtle.ConstantTimeCompare(target[:], digest) == 1 {
				matched = 1
			}
		}
	}
	return matched == 1
}

func appendBoundedHash(hashes []string, h string, limit int) []string {
	if h == "" {
		return hashes
	}
	out := append(slices.Clone(hashes), h)
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

func (s *Store) recordRotatedRefreshHash(digest [sha256.Size]byte, username, grantID, clientID string, now time.Time) {
	s.oauthRotatedMu.Lock()
	defer s.oauthRotatedMu.Unlock()
	if len(s.oauthRotated) >= maxRotatedRefreshHashes {
		var oldestKey [sha256.Size]byte
		var oldestTime time.Time
		first := true
		for k, v := range s.oauthRotated {
			if first || v.rotatedAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.rotatedAt
				first = false
			}
		}
		if !first {
			delete(s.oauthRotated, oldestKey)
		}
	}
	s.oauthRotated[digest] = rotatedRefreshRef{
		username:  username,
		grantID:   grantID,
		clientID:  clientID,
		rotatedAt: now,
	}
}

func (s *Store) lookupRotatedRefreshHash(digest [sha256.Size]byte) (rotatedRefreshRef, bool) {
	s.oauthRotatedMu.Lock()
	defer s.oauthRotatedMu.Unlock()
	ref, ok := s.oauthRotated[digest]
	return ref, ok
}

func (s *Store) markGrantPendingRevoked(username, grantID string) {
	s.oauthRotatedMu.Lock()
	s.oauthPendingRevoked[oauthGrantKey(username, grantID)] = struct{}{}
	s.oauthRotatedMu.Unlock()
}

func (s *Store) isGrantPendingRevoked(username, grantID string) bool {
	s.oauthRotatedMu.Lock()
	_, ok := s.oauthPendingRevoked[oauthGrantKey(username, grantID)]
	s.oauthRotatedMu.Unlock()
	return ok
}

func (s *Store) clearGrantReplayState(username, grantID string) {
	s.oauthRotatedMu.Lock()
	defer s.oauthRotatedMu.Unlock()
	delete(s.oauthPendingRevoked, oauthGrantKey(username, grantID))
	for k, v := range s.oauthRotated {
		if v.username == username && v.grantID == grantID {
			delete(s.oauthRotated, k)
		}
	}
}

func (s *Store) purgeOAuthStateForUser(username string) {
	s.oauthRotatedMu.Lock()
	defer s.oauthRotatedMu.Unlock()
	prefix := username + "\x00"
	for k := range s.oauthPendingRevoked {
		if strings.HasPrefix(k, prefix) {
			delete(s.oauthPendingRevoked, k)
		}
	}
	for k, v := range s.oauthRotated {
		if v.username == username {
			delete(s.oauthRotated, k)
		}
	}
}

func (s *Store) filterPendingRevokedGrants(username string, auth *config.UserAuth) *config.UserAuth {
	if auth == nil || len(auth.OAuth.Grants) == 0 {
		return auth
	}
	s.oauthRotatedMu.Lock()
	hasPending := len(s.oauthPendingRevoked) > 0
	if !hasPending {
		s.oauthRotatedMu.Unlock()
		return auth
	}
	filtered := make([]config.OAuthGrant, 0, len(auth.OAuth.Grants))
	for _, g := range auth.OAuth.Grants {
		if _, revoked := s.oauthPendingRevoked[oauthGrantKey(username, g.ID)]; !revoked {
			filtered = append(filtered, g)
		}
	}
	s.oauthRotatedMu.Unlock()
	auth.OAuth.Grants = filtered
	return auth
}

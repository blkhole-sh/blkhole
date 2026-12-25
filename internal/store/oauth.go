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
	// maxRotatedRefreshHashes bounds in-memory multi-hop refresh replay tracking.
	maxRotatedRefreshHashes = 4096
)

var (
	ErrOAuthGrantNotFound  = errors.New("oauth grant not found")
	ErrOAuthGrantExpired   = errors.New("oauth grant is expired")
	ErrOAuthClientMismatch = errors.New("oauth client mismatch")
	ErrOAuthReplay         = errors.New("oauth refresh token replay detected")
)

type rotatedRefreshRef struct {
	username  string
	grantID   string
	rotatedAt time.Time
}

// AddOAuthGrant persists a new OAuth grant in config/users/<username>/auth.yml.
func (s *Store) AddOAuthGrant(username string, grant config.OAuthGrant) error {
	now := s.now().UTC()
	return s.UpdateAuth(username, func(auth *config.UserAuth) error {
		// Prune expired grants before appending.
		auth.OAuth.Grants = slices.DeleteFunc(auth.OAuth.Grants, func(g config.OAuthGrant) bool {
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
		s.purgeRotatedHashesForGrant(username, grantID)
	}
	return err
}

// RotateOAuthRefreshToken finds a refresh token in constant time across all users,
// verifies client_id and expiry, and atomically rotates refresh_token_hash.
// Replaying an already-rotated token revokes the affected grant and returns ErrOAuthReplay.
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
			grants = slices.Clone(e.auth.OAuth.Grants)
		}
		e.mu.Unlock()

		for _, g := range grants {
			if digest, ok := parseMCPTokenDigest(g.RefreshTokenHash); ok {
				if subtle.ConstantTimeCompare(target[:], digest) == 1 {
					activeEntry = e
					activeGrantID = g.ID
				}
			}
			if digest, ok := parseMCPTokenDigest(g.PreviousRefreshTokenHash); ok {
				if subtle.ConstantTimeCompare(target[:], digest) == 1 {
					prevEntry = e
					prevGrantID = g.ID
				}
			}
		}
	}

	// Active refresh token matched: lock user entry and re-verify atomically.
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
		curDigest, curOK := parseMCPTokenDigest(curGrant.RefreshTokenHash)
		if !curOK || subtle.ConstantTimeCompare(target[:], curDigest) != 1 {
			// Concurrent rotation beat us: if this token is now the previous hash, revoke the grant.
			prevDigest, prevOK := parseMCPTokenDigest(curGrant.PreviousRefreshTokenHash)
			if prevOK && subtle.ConstantTimeCompare(target[:], prevDigest) == 1 {
				nextAuth := cloneUserAuth(activeEntry.auth)
				nextAuth.OAuth.Grants = slices.Delete(nextAuth.OAuth.Grants, idx, idx+1)
				if err := s.writeUserAuthLocked(activeEntry.username, nextAuth); err == nil || errors.Is(err, ErrDirSync) {
					activeEntry.auth = nextAuth
				}
				username := activeEntry.username
				activeEntry.mu.Unlock()
				s.purgeRotatedHashesForGrant(username, activeGrantID)
				return "", nil, config.OAuthGrant{}, ErrOAuthReplay
			}
			activeEntry.mu.Unlock()
			return "", nil, config.OAuthGrant{}, ErrOAuthGrantNotFound
		}

		if curGrant.ClientID != clientID {
			activeEntry.mu.Unlock()
			return "", nil, config.OAuthGrant{}, ErrOAuthClientMismatch
		}

		if !curGrant.ExpiresAt.IsZero() && !now.Before(curGrant.ExpiresAt) {
			nextAuth := cloneUserAuth(activeEntry.auth)
			nextAuth.OAuth.Grants = slices.Delete(nextAuth.OAuth.Grants, idx, idx+1)
			if err := s.writeUserAuthLocked(activeEntry.username, nextAuth); err == nil || errors.Is(err, ErrDirSync) {
				activeEntry.auth = nextAuth
			}
			username := activeEntry.username
			activeEntry.mu.Unlock()
			s.purgeRotatedHashesForGrant(username, activeGrantID)
			return "", nil, config.OAuthGrant{}, ErrOAuthGrantExpired
		}

		nextAuth := cloneUserAuth(activeEntry.auth)
		updated := nextAuth.OAuth.Grants[idx]
		updated.PreviousRefreshTokenHash = updated.RefreshTokenHash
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
		authSnap := cloneUserAuth(nextAuth)
		activeEntry.mu.Unlock()

		s.recordRotatedRefreshHash(target, username, updated.ID, now)
		if writeErr != nil {
			return username, authSnap, updated, writeErr
		}
		return username, authSnap, updated, nil
	}

	// Previously rotated hash matched on disk: revoke affected grant immediately.
	if prevEntry != nil {
		_ = s.RevokeOAuthGrant(prevEntry.username, prevGrantID)
		return "", nil, config.OAuthGrant{}, ErrOAuthReplay
	}

	// Multi-hop replay check in memory (R1 -> R2 -> R3, then replay R1).
	if ref, ok := s.popRotatedRefreshHash(target); ok {
		_ = s.RevokeOAuthGrant(ref.username, ref.grantID)
		return "", nil, config.OAuthGrant{}, ErrOAuthReplay
	}

	return "", nil, config.OAuthGrant{}, ErrOAuthGrantNotFound
}

func (s *Store) recordRotatedRefreshHash(digest [sha256.Size]byte, username, grantID string, now time.Time) {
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
		rotatedAt: now,
	}
}

func (s *Store) popRotatedRefreshHash(digest [sha256.Size]byte) (rotatedRefreshRef, bool) {
	s.oauthRotatedMu.Lock()
	defer s.oauthRotatedMu.Unlock()
	ref, ok := s.oauthRotated[digest]
	if ok {
		delete(s.oauthRotated, digest)
	}
	return ref, ok
}

func (s *Store) purgeRotatedHashesForGrant(username, grantID string) {
	s.oauthRotatedMu.Lock()
	defer s.oauthRotatedMu.Unlock()
	for k, v := range s.oauthRotated {
		if v.username == username && v.grantID == grantID {
			delete(s.oauthRotated, k)
		}
	}
}

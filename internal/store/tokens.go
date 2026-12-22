package store

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// DefaultDownloadTokenTTL is the lifetime of temporary /d/<token> profile links.
const DefaultDownloadTokenTTL = 5 * time.Minute

// InviteMode identifies the flow associated with an ephemeral RAM invite.
type InviteMode string

const (
	InviteNew       InviteMode = "new"
	InviteResetAuth InviteMode = "reset_auth"
	InviteResetAll  InviteMode = "reset_all"
)

// Invite represents a single-use RAM-only invite or account-recovery link.
type Invite struct {
	Hash       string     `json:"hash"`
	Mode       InviteMode `json:"mode"`
	Username   string     `json:"username,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	accountGen uint64
}

// DownloadToken represents a 5-minute RAM-only Apple .mobileconfig download token.
type DownloadToken struct {
	Token      string    `json:"token"`
	Username   string    `json:"username"`
	DeviceName string    `json:"device_name"`
	DeviceHash string    `json:"device_hash,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	accountGen uint64
}

// HashMCPToken computes the canonical "sha256:<hex>" digest stored in auth.yml.
func HashMCPToken(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// generateShortHash creates a URL-safe base64url token (9 random bytes = 12 chars).
func generateShortHash() (string, error) {
	b := make([]byte, 9)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate short hash: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// generateMCPToken creates a high-entropy bearer token with a recognizable prefix.
func generateMCPToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate mcp token: %w", err)
	}
	return "blk_" + base64.RawURLEncoding.EncodeToString(b), nil
}

// generateDeviceHash creates an 8-character lowercase hex DNS subdomain hash.
func generateDeviceHash() (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate device hash: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// generateWebAuthnUserID creates a 16-byte random hex handle for WebAuthn user.id.
func generateWebAuthnUserID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate webauthn user id: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// parseMCPTokenDigest extracts raw bytes from a stored "sha256:<hex>" string.
func parseMCPTokenDigest(stored string) ([]byte, bool) {
	hexPart, ok := strings.CutPrefix(stored, "sha256:")
	if !ok {
		return nil, false
	}
	raw, err := hex.DecodeString(hexPart)
	if err != nil || len(raw) != sha256.Size {
		return nil, false
	}
	return raw, true
}

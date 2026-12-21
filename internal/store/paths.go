// Package store implements blkhole's single-writer YAML persistence layer,
// process locking, RAM-only ephemeral tokens, and fsnotify auto-reload.
package store

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Paths holds the resolved filesystem locations used by a blkhole instance.
type Paths struct {
	DataDir        string
	ConfigPath     string
	SocketPath     string
	LockPath       string
	UsersDir       string
	LogsDir        string
	CertsDir       string
	SessionKeyPath string
}

// ResolvePaths determines runtime paths using precedence:
// explicit flag value > BLKHOLE_* env var > default under UserConfigDir/blkhole.
// All returned paths are cleaned and converted to absolute paths so later
// directory-watch comparisons and relative list resolution stay stable.
func ResolvePaths(dataDir, configPath, socketPath string, lookupEnv func(string) (string, bool)) (Paths, error) {
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}

	// 1. Resolve DataDir: explicit flag -> BLKHOLE_DATA_DIR -> ~/.config/blkhole.
	dir := strings.TrimSpace(dataDir)
	if dir == "" {
		if v, ok := lookupEnv("BLKHOLE_DATA_DIR"); ok && strings.TrimSpace(v) != "" {
			dir = strings.TrimSpace(v)
		}
	}
	if dir == "" {
		cfgDir, err := os.UserConfigDir()
		if err != nil {
			return Paths{}, fmt.Errorf("locate config directory: %w (set HOME, XDG_CONFIG_HOME, or BLKHOLE_DATA_DIR)", err)
		}
		dir = filepath.Join(cfgDir, "blkhole")
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return Paths{}, fmt.Errorf("resolve data dir %q: %w", dir, err)
	}

	// 2. Resolve ConfigPath: explicit flag -> BLKHOLE_CONFIG -> <data-dir>/config.yml.
	// Keeping ConfigPath independent allows read-only GitOps mounts in Docker.
	cfgPath := strings.TrimSpace(configPath)
	if cfgPath == "" {
		if v, ok := lookupEnv("BLKHOLE_CONFIG"); ok && strings.TrimSpace(v) != "" {
			cfgPath = strings.TrimSpace(v)
		}
	}
	if cfgPath == "" {
		cfgPath = filepath.Join(absDir, "config.yml")
	}
	absCfg, err := filepath.Abs(cfgPath)
	if err != nil {
		return Paths{}, fmt.Errorf("resolve config path %q: %w", cfgPath, err)
	}

	// 3. Resolve SocketPath: explicit flag -> BLKHOLE_SOCKET -> <data-dir>/admin.sock.
	// In Docker, BLKHOLE_SOCKET defaults to /tmp/blkhole.sock to avoid bind-mount socket issues.
	sockPath := strings.TrimSpace(socketPath)
	if sockPath == "" {
		if v, ok := lookupEnv("BLKHOLE_SOCKET"); ok && strings.TrimSpace(v) != "" {
			sockPath = strings.TrimSpace(v)
		}
	}
	if sockPath == "" {
		sockPath = filepath.Join(absDir, "admin.sock")
	}
	absSock, err := filepath.Abs(sockPath)
	if err != nil {
		return Paths{}, fmt.Errorf("resolve socket path %q: %w", sockPath, err)
	}

	return Paths{
		DataDir:        absDir,
		ConfigPath:     absCfg,
		SocketPath:     absSock,
		LockPath:       filepath.Join(absDir, "blkhole.lock"),
		UsersDir:       filepath.Join(absDir, "users"),
		LogsDir:        filepath.Join(absDir, "logs"),
		CertsDir:       filepath.Join(absDir, "certs"),
		SessionKeyPath: filepath.Join(absDir, "session.key"),
	}, nil
}

// UserConfigPath returns the path to users/<username>.yml.
func (p Paths) UserConfigPath(username string) string {
	return filepath.Join(p.UsersDir, username+".yml")
}

// UserAuthPath returns the path to users/<username>.auth.yml.
func (p Paths) UserAuthPath(username string) string {
	return filepath.Join(p.UsersDir, username+".auth.yml")
}

// UserLogsDir returns the path to logs/<username>.
func (p Paths) UserLogsDir(username string) string {
	return filepath.Join(p.LogsDir, username)
}

// LoadOrCreateSessionKey loads the session signing key from BLKHOLE_SECRET
// (hex-encoded, 32-64 bytes) or session.key on disk, generating and persisting
// a fresh 32-byte key with 0600 permissions on first startup.
func LoadOrCreateSessionKey(path string, lookupEnv func(string) (string, bool)) ([]byte, error) {
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}

	// Explicit BLKHOLE_SECRET takes precedence over any persisted key file.
	if raw, ok := lookupEnv("BLKHOLE_SECRET"); ok && strings.TrimSpace(raw) != "" {
		return decodeSecretHex(strings.TrimSpace(raw), "BLKHOLE_SECRET")
	}

	// Reuse an existing persisted key file if present; fail fast on I/O errors other than ENOENT.
	if data, err := os.ReadFile(path); err == nil {
		return decodeSecretHex(strings.TrimSpace(string(data)), path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read session key %q: %w", path, err)
	}

	// First startup: generate a random 32-byte key and persist it atomically with 0600 perms.
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate session key: %w", err)
	}
	encoded := hex.EncodeToString(key) + "\n"
	if err := WriteFileAtomic(path, []byte(encoded), 0o600); err != nil {
		return nil, fmt.Errorf("write session key %q: %w", path, err)
	}
	return key, nil
}

// decodeSecretHex validates that raw is a hex-encoded secret decoding to 32-64 bytes.
func decodeSecretHex(raw, source string) ([]byte, error) {
	key, err := hex.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("%s must be hex-encoded: %w", source, err)
	}
	if len(key) < 32 || len(key) > 64 {
		return nil, fmt.Errorf("%s must decode to 32-64 bytes (got %d)", source, len(key))
	}
	return key, nil
}

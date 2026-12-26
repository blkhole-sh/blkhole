// Package store implements blkhole's YAML persistence, locking, ephemeral tokens, and file watching.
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

// ErrLegacyLayout indicates legacy top-level paths were found in <data-dir>.
var ErrLegacyLayout = errors.New("legacy data directory layout detected")

// Paths holds the resolved filesystem locations used by a blkhole instance.
type Paths struct {
	DataDir          string
	ConfigDir        string
	ConfigPath       string
	ListsDir         string
	UsersDir         string
	LogsDir          string
	TLSACMEDir       string
	TLSCADir         string
	SocketPath       string
	LockPath         string
	SessionKeyPath   string
	OAuthClientsPath string
}

// ResolvePaths resolves runtime paths (flags > BLKHOLE_* env > UserConfigDir/blkhole).
func ResolvePaths(dataDir, configPath, socketPath string, lookupEnv func(string) (string, bool)) (Paths, error) {
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}

	// Resolve DataDir: flag -> BLKHOLE_DATA_DIR -> ~/.config/blkhole.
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

	configDir := filepath.Join(absDir, "config")

	// Resolve ConfigPath: flag -> BLKHOLE_CONFIG -> <data-dir>/config/config.yml.
	cfgPath := strings.TrimSpace(configPath)
	if cfgPath == "" {
		if v, ok := lookupEnv("BLKHOLE_CONFIG"); ok && strings.TrimSpace(v) != "" {
			cfgPath = strings.TrimSpace(v)
		}
	}
	if cfgPath == "" {
		cfgPath = filepath.Join(configDir, "config.yml")
	}
	absCfg, err := filepath.Abs(cfgPath)
	if err != nil {
		return Paths{}, fmt.Errorf("resolve config path %q: %w", cfgPath, err)
	}

	// Resolve SocketPath: flag -> BLKHOLE_SOCKET -> <data-dir>/admin.sock.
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
		DataDir:          absDir,
		ConfigDir:        configDir,
		ConfigPath:       absCfg,
		ListsDir:         filepath.Join(configDir, "lists"),
		UsersDir:         filepath.Join(configDir, "users"),
		LogsDir:          filepath.Join(absDir, "logs"),
		TLSACMEDir:       filepath.Join(absDir, "tls", "acme"),
		TLSCADir:         filepath.Join(absDir, "tls", "ca"),
		SocketPath:       absSock,
		LockPath:         filepath.Join(absDir, "blkhole.lock"),
		SessionKeyPath:   filepath.Join(absDir, "session.key"),
		OAuthClientsPath: filepath.Join(absDir, "oauth_clients.json"),
	}, nil
}

// UserDir returns the path to config/users/<username>.
func (p Paths) UserDir(username string) string {
	return filepath.Join(p.UsersDir, username)
}

// UserConfigPath returns the path to config/users/<username>/config.yml.
func (p Paths) UserConfigPath(username string) string {
	return filepath.Join(p.UserDir(username), "config.yml")
}

// UserAuthPath returns the path to config/users/<username>/auth.yml.
func (p Paths) UserAuthPath(username string) string {
	return filepath.Join(p.UserDir(username), "auth.yml")
}

// UserListsDir returns the path to config/users/<username>/lists.
func (p Paths) UserListsDir(username string) string {
	return filepath.Join(p.UserDir(username), "lists")
}

// UserLogsDir returns the path to logs/<username>.
func (p Paths) UserLogsDir(username string) string {
	return filepath.Join(p.LogsDir, username)
}

// DetectLegacyLayout fails fast if legacy top-level paths exist in paths.DataDir,
// printing actionable manual migration steps instead of silently seeding a fresh config.
func DetectLegacyLayout(paths Paths) error {
	if strings.TrimSpace(paths.DataDir) == "" {
		return nil
	}

	dataDir := filepath.Clean(paths.DataDir)
	cfgPath := filepath.Clean(paths.ConfigPath)

	type legacyCheck struct {
		rel     string
		wantDir bool
		target  string
		hint    string
	}
	checks := []legacyCheck{
		{
			rel:     "config.yml",
			wantDir: false,
			target:  "config/config.yml",
			hint:    "mkdir -p config && mv config.yml config/config.yml",
		},
		{
			rel:     "users",
			wantDir: true,
			target:  "config/users/<name>/{config.yml,auth.yml}",
			hint:    "mkdir -p config/users/<name> && mv users/<name>.yml config/users/<name>/config.yml && mv users/<name>.auth.yml config/users/<name>/auth.yml\n  # After migrating all users: rmdir users",
		},
		{
			rel:     "certs",
			wantDir: true,
			target:  "tls/acme/",
			hint:    "mkdir -p tls && test ! -e tls/acme && mv certs tls/acme",
		},
		{
			rel:     "ca",
			wantDir: true,
			target:  "tls/ca/",
			hint:    "mkdir -p tls && test ! -e tls/ca && mv ca tls/ca",
		},
	}

	var found, steps []string
	movingConfig := false
	for _, c := range checks {
		full := filepath.Join(dataDir, c.rel)
		// Do not falsely trigger on <data-dir>/config.yml when --config/BLKHOLE_CONFIG explicitly targets it.
		if c.rel == "config.yml" && cfgPath == full {
			continue
		}
		info, err := os.Stat(full)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("check legacy path %q: %w", full, err)
		}
		if info.IsDir() != c.wantDir {
			continue
		}
		// Also treat symlink/path-alias overrides resolving to <data-dir>/config.yml as explicit targets.
		if c.rel == "config.yml" {
			if cfgInfo, err := os.Stat(cfgPath); err == nil && os.SameFile(cfgInfo, info) {
				continue
			}
			movingConfig = true
		}
		label := c.rel
		if c.wantDir {
			label += "/"
		}
		found = append(found, fmt.Sprintf("%s -> %s", label, c.target))
		steps = append(steps, "  "+c.hint)
	}

	if len(found) == 0 {
		return nil
	}

	listsNote := ""
	if movingConfig {
		listsNote = " (if you also have lists/, run: mv lists config/lists)"
	}

	return fmt.Errorf(
		"%w in %q (%s)\nMove legacy files manually inside %s%s:\n%s",
		ErrLegacyLayout,
		dataDir,
		strings.Join(found, ", "),
		dataDir,
		listsNote,
		strings.Join(steps, "\n"),
	)
}

// LoadOrCreateSessionKey loads the HMAC session key from BLKHOLE_SECRET or session.key, creating one on first run.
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

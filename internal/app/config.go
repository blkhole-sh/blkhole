package app

import (
	"crypto/tls"
	"fmt"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/store"
)

var pseudoVersionHash = regexp.MustCompile(`^v\d+\.\d+\.\d+.*[-.]\d{8}(?:\d{6})?-([0-9a-fA-F]+)(?:\+incompatible)?$`)

// Config defines the runtime configuration for a blkhole server instance.
type Config struct {
	Paths         store.Paths
	Domain        string
	Port          string
	SessionKey    []byte
	BlockIPs      services.BlockIPs
	RootCA        services.RootCAService
	HTTPTLSConfig *tls.Config
	DNSTLSConfig  *tls.Config
}

// ServeFlags holds CLI flag overrides passed to the server entrypoint.
type ServeFlags struct {
	DataDir    string
	ConfigPath string
	SocketPath string
	Domain     string
	Port       string
	Upstream   string
	BlockIPv4  string
	BlockIPv6  string
}

// isLocalhostDomain reports whether domain targets localhost (case-insensitive,
// ignoring a trailing DNS root dot) matching servers.InitTLS behavior.
func isLocalhostDomain(domain string) bool {
	return strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(domain), "."), "localhost")
}

// BaseURL returns the external scheme + host URL for this server instance.
func (c *Config) BaseURL() string {
	if c.Port != "" {
		return "http://localhost:" + c.Port
	}
	if isLocalhostDomain(c.Domain) {
		return "http://localhost"
	}
	return "https://" + c.Domain
}

// Mode reports whether the instance runs in "standalone" (HTTPS/DoT/DoQ) or "http" mode.
func (c *Config) Mode() string {
	if c.Port != "" || isLocalhostDomain(c.Domain) {
		return "http"
	}
	return "standalone"
}

// initRuntimeConfig opens the YAML store at paths, applies CLI flag overrides
// on top of config.yml + BLKHOLE_* env vars, and prepares runtime fields.
// Callers must hold blkhole.lock before calling initRuntimeConfig.
func initRuntimeConfig(paths store.Paths, f ServeFlags) (*Config, *store.Store, error) {
	// Open store (seeds default config.yml on first startup and applies BLKHOLE_* env vars).
	st, err := store.Open(paths, store.Options{AutoSeedConfig: true})
	if err != nil {
		return nil, nil, err
	}

	// Apply explicit CLI flag overrides on top of config.yml + env settings.
	settings := st.GlobalConfig().Settings
	if f.Domain != "" {
		settings.Domain = f.Domain
		if f.Port == "" {
			settings.Port = 0
		}
	}
	if f.Port != "" {
		p, err := strconv.Atoi(f.Port)
		if err != nil {
			return nil, nil, fmt.Errorf("-p must be a valid port number: %w", err)
		}
		settings.Port = p
		if f.Domain == "" {
			settings.Domain = ""
		}
	}
	if f.Upstream != "" {
		settings.Upstream = f.Upstream
	}
	if f.BlockIPv4 != "" {
		settings.BlockIPv4 = f.BlockIPv4
	}
	if f.BlockIPv6 != "" {
		settings.BlockIPv6 = f.BlockIPv6
	}

	// Validate combined listener mode and settings.
	checkCfg := &config.GlobalConfig{Settings: settings}
	if err := config.ValidateGlobalConfig(checkCfg); err != nil {
		return nil, nil, err
	}
	if settings.Domain == "" && settings.Port == 0 {
		return nil, nil, fmt.Errorf("either domain (-d / BLKHOLE_DOMAIN / settings.domain) or port (-p / BLKHOLE_PORT / settings.port) is required")
	}

	sessionKey, err := store.LoadOrCreateSessionKey(paths.SessionKeyPath, nil)
	if err != nil {
		return nil, nil, err
	}

	blockIPs, err := services.ParseBlockIPs(settings.BlockIPv4, settings.BlockIPv6)
	if err != nil {
		return nil, nil, err
	}

	portStr := ""
	if settings.Port > 0 {
		portStr = strconv.Itoa(settings.Port)
	}
	domain := settings.Domain
	if domain == "" && portStr != "" {
		domain = "localhost"
	}

	cfg := &Config{
		Paths:      paths,
		Domain:     domain,
		Port:       portStr,
		SessionKey: sessionKey,
		BlockIPs:   blockIPs,
	}
	return cfg, st, nil
}

// buildRevision reports the short VCS revision of the running binary. Empty
// when unavailable.
func buildRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return revisionFromBuildInfo(info)
}

func revisionFromBuildInfo(info *debug.BuildInfo) string {
	if revision := revisionFromSettings(info.Settings); revision != "" {
		return revision
	}
	return revisionFromModuleVersion(info.Main.Version)
}

func revisionFromSettings(settings []debug.BuildSetting) string {
	for _, s := range settings {
		if s.Key == "vcs.revision" {
			if len(s.Value) > 7 {
				return s.Value[:7]
			}
			return s.Value
		}
	}
	return ""
}

func revisionFromModuleVersion(version string) string {
	matches := pseudoVersionHash.FindStringSubmatch(version)
	if len(matches) != 2 {
		return ""
	}
	if len(matches[1]) > 7 {
		return matches[1][:7]
	}
	return matches[1]
}

package app

import (
	"crypto/tls"
	"encoding/hex"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"

	"github.com/blkhole-sh/blkhole/internal/services"
)

var pseudoVersionHash = regexp.MustCompile(`^v\d+\.\d+\.\d+.*[-.]\d{8}(?:\d{6})?-([0-9a-fA-F]+)(?:\+incompatible)?$`)

// Config defines the blkhole runtime configuration.
type Config struct {
	Domain        string
	Port          string
	UpstreamDNS   string
	Secret        []byte
	BlockIPs      services.BlockIPs
	RootCA        services.RootCAService
	HTTPTLSConfig *tls.Config
	DNSTLSConfig  *tls.Config
}

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func initConfig() (*Config, error) {
	var cfg Config
	var secretHex string
	var blockIPv4 string
	var blockIPv6 string

	flag.StringVar(&cfg.Port, "p", envOrDefault("BLKHOLE_PORT", ""), "HTTP port (local mode only, mutually exclusive with -d)")
	flag.StringVar(&cfg.Domain, "d", envOrDefault("BLKHOLE_DOMAIN", "localhost"), "Domain for HTTPS with autocert (production mode, mutually exclusive with -p)")
	flag.StringVar(&cfg.UpstreamDNS, "u", envOrDefault("BLKHOLE_UPSTREAM_DNS", "9.9.9.9:53"), "Upstream DNS server")
	flag.StringVar(&secretHex, "s", envOrDefault("BLKHOLE_SECRET", ""), "Instance secret for sessions and authenticator keys (32–64 hex-encoded bytes)")
	flag.StringVar(&blockIPv4, "block-ipv4", envOrDefault("BLKHOLE_BLOCK_IPV4", ""), "IPv4 address returned for blocked DNS A queries")
	flag.StringVar(&blockIPv6, "block-ipv6", envOrDefault("BLKHOLE_BLOCK_IPV6", ""), "Optional IPv6 address returned for blocked DNS AAAA queries")

	flag.Parse()

	// Validate mode flags
	if cfg.Domain == "" && cfg.Port == "" {
		return nil, fmt.Errorf("either -p (local mode) or -d (production mode) is required")
	}
	if cfg.Port != "" && cfg.Domain != "" && cfg.Domain != "localhost" {
		return nil, fmt.Errorf("-p (local mode) and -d (production mode) are mutually exclusive")
	}

	// Validate common required flags
	var missing []string
	if cfg.UpstreamDNS == "" {
		missing = append(missing, "-u / BLKHOLE_UPSTREAM_DNS")
	}
	if secretHex == "" {
		missing = append(missing, "-s / BLKHOLE_SECRET")
	}

	if len(missing) > 0 {
		return nil, fmt.Errorf("missing required flags: %v", missing)
	}

	secret, err := decodeSecret(secretHex)
	if err != nil {
		return nil, err
	}
	cfg.Secret = secret

	blockIPs, err := services.ParseBlockIPs(blockIPv4, blockIPv6)
	if err != nil {
		return nil, err
	}
	cfg.BlockIPs = blockIPs
	return &cfg, nil
}

// configPath resolves a path inside the blkhole config directory. It exits
// rather than falling back to a relative path, which would silently point at a
// different database or certificate cache depending on the working directory.
func configPath(elem ...string) string {
	configDir, err := os.UserConfigDir()
	if err != nil {
		log.Fatalf("failed to locate config directory: %v (set HOME or XDG_CONFIG_HOME)", err)
	}
	return filepath.Join(append([]string{configDir, "blkhole"}, elem...)...)
}

func decodeSecret(secretHex string) ([]byte, error) {
	secret, err := hex.DecodeString(secretHex)
	if err != nil {
		return nil, fmt.Errorf("-s / BLKHOLE_SECRET must be hex-encoded: %w", err)
	}
	if len(secret) < 32 || len(secret) > 64 {
		return nil, fmt.Errorf("-s / BLKHOLE_SECRET must decode to 32–64 bytes (got %d)", len(secret))
	}
	return secret, nil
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

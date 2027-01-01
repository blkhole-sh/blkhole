package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-yaml"
)

// Default runtime values for GlobalConfig.
const (
	DefaultUpstream         = "9.9.9.9:53"
	DefaultLogRetentionDays = 90
	DefaultListRefresh      = 6 * time.Hour
	DefaultInviteTTL        = 24 * time.Hour
	DefaultTimezone         = "UTC"
)

// AuthFileHeader is prepended to every server-managed config/users/<name>/auth.yml.
const AuthFileHeader = "# Managed by blkhole — do not edit manually\n"

// OS identifies a user device's operating system.
type OS string

const (
	OSMacOS   OS = "macos"
	OSIOS     OS = "ios"
	OSAndroid OS = "android"
	OSLinux   OS = "linux"
	OSWindows OS = "windows"
	OSOther   OS = "other"
)

// Duration wraps time.Duration for YAML string marshaling (e.g. "6h", "24h").
type Duration time.Duration

// UnmarshalYAML parses a Go duration string from YAML.
func (d *Duration) UnmarshalYAML(b []byte) error {
	var raw string
	if err := yaml.Unmarshal(b, &raw); err != nil {
		return err
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		*d = 0
		return nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", raw, err)
	}
	*d = Duration(parsed)
	return nil
}

// MarshalYAML formats a Duration cleanly in YAML (trimming redundant "0m0s").
func (d Duration) MarshalYAML() ([]byte, error) {
	return yaml.Marshal(formatDuration(time.Duration(d)))
}

func formatDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "h0m0s") {
		return strings.TrimSuffix(s, "0m0s")
	}
	if strings.HasSuffix(s, "m0s") {
		return strings.TrimSuffix(s, "0s")
	}
	return s
}

// GlobalConfig represents the admin-managed config.yml.
type GlobalConfig struct {
	Settings GlobalSettings     `yaml:"settings,omitempty"`
	Lists    map[string]ListDef `yaml:"lists,omitempty"`
	Baseline []string           `yaml:"baseline,omitempty"`
}

// GlobalSettings holds instance-wide server settings.
type GlobalSettings struct {
	Domain           string   `yaml:"domain,omitempty"`
	Port             int      `yaml:"port,omitempty"`
	Upstream         string   `yaml:"upstream,omitempty"`
	BlockIPv4        string   `yaml:"block_ipv4,omitempty"`
	BlockIPv6        string   `yaml:"block_ipv6,omitempty"`
	LogRetentionDays *int     `yaml:"log_retention_days,omitempty"`
	ListRefresh      Duration `yaml:"list_refresh,omitempty"`
	InviteTTL        Duration `yaml:"invite_ttl,omitempty"`
}

// EffectiveUpstream returns the configured upstream DNS server or the default.
func (s GlobalSettings) EffectiveUpstream() string {
	if s.Upstream != "" {
		return s.Upstream
	}
	return DefaultUpstream
}

// EffectiveLogRetentionDays returns the configured retention days (0 = unlimited) or default 90.
func (s GlobalSettings) EffectiveLogRetentionDays() int {
	if s.LogRetentionDays != nil {
		return *s.LogRetentionDays
	}
	return DefaultLogRetentionDays
}

// EffectiveListRefresh returns the configured list refresh interval or default 6h.
func (s GlobalSettings) EffectiveListRefresh() time.Duration {
	if s.ListRefresh > 0 {
		return time.Duration(s.ListRefresh)
	}
	return DefaultListRefresh
}

// EffectiveInviteTTL returns the configured invite TTL or default 24h.
func (s GlobalSettings) EffectiveInviteTTL() time.Duration {
	if s.InviteTTL > 0 {
		return time.Duration(s.InviteTTL)
	}
	return DefaultInviteTTL
}

// ListDef defines a blocklist from a remote URL/local path and/or inline rules.
// In YAML it accepts either a shorthand string ("https://..." or "./lists/custom.hosts")
// or an object ({ source, block, allow }).
type ListDef struct {
	Source string   `yaml:"source,omitempty"`
	Block  []string `yaml:"block,omitempty"`
	Allow  []string `yaml:"allow,omitempty"`
}

// UnmarshalYAML decodes either a shorthand string or a structured ListDef mapping.
func (l *ListDef) UnmarshalYAML(b []byte) error {
	// Treat empty or explicit null values as an empty ListDef (caught later by validation).
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*l = ListDef{}
		return nil
	}

	// First try the shorthand string form (e.g. "ads: https://..." or "custom: ./lists/custom.hosts").
	var shorthand string
	if err := yaml.Unmarshal(trimmed, &shorthand); err == nil {
		*l = ListDef{Source: strings.TrimSpace(shorthand)}
		return nil
	}

	// Otherwise decode the structured object form strictly ({ source, block, allow }).
	type listDefAlias struct {
		Source string   `yaml:"source,omitempty"`
		Block  []string `yaml:"block,omitempty"`
		Allow  []string `yaml:"allow,omitempty"`
	}
	var obj listDefAlias
	if err := yaml.UnmarshalWithOptions(trimmed, &obj, yaml.DisallowUnknownField()); err != nil {
		return err
	}
	*l = ListDef{
		Source: strings.TrimSpace(obj.Source),
		Block:  obj.Block,
		Allow:  obj.Allow,
	}
	return nil
}

// MarshalYAML emits the shorthand string when only Source is set, otherwise the object form.
func (l ListDef) MarshalYAML() ([]byte, error) {
	if l.Source != "" && len(l.Block) == 0 && len(l.Allow) == 0 {
		return yaml.Marshal(l.Source)
	}
	type listDefAlias struct {
		Source string   `yaml:"source,omitempty"`
		Block  []string `yaml:"block,omitempty"`
		Allow  []string `yaml:"allow,omitempty"`
	}
	return yaml.Marshal(listDefAlias{
		Source: l.Source,
		Block:  l.Block,
		Allow:  l.Allow,
	})
}

// ListFile represents a standalone local .yml/.yaml blocklist file.
type ListFile struct {
	Block []string `yaml:"block,omitempty"`
	Allow []string `yaml:"allow,omitempty"`
}

// UserConfig represents a per-user config/users/<name>/config.yml file.
type UserConfig struct {
	Settings  UserSettings           `yaml:"settings,omitempty"`
	Devices   map[string]OS          `yaml:"devices,omitempty"`
	Lists     map[string]ListDef     `yaml:"lists,omitempty"`
	Baseline  *[]string              `yaml:"baseline,omitempty"`
	Schedules map[string]ScheduleDef `yaml:"schedules,omitempty"`
}

// UserSettings holds per-user preferences.
type UserSettings struct {
	Timezone string `yaml:"timezone,omitempty"`
	Logging  *bool  `yaml:"logging,omitempty"`
}

// EffectiveTimezone returns the user's configured IANA timezone or "UTC".
func (s UserSettings) EffectiveTimezone() string {
	if s.Timezone != "" {
		return s.Timezone
	}
	return DefaultTimezone
}

// LoggingEnabled reports whether query logging is enabled for the user (default true).
func (s UserSettings) LoggingEnabled() bool {
	if s.Logging == nil {
		return true
	}
	return *s.Logging
}

// DeviceTargets represents either "all" or an explicit list of device names in a schedule.
type DeviceTargets struct {
	All   bool
	Names []string
}

// UnmarshalYAML decodes either "all" or a string sequence of device names.
func (d *DeviceTargets) UnmarshalYAML(b []byte) error {
	trimmed := bytes.TrimSpace(b)

	// Accept the scalar keyword "all" to target every device of the user.
	var single string
	if err := yaml.Unmarshal(trimmed, &single); err == nil {
		if strings.EqualFold(strings.TrimSpace(single), "all") {
			*d = DeviceTargets{All: true}
			return nil
		}
		return fmt.Errorf("devices must be \"all\" or a list of device names, got %q", single)
	}

	// Otherwise decode an explicit list of device names (e.g. [macbook, iphone]).
	var names []string
	if err := yaml.Unmarshal(trimmed, &names); err != nil {
		return fmt.Errorf("devices must be \"all\" or a list of device names: %w", err)
	}
	*d = DeviceTargets{Names: names}
	return nil
}

// MarshalYAML encodes "all" as a scalar string and explicit device lists as a sequence.
func (d DeviceTargets) MarshalYAML() ([]byte, error) {
	if d.All {
		return yaml.Marshal("all")
	}
	return yaml.Marshal(d.Names)
}

// ScheduleDef represents a time-based blocking schedule in config/users/<name>/config.yml.
type ScheduleDef struct {
	Enabled *bool             `yaml:"enabled,omitempty"`
	Devices DeviceTargets     `yaml:"devices"`
	Lists   []string          `yaml:"lists"`
	When    map[string]string `yaml:"when"`
}

// IsEnabled reports whether the schedule is active (default true when omitted).
func (s ScheduleDef) IsEnabled() bool {
	if s.Enabled == nil {
		return true
	}
	return *s.Enabled
}

// UserAuth represents the server-managed config/users/<name>/auth.yml file.
type UserAuth struct {
	AuthRevision uint64            `yaml:"auth_revision,omitempty"`
	Devices      map[string]string `yaml:"devices,omitempty"`
	MCPToken     string            `yaml:"mcp_token,omitempty"`
	WebAuthn     WebAuthnAuth      `yaml:"webauthn,omitempty"`
	OAuth        OAuthAuth         `yaml:"oauth,omitempty"`
}

// OAuthAuth stores persistent OAuth 2.1 grants for a user.
type OAuthAuth struct {
	Grants []OAuthGrant `yaml:"grants,omitempty"`
}

// OAuthGrant stores a single OAuth 2.1 grant in config/users/<name>/auth.yml.
// Refresh token hashes are stored as "sha256:<hex>"; plaintext tokens are never persisted.
type OAuthGrant struct {
	ID                        string    `yaml:"id"`
	ClientID                  string    `yaml:"client_id"`
	ClientName                string    `yaml:"client_name,omitempty"`
	RefreshTokenHash          string    `yaml:"refresh_token_hash,omitempty"`
	RotatedRefreshTokenHashes []string  `yaml:"rotated_refresh_token_hashes,omitempty"`
	Scope                     string    `yaml:"scope,omitempty"`
	CreatedAt                 time.Time `yaml:"created_at"`
	ExpiresAt                 time.Time `yaml:"expires_at"`
	LastUsedAt                time.Time `yaml:"last_used_at,omitempty"`
}

// WebAuthnAuth stores a user's WebAuthn handle and registered passkeys.
type WebAuthnAuth struct {
	UserID   string          `yaml:"user_id,omitempty"`
	Passkeys []PasskeyRecord `yaml:"passkeys,omitempty"`
}

// PasskeyRecord stores the WebAuthn Level 3 fields required by go-webauthn.
type PasskeyRecord struct {
	ID             string   `yaml:"id"`
	Name           string   `yaml:"name"`
	PublicKey      string   `yaml:"public_key"`
	SignCount      uint32   `yaml:"sign_count"`
	BackupEligible bool     `yaml:"backup_eligible"`
	BackupState    bool     `yaml:"backup_state"`
	Transports     []string `yaml:"transports,omitempty"`
}

// DefaultGlobalConfig returns a sensible seed configuration with the curated
// StevenBlack blocklists and ads enabled as the default baseline.
func DefaultGlobalConfig() *GlobalConfig {
	retention := DefaultLogRetentionDays
	return &GlobalConfig{
		Settings: GlobalSettings{
			Upstream:         DefaultUpstream,
			LogRetentionDays: &retention,
			ListRefresh:      Duration(DefaultListRefresh),
			InviteTTL:        Duration(DefaultInviteTTL),
		},
		Lists: map[string]ListDef{
			"ads":      {Source: "https://raw.githubusercontent.com/StevenBlack/hosts/master/hosts"},
			"social":   {Source: "https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/social/hosts"},
			"gambling": {Source: "https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/gambling/hosts"},
			"fakenews": {Source: "https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/fakenews/hosts"},
			"porn":     {Source: "https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/porn/hosts"},
		},
		Baseline: []string{"ads"},
	}
}

// DefaultConfigYAML renders a clean starter config.yml for first-time initialization.
func DefaultConfigYAML() []byte {
	return []byte(`settings:
  upstream: 9.9.9.9:53
  log_retention_days: 90
  list_refresh: 6h
  invite_ttl: 24h

lists:
  ads: https://raw.githubusercontent.com/StevenBlack/hosts/master/hosts
  social: https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/social/hosts
  gambling: https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/gambling/hosts
  fakenews: https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/fakenews/hosts
  porn: https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/porn/hosts

baseline: [ads]
`)
}

// decodeSingleYAML strictly decodes exactly one YAML document into dst,
// rejecting unknown fields, duplicate map keys, and trailing "---" documents.
func decodeSingleYAML(data []byte, dst any) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}

	// Decode the first document strictly; comment-only files yield io.EOF.
	dec := yaml.NewDecoder(bytes.NewReader(data), yaml.DisallowUnknownField())
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}

	// Require EOF after the first document so trailing "---" documents cannot be silently ignored.
	var extra any
	if err := dec.Decode(&extra); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return fmt.Errorf("multiple YAML documents are not allowed: %w", err)
	}
	return fmt.Errorf("multiple YAML documents are not allowed")
}

// ParseGlobalConfig decodes config.yml strictly (rejecting unknown keys, duplicate keys, and multi-document YAML).
func ParseGlobalConfig(data []byte) (*GlobalConfig, error) {
	cfg := &GlobalConfig{}
	if err := decodeSingleYAML(data, cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// ParseUserConfig decodes config/users/<name>/config.yml strictly (rejecting unknown keys, duplicate keys, and multi-document YAML).
func ParseUserConfig(data []byte) (*UserConfig, error) {
	cfg := &UserConfig{}
	if err := decodeSingleYAML(data, cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// ParseUserAuth decodes config/users/<name>/auth.yml strictly.
func ParseUserAuth(data []byte) (*UserAuth, error) {
	auth := &UserAuth{}
	if err := decodeSingleYAML(data, auth); err != nil {
		return nil, err
	}
	return auth, nil
}

// ParseListFile decodes a standalone local .yml/.yaml blocklist file strictly.
func ParseListFile(data []byte) (*ListFile, error) {
	lf := &ListFile{}
	if err := decodeSingleYAML(data, lf); err != nil {
		return nil, err
	}
	return lf, nil
}

// MarshalListFile serializes a standalone YAML ListFile cleanly.
func MarshalListFile(lf *ListFile) ([]byte, error) {
	return yaml.Marshal(lf)
}

// MarshalUserConfig serializes a UserConfig cleanly to YAML.
func MarshalUserConfig(cfg *UserConfig) ([]byte, error) {
	return yaml.Marshal(cfg)
}

// MarshalUserAuth serializes a UserAuth with the managed-file header comment.
func MarshalUserAuth(auth *UserAuth) ([]byte, error) {
	body, err := yaml.Marshal(auth)
	if err != nil {
		return nil, err
	}
	return append([]byte(AuthFileHeader), body...), nil
}

// ApplyEnvOverrides overlays BLKHOLE_* environment variables onto GlobalSettings.
// Pass nil for lookupEnv to use os.LookupEnv.
func (s *GlobalSettings) ApplyEnvOverrides(lookupEnv func(string) (string, bool)) error {
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}

	// Transport & listener mode overrides (domain vs. port).
	// When only one listener env var is provided, clear the opposite mode inherited from config.yml;
	// when both env vars are supplied simultaneously, retain both so validation flags the conflict.
	envDomain, hasDomain := lookupEnv("BLKHOLE_DOMAIN")
	envDomain = strings.TrimSpace(envDomain)
	hasDomain = hasDomain && envDomain != ""

	envPort, hasPort := lookupEnv("BLKHOLE_PORT")
	envPort = strings.TrimSpace(envPort)
	hasPort = hasPort && envPort != ""

	if hasDomain {
		s.Domain = envDomain
		if !hasPort {
			s.Port = 0
		}
	}
	if hasPort {
		p, err := strconv.Atoi(envPort)
		if err != nil {
			return fmt.Errorf("BLKHOLE_PORT: invalid port %q", envPort)
		}
		s.Port = p
		if !hasDomain {
			s.Domain = ""
		}
	}

	// DNS upstream and synthetic block-page target IPs (keep legacy BLKHOLE_UPSTREAM_DNS fallback).
	if v, ok := lookupEnv("BLKHOLE_UPSTREAM"); ok && strings.TrimSpace(v) != "" {
		s.Upstream = strings.TrimSpace(v)
	} else if v, ok := lookupEnv("BLKHOLE_UPSTREAM_DNS"); ok && strings.TrimSpace(v) != "" {
		s.Upstream = strings.TrimSpace(v)
	}
	if v, ok := lookupEnv("BLKHOLE_BLOCK_IPV4"); ok && strings.TrimSpace(v) != "" {
		s.BlockIPv4 = strings.TrimSpace(v)
	}
	if v, ok := lookupEnv("BLKHOLE_BLOCK_IPV6"); ok && strings.TrimSpace(v) != "" {
		s.BlockIPv6 = strings.TrimSpace(v)
	}

	// Retention, refresh, and invite lifetime overrides.
	if v, ok := lookupEnv("BLKHOLE_LOG_RETENTION_DAYS"); ok && strings.TrimSpace(v) != "" {
		days, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return fmt.Errorf("BLKHOLE_LOG_RETENTION_DAYS: invalid integer %q", v)
		}
		s.LogRetentionDays = &days
	}
	if v, ok := lookupEnv("BLKHOLE_LIST_REFRESH"); ok && strings.TrimSpace(v) != "" {
		d, err := time.ParseDuration(strings.TrimSpace(v))
		if err != nil {
			return fmt.Errorf("BLKHOLE_LIST_REFRESH: %w", err)
		}
		s.ListRefresh = Duration(d)
	}
	if v, ok := lookupEnv("BLKHOLE_INVITE_TTL"); ok && strings.TrimSpace(v) != "" {
		d, err := time.ParseDuration(strings.TrimSpace(v))
		if err != nil {
			return fmt.Errorf("BLKHOLE_INVITE_TTL: %w", err)
		}
		s.InviteTTL = Duration(d)
	}
	return nil
}

package config

import (
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

var (
	usernamePattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,31}$`)
	deviceNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	listNamePattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	schedNamePattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// ReservedUsernames are URL path segments owned by blkhole that cannot be claimed as usernames.
var ReservedUsernames = map[string]struct{}{
	"i":           {},
	"d":           {},
	"mcp":         {},
	"oauth":       {},
	"api":         {},
	"blocked":     {},
	"setup":       {},
	"admin":       {},
	"assets":      {},
	"static":      {},
	"dns-query":   {},
	"health":      {},
	"favicon.ico": {},
	"robots.txt":  {},
}

// ValidateUsernameFormat checks only the username slug pattern without rejecting
// newly reserved route names, so pre-existing on-disk user directories remain loadable.
func ValidateUsernameFormat(name string) error {
	if !usernamePattern.MatchString(name) {
		return fmt.Errorf("username %q must match ^[a-z0-9][a-z0-9_-]{1,31}$", name)
	}
	return nil
}

// ValidateUsername checks username format and reserved route collisions for new accounts.
func ValidateUsername(name string) error {
	if _, reserved := ReservedUsernames[strings.ToLower(name)]; reserved {
		return fmt.Errorf("username %q is reserved", name)
	}
	return ValidateUsernameFormat(name)
}

// ValidateDeviceName checks device slug format and rejects "all".
func ValidateDeviceName(name string) error {
	if name == "all" {
		return fmt.Errorf("device name %q is reserved", name)
	}
	if !deviceNamePattern.MatchString(name) {
		return fmt.Errorf("device name %q must match ^[a-z0-9][a-z0-9-]{0,31}$", name)
	}
	return nil
}

// ValidateOS checks that os is one of the supported device OS values.
func ValidateOS(os OS) error {
	switch os {
	case OSMacOS, OSIOS, OSAndroid, OSLinux, OSWindows, OSOther:
		return nil
	default:
		return fmt.Errorf("unsupported os %q (expected macos, ios, android, linux, windows, or other)", os)
	}
}

// ValidateListName checks list slug format.
func ValidateListName(name string) error {
	if !listNamePattern.MatchString(name) {
		return fmt.Errorf("list name %q must match ^[a-z0-9][a-z0-9-]{0,62}$", name)
	}
	return nil
}

// ValidateScheduleName checks schedule slug format.
func ValidateScheduleName(name string) error {
	if !schedNamePattern.MatchString(name) {
		return fmt.Errorf("schedule name %q must match ^[a-z0-9][a-z0-9-]{0,62}$", name)
	}
	return nil
}

// IsRemoteSource reports whether source is an explicit URL with a scheme.
func IsRemoteSource(source string) bool {
	return strings.Contains(source, "://")
}

// IsLocalSource reports whether a non-empty source is a local filesystem path.
func IsLocalSource(source string) bool {
	return source != "" && !IsRemoteSource(source)
}

// ParseUserListSource validates a user-scoped YAML list source path and returns its
// basename ("<valid-list-name>.yml"). Only "./lists/<valid-list-name>.yml" and
// "lists/<valid-list-name>.yml" are accepted.
func ParseUserListSource(source string) (string, bool) {
	if source == "" || strings.ContainsAny(source, "\\\r\n\x00") {
		return "", false
	}
	var rest string
	if strings.HasPrefix(source, "./lists/") {
		rest = strings.TrimPrefix(source, "./lists/")
	} else if strings.HasPrefix(source, "lists/") {
		rest = strings.TrimPrefix(source, "lists/")
	} else {
		return "", false
	}
	if rest == "" || strings.ContainsRune(rest, '/') || !strings.HasSuffix(rest, ".yml") {
		return "", false
	}
	stem := strings.TrimSuffix(rest, ".yml")
	if ValidateListName(stem) != nil {
		return "", false
	}
	return rest, true
}

// UserListSource returns the canonical relative source path "./lists/<name>.yml".
func UserListSource(name string) string {
	return "./lists/" + name + ".yml"
}

// MaxListEntries caps the combined block/allow rules accepted in a single list source.
const MaxListEntries = 500_000

// ValidateListFile checks that a standalone YAML list file defines at least one valid block or allow domain.
func ValidateListFile(lf *ListFile) error {
	if lf == nil || (len(lf.Block) == 0 && len(lf.Allow) == 0) {
		return fmt.Errorf("list file must define at least one block or allow domain")
	}
	if len(lf.Block)+len(lf.Allow) > MaxListEntries {
		return fmt.Errorf("list file exceeds maximum of %d rules", MaxListEntries)
	}
	for _, raw := range lf.Block {
		if _, ok := NormalizeDomain(raw); !ok {
			return fmt.Errorf("invalid block domain %q", raw)
		}
	}
	for _, raw := range lf.Allow {
		if _, ok := NormalizeDomain(raw); !ok {
			return fmt.Errorf("invalid allow domain %q", raw)
		}
	}
	return nil
}

// ValidateGlobalConfig validates config.yml settings, lists, and baseline references.
func ValidateGlobalConfig(cfg *GlobalConfig) error {
	if cfg == nil {
		return fmt.Errorf("global config is nil")
	}

	// Validate listener mode (standalone domain vs. plain HTTP port).
	s := cfg.Settings
	if s.Domain != "" && s.Port != 0 {
		return fmt.Errorf("settings.domain and settings.port are mutually exclusive")
	}
	if s.Port != 0 && (s.Port < 1 || s.Port > 65535) {
		return fmt.Errorf("settings.port must be between 1 and 65535, got %d", s.Port)
	}
	if s.Domain != "" && s.Domain != "localhost" && !ValidDNSName(strings.ToLower(s.Domain), false) {
		return fmt.Errorf("settings.domain %q is not a valid domain name", s.Domain)
	}

	// Validate upstream DNS endpoint and optional synthetic block-page IPs.
	upstream := s.EffectiveUpstream()
	if err := validateUpstreamAddr(upstream); err != nil {
		return fmt.Errorf("settings.upstream: %w", err)
	}
	if s.BlockIPv4 != "" {
		addr, err := netip.ParseAddr(s.BlockIPv4)
		if err != nil || !addr.Is4() || addr.IsUnspecified() {
			return fmt.Errorf("settings.block_ipv4: invalid IPv4 address %q", s.BlockIPv4)
		}
	}
	if s.BlockIPv6 != "" {
		addr, err := netip.ParseAddr(s.BlockIPv6)
		if err != nil || !addr.Is6() || addr.Is4In6() || addr.IsUnspecified() {
			return fmt.Errorf("settings.block_ipv6: invalid IPv6 address %q", s.BlockIPv6)
		}
	}

	// Validate retention and duration bounds.
	if s.LogRetentionDays != nil && *s.LogRetentionDays < 0 {
		return fmt.Errorf("settings.log_retention_days must be >= 0, got %d", *s.LogRetentionDays)
	}
	if s.ListRefresh < 0 {
		return fmt.Errorf("settings.list_refresh must be positive, got %s", time.Duration(s.ListRefresh))
	}
	if s.InviteTTL < 0 {
		return fmt.Errorf("settings.invite_ttl must be positive, got %s", time.Duration(s.InviteTTL))
	}

	// Validate admin lists (local filesystem paths are allowed in config.yml).
	for name, list := range cfg.Lists {
		if err := ValidateListName(name); err != nil {
			return fmt.Errorf("lists.%s: %w", name, err)
		}
		if err := validateListDef(list, true); err != nil {
			return fmt.Errorf("lists.%s: %w", name, err)
		}
	}

	// Verify all global baseline entries point to defined admin lists.
	for _, name := range cfg.Baseline {
		if _, ok := cfg.Lists[name]; !ok {
			return fmt.Errorf("baseline references unknown list %q", name)
		}
	}

	return nil
}

// ValidateUserConfig validates a user's config against the inherited global config.
func ValidateUserConfig(cfg *UserConfig, global *GlobalConfig) error {
	if cfg == nil {
		return fmt.Errorf("user config is nil")
	}

	// Validate user timezone (used to evaluate schedule windows).
	if _, err := time.LoadLocation(cfg.Settings.EffectiveTimezone()); err != nil {
		return fmt.Errorf("settings.timezone %q: %w", cfg.Settings.EffectiveTimezone(), err)
	}

	// Validate declared devices and OS values.
	for name, osVal := range cfg.Devices {
		if err := ValidateDeviceName(name); err != nil {
			return fmt.Errorf("devices.%s: %w", name, err)
		}
		if err := ValidateOS(osVal); err != nil {
			return fmt.Errorf("devices.%s: %w", name, err)
		}
	}

	// Validate user lists; local paths are restricted to ./lists/<valid-list-name>.yml.
	for name, list := range cfg.Lists {
		if err := ValidateListName(name); err != nil {
			return fmt.Errorf("lists.%s: %w", name, err)
		}
		if err := validateListDef(list, false); err != nil {
			return fmt.Errorf("lists.%s: %w", name, err)
		}
	}

	// Resolve inherited + user-defined lists so baseline and schedules can reference both.
	effectiveLists := EffectiveLists(global, cfg)

	// Validate user baseline override when explicitly specified (including empty []).
	if cfg.Baseline != nil {
		for _, name := range *cfg.Baseline {
			if _, ok := effectiveLists[name]; !ok {
				return fmt.Errorf("baseline references unknown list %q", name)
			}
		}
	}

	// Validate each schedule's device targets, list references, and time windows.
	for name, sched := range cfg.Schedules {
		if err := ValidateScheduleName(name); err != nil {
			return fmt.Errorf("schedules.%s: %w", name, err)
		}
		if !sched.Devices.All {
			if len(sched.Devices.Names) == 0 {
				return fmt.Errorf("schedules.%s.devices must specify \"all\" or at least one device", name)
			}
			for _, dev := range sched.Devices.Names {
				if _, ok := cfg.Devices[dev]; !ok {
					return fmt.Errorf("schedules.%s references unknown device %q", name, dev)
				}
			}
		}
		if len(sched.Lists) == 0 {
			return fmt.Errorf("schedules.%s.lists must reference at least one list", name)
		}
		for _, listName := range sched.Lists {
			if _, ok := effectiveLists[listName]; !ok {
				return fmt.Errorf("schedules.%s references unknown list %q", name, listName)
			}
		}
		if _, err := ParseWhen(sched.When); err != nil {
			return fmt.Errorf("schedules.%s: %w", name, err)
		}
	}

	return nil
}

// EffectiveLists merges inherited global lists with user overrides/additions.
// A user list with the same key completely replaces the admin list for that user.
func EffectiveLists(global *GlobalConfig, user *UserConfig) map[string]ListDef {
	merged := make(map[string]ListDef)
	if global != nil {
		maps.Copy(merged, global.Lists)
	}
	if user != nil {
		maps.Copy(merged, user.Lists)
	}
	return merged
}

// EffectiveBaseline resolves the active baseline list names for a user.
// When user.Baseline is nil, global.Baseline is inherited live; when non-nil
// (including empty []), it replaces global.Baseline completely.
func EffectiveBaseline(global *GlobalConfig, user *UserConfig) []string {
	if user != nil && user.Baseline != nil {
		return slices.Clone(*user.Baseline)
	}
	if global != nil {
		return slices.Clone(global.Baseline)
	}
	return nil
}

func validateListDef(list ListDef, allowLocal bool) error {
	// Reject completely empty lists that provide neither a source nor inline rules.
	if list.Source == "" && len(list.Block) == 0 && len(list.Allow) == 0 {
		return fmt.Errorf("list must define at least one of source, block, or allow")
	}

	// Validate remote URLs (HTTPS without credentials) vs. local filesystem paths.
	if list.Source != "" {
		if IsRemoteSource(list.Source) {
			if len(list.Source) > 8192 {
				return fmt.Errorf("source URL too long")
			}
			u, err := url.Parse(list.Source)
			if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
				return fmt.Errorf("source URL %q must use HTTPS without credentials", list.Source)
			}
		} else if allowLocal {
			if strings.ContainsAny(list.Source, "\r\n\x00") {
				return fmt.Errorf("invalid local source path %q", list.Source)
			}
		} else {
			if _, ok := ParseUserListSource(list.Source); !ok {
				return fmt.Errorf("user local list source %q must match ./lists/<list-name>.yml", list.Source)
			}
		}
	}

	// Validate inline block and allow domains.
	for _, raw := range list.Block {
		if _, ok := NormalizeDomain(raw); !ok {
			return fmt.Errorf("invalid block domain %q", raw)
		}
	}
	for _, raw := range list.Allow {
		if _, ok := NormalizeDomain(raw); !ok {
			return fmt.Errorf("invalid allow domain %q", raw)
		}
	}
	return nil
}

func validateUpstreamAddr(addr string) error {
	endpoint, err := netip.ParseAddrPort(addr)
	if err != nil || endpoint.Port() == 0 || endpoint.Addr().Unmap().IsUnspecified() || endpoint.Addr().Zone() != "" {
		return fmt.Errorf("expected an IP address and port (1-65535), got %q", addr)
	}
	return nil
}

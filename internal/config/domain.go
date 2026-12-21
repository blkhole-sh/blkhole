// Package config defines the YAML schemas, defaults, inheritance rules, and
// validators for blkhole v0.2 configuration files.
package config

import (
	"regexp"
	"strings"
)

var (
	dnsLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`)
	dnsTLD   = regexp.MustCompile(`^(?:[a-z]{2,}|xn--[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)$`)
)

// ValidDNSName reports whether name is a valid lowercase DNS hostname without a
// trailing root dot. When serviceLabels is true, leading underscores are
// permitted on non-TLD labels (e.g. _443._https.example.com).
func ValidDNSName(name string, serviceLabels bool) bool {
	// Require at least two labels (name + TLD) within the RFC 1035 253-byte limit.
	lastDot := strings.LastIndexByte(name, '.')
	if len(name) > 253 || lastDot < 0 {
		return false
	}

	// Validate the TLD separately (alphabetic or punycode xn-- label).
	tld := name[lastDot+1:]
	if len(tld) > 63 || !dnsTLD.MatchString(tld) {
		return false
	}

	// Validate each preceding label; allow leading underscores only for DNS service queries.
	for label := range strings.SplitSeq(name[:lastDot], ".") {
		if len(label) > 63 {
			return false
		}
		if serviceLabels {
			label = strings.TrimPrefix(label, "_")
		}
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

// NormalizeDomain canonicalizes a blocklist or rule domain by lowercasing,
// trimming whitespace, removing a trailing root dot, and stripping leading
// "www." prefixes. It returns the normalized domain and whether it is valid.
func NormalizeDomain(raw string) (string, bool) {
	// Canonicalize case, surrounding whitespace, and trailing DNS root dot.
	domain := strings.ToLower(strings.TrimSpace(raw))
	domain = strings.TrimSuffix(domain, ".")
	if len(domain) > 253 {
		return "", false
	}

	// Collapse leading "www." prefixes so www.example.com and example.com share one rule.
	for strings.HasPrefix(domain, "www.") {
		domain = strings.TrimPrefix(domain, "www.")
	}
	return domain, ValidDNSName(domain, false)
}

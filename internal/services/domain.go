package services

import (
	"regexp"
	"strings"
)

var dnsLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`)
var dnsTLD = regexp.MustCompile(`^(?:[a-z]{2,}|xn--[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)$`)

// validDNSName expects a lowercase name without the root dot. Only DNS queries
// admit leading underscores in labels (e.g. _443._https.example.com).
func validDNSName(name string, serviceLabels bool) bool {
	lastDot := strings.LastIndexByte(name, '.')
	if len(name) > 253 || lastDot < 0 {
		return false
	}
	tld := name[lastDot+1:]
	if len(tld) > 63 || !dnsTLD.MatchString(tld) {
		return false
	}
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

func normalizeListDomain(raw string) (string, bool) {
	domain := strings.ToLower(strings.TrimSpace(raw))
	domain = strings.TrimSuffix(domain, ".")
	// Imports and cache reloads both canonicalize names. Their result must be stable.
	if len(domain) > 253 {
		return "", false
	}
	for strings.HasPrefix(domain, "www.") {
		domain = strings.TrimPrefix(domain, "www.")
	}
	return domain, validDNSName(domain, false)
}

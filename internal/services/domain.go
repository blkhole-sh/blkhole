package services

import "github.com/blkhole-sh/blkhole/internal/config"

func validDNSName(name string, serviceLabels bool) bool {
	return config.ValidDNSName(name, serviceLabels)
}

func normalizeListDomain(raw string) (string, bool) {
	return config.NormalizeDomain(raw)
}

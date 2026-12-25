package services

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/blkhole-sh/blkhole/internal/config"
)

// MaxListEntries caps the number of parsed rules accepted from a single blocklist source.
const MaxListEntries = config.MaxListEntries

// ListRule is a repository-independent parsed domain rule.
type ListRule struct {
	Domain  string
	Allowed bool
}

var (
	adblockRulePattern = regexp.MustCompile(`^(@@)?\|\|([^\s^]+)\^$`)
	hostsRulePattern   = regexp.MustCompile(`^(?:0\.0\.0\.0|127\.0\.0\.1|::1?)\s+`)
)

// ParseListRules parses line-based blocklist formats (plain domains, IPv4/IPv6
// hosts files, Adblock/AdGuard DNS rules, and *. wildcard lines).
func ParseListRules(r io.Reader) ([]ListRule, error) {
	// Cap total bytes read to guard memory against oversized remote/local files.
	limited := &io.LimitedReader{R: r, N: MaxListSourceBytes + 1}
	scanner := bufio.NewScanner(limited)
	var entries []ListRule

	for scanner.Scan() {
		if limited.N == 0 {
			return nil, ErrListTooLarge
		}

		// Skip blank lines and full-line comments / Adblock section headers.
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.ContainsRune("#![", rune(line[0])) {
			continue
		}

		// Detect line format: Adblock DNS, IPv4/IPv6 hosts entry, or plain/wildcard domain.
		var candidates []string
		allowed, hosts := false, false
		if match := adblockRulePattern.FindStringSubmatch(line); match != nil {
			// Adblock DNS syntax: "||example.com^" (block) or "@@||example.com^" (allow).
			candidates = []string{match[2]}
			allowed = match[1] == "@@"
		} else if prefix := hostsRulePattern.FindString(line); prefix != "" {
			// Hosts syntax: strip leading sinkhole IP and any trailing "# comment".
			names, _, _ := strings.Cut(line[len(prefix):], "#")
			candidates, hosts = strings.Fields(names), true
		} else {
			// Plain or wildcard domain line: strip whitespace-delimited "# comment" and leading "*.".
			plain := stripInlineComment(line)
			plain = strings.TrimPrefix(plain, "*.")
			if plain == "" {
				continue
			}
			candidates = []string{plain}
		}

		// Normalize and validate each extracted domain candidate.
		// Wildcard prefixes ("*.") are stripped only in the plain-domain branch above
		// so wildcard-bearing Adblock rules like "@@||*.example.com^" are rejected cleanly.
		for _, candidate := range candidates {
			domain, ok := config.NormalizeDomain(candidate)
			if !ok || (hosts && domain == "localhost.localdomain") {
				continue
			}
			if len(entries) >= MaxListEntries {
				return nil, ErrListTooLarge
			}
			entries = append(entries, ListRule{Domain: domain, Allowed: allowed})
		}
	}

	if limited.N == 0 {
		return nil, ErrListTooLarge
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, errors.New("no recognizable blocklist rules")
	}
	return entries, nil
}

// stripInlineComment removes a trailing "# ..." comment only when preceded by
// whitespace and NOT starting an Adblock cosmetic selector ("##", "#@#", "#?#"),
// so cosmetic rules like "example.com##.ad" or "example.com ##.ad" are never
// truncated into bare DNS block rules.
func stripInlineComment(line string) string {
	idx := strings.IndexAny(line, " \t")
	if idx < 0 {
		return line
	}
	rest := strings.TrimSpace(line[idx:])
	if strings.HasPrefix(rest, "##") || strings.HasPrefix(rest, "#@#") || strings.HasPrefix(rest, "#?#") {
		return line
	}
	if strings.HasPrefix(rest, "#") {
		return strings.TrimSpace(line[:idx])
	}
	return line
}

// ParseYAMLListRules parses a local .yml/.yaml blocklist file ({ block, allow }).
func ParseYAMLListRules(r io.Reader) ([]ListRule, error) {
	data, err := io.ReadAll(&io.LimitedReader{R: r, N: MaxListSourceBytes + 1})
	if err != nil {
		return nil, err
	}
	if len(data) > MaxListSourceBytes {
		return nil, ErrListTooLarge
	}
	lf, err := config.ParseListFile(data)
	if err != nil {
		return nil, err
	}
	entries := make([]ListRule, 0, len(lf.Block)+len(lf.Allow))
	for _, raw := range lf.Block {
		domain, ok := config.NormalizeDomain(raw)
		if !ok {
			return nil, fmt.Errorf("invalid block domain %q", raw)
		}
		if len(entries) >= MaxListEntries {
			return nil, ErrListTooLarge
		}
		entries = append(entries, ListRule{Domain: domain, Allowed: false})
	}
	for _, raw := range lf.Allow {
		domain, ok := config.NormalizeDomain(raw)
		if !ok {
			return nil, fmt.Errorf("invalid allow domain %q", raw)
		}
		if len(entries) >= MaxListEntries {
			return nil, ErrListTooLarge
		}
		entries = append(entries, ListRule{Domain: domain, Allowed: true})
	}
	if len(entries) == 0 {
		return nil, errors.New("no recognizable blocklist rules")
	}
	return entries, nil
}

// LoadUserListFile reads and parses a user-scoped YAML list file strictly confined
// to userListsDir via os.OpenRoot (blocking traversal, non-.yml files, and escaping symlinks).
func LoadUserListFile(userListsDir, source string) ([]ListRule, error) {
	filename, ok := config.ParseUserListSource(strings.TrimSpace(source))
	if !ok {
		return nil, fmt.Errorf("invalid user list source %q (expected ./lists/<list-name>.yml)", source)
	}
	root, err := os.OpenRoot(userListsDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	f, err := root.Open(filename)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	return ParseYAMLListRules(f)
}

// ListLoader fetches and parses ListDef sources (HTTPS URLs and admin local files)
// without coupling to any database repository.
type ListLoader struct {
	client *http.Client
}

// NewListLoader creates a ListLoader using the SSRF-hardened HTTP client.
func NewListLoader() *ListLoader {
	return &ListLoader{client: newListHTTPClient()}
}

// LoadListDef resolves a ListDef's optional source (remote HTTPS URL or admin
// local file relative to baseDir) and appends any inline block/allow rules.
func (l *ListLoader) LoadListDef(ctx context.Context, def config.ListDef, baseDir string, allowLocal bool) ([]ListRule, error) {
	var rules []ListRule

	if def.Source != "" {
		srcRules, err := l.readListSource(ctx, def.Source, baseDir, allowLocal)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrListSource, err)
		}
		rules = append(rules, srcRules...)
	}

	for _, raw := range def.Block {
		domain, ok := config.NormalizeDomain(raw)
		if !ok {
			return nil, fmt.Errorf("invalid block domain %q", raw)
		}
		if len(rules) >= MaxListEntries {
			return nil, ErrListTooLarge
		}
		rules = append(rules, ListRule{Domain: domain, Allowed: false})
	}
	for _, raw := range def.Allow {
		domain, ok := config.NormalizeDomain(raw)
		if !ok {
			return nil, fmt.Errorf("invalid allow domain %q", raw)
		}
		if len(rules) >= MaxListEntries {
			return nil, ErrListTooLarge
		}
		rules = append(rules, ListRule{Domain: domain, Allowed: true})
	}

	return rules, nil
}

func (l *ListLoader) readListSource(ctx context.Context, source, baseDir string, allowLocal bool) ([]ListRule, error) {
	text := strings.TrimSpace(source)
	if text == "" {
		return nil, nil
	}

	// Remote HTTPS source: validate URL policy and fetch through the SSRF-hardened client.
	if config.IsRemoteSource(text) {
		if len(text) > 8192 {
			return nil, errors.New("blocklist URL too long")
		}
		u, err := url.Parse(text)
		if err != nil {
			return nil, errors.New("invalid blocklist URL")
		}
		if err := validateListURL(u); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, err
		}
		resp, err := l.client.Do(req)
		if err != nil {
			var ue *url.Error
			if errors.As(err, &ue) {
				return nil, ue.Err
			}
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("blocklist server returned HTTP %d", resp.StatusCode)
		}
		if resp.ContentLength > MaxListSourceBytes {
			return nil, ErrListTooLarge
		}
		return ParseListRules(resp.Body)
	}

	// Local filesystem source: restricted strictly to admin config.yml (allowLocal == true).
	if !allowLocal {
		return nil, errors.New("local blocklist paths are not allowed")
	}
	path := text
	if !filepath.IsAbs(path) && baseDir != "" {
		path = filepath.Join(baseDir, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	// Dispatch by extension: .yml/.yaml use structured YAML rules, everything else uses the line parser.
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".yml" || ext == ".yaml" {
		return ParseYAMLListRules(f)
	}
	return ParseListRules(f)
}

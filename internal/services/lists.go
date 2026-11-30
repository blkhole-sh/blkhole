package services

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
)

var (
	adblockPattern = regexp.MustCompile(`^(@@)?\|\|([^\s^]+)\^$`)
	hostsPattern   = regexp.MustCompile(`^(?:0\.0\.0\.0|127\.0\.0\.1)\s+`)
)

// defaultLists are the curated blocklists seeded for every new user.
var defaultLists = []struct{ name, description, source string }{
	{"Ads & Trackers", "Blocks advertising and tracking domains", "https://raw.githubusercontent.com/StevenBlack/hosts/master/hosts"},
	{"Social Media", "Blocks social media domains", "https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/social/hosts"},
	{"Gambling", "Blocks gambling domains", "https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/gambling/hosts"},
	{"Fake News", "Blocks fake news domains", "https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/fakenews/hosts"},
	{"Adult Content", "Blocks adult content domains", "https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/porn/hosts"},
}

type ListService interface {
	LoadList(context.Context, *model.List, model.ListMetadataPatch) error
	Delete(int) error
	SeedDefaults(userID int) error
}

type listService struct {
	lists          repos.ListRepo
	contentBlocker ContentBlocker
	client         *http.Client
}

func NewListService(lists repos.ListRepo, contentBlocker ContentBlocker) ListService {
	return &listService{lists: lists, contentBlocker: contentBlocker, client: newListHTTPClient()}
}

// Parse line by line, including files whose leading comments exceed 100 lines.
func parseList(r io.Reader) ([]repos.ListEntry, error) {
	limited := &io.LimitedReader{R: r, N: MaxListSourceBytes + 1}
	scanner := bufio.NewScanner(limited)
	var entries []repos.ListEntry
	for scanner.Scan() {
		if limited.N == 0 {
			return nil, ErrListTooLarge
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.ContainsRune("#![", rune(line[0])) {
			continue
		}
		candidates := []string{line}
		allowed, hosts := false, false
		if match := adblockPattern.FindStringSubmatch(line); match != nil {
			candidates[0], allowed = match[2], match[1] == "@@"
		} else if prefix := hostsPattern.FindString(line); prefix != "" {
			names, _, _ := strings.Cut(line[len(prefix):], "#")
			candidates, hosts = strings.Fields(names), true
		}
		for _, candidate := range candidates {
			domain, ok := normalizeListDomain(candidate)
			if !ok || (hosts && domain == "localhost.localdomain") {
				continue
			}
			if len(entries) >= 500_000 {
				return nil, ErrListTooLarge
			}
			entries = append(entries, repos.ListEntry{Domain: domain, Allowed: allowed})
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

func (ls *listService) SeedDefaults(userID int) error {
	var failures []error
	for _, d := range defaultLists {
		l := &model.List{Name: d.name, Description: d.description, Source: d.source, UserID: userID, IsDefault: true}
		err := ls.lists.EnsureDefault(l)
		if err == nil && l.RuleCount == 0 {
			err = ls.LoadList(context.Background(), l, model.ListMetadataPatch{})
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("seed %q: %w", d.name, err))
		}
	}
	return errors.Join(failures...)
}

func (ls *listService) LoadList(ctx context.Context, l *model.List, patch model.ListMetadataPatch) error {
	entries, err := ls.readSource(ctx, l.Source)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrListSource, err)
	}
	if err := ls.lists.ReplaceRules(l, entries, patch); err != nil {
		return err
	}
	return ls.contentBlocker.Reload()
}

func (ls *listService) Delete(id int) error {
	if err := ls.lists.Delete(id); err != nil {
		return err
	}
	return ls.contentBlocker.Reload()
}

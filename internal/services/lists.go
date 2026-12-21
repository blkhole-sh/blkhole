package services

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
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
	rules, err := ParseListRules(r)
	if err != nil {
		return nil, err
	}
	entries := make([]repos.ListEntry, len(rules))
	for i, rule := range rules {
		entries[i] = repos.ListEntry{Domain: rule.Domain, Allowed: rule.Allowed}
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

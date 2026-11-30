package cache

import (
	"strings"
	"testing"

	"github.com/blkhole-sh/blkhole/internal/model"
)

func lowercaseName(name string) (string, bool) { return strings.ToLower(name), true }

func TestDomainCache_MatchingRules(t *testing.T) {
	dc := NewDomainCache()
	dc.Load([]*model.Domain{
		{ID: 1, Name: "example.com"}, {ID: 2, Name: "Sub.Example.COM"},
		{ID: 3, Name: "com"}, {ID: 4, Name: "sub.example.com"},
	}, []*model.Rule{
		{ID: 10, DomainID: 1}, {ID: 20, DomainID: 2, Allowed: true},
		{ID: 30, DomainID: 3}, {ID: 40, DomainID: 4},
	}, lowercaseName)
	for _, tc := range []struct {
		domain  string
		blocked bool
	}{
		{"sub.example.com", false}, {"leaf.sub.example.com", false},
		{"example.com", true}, {"other.example.com", true},
		{"submarine.example.com", true}, {"notexample.com", false}, {"com", false},
	} {
		t.Run(tc.domain, func(t *testing.T) {
			if got := dc.IsBlocked(tc.domain, func(int) bool { return true }); got != tc.blocked {
				t.Errorf("IsBlocked(%q) = %v; want %v", tc.domain, got, tc.blocked)
			}
		})
	}
}

func TestDomainCache_LoadClearsStaleEntries(t *testing.T) {
	dc := NewDomainCache()
	dc.Load([]*model.Domain{{ID: 1, Name: "old.example.com"}}, []*model.Rule{{ID: 100, DomainID: 1}}, lowercaseName)
	dc.Load([]*model.Domain{{ID: 2, Name: "new.example.com"}}, []*model.Rule{{ID: 200, DomainID: 2}, {ID: 201, DomainID: 2, Allowed: true}}, lowercaseName)
	if dc.IsBlocked("old.example.com", func(int) bool { return true }) {
		t.Error("old domain still blocks after reload")
	}
	if !dc.IsBlocked("new.example.com", func(id int) bool { return id == 200 }) {
		t.Error("new block missing after reload")
	}
	if dc.IsBlocked("new.example.com", func(int) bool { return true }) {
		t.Error("new exception missing after reload")
	}
}

func TestReverseDomain(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"example.com", "com.example"},
		{"sub.example.com", "com.example.sub"},
		{"a.b.c.d", "d.c.b.a"},
		{"single", "single"},
	}

	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			got := reverseDomain(tc.input)
			if got != tc.want {
				t.Errorf("reverseDomain(%q) = %q; want %q", tc.input, got, tc.want)
			}
		})
	}
}

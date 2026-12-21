package services

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/blkhole-sh/blkhole/internal/config"
)

func TestParseListRulesAllLineFormats(t *testing.T) {
	const input = `
# Plain domains with inline comments
tracker.example.com # comment here
WWW.Inline.Example.com. # strip www and trailing dot

# Wildcard domains
*.wild.example.com

# IPv4 & IPv6 hosts
0.0.0.0 ipv4-zero.example.com alias.example.com # hosts comment
127.0.0.1 localhost.localdomain ipv4-loop.example.com
:: ipv6-zero.example.com
::1 localhost.localdomain ipv6-loop.example.com

# Adblock / AdGuard DNS rules
||adblock.example.com^
@@||allow.example.com^
@@||*.wildcard-allow-ignored.example.com^
example.com##.cosmetic-ignored
spaced-cosmetic.example.com ##.cosmetic-ignored
spaced-except.example.com #@#div.ad
spaced-ext.example.com #?#div.ad
`
	got, err := ParseListRules(strings.NewReader(input))
	if err != nil {
		t.Fatalf("ParseListRules: %v", err)
	}
	want := []ListRule{
		{Domain: "tracker.example.com"},
		{Domain: "inline.example.com"},
		{Domain: "wild.example.com"},
		{Domain: "ipv4-zero.example.com"},
		{Domain: "alias.example.com"},
		{Domain: "ipv4-loop.example.com"},
		{Domain: "ipv6-zero.example.com"},
		{Domain: "ipv6-loop.example.com"},
		{Domain: "adblock.example.com"},
		{Domain: "allow.example.com", Allowed: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ParseListRules:\n got  %v\n want %v", got, want)
	}
}

func TestParseYAMLListRules(t *testing.T) {
	const yamlList = `
block:
  - Tracker.Example.com
  - www.ads.example.com.
allow:
  - safe.example.com
`
	got, err := ParseYAMLListRules(strings.NewReader(yamlList))
	if err != nil {
		t.Fatalf("ParseYAMLListRules: %v", err)
	}
	want := []ListRule{
		{Domain: "tracker.example.com", Allowed: false},
		{Domain: "ads.example.com", Allowed: false},
		{Domain: "safe.example.com", Allowed: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	// Include valid entries alongside invalid ones so empty-list errors cannot mask validation failures.
	if _, err := ParseYAMLListRules(strings.NewReader("block:\n  - valid.example.com\nunknown_field: [a.com]\n")); err == nil || strings.Contains(err.Error(), "no recognizable") {
		t.Fatalf("expected unknown-field error, got %v", err)
	}
	if _, err := ParseYAMLListRules(strings.NewReader("block:\n  - valid.example.com\n  - not a domain\n")); err == nil || !strings.Contains(err.Error(), "invalid block domain") {
		t.Fatalf("expected invalid block domain error, got %v", err)
	}
}

func TestListLoaderLocalAndRemotePolicy(t *testing.T) {
	dir := t.TempDir()
	listsDir := filepath.Join(dir, "lists")
	if err := os.MkdirAll(listsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(listsDir, "custom.hosts"), []byte(":: local-hosts.example.com\n*.local-wild.example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(listsDir, "custom.yml"), []byte("block:\n  - yaml-block.example.com\nallow:\n  - yaml-allow.example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	loader := NewListLoader()

	// Admin (allowLocal=true): relative hosts + inline allow.
	rules, err := loader.LoadListDef(t.Context(), config.ListDef{
		Source: "./lists/custom.hosts",
		Allow:  []string{"override.example.com"},
	}, dir, true)
	if err != nil {
		t.Fatalf("LoadListDef(local hosts): %v", err)
	}
	wantHosts := []ListRule{
		{Domain: "local-hosts.example.com"},
		{Domain: "local-wild.example.com"},
		{Domain: "override.example.com", Allowed: true},
	}
	if !slices.Equal(rules, wantHosts) {
		t.Fatalf("local hosts got %v, want %v", rules, wantHosts)
	}

	// Admin (allowLocal=true): local .yml list file.
	yamlRules, err := loader.LoadListDef(t.Context(), config.ListDef{Source: "./lists/custom.yml"}, dir, true)
	if err != nil {
		t.Fatalf("LoadListDef(local yml): %v", err)
	}
	wantYAML := []ListRule{
		{Domain: "yaml-block.example.com", Allowed: false},
		{Domain: "yaml-allow.example.com", Allowed: true},
	}
	if !slices.Equal(yamlRules, wantYAML) {
		t.Fatalf("local yaml got %v, want %v", yamlRules, wantYAML)
	}

	// User (allowLocal=false): local paths MUST be rejected.
	if _, err := loader.LoadListDef(t.Context(), config.ListDef{Source: "./lists/custom.hosts"}, dir, false); err == nil {
		t.Fatal("expected error when allowLocal=false for local list path")
	}
}

func TestParseListHostsAliasesAndLimits(t *testing.T) {
	const text = "0.0.0.0\tWWW.First.Example. bad!\tsecond.example# ignore.example\n" +
		"127.0.0.1 bad! localhost.localdomain Third.Example # fourth.example\n" +
		"0.0.0.0 single.example\n"
	got, err := ParseListRules(strings.NewReader(text))
	want := []ListRule{{Domain: "first.example"}, {Domain: "second.example"}, {Domain: "third.example"}, {Domain: "single.example"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("ParseListRules = %v, %v; want %v, nil", got, err, want)
	}
	if _, err := ParseListRules(strings.NewReader("0.0.0.0 extra! localhost.localdomain # ignored.example")); err == nil {
		t.Fatal("accepted a list without a valid hostname")
	}
}

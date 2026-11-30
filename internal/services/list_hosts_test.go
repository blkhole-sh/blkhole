package services

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/blkhole-sh/blkhole/internal/repos"
)

func TestParseListHostsAliases(t *testing.T) {
	const text = "0.0.0.0\tWWW.First.Example. bad!\tsecond.example# ignore.example\n" +
		"127.0.0.1 bad! localhost.localdomain Third.Example # fourth.example\n" +
		"0.0.0.0 single.example\n"
	got, err := parseList(strings.NewReader(text))
	want := []repos.ListEntry{{Domain: "first.example"}, {Domain: "second.example"}, {Domain: "third.example"}, {Domain: "single.example"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("parseList = %v, %v; want %v, nil", got, err, want)
	}
	if _, err := parseList(strings.NewReader("0.0.0.0 extra! localhost.localdomain # ignored.example")); err == nil {
		t.Fatal("accepted a list without a valid hostname")
	}
}

func TestParseListHostsAliasesEntryLimit(t *testing.T) {
	// The last row has room for two entries but contains three valid aliases.
	row := "0.0.0.0" + strings.Repeat(" a.co", 1000) + "\n"
	source := strings.Repeat(row, 499) + "127.0.0.1" + strings.Repeat(" b.co", 998) + "\n0.0.0.0 c.co d.co e.co"
	if got, err := parseList(strings.NewReader(source)); !errors.Is(err, ErrListTooLarge) || got != nil {
		t.Fatalf("got %d entries, %v; want no entries and ErrListTooLarge", len(got), err)
	}
}

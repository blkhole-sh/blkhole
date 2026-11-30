package services

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/cache"
	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
)

type listTransport func(*http.Request) (*http.Response, error)

func (rt listTransport) RoundTrip(r *http.Request) (*http.Response, error) { return rt(r) }
func listResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: -1}
}

func TestParseListFormats(t *testing.T) {
	text := strings.Repeat("! comment\n", 105) + `[Adblock Plus]
@@||good.example^
||ad.example^
127.0.0.1 localhost.localdomain
0.0.0.0 hosts.example
not a domain
 plain.example
`
	entries, err := parseList(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	want := []repos.ListEntry{{Domain: "good.example", Allowed: true}, {Domain: "ad.example"}, {Domain: "hosts.example"}, {Domain: "plain.example"}}
	if !reflect.DeepEqual(entries, want) {
		t.Errorf("got %v, want %v", entries, want)
	}
	for _, bad := range []string{"invalid", strings.Repeat("x", 65536)} {
		if _, err := parseList(strings.NewReader(bad)); err == nil {
			t.Error("expected parser error")
		}
	}
}

func TestListSourcePolicy(t *testing.T) {
	svc := NewListService(nil, nil).(*listService)
	svc.client.Transport = listTransport(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected outgoing request"); return nil, nil })
	for _, source := range []string{"/example/list", "./list", "../list", "http://source.test", "file:///list", "https://user:password@source.test", "https://127.0.0.1/list", "https://[::1]/list"} {
		if _, err := svc.readSource(t.Context(), source); err == nil {
			t.Errorf("accepted %s", source)
		}
	}
	for _, addr := range []string{"127.0.0.1", "169.254.1.1", "10.0.0.1", "192.168.1.1", "172.16.1.2", "0.0.0.0", "100.64.0.1", "::1", "::ffff:127.0.0.1", "fc00::1", "fe80::1", "ff02::1", "64:ff9b::1"} {
		if publicListIP(netip.MustParseAddr(addr)) {
			t.Errorf("accepted non-public %s", addr)
		}
	}
	for _, addr := range []string{"1.1.1.1", "2606:4700:4700::1111"} {
		if !publicListIP(netip.MustParseAddr(addr)) {
			t.Errorf("rejected public %s", addr)
		}
	}
	for _, location := range []string{"http://source.test/list", "https://192.168.1.1/list"} {
		calls := 0
		svc.client.Transport = listTransport(func(*http.Request) (*http.Response, error) {
			calls++
			r := listResponse(302, "")
			r.Header.Set("Location", location)
			return r, nil
		})
		if _, err := svc.readSource(t.Context(), "https://source.test/list"); err == nil || calls != 1 {
			t.Errorf("redirect %s: calls=%d, err=%v", location, calls, err)
		}
	}
}

// Emit harmless comment records so that an unknown-length download can cross
// the byte cap without allocating a large fixture or opening any connection.
type commentReader struct{}

func (commentReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = '#'
		if i%64 == 63 {
			p[i] = '\n'
		}
	}
	return len(p), nil
}

func TestListDownloadLimits(t *testing.T) {
	svc := NewListService(nil, nil).(*listService)
	svc.client.Transport = listTransport(func(*http.Request) (*http.Response, error) {
		r := listResponse(200, "")
		r.Body = io.NopCloser(io.LimitReader(commentReader{}, MaxListSourceBytes+1))
		return r, nil
	})
	if _, err := svc.readSource(t.Context(), "https://source.test/list"); !errors.Is(err, ErrListTooLarge) {
		t.Errorf("oversized body: %v", err)
	}
	if svc.client.Timeout <= 0 {
		t.Fatal("production client has no timeout")
	}
	svc.client.Timeout = 20 * time.Millisecond
	svc.client.Transport = listTransport(func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() })
	if _, err := svc.readSource(t.Context(), "https://source.test/list"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("timeout error: %v", err)
	}
}

func TestListImportEffectiveRules(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	lists, domains, rules := repos.NewListRepo(db), repos.NewDomainRepo(db), repos.NewRuleRepo(db)
	devices, schedules := repos.NewDeviceRepo(db), repos.NewScheduleRepo(db)
	blocker := NewContentBlocker(devices, rules, schedules, domains, cache.NewDeviceCache())
	svc := NewListService(lists, blocker).(*listService)
	user := createTestUser(t, repos.NewUserRepo(db))
	hash := createTestDevice(t, devices, user)
	main := &model.List{Name: "main", UserID: user, Source: "old.example\nshared.example\nold.example"}
	other := &model.List{Name: "other", UserID: user, Source: "shared.example"}
	load := func(l *model.List) {
		t.Helper()
		if err := svc.LoadList(t.Context(), l, model.ListMetadataPatch{}); err != nil {
			t.Fatal(err)
		}
	}
	load(main)
	load(other)
	sched := &model.Schedule{Name: "always", StartTime: "00:00", EndTime: "00:00", Active: true, UserID: user, Monday: true, Tuesday: true, Wednesday: true, Thursday: true, Friday: true, Saturday: true, Sunday: true}
	sid, err := schedules.Create(sched)
	if err != nil {
		t.Fatal(err)
	}
	dev, err := devices.FindByHash(hash)
	if err != nil {
		t.Fatal(err)
	}
	if err := schedules.LinkDevice(sid, dev.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{main.ID, other.ID} {
		if err := schedules.LinkList(sid, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := blocker.Reload(); err != nil {
		t.Fatal(err)
	}
	blocked := func(domain string, want bool) {
		t.Helper()
		got, err := blocker.IsBlocked(domain, hash)
		if err != nil || got != want {
			t.Fatalf("IsBlocked(%s)=%v,%v; want %v", domain, got, err, want)
		}
	}
	stored := func(count int, source string) {
		t.Helper()
		l, err := lists.FindByID(main.ID)
		if err != nil {
			t.Fatal(err)
		}
		if l.Count != count || l.RuleCount != count || l.Source != source {
			t.Fatalf("stored count=%d actual=%d source=%q", l.Count, l.RuleCount, l.Source)
		}
	}
	blocked("old.example", true)
	stored(2, main.Source)
	main.Source = "new.example"
	load(main)
	stored(1, main.Source)
	blocked("old.example", false)
	blocked("new.example", true)
	blocked("shared.example", true)
	svc.client.Transport = listTransport(func(*http.Request) (*http.Response, error) { return listResponse(404, "missing"), nil })
	for _, bad := range []string{"invalid source", "https://source.test/missing"} {
		main.Source = bad
		if err := svc.LoadList(t.Context(), main, model.ListMetadataPatch{}); !errors.Is(err, ErrListSource) {
			t.Fatal(err)
		}
		stored(1, "new.example")
		blocked("new.example", true)
	}
	// Reject an insert inside the replacement transaction, after deleting old links.
	if _, err := db.Exec(`CREATE TRIGGER reject_link BEFORE INSERT ON list_rule BEGIN SELECT RAISE(ABORT, 'fixture failure'); END`); err != nil {
		t.Fatal(err)
	}
	main.Source = "replacement.example"
	if err := svc.LoadList(t.Context(), main, model.ListMetadataPatch{}); err == nil {
		t.Fatal("expected transaction failure")
	}
	stored(1, "new.example")
	blocked("new.example", true)
	main.Source = ""
	load(main)
	stored(0, "")
	blocked("new.example", false)
	blocked("shared.example", true)
	if err := svc.Delete(other.ID); err != nil {
		t.Fatal(err)
	}
	blocked("shared.example", false)
	if err := svc.Delete(other.ID); err == nil {
		t.Fatal("missing list deletion succeeded")
	}
}

func TestSeedDefaultsRepairsPartialLists(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	lists := repos.NewListRepo(db)
	user := createTestUser(t, repos.NewUserRepo(db))
	blocker := NewContentBlocker(repos.NewDeviceRepo(db), repos.NewRuleRepo(db), repos.NewScheduleRepo(db), repos.NewDomainRepo(db), cache.NewDeviceCache())
	svc := NewListService(lists, blocker).(*listService)
	// Simulate a legacy empty row with a misleading count and four missing rows.
	d := defaultLists[0]
	l := &model.List{Name: d.name, Source: d.source, IsDefault: true, UserID: user}
	if _, err := lists.Create(l); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE list SET count=9 WHERE id=?", l.ID); err != nil {
		t.Fatal(err)
	}
	calls := 0
	svc.client.Transport = listTransport(func(*http.Request) (*http.Response, error) {
		calls++
		if calls == 2 {
			return listResponse(503, ""), nil
		}
		return listResponse(200, "seed.example"), nil
	})
	if err := svc.SeedDefaults(user); err == nil {
		t.Fatal("expected failure for unavailable source")
	}
	if calls != len(defaultLists) {
		t.Fatal(calls)
	}
	if err := svc.SeedDefaults(user); err != nil {
		t.Fatal(err)
	}
	if calls != len(defaultLists)+1 {
		t.Fatalf("expected just one retry: got %d fetches", calls)
	}
	if err := svc.SeedDefaults(user); err != nil || calls != len(defaultLists)+1 {
		t.Fatalf("unnecessary reseed, calls=%d err=%v", calls, err)
	}
	rows, err := lists.FindByUser(user)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(defaultLists) {
		t.Fatalf("got %d default lists", len(rows))
	}
	for _, r := range rows {
		if !r.IsDefault || r.Count != 1 || r.RuleCount != 1 {
			t.Errorf("unexpected default: %+v", r)
		}
	}
}

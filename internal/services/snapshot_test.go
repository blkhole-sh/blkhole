package services

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/querylog"
	"github.com/blkhole-sh/blkhole/internal/store"
	"github.com/miekg/dns"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func httpTextResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Header:        http.Header{},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

func TestSnapshotPrecedenceSchedulesAndDiagnostics(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}

	// Global baseline blocks ads.example and youtube.com, but a deeper list allows music.youtube.com.
	adsList := CompileList("ads", []ListRule{
		{Domain: "ads.example.com", Allowed: false},
		{Domain: "tie.example.com", Allowed: false},
	})
	deepWork := CompileList("deep-work", []ListRule{
		{Domain: "youtube.com", Allowed: false},
		{Domain: "music.youtube.com", Allowed: true},
		{Domain: "tie.example.com", Allowed: true},
	})
	sleepList := CompileList("sleep", []ListRule{
		{Domain: "netflix.com", Allowed: false},
	})

	workWhen, err := config.ParseWhen(map[string]string{"mon": "09:00-17:00"})
	if err != nil {
		t.Fatal(err)
	}
	sleepWhen, err := config.ParseWhen(map[string]string{"sun": "22:00-07:00"})
	if err != nil {
		t.Fatal(err)
	}

	mac := &CompiledDevice{
		Username:   "ari",
		DeviceName: "macbook",
		DeviceHash: "hash-mac",
		Timezone:   berlin,
		Logging:    true,
		Baseline:   []*CompiledList{adsList},
		Schedules: []CompiledSchedule{
			{Name: "work", When: workWhen, Lists: []*CompiledList{deepWork}},
			{Name: "sleep", When: sleepWhen, Lists: []*CompiledList{sleepList}},
		},
	}
	snap := &RuntimeSnapshot{
		Upstream:     "1.1.1.1:53",
		ByDeviceHash: map[string]*CompiledDevice{"hash-mac": mac},
		ByUser:       map[string]*CompiledUser{"ari": {Username: "ari", Devices: map[string]*CompiledDevice{"macbook": mac}}},
	}

	// Monday 2026-12-21 10:00 CET (09:00 UTC) -> work active, sleep inactive.
	monWork := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)

	// Subdomain of baseline block is blocked with baseline attribution.
	dec, _, ok := snap.Evaluate("sub.ads.example.com", "hash-mac", monWork)
	if !ok || !dec.Blocked || dec.ListName != "ads" || dec.Source != "baseline" || dec.MatchedDomain != "ads.example.com" {
		t.Fatalf("unexpected baseline subdomain decision: %+v ok=%v", dec, ok)
	}

	// Subdomain of schedule block is blocked; more specific allow wins.
	dec, _, _ = snap.Evaluate("www.youtube.com", "hash-mac", monWork)
	if !dec.Blocked || dec.Source != "schedule:work" || dec.ListName != "deep-work" {
		t.Fatalf("expected youtube.com blocked by schedule:work, got %+v", dec)
	}
	dec, _, _ = snap.Evaluate("api.music.youtube.com", "hash-mac", monWork)
	if dec.Blocked || dec.MatchedDomain != "music.youtube.com" || dec.ListName != "deep-work" {
		t.Fatalf("expected music.youtube.com allowed by more specific rule, got %+v", dec)
	}

	// Exact domain tie: allow beats block.
	dec, _, _ = snap.Evaluate("tie.example.com", "hash-mac", monWork)
	if dec.Blocked || dec.ListName != "deep-work" {
		t.Fatalf("expected allow to win exact tie, got %+v", dec)
	}

	// Overnight Sunday 22:00-07:00 CET is still active Monday 06:30 CET (05:30 UTC).
	monEarly := time.Date(2026, 12, 21, 5, 30, 0, 0, time.UTC)
	dec, _, _ = snap.Evaluate("netflix.com", "hash-mac", monEarly)
	if !dec.Blocked || dec.Source != "schedule:sleep" || dec.ListName != "sleep" {
		t.Fatalf("expected overnight sleep schedule active at 06:30 CET, got %+v", dec)
	}

	// At Monday 10:00 CET, sleep is inactive.
	dec, _, _ = snap.Evaluate("netflix.com", "hash-mac", monWork)
	if dec.Blocked {
		t.Fatalf("expected sleep schedule inactive at 10:00 CET, got %+v", dec)
	}

	// CheckDomain reports diagnostics cleanly.
	results, err := snap.CheckDomain("ari", "youtube.com", "macbook", monWork)
	if err != nil || len(results) != 1 || !results[0].Blocked || results[0].Source != "schedule:work" {
		t.Fatalf("CheckDomain unexpected result: %+v err=%v", results, err)
	}
}

func TestContentBlockerStoreIntegrationAndRemoteFallback(t *testing.T) {
	dir := t.TempDir()
	paths, err := store.ResolvePaths(dir, "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.ListsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.ListsDir, "local.yml"), []byte("block:\n  - local-blocked.example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	globalYAML := `
settings:
  upstream: 1.1.1.1:53
lists:
  remote-ads: https://lists.example.com/ads.hosts
  local-extra: ./lists/local.yml
baseline: [remote-ads, local-extra]
`
	if err := store.WriteFileAtomic(paths.ConfigPath, []byte(globalYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(paths, store.Options{})
	if err != nil {
		t.Fatal(err)
	}

	// Register two users sharing the global lists; bob disables baseline ([]).
	invA, _ := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	_, _, err = st.CompleteInviteRegistration(invA.Hash, "", "", config.PasskeyRecord{ID: "p1", Name: "Mac", PublicKey: "pk"})
	if err != nil {
		t.Fatal(err)
	}
	ariHash, err := st.AddDevice("ari", "macbook", config.OSMacOS)
	if err != nil {
		t.Fatal(err)
	}

	invB, _ := st.CreateInvite(store.InviteNew, "bob", time.Hour)
	_, _, err = st.CompleteInviteRegistration(invB.Hash, "", "", config.PasskeyRecord{ID: "p2", Name: "Linux", PublicKey: "pk"})
	if err != nil {
		t.Fatal(err)
	}
	bobHash, err := st.AddDevice("bob", "desktop", config.OSLinux)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateUserConfig("bob", func(c *config.UserConfig) error {
		empty := []string{}
		c.Baseline = &empty
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Stub remote HTTP fetch: first succeeds, second fails transiently, third updates list.
	var callNum atomic.Int32
	loader := NewListLoader()
	loader.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		switch callNum.Add(1) {
		case 1:
			return httpTextResp(200, "0.0.0.0 remote-v1.example.com\n"), nil
		case 2:
			return httpTextResp(503, "unavailable"), nil
		default:
			return httpTextResp(200, "0.0.0.0 remote-v2.example.com\n"), nil
		}
	})

	blocker := NewContentBlocker(st, loader)
	if err := blocker.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer blocker.Stop()

	// Ari inherits both remote-ads and local-extra; bob disabled baseline.
	if blocked, err := blocker.IsBlocked("remote-v1.example.com", ariHash); err != nil || !blocked {
		t.Fatalf("ari remote-v1 blocked=%v err=%v, want true", blocked, err)
	}
	if blocked, err := blocker.IsBlocked("local-blocked.example.com", ariHash); err != nil || !blocked {
		t.Fatalf("ari local-blocked=%v err=%v, want true", blocked, err)
	}
	if blocked, err := blocker.IsBlocked("remote-v1.example.com", bobHash); err != nil || blocked {
		t.Fatalf("bob remote-v1 blocked=%v err=%v, want false (baseline: [])", blocked, err)
	}

	// Transient refresh failure must preserve previously cached remote-v1 rule.
	if err := blocker.RefreshRemoteLists(t.Context()); err != nil {
		t.Fatalf("RefreshRemoteLists(transient fail): %v", err)
	}
	if blocked, _ := blocker.IsBlocked("remote-v1.example.com", ariHash); !blocked {
		t.Fatal("transient remote fetch error wiped previously cached rules")
	}

	// Subsequent healthy refresh swaps to remote-v2.
	if err := blocker.RefreshRemoteLists(t.Context()); err != nil {
		t.Fatalf("RefreshRemoteLists(v2): %v", err)
	}
	if blocked, _ := blocker.IsBlocked("remote-v2.example.com", ariHash); !blocked {
		t.Fatal("expected remote-v2 blocked after successful refresh")
	}
	if blocked, _ := blocker.IsBlocked("remote-v1.example.com", ariHash); blocked {
		t.Fatal("expected stale remote-v1 unblocked after v2 refresh")
	}

	// Deleting ari's device and reloading makes DNS immediately return REFUSED.
	if err := st.RemoveDevice("ari", "macbook"); err != nil {
		t.Fatal(err)
	}
	if err := blocker.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	res := NewResolver(blocker, nil, BlockIPs{})
	reply, err := res.Resolve(newTestDNSMsg("remote-v2.example.com"), ariHash)
	if err != nil || reply.Rcode != dns.RcodeRefused {
		t.Fatalf("deleted device hash reply: rcode=%v err=%v, want REFUSED", reply.Rcode, err)
	}
}

func TestContentBlockerConcurrentRefreshDoesNotResurrectDeletedUser(t *testing.T) {
	dir := t.TempDir()
	globalYAML := `
settings:
  upstream: 1.1.1.1:53
lists:
  remote-ads: https://lists.example.com/ads.hosts
baseline: [remote-ads]
`
	paths, err := store.ResolvePaths(dir, "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFileAtomic(paths.ConfigPath, []byte(globalYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(paths, store.Options{})
	if err != nil {
		t.Fatal(err)
	}

	// Register two active users (ari and bob), both sharing the remote blocklist.
	invA, _ := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	if _, _, err := st.CompleteInviteRegistration(invA.Hash, "", "", config.PasskeyRecord{ID: "p1", Name: "Mac", PublicKey: "pk"}); err != nil {
		t.Fatal(err)
	}
	ariHash, err := st.AddDevice("ari", "macbook", config.OSMacOS)
	if err != nil {
		t.Fatal(err)
	}

	invB, _ := st.CreateInvite(store.InviteNew, "bob", time.Hour)
	if _, _, err := st.CompleteInviteRegistration(invB.Hash, "", "", config.PasskeyRecord{ID: "p2", Name: "Linux", PublicKey: "pk"}); err != nil {
		t.Fatal(err)
	}
	bobHash, err := st.AddDevice("bob", "desktop", config.OSLinux)
	if err != nil {
		t.Fatal(err)
	}

	// Synchronize the second HTTP fetch so we can delete bob mid-refresh.
	fetchStarted := make(chan struct{})
	releaseFetch := make(chan struct{})
	var callNum atomic.Int32
	loader := NewListLoader()
	loader.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		if callNum.Add(1) == 1 {
			return httpTextResp(200, "0.0.0.0 remote-v1.example.com\n"), nil
		}
		close(fetchStarted)
		<-releaseFetch
		return httpTextResp(200, "0.0.0.0 remote-v2.example.com\n"), nil
	})

	blocker := NewContentBlocker(st, loader)
	if err := blocker.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer blocker.Stop()

	// Start a slow periodic refresh that begins while bob still exists.
	refreshDone := make(chan error, 1)
	go func() {
		refreshDone <- blocker.RefreshRemoteLists(t.Context())
	}()

	// Wait until the slow refresh is mid-HTTP fetch, then delete bob and reload immediately.
	<-fetchStarted
	if err := st.DeleteUser("bob"); err != nil {
		t.Fatalf("DeleteUser(bob): %v", err)
	}
	if err := blocker.Reload(t.Context()); err != nil {
		t.Fatalf("Reload after delete: %v", err)
	}

	// Bob must be revoked immediately after Reload.
	res := NewResolver(blocker, nil, BlockIPs{})
	reply, err := res.Resolve(newTestDNSMsg("remote-v1.example.com"), bobHash)
	if err != nil || reply.Rcode != dns.RcodeRefused {
		t.Fatalf("bob before refresh completes: rcode=%v err=%v, want REFUSED", reply.Rcode, err)
	}

	// Unblock the older slow refresh and wait for it to publish.
	close(releaseFetch)
	if err := <-refreshDone; err != nil {
		t.Fatalf("RefreshRemoteLists: %v", err)
	}

	// Bob must remain REFUSED (never resurrected by the slower refresh), while ari gets remote-v2.
	reply, err = res.Resolve(newTestDNSMsg("remote-v2.example.com"), bobHash)
	if err != nil || reply.Rcode != dns.RcodeRefused {
		t.Fatalf("bob resurrected after slow refresh: rcode=%v err=%v, want REFUSED", reply.Rcode, err)
	}
	if blocked, err := blocker.IsBlocked("remote-v2.example.com", ariHash); err != nil || !blocked {
		t.Fatalf("ari remote-v2 blocked=%v err=%v, want true", blocked, err)
	}
}

func TestContentBlockerPerUserYAMLListAndSymlinkIsolation(t *testing.T) {
	dir := t.TempDir()
	paths, err := store.ResolvePaths(dir, "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFileAtomic(paths.ConfigPath, []byte("settings:\n  upstream: 1.1.1.1:53\nlists: {}\nbaseline: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(paths, store.Options{})
	if err != nil {
		t.Fatal(err)
	}

	// Register ari and bob.
	invA, _ := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	if _, _, err := st.CompleteInviteRegistration(invA.Hash, "", "", config.PasskeyRecord{ID: "p1", Name: "Mac", PublicKey: "pk"}); err != nil {
		t.Fatal(err)
	}
	ariHash, err := st.AddDevice("ari", "macbook", config.OSMacOS)
	if err != nil {
		t.Fatal(err)
	}
	invB, _ := st.CreateInvite(store.InviteNew, "bob", time.Hour)
	if _, _, err := st.CompleteInviteRegistration(invB.Hash, "", "", config.PasskeyRecord{ID: "p2", Name: "Linux", PublicKey: "pk"}); err != nil {
		t.Fatal(err)
	}
	bobHash, err := st.AddDevice("bob", "desktop", config.OSLinux)
	if err != nil {
		t.Fatal(err)
	}

	// ari creates a file-backed YAML list and enables it in baseline.
	if err := st.SetUserList("ari", "focus", config.ListDef{}, &config.ListFile{
		Block: []string{"youtube.com"},
		Allow: []string{"music.youtube.com"},
	}); err != nil {
		t.Fatalf("SetUserList(ari): %v", err)
	}
	if err := st.UpdateUserConfig("ari", func(c *config.UserConfig) error {
		b := []string{"focus"}
		c.Baseline = &b
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// bob tries to escape via symlink from bob/lists/stolen.yml -> ../../ari/lists/focus.yml.
	if err := os.MkdirAll(paths.UserListsDir("bob"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../ari/lists/focus.yml", filepath.Join(paths.UserListsDir("bob"), "stolen.yml")); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateUserConfig("bob", func(c *config.UserConfig) error {
		c.Lists = map[string]config.ListDef{"stolen": {Source: "./lists/stolen.yml"}}
		b := []string{"stolen"}
		c.Baseline = &b
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	blocker := NewContentBlocker(st, nil)
	if err := blocker.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// ari's file-backed YAML rules work (youtube.com blocked, music.youtube.com allowed).
	if blocked, err := blocker.IsBlocked("youtube.com", ariHash); err != nil || !blocked {
		t.Fatalf("ari youtube.com blocked=%v err=%v, want true", blocked, err)
	}
	if blocked, err := blocker.IsBlocked("music.youtube.com", ariHash); err != nil || blocked {
		t.Fatalf("ari music.youtube.com blocked=%v err=%v, want false", blocked, err)
	}

	// bob's escaping symlink must NOT load ari's rules.
	if blocked, err := blocker.IsBlocked("youtube.com", bobHash); err != nil || blocked {
		t.Fatalf("bob escaping symlink loaded ari rules: blocked=%v err=%v", blocked, err)
	}
}

func TestStaleSnapshotQueryLogDroppedAcrossUsernameReuse(t *testing.T) {
	dir := t.TempDir()
	paths, err := store.ResolvePaths(dir, "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFileAtomic(paths.ConfigPath, []byte("settings:\n  upstream: 127.0.0.1:1\nlists:\n  ads:\n    source: ./lists/ads.hosts\nbaseline: [ads]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFileAtomic(filepath.Join(paths.ConfigDir, "lists", "ads.hosts"), []byte("0.0.0.0 ads.example\n0.0.0.0 new-ads.example\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(paths, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ql := querylog.NewEngine(querylog.Options{
		LogsDir:        paths.LogsDir,
		FlushInterval:  time.Hour,
		UserExists:     st.UserExists,
		UserAccountGen: st.UserAccountGen,
	})
	st.SetOnUserDeleted(func(username string) {
		_ = ql.DeleteUserLogs(username)
	})
	blocker := NewContentBlocker(st, nil)
	st.SetOnChange(func() {
		if err := blocker.Reload(t.Context()); err != nil {
			t.Errorf("blocker.Reload: %v", err)
		}
	})
	if err := blocker.Init(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Register original owner of "ari" and capture the compiled snapshot held by an in-flight resolver.
	inv1, _ := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	if _, _, err := st.CompleteInviteRegistration(inv1.Hash, "", "", config.PasskeyRecord{ID: "p1", Name: "OldMac", PublicKey: "pk1"}); err != nil {
		t.Fatal(err)
	}
	oldHash, err := st.AddDevice("ari", "old-mac", config.OSMacOS)
	if err != nil {
		t.Fatal(err)
	}
	staleSnap := blocker.Snapshot()
	if staleSnap.ByDeviceHash[oldHash].AccountGen == 0 {
		t.Fatal("expected non-zero AccountGen on compiled device")
	}

	// Delete the original account; stale in-flight resolver resolves a blocked query afterwards.
	if err := st.DeleteUser("ari"); err != nil {
		t.Fatal(err)
	}
	staleResolver := NewResolver(staticSnapshotBlocker{snap: staleSnap}, ql, BlockIPs{})
	if _, err := staleResolver.Resolve(newTestDNSMsg("ads.example"), oldHash); err != nil {
		t.Fatalf("stale resolve: %v", err)
	}

	// New owner registers the same username "ari" and makes a fresh blocked query.
	inv2, _ := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	if _, _, err := st.CompleteInviteRegistration(inv2.Hash, "", "", config.PasskeyRecord{ID: "p2", Name: "NewPhone", PublicKey: "pk2"}); err != nil {
		t.Fatal(err)
	}
	newHash, err := st.AddDevice("ari", "new-phone", config.OSIOS)
	if err != nil {
		t.Fatal(err)
	}
	// Another late stale query arrives after the new account already exists.
	if _, err := staleResolver.Resolve(newTestDNSMsg("ads.example"), oldHash); err != nil {
		t.Fatalf("stale resolve after reuse: %v", err)
	}

	liveResolver := NewResolver(blocker, ql, BlockIPs{})
	if _, err := liveResolver.Resolve(newTestDNSMsg("new-ads.example"), newHash); err != nil {
		t.Fatalf("live resolve: %v", err)
	}

	// Verify GetLogs, GetStats, ExportParquet, and FlushAll only observe the new owner's query.
	logs, err := ql.GetLogs("ari", querylog.LogFilter{})
	if err != nil || len(logs) != 1 || logs[0].Domain != "new-ads.example" || logs[0].Device != "new-phone" {
		t.Fatalf("GetLogs = (%+v, %v), want only new-ads.example/new-phone", logs, err)
	}
	stats, err := ql.GetStats("ari", querylog.StatsOptions{GroupBy: "domain"})
	if err != nil || stats.TotalQueries != 1 || len(stats.Buckets) != 1 || stats.Buckets[0].Key != "new-ads.example" {
		t.Fatalf("GetStats = (%+v, %v), want only new-ads.example", stats, err)
	}
	var exported bytes.Buffer
	count, err := ql.ExportParquet(t.Context(), &exported, "ari", nil, nil)
	if err != nil || count != 1 {
		t.Fatalf("ExportParquet = (%d, %v), want 1", count, err)
	}
	if err := ql.FlushAll(); err != nil {
		t.Fatalf("FlushAll: %v", err)
	}
	logsAfterFlush, err := ql.GetLogs("ari", querylog.LogFilter{})
	if err != nil || len(logsAfterFlush) != 1 || logsAfterFlush[0].Domain != "new-ads.example" {
		t.Fatalf("GetLogs after FlushAll = (%+v, %v), want only new-ads.example", logsAfterFlush, err)
	}
}

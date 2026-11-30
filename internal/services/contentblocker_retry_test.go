package services

import (
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/blkhole-sh/blkhole/internal/cache"
	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
)

var errRetryTestRead = errors.New("temporary read failure")

type retryTestDomains struct {
	repos.DomainRepo
	fail  atomic.Bool
	reads atomic.Int64
}

func (d *retryTestDomains) FindAll() ([]*model.Domain, error) {
	d.reads.Add(1)
	if d.fail.Load() {
		return nil, errRetryTestRead
	}
	return d.DomainRepo.FindAll()
}

func TestContentBlocker_RetryPublishesDeletion(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	users, devices := repos.NewUserRepo(db), repos.NewDeviceRepo(db)
	owner := createTestUser(t, users)
	hash := createTestDevice(t, devices, owner)
	domains := &retryTestDomains{DomainRepo: repos.NewDomainRepo(db)}
	resolverDevices := cache.NewDeviceCache()
	rules, schedules := repos.NewRuleRepo(db), repos.NewScheduleRepo(db)
	cb := NewContentBlocker(devices, rules, schedules, domains, resolverDevices)

	synctest.Test(t, func(t *testing.T) {
		defer cb.Stop()
		const domain = "blocked.example"
		createTestSchedule(t, schedules, rules, domains, devices, hash, nil, []string{domain}, owner)
		if err := cb.Init(); err != nil {
			t.Fatal(err)
		}
		if err := users.Delete(owner); err != nil {
			t.Fatal(err)
		}
		checkPublished := func(want bool) {
			t.Helper()
			_, recognized := resolverDevices.GetDeviceID(hash)
			blocked, err := cb.IsBlocked(domain, hash)
			if err != nil || recognized != want || blocked != want {
				t.Fatalf("published device: recognized=%v blocked=%v err=%v; want both %v", recognized, blocked, err, want)
			}
		}
		domains.fail.Store(true)
		for range 3 {
			if err := cb.Reload(); !errors.Is(err, errRetryTestRead) || !errors.Is(err, ErrDNSReloadPending) {
				t.Fatalf("Reload did not report read failure: %v", err)
			}
		}
		checkPublished(true) // failed reads leave both snapshots intact
		// All three callers share one timer. The delay doubles up to a minute.
		for _, seconds := range []int{1, 2, 4, 8, 16, 32, 60, 60} {
			reads := domains.reads.Load()
			time.Sleep(time.Duration(seconds)*time.Second - time.Millisecond)
			synctest.Wait()
			if domains.reads.Load() != reads {
				t.Fatalf("retried before %ds backoff elapsed", seconds)
			}
			time.Sleep(time.Millisecond)
			synctest.Wait()
			if domains.reads.Load() != reads+1 {
				t.Fatalf("got %d retries at deadline, want one", domains.reads.Load()-reads)
			}
		}
		domains.fail.Store(false)
		time.Sleep(time.Minute)
		synctest.Wait()
		checkPublished(false) // background retry published the committed deletion
		reads := domains.reads.Load()
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if domains.reads.Load() != reads {
			t.Fatal("continued retrying after successful publication")
		}
	})
}

func TestContentBlocker_RetryPublishesListDeletion(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	lists, devices := repos.NewListRepo(db), repos.NewDeviceRepo(db)
	rules, schedules := repos.NewRuleRepo(db), repos.NewScheduleRepo(db)
	domains := &retryTestDomains{DomainRepo: repos.NewDomainRepo(db)}
	owner := createTestUser(t, repos.NewUserRepo(db))
	hash := createTestDevice(t, devices, owner)
	const domain = "from-list.example"
	id := createTestList(t, lists, rules, domains, owner, []string{domain})

	synctest.Test(t, func(t *testing.T) {
		cb := NewContentBlocker(devices, rules, schedules, domains, cache.NewDeviceCache())
		defer cb.Stop()
		createTestSchedule(t, schedules, rules, domains, devices, hash, []int{id}, nil, owner)
		if err := cb.Init(); err != nil {
			t.Fatal(err)
		}
		domains.fail.Store(true)
		if err := NewListService(lists, cb).Delete(id); !errors.Is(err, ErrDNSReloadPending) {
			t.Fatalf("committed delete did not report pending reload: %v", err)
		}
		if _, err := lists.FindByID(id); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("deleted list still present or unreadable: %v", err)
		}
		if got, err := cb.IsBlocked(domain, hash); err != nil || !got {
			t.Fatalf("old snapshot after delete: blocked=%v err=%v", got, err)
		}
		domains.fail.Store(false)
		time.Sleep(time.Second)
		synctest.Wait()
		if got, err := cb.IsBlocked(domain, hash); err != nil || got {
			t.Fatalf("snapshot after retry: blocked=%v err=%v", got, err)
		}
	})
}

func TestContentBlocker_RetryLifecycle(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	synctest.Test(t, func(t *testing.T) {
		domains := &retryTestDomains{DomainRepo: repos.NewDomainRepo(db)}
		domains.fail.Store(true)
		cb := NewContentBlocker(repos.NewDeviceRepo(db), repos.NewRuleRepo(db), repos.NewScheduleRepo(db), domains, cache.NewDeviceCache())
		defer cb.Stop()
		checkIdle := func(wantReads int64) {
			t.Helper()
			time.Sleep(time.Minute)
			synctest.Wait()
			if domains.reads.Load() != wantReads {
				t.Fatalf("got %d snapshot reads, want %d", domains.reads.Load(), wantReads)
			}
		}
		if err := cb.Init(); !errors.Is(err, errRetryTestRead) || errors.Is(err, ErrDNSReloadPending) {
			t.Fatalf("Init must fail without retaining a retry: %v", err)
		}
		checkIdle(1)
		if err := cb.Reload(); !errors.Is(err, ErrDNSReloadPending) {
			t.Fatal(err)
		}
		domains.fail.Store(false)
		if err := cb.Reload(); err != nil {
			t.Fatal(err)
		}
		checkIdle(3) // successful foreground publication supersedes the pending retry
		domains.fail.Store(true)
		if err := cb.Reload(); !errors.Is(err, ErrDNSReloadPending) {
			t.Fatal(err)
		}
		cb.Stop()
		if err := cb.Reload(); err == nil || errors.Is(err, ErrDNSReloadPending) {
			t.Fatalf("Reload after Stop: %v", err)
		}
		checkIdle(4) // neither in-flight timers nor late callers may use SQLite after Stop
	})
}

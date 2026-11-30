package repos

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
	"time"

	schema "github.com/blkhole-sh/blkhole/internal/db"
	"github.com/blkhole-sh/blkhole/internal/model"
	_ "github.com/mattn/go-sqlite3"
)

func setupQueryLogTestDB(t testing.TB) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	for _, query := range []string{
		`CREATE TABLE user (id INTEGER PRIMARY KEY, name TEXT, email TEXT, password_hash TEXT)`,
		`CREATE TABLE device (id INTEGER PRIMARY KEY, hash TEXT, name TEXT, os TEXT, user_id INTEGER)`,
		`CREATE TABLE query_log (id INTEGER PRIMARY KEY, device_hash TEXT, domain TEXT, blocked INTEGER, timestamp INTEGER)`,
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatalf("schema setup: %v", err)
		}
	}
	return db
}

func TestQueryLogRepoFindFilteredByUser(t *testing.T) {
	db := setupQueryLogTestDB(t)
	defer db.Close()

	db.Exec(`INSERT INTO user (id, name) VALUES (1, 'A'), (2, 'B')`)
	db.Exec(`INSERT INTO device (id, hash, name, user_id) VALUES (1, 'mac', 'MacBook', 1), (2, 'tv', 'TV', 1), (3, 'other', 'Other', 2)`)
	db.Exec(`INSERT INTO query_log (device_hash, domain, blocked, timestamp) VALUES
		('mac', 'ads.example', 1, 300),
		('mac', 'allowed.example', 0, 200),
		('tv', 'tv.example', 0, 250),
		('other', 'private.example', 1, 300)`)

	repo := NewQueryLogRepo(db)
	logs, total, err := repo.FindFilteredByUser(1, QueryLogFilter{
		DeviceIDs: []int{1},
		From:      time.Unix(150, 0),
		To:        time.Unix(350, 0),
		Limit:     1,
		Offset:    1,
	})
	if err != nil {
		t.Fatalf("FindFilteredByUser: %v", err)
	}
	if total != 2 {
		t.Fatalf("expected total 2, got %d", total)
	}
	if len(logs) != 1 || logs[0].Domain != "allowed.example" || logs[0].DeviceName != "MacBook" {
		t.Fatalf("unexpected filtered logs: %#v", logs)
	}
}

func TestQueryLogRepoDashboardStats(t *testing.T) {
	db := setupQueryLogTestDB(t)
	defer db.Close()

	db.Exec(`INSERT INTO user (id, name) VALUES (1, 'A')`)
	db.Exec(`INSERT INTO device (id, hash, name, user_id) VALUES (1, 'mac', 'MacBook', 1), (2, 'tv', 'TV', 1)`)
	from := time.Date(2026, 8, 20, 0, 0, 0, 0, time.Local)
	macMorning := from.Add(9 * time.Hour).Unix()
	macLater := from.Add(10 * time.Hour).Unix()
	tvEvening := from.Add(20 * time.Hour).Unix()
	db.Exec(`INSERT INTO query_log (device_hash, domain, blocked, timestamp) VALUES
		('mac', 'ads.example', 1, ?),
		('mac', 'ads.example', 1, ?),
		('mac', 'allowed.example', 0, ?),
		('tv', 'tv.example', 1, ?)`, macMorning, macMorning, macLater, tvEvening)

	repo := NewQueryLogRepo(db)
	domains, err := repo.GetDomainStats([]string{"mac", "tv"}, from, from.Add(24*time.Hour), true, 5)
	if err != nil {
		t.Fatalf("GetDomainStats: %v", err)
	}
	if len(domains) != 2 || domains[0].Domain != "ads.example" || domains[0].Count != 2 {
		t.Fatalf("unexpected domain stats: %#v", domains)
	}

	activity, err := repo.GetHourlyActivity([]string{"mac", "tv"}, from, from.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("GetHourlyActivity: %v", err)
	}
	if activity["mac"][9] != 2 || activity["mac"][10] != 1 || activity["tv"][20] != 1 {
		t.Fatalf("unexpected hourly activity: %#v", activity)
	}

	lastSeen, err := repo.GetLastQueries([]string{"mac", "tv"})
	if err != nil {
		t.Fatalf("GetLastQueries: %v", err)
	}
	if lastSeen["mac"].Unix() != macLater || lastSeen["tv"].Unix() != tvEvening {
		t.Fatalf("unexpected last queries: %#v", lastSeen)
	}
}

func TestGetQPSPeaksAggregatesSelectedDevicesOverMultipleDays(t *testing.T) {
	db := setupQueryLogTestDB(t)
	defer db.Close()
	_, err := db.Exec(`INSERT INTO query_log(device_hash,blocked,timestamp) VALUES
    ('a',1,0), ('a',1,0), -- excluded by from
    ('a',0,11),('b',0,11),('a',0,11),('a',1,21),('a',1,21),('b',0,21),
    ('b',1,31),('a',1,31),('c',1,31),('c',1,31), -- a foreign device would change the peak
    ('a',0,864008),('b',0,864008), ('a',1,2592000)`) // end is exclusive
	if err != nil {
		t.Fatal(err)
	}
	total, blocked, err := NewQueryLogRepo(db).GetQPSPeaks([]string{"a", "b"}, time.Unix(1, 0), time.Unix(2592000, 0), 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	wantTotal := []model.StatCount{{Timestamp: time.Unix(11, 0).UTC(), Count: 3}, {Timestamp: time.Unix(864008, 0).UTC(), Count: 2}}
	wantBlocked := []model.StatCount{{Timestamp: time.Unix(21, 0).UTC(), Count: 2}}
	if !slices.Equal(total, wantTotal) || !slices.Equal(blocked, wantBlocked) {
		t.Fatalf("total=%v blocked=%v", total, blocked)
	}
}

func TestInsertBatchRollsBackOnWriteError(t *testing.T) {
	db := setupQueryLogTestDB(t)
	defer db.Close()
	_, err := db.Exec(`INSERT INTO device(hash) VALUES ('a'); CREATE TRIGGER fail_one BEFORE INSERT ON query_log WHEN NEW.domain='reject' BEGIN SELECT RAISE(ABORT,'reject'); END;`)
	if err != nil {
		t.Fatal(err)
	}
	err = NewQueryLogRepo(db).InsertBatch([]model.QueryLog{{DeviceHash: "a", Domain: "first"}, {DeviceHash: "a", Domain: "reject"}})
	if err == nil {
		t.Fatal("expected transaction failure")
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM query_log`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows=%d err=%v", n, err)
	}
}

// Each iteration writes one normal 50-entry flush against file-backed SQLite.
func BenchmarkQueryLogWrites(b *testing.B) {
	for _, name := range []string{"autocommit_50", "batched_50"} {
		b.Run(name, func(b *testing.B) {
			db, err := schema.Open(filepath.Join(b.TempDir(), "log.db"))
			if err != nil {
				b.Fatal(err)
			}
			defer db.Close()
			if err := schema.Init(db); err != nil {
				b.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO user(id,name,email,password_hash) VALUES(1,'name','email','hash'); INSERT INTO device(id,user_id,name,os,hash) VALUES (1,1,'device','test','a')`); err != nil {
				b.Fatal(err)
			}
			repo := NewQueryLogRepo(db)
			entries := make([]model.QueryLog, 50)
			for i := range entries {
				entries[i] = model.QueryLog{DeviceHash: "a", Domain: "example.test", Blocked: i%2 == 0, Timestamp: time.Now().Unix()}
			}
			for b.Loop() {
				if name == "batched_50" {
					if err := repo.InsertBatch(entries); err != nil {
						b.Fatal(err)
					}
				} else {
					for _, e := range entries {
						if _, err := db.Exec(`INSERT INTO query_log(device_hash,domain,blocked,timestamp) VALUES(?,?,?,?)`, e.DeviceHash, e.Domain, e.Blocked, e.Timestamp); err != nil {
							b.Fatal(err)
						}
					}
				}
			}
		})
	}
}

// Compare Go allocations for the same 30 days with one active second per minute.
func BenchmarkDashboardQPS30d(b *testing.B) {
	db := setupQueryLogTestDB(b)
	defer db.Close()
	span := 30 * 24 * time.Hour
	_, err := db.Exec(`CREATE INDEX log_device_time ON query_log(device_hash,timestamp);
        WITH RECURSIVE samples(ts) AS (SELECT 0 UNION ALL SELECT ts+60 FROM samples WHERE ts+60 < ?)
        INSERT INTO query_log(device_hash,blocked,timestamp) SELECT 'a',ts%120=0,ts FROM samples`, int64(span/time.Second))
	if err != nil {
		b.Fatal(err)
	}
	repo := NewQueryLogRepo(db)
	hashes := []string{"a"}
	from := time.Unix(0, 0)
	to := from.Add(span)
	b.Run("second_maps", func(b *testing.B) {
		for b.Loop() {
			total, _, err := repo.GetAggregatedStats(hashes, from, to, 1)
			if err != nil || len(total) != 43200 {
				b.Fatalf("seconds=%d err=%v", len(total), err)
			}
		}
	})
	b.Run("window_peaks", func(b *testing.B) {
		for b.Loop() {
			total, _, err := repo.GetQPSPeaks(hashes, from, to, 2*time.Hour)
			if err != nil || len(total) != 360 {
				b.Fatalf("windows=%d err=%v", len(total), err)
			}
		}
	})
}

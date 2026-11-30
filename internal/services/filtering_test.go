package services

import (
	"slices"
	"testing"

	"github.com/blkhole-sh/blkhole/internal/cache"
	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
)

func TestListImportNormalizationIsStableOnReload(t *testing.T) {
	imported, ok := normalizeListDomain("WWW.www.Example.COM.")
	reloaded, valid := normalizeListDomain(imported)
	if !ok || !valid || imported != "example.com" || reloaded != imported {
		t.Fatalf("imported %q (%t), reloaded %q (%t)", imported, ok, reloaded, valid)
	}
	if _, ok := normalizeListDomain("www.www.com"); ok {
		t.Fatal("stripping WWW prefixes must not create a bare TLD rule")
	}
}

func TestListImportNormalizesDomains(t *testing.T) {
	want := []string{"example.com", "plain.example.com"}
	for _, tc := range []struct {
		name, source string
		domains      []string
	}{
		{"domains", "  WWW.Example.COM.  \nPlain.Example.COM\nwww.com\n.example.com\nbad..example.com\ninvalid.example/path", want},
		{"hosts", "0.0.0.0 WWW.Example.COM.\n127.0.0.1 Plain.Example.COM # alias\n0.0.0.0 www.com\n0.0.0.0 .example.com\n0.0.0.0 bad..example.com\n0.0.0.0 bad.com/path\n0.0.0.0 valid.example extra!", []string{"example.com", "plain.example.com", "valid.example"}},
		{"adblock", "||WWW.Example.COM.^\n||Plain.Example.COM^\n||www.com^\n||.example.com^\n||bad..example.com^\n||invalid.example/path^\n@@||invalid.example^junk", want},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupTestDB(t)
			defer db.Close()
			lists, rules, domains := repos.NewListRepo(db), repos.NewRuleRepo(db), repos.NewDomainRepo(db)
			l := &model.List{Name: tc.name, Source: tc.source, UserID: createTestUser(t, repos.NewUserRepo(db))}
			blocker := NewContentBlocker(repos.NewDeviceRepo(db), rules, repos.NewScheduleRepo(db), domains, cache.NewDeviceCache())
			if err := NewListService(lists, blocker).LoadList(t.Context(), l, model.ListMetadataPatch{}); err != nil {
				t.Fatal(err)
			}
			stored, err := domains.FindAll()
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, d := range stored {
				names = append(names, d.Name)
			}
			slices.Sort(names)
			if !slices.Equal(names, tc.domains) {
				t.Errorf("stored domains = %q; want %q", names, tc.domains)
			}
		})
	}
}

func TestContentBlocker_ActiveDomainPrecedence(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	users, devices := repos.NewUserRepo(db), repos.NewDeviceRepo(db)
	lists, rules, domains := repos.NewListRepo(db), repos.NewRuleRepo(db), repos.NewDomainRepo(db)
	schedules := repos.NewScheduleRepo(db)
	blocker := NewContentBlocker(devices, rules, schedules, domains, cache.NewDeviceCache())
	svc := NewListService(lists, blocker)
	userID := createTestUser(t, users)
	hash := createTestDevice(t, devices, userID)
	other := &model.User{Name: "Other", Email: "other@example.com", PasswordHash: "test"}
	if err := users.Create(other); err != nil {
		t.Fatal(err)
	}

	importList := func(name, source string, owner int) int {
		t.Helper()
		l := &model.List{Name: name, Source: source, UserID: owner}
		if err := svc.LoadList(t.Context(), l, model.ListMetadataPatch{}); err != nil {
			t.Fatal(err)
		}
		return l.ID
	}
	active := importList("active", "||WWW.Parent.Example^\n@@||except.parent.example^\n@@||only.example^\n@@||tie.example^\n||site.xn--p1ai^", userID)
	createTestSchedule(t, schedules, rules, domains, devices, hash, nil, []string{"tie.example", "blocked.except.parent.example"}, userID)
	createTestSchedule(t, schedules, rules, domains, devices, hash, []int{active}, nil, userID)
	importList("other user", "@@||other.parent.example^", other.ID)
	inactive := importList("inactive", "@@||inactive.parent.example^", userID)
	device, err := devices.FindByHash(hash)
	if err != nil {
		t.Fatal(err)
	}
	_, err = schedules.Create(&model.Schedule{Name: "off", UserID: userID, StartTime: "00:00", EndTime: "00:00", DeviceIDs: []int{device.ID}, ListIDs: []int{inactive}})
	if err != nil {
		t.Fatal(err)
	}
	if err := blocker.Init(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		query   string
		blocked bool
	}{
		{"only.example", false},
		{"tie.example", false},
		{"PARENT.example.", true},
		{"a.except.parent.example", false},
		{"blocked.except.parent.example", true},
		{"inactive.parent.example", true},
		{"other.parent.example", true},
		{"_443._https.parent.example.", true},
		{"_dmarc.parent.example", true},
		{"SITE.XN--P1AI.", true},
		{"unrelated.example", false},
	} {
		t.Run(tc.query, func(t *testing.T) {
			got, err := blocker.IsBlocked(tc.query, hash)
			if err != nil || got != tc.blocked {
				t.Errorf("IsBlocked(%q) = %v, %v; want %v, nil", tc.query, got, err, tc.blocked)
			}
		})
	}
}

func TestContentBlocker_PersistedDomainAliases(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	// Insert the rows directly: an upgrade must work without rewriting or reimporting either user's lists.
	_, err := db.Exec(`
		INSERT INTO user (id, name, email, password_hash) VALUES
			(1, 'A', 'a@example.com', 'test'), (2, 'B', 'b@example.com', 'test');
		INSERT INTO device (id, name, os, hash, user_id) VALUES
			(1, 'A', 'iOS', 'device-a', 1), (2, 'B', 'iOS', 'device-b', 2);
		INSERT INTO schedule (id, name, start_time, end_time, days, active, user_id) VALUES
			(1, 'A', '00:00', '00:00', 127, 1, 1), (2, 'B', '00:00', '00:00', 127, 1, 2);
		INSERT INTO device_schedule (device_id, schedule_id) VALUES (1, 1), (2, 2);
		INSERT INTO domain (id, name) VALUES (1, 'Legacy.Example'), (2, 'LEGACY.example'),
			(3, 'WWW.Legacy.Example.'), (4, 'WWW.COM'), (5, 'com');
		INSERT INTO rule (id, domain_id, allowed) VALUES (11, 1, 0), (12, 2, 0),
			(13, 3, 1), (14, 4, 0), (15, 5, 0);
		INSERT INTO schedule_rule (schedule_id, rule_id) VALUES (1, 11), (1, 14), (1, 15), (2, 12);
	`)
	if err != nil {
		t.Fatal(err)
	}
	cb := NewContentBlocker(repos.NewDeviceRepo(db), repos.NewRuleRepo(db), repos.NewScheduleRepo(db), repos.NewDomainRepo(db), cache.NewDeviceCache())
	if err := cb.Init(); err != nil {
		t.Fatal(err)
	}
	check := func(hash, query string, want bool) {
		t.Helper()
		if got, err := cb.IsBlocked(query, hash); got != want || err != nil {
			t.Errorf("IsBlocked(%q, %q) = %v, %v; want %v, nil", query, hash, got, err, want)
		}
	}
	check("device-a", "legacy.example", true)
	check("device-b", "legacy.example", true)
	check("device-a", "unrelated.com", false)

	// An exception on the WWW alias applies at exactly the same specificity, only for B.
	if _, err := db.Exec(`INSERT INTO schedule_rule (schedule_id, rule_id) VALUES (2, 13)`); err != nil {
		t.Fatal(err)
	}
	if err := cb.Reload(); err != nil {
		t.Fatal(err)
	}
	check("device-a", "sub.legacy.example", true)
	check("device-b", "sub.legacy.example", false)
}

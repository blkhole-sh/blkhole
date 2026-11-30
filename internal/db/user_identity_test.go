package db

import (
	"path/filepath"
	"testing"

	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/pressly/goose/v3"
)

func TestUserIdentityMigration(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "users.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	goose.SetBaseFS(migrations)
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, "migrations", 6); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO user (id,name,email,password_hash) VALUES
		(3,'Owner','owner@example.org','hash'), (9,'Nine','nine@example.org','hash9');
		INSERT INTO device(id,name,os,hash,user_id) VALUES (4,'Phone','iOS','phone',3);
		INSERT INTO list(id,name,user_id) VALUES (6,'Rules',3);
		INSERT INTO schedule(id,name,start_time,end_time,days,user_id) VALUES (5,'Always','00:00','00:00',127,3);
		INSERT INTO domain(id,name) VALUES (8,'example.org');
		INSERT INTO rule(id,allowed,domain_id) VALUES (7,0,8);
		INSERT INTO device_schedule VALUES (4,5); INSERT INTO list_schedule VALUES (6,5);
		INSERT INTO schedule_rule VALUES (5,7); INSERT INTO list_rule VALUES (6,7);
		INSERT INTO query_log(device_hash,domain,timestamp) VALUES ('phone','example.org',1);`); err != nil {
		t.Fatal(err)
	}
	if err := Init(db); err != nil {
		t.Fatal(err)
	}
	users := repos.NewUserRepo(db)
	for _, want := range []model.User{
		{ID: 3, Name: "Owner", Email: "owner@example.org", PasswordHash: "hash"},
		{ID: 9, Name: "Nine", Email: "nine@example.org", PasswordHash: "hash9"},
	} {
		got, err := users.FindByID(want.ID)
		if err != nil || got.ID != want.ID || got.Name != want.Name || got.Email != want.Email || got.PasswordHash != want.PasswordHash {
			t.Fatalf("user %d changed during migration: %+v, %v", want.ID, got, err)
		}
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM user u JOIN device d ON d.user_id=u.id JOIN schedule s ON s.user_id=u.id
		JOIN list l ON l.user_id=u.id JOIN device_schedule ds ON ds.device_id=d.id AND ds.schedule_id=s.id
		JOIN list_schedule ls ON ls.list_id=l.id AND ls.schedule_id=s.id JOIN list_rule lr ON lr.list_id=l.id
		JOIN schedule_rule sr ON sr.schedule_id=s.id AND sr.rule_id=lr.rule_id
		JOIN query_log q ON q.device_hash=d.hash
		WHERE u.id=3 AND d.id=4 AND s.id=5 AND l.id=6 AND lr.rule_id=7 AND q.domain='example.org'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("missing migrated relations: count=%d, err=%v", count, err)
	}
	assertRelationCount(t, db, "pragma_foreign_key_check", 0)
	// Delete the highest existing ID before the first post-upgrade signup.
	if err := users.Delete(9); err != nil {
		t.Fatal(err)
	}
	member := &model.User{Name: "New", Email: "new@example.org", PasswordHash: "hash"}
	if err := users.Create(member); err != nil || member.ID <= 9 {
		t.Fatalf("new user ID=%d, want >9; err=%v", member.ID, err)
	}
}

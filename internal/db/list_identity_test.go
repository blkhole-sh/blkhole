package db

import (
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
)

func TestListIdentityMigration(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "lists.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	goose.SetBaseFS(migrations)
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(db, "migrations", 5); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO user (id,name,email,password_hash) VALUES (3,'owner','owner@example.org','hash');
 INSERT INTO list (id,name,description,source,user_id,count,is_default) VALUES (19,'kept','desc','keep.test',3,1,1);
 INSERT INTO domain (id,name) VALUES (9,'keep.test'); INSERT INTO rule (id,domain_id,allowed) VALUES (7,9,0);
 INSERT INTO schedule (id,name,user_id,start_time,end_time,days) VALUES (4,'always',3,'00:00','00:00',127);
 INSERT INTO list_rule VALUES (19,7); INSERT INTO list_schedule VALUES (19,4);`); err != nil {
		t.Fatal(err)
	}
	if err := Init(db); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM list l JOIN list_rule r ON r.list_id=l.id JOIN list_schedule s ON s.list_id=l.id
 WHERE l.id=19 AND l.user_id=3 AND l.name='kept' AND l.description='desc' AND l.source='keep.test'
 AND l.is_default=1 AND l.count=1 AND r.rule_id=7 AND s.schedule_id=4`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("list and links not preserved: count=%d, err=%v", count, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("foreign key violations: %d, %v", count, err)
	}
	if _, err := db.Exec(`DELETE FROM list WHERE id=19`); err != nil {
		t.Fatal(err)
	}
	assertRelationCount(t, db, "list_rule", 0)
	assertRelationCount(t, db, "list_schedule", 0)
	var id int
	if err := db.QueryRow(`INSERT INTO list (name,user_id) VALUES ('new',3) RETURNING id`).Scan(&id); err != nil || id <= 19 {
		t.Fatalf("new list id=%d, want >19; err=%v", id, err)
	}
}

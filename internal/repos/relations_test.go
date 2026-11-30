package repos

import (
	"testing"

	"github.com/blkhole-sh/blkhole/internal/model"
)

func TestScheduleLookupFlags(t *testing.T) {
	db := setupScheduleTestDB(t)
	defer db.Close()
	insertSchedUser(t, db)
	_, err := db.Exec(`
		INSERT INTO device (id,hash,name,os,user_id) VALUES (1,'hash','Phone','iOS',1);
		INSERT INTO list (id,name,user_id) VALUES (1,'List',1);
		INSERT INTO schedule (id,name,start_time,end_time,active,is_default,user_id) VALUES (1,'Default','08:00','12:00',1,1,1);
		INSERT INTO device_schedule VALUES (1,1);
		INSERT INTO schedule_rule VALUES (1,1);
		INSERT INTO list_schedule VALUES (1,1);`)
	if err != nil {
		t.Fatal(err)
	}
	schedules := NewScheduleRepo(db)
	for name, lookup := range map[string]func() ([]*model.Schedule, error){
		"device": func() ([]*model.Schedule, error) { return schedules.FindByDevice("hash") },
		"rule":   func() ([]*model.Schedule, error) { return schedules.FindByRule(1) },
		"list":   func() ([]*model.Schedule, error) { return schedules.FindByList(1) },
	} {
		t.Run(name, func(t *testing.T) {
			rows, err := lookup()
			if err != nil || len(rows) != 1 {
				t.Fatalf("got %d rows: %v", len(rows), err)
			}
			if !rows[0].Active || !rows[0].IsDefault {
				t.Fatalf("lost schedule flags: %+v", rows[0])
			}
		})
	}
}

func TestCacheRowReadsDoNotAccessRelationTables(t *testing.T) {
	db := setupScheduleTestDB(t)
	defer db.Close()
	insertSchedUser(t, db)
	_, err := db.Exec(`
		INSERT INTO device (id,hash,name,os,user_id) VALUES (1,'hash','Phone','iOS',1);
		INSERT INTO schedule (id,name,start_time,end_time,user_id) VALUES (1,'Morning','08:00','12:00',1);
		DROP TABLE device_schedule; DROP TABLE schedule_rule; DROP TABLE list_schedule;`)
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := NewDeviceRepo(db).FindAllRows(); err != nil || len(rows) != 1 {
		t.Errorf("device rows: %v (%v)", rows, err)
	}
	if rows, err := NewScheduleRepo(db).FindAllRows(); err != nil || len(rows) != 1 {
		t.Errorf("schedule rows: %v (%v)", rows, err)
	}
}

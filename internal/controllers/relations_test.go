package controllers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	appdb "github.com/blkhole-sh/blkhole/internal/db"
	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/go-chi/chi/v5"
)

func TestRelationDTOs(t *testing.T) {
	db, err := appdb.Open(filepath.Join(t.TempDir(), "relations.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := appdb.Init(db); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		INSERT INTO user (id,name,email,password_hash) VALUES (1,'Owner','a@example.org','hash');
		INSERT INTO device (id,name,os,hash,user_id) VALUES (22,'Phone','iOS','a',1), (11,'Phone','iOS','b',1), (33,'Tablet','iOS','c',1);
		INSERT INTO list (id,name,user_id) VALUES (5,'Zulu',1), (9,'Alpha',1);
		INSERT INTO schedule (id,name,start_time,end_time,days,user_id) VALUES (20,'Morning','08:00','12:00',1,1);
		INSERT INTO device_schedule VALUES (11,20);`)
	if err != nil {
		t.Fatal(err)
	}
	devices, schedules, lists := repos.NewDeviceRepo(db), repos.NewScheduleRepo(db), repos.NewListRepo(db)
	dc := NewDeviceController("dns.example", devices, &MockContentBlocker{}, schedules, &MockCryptoService{}, mockAuth(1))
	sc := NewScheduleController(schedules, devices, lists, &MockContentBlocker{}, mockAuth(1))
	r := chi.NewRouter()
	r.Put("/schedules", sc.Create)
	r.Get("/schedules/{id}", sc.FindByID)
	r.Patch("/schedules/{id}", sc.Update)
	r.Get("/users/{userId}/schedules", sc.FindByUser)
	r.Get("/devices/{id}", dc.FindByID)
	r.Patch("/devices/{id}", dc.Update)
	r.Get("/users/{userId}/devices", dc.FindByUser)
	r.Put("/devices", dc.Create)
	request := func(method, path, body string, out any) {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	checkSchedule := func(s model.ScheduleDTO) {
		t.Helper()
		if !slices.Equal(s.DeviceIDs, []int{11, 22, 33}) || !slices.Equal(s.DeviceNames, []string{"Phone", "Phone", "Tablet"}) ||
			!slices.Equal(s.ListIDs, []int{5, 9}) || !slices.Equal(s.ListNames, []string{"Zulu", "Alpha"}) {
			t.Errorf("schedule relations: devices %v/%v, lists %v/%v", s.DeviceIDs, s.DeviceNames, s.ListIDs, s.ListNames)
		}
	}
	body := `{"name":"Morning","startTime":"08:00","endTime":"12:00","active":true,"monday":true,"deviceIds":[33,22,11],"listIds":[9,5]}`
	for _, tc := range []struct{ method, path, body string }{
		{"PUT", "/schedules", body}, {"GET", "/schedules/21", ""}, {"PATCH", "/schedules/21", body},
	} {
		var s model.ScheduleDTO
		request(tc.method, tc.path, tc.body, &s)
		checkSchedule(s)
	}
	var ss []model.ScheduleDTO
	request("GET", "/users/1/schedules", "", &ss)
	if len(ss) != 2 {
		t.Fatalf("schedules: %v", ss)
	}
	for _, s := range ss {
		if s.ID == 21 {
			checkSchedule(s)
		}
	}
	checkDevice := func(d model.DeviceDTO) {
		t.Helper()
		if !slices.Equal(d.ScheduleIDs, []int{20, 21}) || !slices.Equal(d.ScheduleNames, []string{"Morning", "Morning"}) {
			t.Errorf("device relations: %v/%v", d.ScheduleIDs, d.ScheduleNames)
		}
	}
	var d model.DeviceDTO
	request("GET", "/devices/11", "", &d)
	checkDevice(d)
	request("PATCH", "/devices/11", `{"name":"Phone","os":"iOS"}`, &d)
	checkDevice(d)
	var ds []model.DeviceDTO
	request("GET", "/users/1/devices", "", &ds)
	if len(ds) != 3 {
		t.Fatalf("devices: %v", ds)
	}
	for _, d := range ds {
		if d.ID == 11 {
			checkDevice(d)
		}
	}
	request("PUT", "/devices", `{"name":"New","os":"iOS","scheduleIds":[21]}`, &d)
	if d.ScheduleIDs == nil || len(d.ScheduleIDs) != 0 || d.ScheduleNames == nil || len(d.ScheduleNames) != 0 {
		t.Errorf("new device should have empty relations: %+v", d)
	}
}

package controllers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/blkhole-sh/blkhole/internal/cache"
	schema "github.com/blkhole-sh/blkhole/internal/db"
	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/blkhole-sh/blkhole/internal/services"
)

// MockContentBlocker satisfies services.ContentBlocker
type MockContentBlocker struct {
	IsBlockedFunc func(domain, deviceHash string) (bool, error)
}

func (m *MockContentBlocker) Init() error   { return nil }
func (m *MockContentBlocker) Reload() error { return nil }
func (m *MockContentBlocker) IsBlocked(domain, deviceHash string) (bool, error) {
	if m.IsBlockedFunc != nil {
		return m.IsBlockedFunc(domain, deviceHash)
	}
	return false, nil
}

// MockScheduleRepoFull extends MockScheduleRepo with configurable FindByID/FindByUser
type MockScheduleRepoFull struct {
	MockScheduleRepo
	CreateFn     func(s *model.Schedule) (int, error)
	UpdateFn     func(id int, s *model.Schedule) error
	FindByIDFn   func(id int) (*model.Schedule, error)
	FindByUserFn func(userID int) ([]*model.Schedule, error)
}

func (m *MockScheduleRepoFull) Create(s *model.Schedule) (int, error) {
	if m.CreateFn != nil {
		return m.CreateFn(s)
	}
	return 0, nil
}
func (m *MockScheduleRepoFull) Update(id int, s *model.Schedule) error {
	if m.UpdateFn != nil {
		return m.UpdateFn(id, s)
	}
	return nil
}
func (m *MockScheduleRepoFull) FindByID(id int) (*model.Schedule, error) {
	if m.FindByIDFn != nil {
		return m.FindByIDFn(id)
	}
	return nil, fmt.Errorf("not found")
}
func (m *MockScheduleRepoFull) FindByUser(userID int) ([]*model.Schedule, error) {
	if m.FindByUserFn != nil {
		return m.FindByUserFn(userID)
	}
	return []*model.Schedule{}, nil
}

func scheduleTestDevices() *MockDeviceRepo {
	return &MockDeviceRepo{FindByHashFunc: func(hash string) (*model.Device, error) {
		switch hash {
		case "abc":
			return &model.Device{UserID: 1}, nil
		case "other":
			return &model.Device{UserID: 2}, nil
		default:
			return nil, sql.ErrNoRows
		}
	}}
}

func TestScheduleController_IsBlocked_RequiresOwnedDevice(t *testing.T) {
	for _, tt := range []struct {
		hash string
		auth *MockAuthService
		want int
	}{
		{"other", mockAuth(1), http.StatusNotFound},
		{"unknown", mockAuth(1), http.StatusNotFound},
		{"", mockAuth(1), http.StatusNotFound},
		{"abc", &MockAuthService{}, http.StatusUnauthorized},
	} {
		t.Run("hash="+tt.hash, func(t *testing.T) {
			blocker := &MockContentBlocker{IsBlockedFunc: func(_, _ string) (bool, error) {
				t.Error("ownership must be verified before evaluating the domain")
				return false, nil
			}}
			controller := NewScheduleController(&MockScheduleRepo{}, scheduleTestDevices(), &MockListRepo{}, blocker, tt.auth)
			rr := httptest.NewRecorder()
			controller.IsBlocked(rr, httptest.NewRequest(http.MethodGet, "/api/is-blocked?domain=example.com&deviceHash="+tt.hash, nil))
			if rr.Code != tt.want {
				t.Errorf("code = %d, want %d", rr.Code, tt.want)
			}
		})
	}
}

func TestScheduleController_IsBlocked_Blocked(t *testing.T) {
	blocker := &MockContentBlocker{
		IsBlockedFunc: func(domain, _ string) (bool, error) { return true, nil },
	}
	controller := NewScheduleController(&MockScheduleRepo{}, scheduleTestDevices(), &MockListRepo{}, blocker, mockAuth(1))

	req := httptest.NewRequest(http.MethodGet, "/api/is-blocked?domain=evil.com&deviceHash=abc", nil)
	rr := httptest.NewRecorder()
	controller.IsBlocked(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), `"blocked":true`) {
		t.Errorf("expected blocked:true in response, got %s", rr.Body.String())
	}
}

func TestScheduleController_IsBlocked_NotBlocked(t *testing.T) {
	blocker := &MockContentBlocker{
		IsBlockedFunc: func(_, _ string) (bool, error) { return false, nil },
	}
	controller := NewScheduleController(&MockScheduleRepo{}, scheduleTestDevices(), &MockListRepo{}, blocker, mockAuth(1))

	req := httptest.NewRequest(http.MethodGet, "/api/is-blocked?domain=google.com&deviceHash=abc", nil)
	rr := httptest.NewRecorder()
	controller.IsBlocked(rr, req)

	if !strings.Contains(rr.Body.String(), `"blocked":false`) {
		t.Errorf("expected blocked:false in response, got %s", rr.Body.String())
	}
}

func TestScheduleController_IsBlocked_Error(t *testing.T) {
	blocker := &MockContentBlocker{
		IsBlockedFunc: func(_, _ string) (bool, error) { return false, fmt.Errorf("invalid") },
	}
	controller := NewScheduleController(&MockScheduleRepo{}, scheduleTestDevices(), &MockListRepo{}, blocker, mockAuth(1))

	req := httptest.NewRequest(http.MethodGet, "/api/is-blocked?domain=bad..domain&deviceHash=abc", nil)
	rr := httptest.NewRecorder()
	controller.IsBlocked(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestScheduleController_Create_Success(t *testing.T) {
	schedRepo := &MockScheduleRepoFull{CreateFn: func(s *model.Schedule) (int, error) {
		if s.IsDefault || !slices.Equal(s.DeviceIDs, []int{1, 2}) || !slices.Equal(s.ListIDs, []int{3}) {
			t.Errorf("unexpected persisted schedule: %+v", s)
		}
		return 1, nil
	}}
	controller := NewScheduleController(schedRepo, &MockDeviceRepo{}, &MockListRepo{}, &MockContentBlocker{}, mockAuth(1))

	body, _ := json.Marshal(map[string]interface{}{
		"name":      "Morning",
		"startTime": "08:00",
		"endTime":   "12:00",
		"userId":    1,
		"monday":    true,
		"isDefault": true,
		"deviceIds": []int{1, 2, 1},
		"listIds":   []int{3, 3},
	})
	req := httptest.NewRequest(http.MethodPost, "/schedules", bytes.NewBuffer(body))
	rr := httptest.NewRecorder()
	controller.Create(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestScheduleController_Create_InvalidJSON(t *testing.T) {
	controller := NewScheduleController(&MockScheduleRepo{}, &MockDeviceRepo{}, &MockListRepo{}, &MockContentBlocker{}, mockAuth(1))

	req := httptest.NewRequest(http.MethodPost, "/schedules", bytes.NewBufferString("bad"))
	rr := httptest.NewRecorder()
	controller.Create(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestScheduleController_Create_InvalidRelation(t *testing.T) {
	schedRepo := &MockScheduleRepoFull{
		CreateFn: func(s *model.Schedule) (int, error) {
			return 0, repos.ErrInvalidScheduleRelation
		},
	}
	controller := NewScheduleController(schedRepo, &MockDeviceRepo{}, &MockListRepo{}, &MockContentBlocker{}, mockAuth(1))

	req := httptest.NewRequest(http.MethodPost, "/schedules", bytes.NewBufferString(`{"name":"Morning","startTime":"08:00","endTime":"12:00","monday":true,"deviceIds":[99]}`))
	rr := httptest.NewRecorder()
	controller.Create(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestScheduleController_Update_InvalidRelation(t *testing.T) {
	schedRepo := &MockScheduleRepoFull{
		UpdateFn: func(id int, s *model.Schedule) error {
			return repos.ErrInvalidScheduleRelation
		},
		FindByIDFn: func(id int) (*model.Schedule, error) {
			return &model.Schedule{ID: id, UserID: 1}, nil
		},
	}
	controller := NewScheduleController(schedRepo, &MockDeviceRepo{}, &MockListRepo{}, &MockContentBlocker{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodPatch, "/schedules/1", bytes.NewBufferString(`{"name":"Morning","startTime":"08:00","endTime":"12:00","monday":true,"listIds":[99]}`)), "id", "1")
	rr := httptest.NewRecorder()
	controller.Update(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestScheduleController_FilterEffectiveSchedules(t *testing.T) {
	repo := &MockScheduleRepoFull{FindByUserFn: func(int) ([]*model.Schedule, error) {
		return []*model.Schedule{
			{ID: 1, Active: true, StartTime: "08:00", EndTime: "08:00", Monday: true, Tuesday: true, Wednesday: true, Thursday: true, Friday: true, Saturday: true, Sunday: true},
			{ID: 2, Active: true}, // No selected weekdays.
			{ID: 3},               // Disabled.
		}, nil
	}}
	controller := NewScheduleController(repo, &MockDeviceRepo{}, &MockListRepo{}, &MockContentBlocker{}, mockAuth(1))
	for _, tc := range []struct {
		suffix string
		count  int
	}{{"", 3}, {"?effective=true", 1}} {
		r := withParam(httptest.NewRequest(http.MethodGet, "/users/1/schedules"+tc.suffix, nil), "userId", "1")
		w := httptest.NewRecorder()
		controller.FindByUser(w, r)
		var got []model.ScheduleDTO
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got) != tc.count || got[0].ID != 1 {
			t.Fatalf("%q: response %s, err %v", tc.suffix, w.Body, err)
		}
	}
}

func TestEffectiveSchedulesAndDNSAfterTimezoneChange(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := schema.Init(db); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		INSERT INTO user (id,name,email,password_hash) VALUES (1,'Owner','owner@example.test','hash');
		INSERT INTO device (id,name,os,hash,user_id) VALUES (1,'Phone','iOS','phone',1);
		INSERT INTO schedule (id,name,start_time,end_time,days,user_id) VALUES (1,'Monday office hours','09:00','17:00',1,1);
		INSERT INTO device_schedule (device_id,schedule_id) VALUES (1,1);
		INSERT INTO domain (id,name) VALUES (1,'blocked.example');
		INSERT INTO rule (id,allowed,domain_id) VALUES (1,0,1);
		INSERT INTO schedule_rule (schedule_id,rule_id) VALUES (1,1);
	`)
	if err != nil {
		t.Fatal(err)
	}
	users, devices, schedules := repos.NewUserRepo(db), repos.NewDeviceRepo(db), repos.NewScheduleRepo(db)
	blocker := services.NewContentBlocker(devices, repos.NewRuleRepo(db), schedules, repos.NewDomainRepo(db), cache.NewDeviceCache())
	defer blocker.Stop()
	if err := blocker.Init(); err != nil {
		t.Fatal(err)
	}
	auth := &MockAuthService{UserFromContextFunc: func(context.Context) (*model.User, error) { return users.FindByID(1) }}
	sc := NewScheduleController(schedules, devices, repos.NewListRepo(db), blocker, auth)
	uc := NewUserController(users, blocker, auth, &MockCryptoService{}, true)

	synctest.Test(t, func(t *testing.T) {
		check := func(wantActive bool) {
			t.Helper()
			w := httptest.NewRecorder()
			sc.FindByUser(w, withParam(httptest.NewRequest(http.MethodGet, "/api/users/1/schedules?effective=true", nil), "userId", "1"))
			var got []model.ScheduleDTO
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
				t.Fatalf("effective schedules: %d %s", w.Code, w.Body)
			}
			if (wantActive && (len(got) != 1 || got[0].ID != 1)) || (!wantActive && len(got) != 0) {
				t.Errorf("%s: effective schedules %s, want active %v", time.Now(), w.Body, wantActive)
			}
			if blocked, err := blocker.IsBlocked("blocked.example", "phone"); err != nil || blocked != wantActive {
				t.Errorf("%s: IsBlocked = %v, %v; want %v", time.Now(), blocked, err, wantActive)
			}
		}
		time.Sleep(time.Until(time.Date(2026, time.November, 30, 21, 59, 59, 0, time.UTC)))
		check(false) // Monday, 21:59:59 UTC, the default owner timezone.
		w := httptest.NewRecorder()
		uc.Update(w, withParam(httptest.NewRequest(http.MethodPatch, "/api/users/1", strings.NewReader(`{"timezone":"America/New_York"}`)), "id", "1"))
		if w.Code != http.StatusOK {
			t.Fatalf("change timezone: %d %s", w.Code, w.Body)
		}
		check(true) // Same instant: Monday, 16:59:59 in New York.
		time.Sleep(time.Second)
		check(false) // 17:00:00 ends the schedule in both paths.
	})
}

func TestScheduleController_FindByID_BadParam(t *testing.T) {
	controller := NewScheduleController(&MockScheduleRepo{}, &MockDeviceRepo{}, &MockListRepo{}, &MockContentBlocker{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodGet, "/schedules/abc", nil), "id", "abc")
	rr := httptest.NewRecorder()
	controller.FindByID(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestScheduleController_FindByID_NotFound(t *testing.T) {
	schedRepo := &MockScheduleRepoFull{
		FindByIDFn: func(id int) (*model.Schedule, error) { return nil, fmt.Errorf("not found") },
	}
	controller := NewScheduleController(schedRepo, &MockDeviceRepo{}, &MockListRepo{}, &MockContentBlocker{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodGet, "/schedules/99", nil), "id", "99")
	rr := httptest.NewRecorder()
	controller.FindByID(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

func TestScheduleController_Delete_Success(t *testing.T) {
	repo := &MockScheduleRepoFull{
		FindByIDFn: func(id int) (*model.Schedule, error) {
			return &model.Schedule{ID: id, IsDefault: false, UserID: 1}, nil
		},
	}
	controller := NewScheduleController(repo, &MockDeviceRepo{}, &MockListRepo{}, &MockContentBlocker{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodDelete, "/schedules/1", nil), "id", "1")
	rr := httptest.NewRecorder()
	controller.Delete(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d", rr.Code)
	}
}

func TestScheduleController_Delete_BadParam(t *testing.T) {
	controller := NewScheduleController(&MockScheduleRepo{}, &MockDeviceRepo{}, &MockListRepo{}, &MockContentBlocker{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodDelete, "/schedules/abc", nil), "id", "abc")
	rr := httptest.NewRecorder()
	controller.Delete(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestScheduleController_RejectsInvalidSchedule(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*model.Schedule)
	}{
		{"blank name", func(s *model.Schedule) { s.Name = " \t" }},
		{"no days", func(s *model.Schedule) { s.Monday = false }},
		{"off-grid start", func(s *model.Schedule) { s.StartTime = "08:01" }},
		{"off-grid end", func(s *model.Schedule) { s.EndTime = "10:03" }},
		{"out of range hour", func(s *model.Schedule) { s.StartTime = "24:00" }},
		{"out of range minute", func(s *model.Schedule) { s.EndTime = "15:60" }},
		{"missing leading zero", func(s *model.Schedule) { s.StartTime = "8:00" }},
	} {
		s := model.Schedule{Name: "Test", StartTime: "22:00", EndTime: "07:55", Monday: true}
		tt.change(&s)
		body, _ := json.Marshal(s)
		for _, method := range []string{http.MethodPut, http.MethodPatch} {
			t.Run(method+"/"+tt.name, func(t *testing.T) {
				repo := &MockScheduleRepoFull{FindByIDFn: func(int) (*model.Schedule, error) { return &model.Schedule{UserID: 1}, nil }}
				controller := NewScheduleController(repo, &MockDeviceRepo{}, &MockListRepo{}, &MockContentBlocker{}, mockAuth(1))
				req := withParam(httptest.NewRequest(method, "/api/schedules/1", bytes.NewReader(body)), "id", "1")
				w := httptest.NewRecorder()
				if method == http.MethodPatch {
					controller.Update(w, req)
				} else {
					controller.Create(w, req)
				}
				if w.Code != http.StatusBadRequest {
					t.Errorf("status = %d, want 400", w.Code)
				}
			})
		}
	}
}

func TestScheduleController_DefaultAssignmentOnly(t *testing.T) {
	original := model.Schedule{Name: "Always", UserID: 1, IsDefault: true, Active: true, StartTime: "00:00", EndTime: "00:00", Monday: true, Tuesday: true, Wednesday: true, Thursday: true, Friday: true, Saturday: true, Sunday: true}
	for _, tt := range []struct {
		name   string
		change func(*model.Schedule)
		want   int
	}{
		{"disable", func(s *model.Schedule) { s.Active = false }, http.StatusForbidden},
		{"skip day", func(s *model.Schedule) { s.Sunday = false }, http.StatusForbidden},
		{"start later", func(s *model.Schedule) { s.StartTime = "00:05" }, http.StatusForbidden},
		{"end earlier", func(s *model.Schedule) { s.EndTime = "23:55" }, http.StatusForbidden},
		{"rename", func(s *model.Schedule) { s.Name = "Not Always" }, http.StatusForbidden},
		{"assign", func(s *model.Schedule) { s.DeviceIDs = []int{2, 2}; s.ListIDs = []int{3, 3} }, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := original
			s.IsDefault = false // persisted flag, not the client's flag, controls protection
			tt.change(&s)
			body, _ := json.Marshal(s)
			saved := false
			repo := &MockScheduleRepoFull{
				FindByIDFn: func(int) (*model.Schedule, error) { return &original, nil },
				UpdateFn: func(_ int, update *model.Schedule) error {
					saved = true
					if !slices.Equal(update.DeviceIDs, []int{2}) || !slices.Equal(update.ListIDs, []int{3}) {
						t.Error("unexpected assignments")
					}
					return nil
				},
			}
			controller := NewScheduleController(repo, &MockDeviceRepo{}, &MockListRepo{}, &MockContentBlocker{}, mockAuth(1))
			req := withParam(httptest.NewRequest(http.MethodPatch, "/api/schedules/1", bytes.NewReader(body)), "id", "1")
			w := httptest.NewRecorder()
			controller.Update(w, req)
			if w.Code != tt.want || saved != (tt.want == http.StatusOK) {
				t.Errorf("status = %d, saved = %v; want status %d", w.Code, saved, tt.want)
			}
		})
	}
}

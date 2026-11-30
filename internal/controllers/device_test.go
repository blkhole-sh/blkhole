package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/go-chi/chi/v5"
)

// MockDeviceRepo satisfies repos.DeviceRepo
type MockDeviceRepo struct {
	CreateFunc     func(d *model.Device) error
	UpdateFunc     func(id int, d *model.Device) error
	DeleteFunc     func(id int) error
	FindByIDFunc   func(id int) (*model.Device, error)
	FindByHashFunc func(hash string) (*model.Device, error)
	FindByUserFunc func(userID int) ([]*model.Device, error)
}

func (m *MockDeviceRepo) Create(d *model.Device) error {
	if m.CreateFunc != nil {
		return m.CreateFunc(d)
	}
	return nil
}
func (m *MockDeviceRepo) Update(id int, d *model.Device) error {
	if m.UpdateFunc != nil {
		return m.UpdateFunc(id, d)
	}
	return nil
}
func (m *MockDeviceRepo) Delete(id int) error {
	if m.DeleteFunc != nil {
		return m.DeleteFunc(id)
	}
	return nil
}
func (m *MockDeviceRepo) LinkSchedule(id int, scheduleID int) error { return nil }
func (m *MockDeviceRepo) FindByID(id int) (*model.Device, error) {
	if m.FindByIDFunc != nil {
		return m.FindByIDFunc(id)
	}
	return nil, fmt.Errorf("not found")
}
func (m *MockDeviceRepo) FindByHash(hash string) (*model.Device, error) {
	if m.FindByHashFunc != nil {
		return m.FindByHashFunc(hash)
	}
	return nil, fmt.Errorf("not found")
}
func (m *MockDeviceRepo) FindByUser(userID int) ([]*model.Device, error) {
	if m.FindByUserFunc != nil {
		return m.FindByUserFunc(userID)
	}
	return []*model.Device{}, nil
}
func (m *MockDeviceRepo) FindBySchedule(scheduleID int) ([]*model.Device, error) {
	return []*model.Device{}, nil
}
func (m *MockDeviceRepo) FindAllRows() ([]*model.Device, error) { return []*model.Device{}, nil }
func (m *MockDeviceRepo) FindDeviceSchedule() ([]*model.DeviceSchedule, error) {
	return []*model.DeviceSchedule{}, nil
}

// MockScheduleRepo satisfies repos.ScheduleRepo
type MockScheduleRepo struct{}

func (m *MockScheduleRepo) Create(s *model.Schedule) (int, error)         { return 0, nil }
func (m *MockScheduleRepo) Update(id int, s *model.Schedule) error        { return nil }
func (m *MockScheduleRepo) Delete(id int) error                           { return nil }
func (m *MockScheduleRepo) LinkDevice(scheduleID int, deviceID int) error { return nil }
func (m *MockScheduleRepo) LinkRule(id int, ruleID int) error             { return nil }
func (m *MockScheduleRepo) LinkList(id int, listID int) error             { return nil }
func (m *MockScheduleRepo) LoadRuleIDs(id int) ([]int, error)             { return []int{}, nil }
func (m *MockScheduleRepo) LoadRelations(s *model.Schedule) error         { return nil }
func (m *MockScheduleRepo) FindByID(id int) (*model.Schedule, error) {
	return nil, fmt.Errorf("not found")
}
func (m *MockScheduleRepo) FindByUser(userID int) ([]*model.Schedule, error) {
	return []*model.Schedule{}, nil
}
func (m *MockScheduleRepo) FindByDevice(deviceHash string) ([]*model.Schedule, error) {
	return []*model.Schedule{}, nil
}
func (m *MockScheduleRepo) FindByRule(ruleID int) ([]*model.Schedule, error) {
	return []*model.Schedule{}, nil
}
func (m *MockScheduleRepo) FindByList(listID int) ([]*model.Schedule, error) {
	return []*model.Schedule{}, nil
}
func (m *MockScheduleRepo) FindAllRows() ([]*model.Schedule, error) { return []*model.Schedule{}, nil }
func (m *MockScheduleRepo) FindScheduleRule() ([]*model.ScheduleRule, error) {
	return []*model.ScheduleRule{}, nil
}
func (m *MockScheduleRepo) FindScheduleList() ([]*model.ScheduleList, error) {
	return []*model.ScheduleList{}, nil
}
func (m *MockScheduleRepo) FindListRule() ([]*model.ListRule, error) {
	return []*model.ListRule{}, nil
}
func (m *MockScheduleRepo) HasDefaultsForUser(userID int) (bool, error) { return false, nil }
func (m *MockScheduleRepo) SeedDefaults(userID int) error               { return nil }

// MockCryptoService satisfies services.CryptoService
type MockCryptoService struct {
	RandomHashFunc func() (string, error)
}

func (m *MockCryptoService) RandomHash() (string, error) {
	if m.RandomHashFunc != nil {
		return m.RandomHashFunc()
	}
	return "mockhash123", nil
}
func (m *MockCryptoService) HashPassword(password string) (string, error) { return "hashed", nil }
func (m *MockCryptoService) VerifyPassword(password, hashed string) (bool, error) {
	return true, nil
}

// withParam attaches chi URL params to a request context.
func withParam(r *http.Request, key, value string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add(key, value)
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

// mockAuth returns an auth service whose current user has the given ID.
func mockAuth(userID int) *MockAuthService {
	return &MockAuthService{
		UserFromContextFunc: func(ctx context.Context) (*model.User, error) {
			return &model.User{ID: userID}, nil
		},
	}
}

func TestDeviceController_Create_Success(t *testing.T) {
	deviceRepo := &MockDeviceRepo{
		CreateFunc: func(d *model.Device) error {
			d.ID = 42
			return nil
		},
	}
	controller := NewDeviceController("dns.example", deviceRepo, &MockContentBlocker{}, &MockScheduleRepo{}, &MockCryptoService{}, mockAuth(1))

	body, _ := json.Marshal(map[string]interface{}{"name": "Test Device", "os": "iOS", "userId": 1, "setupHostname": "alias.invalid"})
	req := httptest.NewRequest(http.MethodPost, "/devices", bytes.NewBuffer(body))
	rr := httptest.NewRecorder()
	controller.Create(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var created model.DeviceDTO
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.SetupHostname != "mockhash123.dns.example" {
		t.Errorf("unexpected setup hostname: %q", created.SetupHostname)
	}
}

func TestDeviceController_Create_InvalidJSON(t *testing.T) {
	controller := NewDeviceController("dns.example", &MockDeviceRepo{}, &MockContentBlocker{}, &MockScheduleRepo{}, &MockCryptoService{}, mockAuth(1))

	req := httptest.NewRequest(http.MethodPost, "/devices", bytes.NewBufferString("not-json"))
	rr := httptest.NewRecorder()
	controller.Create(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestDeviceController_Create_HashError(t *testing.T) {
	crypto := &MockCryptoService{
		RandomHashFunc: func() (string, error) { return "", fmt.Errorf("crypto fail") },
	}
	controller := NewDeviceController("dns.example", &MockDeviceRepo{}, &MockContentBlocker{}, &MockScheduleRepo{}, crypto, mockAuth(1))

	body, _ := json.Marshal(map[string]interface{}{"name": "D", "os": "iOS", "userId": 1})
	req := httptest.NewRequest(http.MethodPost, "/devices", bytes.NewBuffer(body))
	rr := httptest.NewRecorder()
	controller.Create(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rr.Code)
	}
}

func TestDeviceController_FindByUser_SetupHostname(t *testing.T) {
	deviceRepo := &MockDeviceRepo{FindByUserFunc: func(id int) ([]*model.Device, error) {
		return []*model.Device{{ID: 1, UserID: id, Hash: "abc123"}}, nil
	}}
	controller := NewDeviceController("dns.example", deviceRepo, &MockContentBlocker{}, &MockScheduleRepo{}, &MockCryptoService{}, mockAuth(1))
	req := withParam(httptest.NewRequest(http.MethodGet, "https://alias.invalid/api/users/1/devices", nil), "userId", "1")
	rr := httptest.NewRecorder()
	controller.FindByUser(rr, req)
	var devices []struct {
		SetupHostname string `json:"setupHostname"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &devices); err != nil {
		t.Fatal(err)
	}
	if rr.Code != http.StatusOK || len(devices) != 1 || devices[0].SetupHostname != "abc123.dns.example" {
		t.Fatalf("list devices: got status %d, body %s", rr.Code, rr.Body)
	}
}

func TestDeviceController_FindByID_Success(t *testing.T) {
	deviceRepo := &MockDeviceRepo{
		FindByIDFunc: func(id int) (*model.Device, error) {
			return &model.Device{ID: id, Name: "Found", OS: model.MacOS, UserID: 1}, nil
		},
	}
	controller := NewDeviceController("dns.example", deviceRepo, &MockContentBlocker{}, &MockScheduleRepo{}, &MockCryptoService{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodGet, "/devices/1", nil), "id", "1")
	rr := httptest.NewRecorder()
	controller.FindByID(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
}

func TestDeviceController_FindByID_OtherUsersDevice_Forbidden(t *testing.T) {
	deviceRepo := &MockDeviceRepo{
		FindByIDFunc: func(id int) (*model.Device, error) {
			return &model.Device{ID: id, Name: "Found", OS: model.MacOS, UserID: 2}, nil
		},
	}
	controller := NewDeviceController("dns.example", deviceRepo, &MockContentBlocker{}, &MockScheduleRepo{}, &MockCryptoService{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodGet, "/devices/1", nil), "id", "1")
	rr := httptest.NewRecorder()
	controller.FindByID(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestDeviceController_FindByID_BadParam(t *testing.T) {
	controller := NewDeviceController("dns.example", &MockDeviceRepo{}, &MockContentBlocker{}, &MockScheduleRepo{}, &MockCryptoService{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodGet, "/devices/abc", nil), "id", "abc")
	rr := httptest.NewRecorder()
	controller.FindByID(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestDeviceController_FindByID_NotFound(t *testing.T) {
	deviceRepo := &MockDeviceRepo{
		FindByIDFunc: func(id int) (*model.Device, error) {
			return nil, fmt.Errorf("not found")
		},
	}
	controller := NewDeviceController("dns.example", deviceRepo, &MockContentBlocker{}, &MockScheduleRepo{}, &MockCryptoService{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodGet, "/devices/99", nil), "id", "99")
	rr := httptest.NewRecorder()
	controller.FindByID(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

func TestDeviceController_Delete_Success(t *testing.T) {
	deviceRepo := &MockDeviceRepo{
		FindByIDFunc: func(id int) (*model.Device, error) {
			return &model.Device{ID: id, UserID: 1}, nil
		},
		DeleteFunc: func(id int) error { return nil },
	}
	controller := NewDeviceController("dns.example", deviceRepo, &MockContentBlocker{}, &MockScheduleRepo{}, &MockCryptoService{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodDelete, "/devices/1", nil), "id", "1")
	rr := httptest.NewRecorder()
	controller.Delete(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d", rr.Code)
	}
}

func TestDeviceController_Delete_BadParam(t *testing.T) {
	controller := NewDeviceController("dns.example", &MockDeviceRepo{}, &MockContentBlocker{}, &MockScheduleRepo{}, &MockCryptoService{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodDelete, "/devices/abc", nil), "id", "abc")
	rr := httptest.NewRecorder()
	controller.Delete(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/blkhole-sh/blkhole/internal/services"
)

// MockListService satisfies services.ListService
type MockListService struct {
	load func(*model.List) error
	del  func(int) error
}

func (m *MockListService) LoadList(_ context.Context, l *model.List, _ model.ListMetadataPatch) error {
	if m.load != nil {
		return m.load(l)
	}
	return nil
}
func (m *MockListService) Delete(id int) error {
	if m.del != nil {
		return m.del(id)
	}
	return nil
}
func (m *MockListService) SeedDefaults(userID int) error { return nil }

// MockListRepo satisfies repos.ListRepo
type MockListRepo struct {
	CreateFunc     func(l *model.List) (int, error)
	UpdateFunc     func(l *model.List, patch model.ListMetadataPatch) error
	DeleteFunc     func(id int) error
	FindByIDFunc   func(id int) (*model.List, error)
	FindByUserFunc func(userID int) ([]*model.List, error)
}

func (m *MockListRepo) Create(l *model.List) (int, error) {
	if m.CreateFunc != nil {
		return m.CreateFunc(l)
	}
	l.ID = 1
	return 1, nil
}
func (m *MockListRepo) Update(l *model.List, patch model.ListMetadataPatch) error {
	if m.UpdateFunc != nil {
		return m.UpdateFunc(l, patch)
	}
	return nil
}
func (m *MockListRepo) Delete(id int) error {
	if m.DeleteFunc != nil {
		return m.DeleteFunc(id)
	}
	return nil
}
func (m *MockListRepo) LinkSchedule(id int, scheduleID int) error { return nil }
func (m *MockListRepo) LoadRules(id int) ([]model.Rule, error)    { return []model.Rule{}, nil }
func (m *MockListRepo) GetRuleCount(id int) (int, error)          { return 0, nil }
func (m *MockListRepo) LoadScheduleIDs(id int) ([]int, error)     { return []int{}, nil }
func (m *MockListRepo) LoadRelations(l *model.List) error         { return nil }
func (m *MockListRepo) FindByID(id int) (*model.List, error) {
	if m.FindByIDFunc != nil {
		return m.FindByIDFunc(id)
	}
	return nil, fmt.Errorf("not found")
}
func (m *MockListRepo) FindAll() ([]*model.List, error) { return []*model.List{}, nil }
func (m *MockListRepo) FindByUser(userID int) ([]*model.List, error) {
	if m.FindByUserFunc != nil {
		return m.FindByUserFunc(userID)
	}
	return []*model.List{}, nil
}
func (m *MockListRepo) FindBySchedule(scheduleID int) ([]*model.List, error) {
	return []*model.List{}, nil
}

func (m *MockListRepo) EnsureDefault(*model.List) error { return nil }
func (m *MockListRepo) ReplaceRules(*model.List, []repos.ListEntry, model.ListMetadataPatch) error {
	return nil
}

func TestListController_Create_Success(t *testing.T) {
	svc := &MockListService{load: func(l *model.List) error {
		if l.IsDefault {
			t.Error("client supplied isDefault was passed to import")
		}
		l.ID = 10
		return nil
	}}
	controller := NewListController(&MockListRepo{}, svc, mockAuth(1))

	body, _ := json.Marshal(map[string]interface{}{"name": "My List", "userId": 1, "isDefault": true})
	req := httptest.NewRequest(http.MethodPost, "/lists", bytes.NewBuffer(body))
	rr := httptest.NewRecorder()
	controller.Create(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var got model.ListDTO
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || got.ID != 10 || got.Name != "My List" {
		t.Fatalf("unexpected create response %s", rr.Body.String())
	}
}

func TestListController_Create_InvalidJSON(t *testing.T) {
	controller := NewListController(&MockListRepo{}, &MockListService{}, mockAuth(1))

	req := httptest.NewRequest(http.MethodPost, "/lists", bytes.NewBufferString("bad"))
	rr := httptest.NewRecorder()
	controller.Create(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestListController_FindByID_Success(t *testing.T) {
	listRepo := &MockListRepo{
		FindByIDFunc: func(id int) (*model.List, error) {
			return &model.List{ID: id, Name: "Found List", UserID: 1}, nil
		},
	}
	controller := NewListController(listRepo, &MockListService{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodGet, "/lists/1", nil), "id", "1")
	rr := httptest.NewRecorder()
	controller.FindByID(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}
}

func TestListController_FindByID_OtherUsersList_Forbidden(t *testing.T) {
	listRepo := &MockListRepo{
		FindByIDFunc: func(id int) (*model.List, error) {
			return &model.List{ID: id, Name: "Found List", UserID: 2}, nil
		},
	}
	controller := NewListController(listRepo, &MockListService{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodGet, "/lists/1", nil), "id", "1")
	rr := httptest.NewRecorder()
	controller.FindByID(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestListController_FindByID_BadParam(t *testing.T) {
	controller := NewListController(&MockListRepo{}, &MockListService{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodGet, "/lists/abc", nil), "id", "abc")
	rr := httptest.NewRecorder()
	controller.FindByID(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestListController_FindByID_NotFound(t *testing.T) {
	listRepo := &MockListRepo{
		FindByIDFunc: func(id int) (*model.List, error) { return nil, fmt.Errorf("not found") },
	}
	controller := NewListController(listRepo, &MockListService{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodGet, "/lists/99", nil), "id", "99")
	rr := httptest.NewRecorder()
	controller.FindByID(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rr.Code)
	}
}

func TestListController_FindByUser_Success(t *testing.T) {
	listRepo := &MockListRepo{
		FindByUserFunc: func(userID int) ([]*model.List, error) {
			return []*model.List{{ID: 1, Name: "L1"}, {ID: 2, Name: "L2"}}, nil
		},
	}
	controller := NewListController(listRepo, &MockListService{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodGet, "/users/1/lists", nil), "userId", "1")
	rr := httptest.NewRecorder()
	controller.FindByUser(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rr.Code)
	}

	var result []model.ListDTO
	json.NewDecoder(rr.Body).Decode(&result)
	if len(result) != 2 {
		t.Errorf("expected 2 lists, got %d", len(result))
	}
}

func TestListController_Delete_Success(t *testing.T) {
	repo := &MockListRepo{
		FindByIDFunc: func(id int) (*model.List, error) {
			return &model.List{ID: id, IsDefault: false, UserID: 1}, nil
		},
	}
	controller := NewListController(repo, &MockListService{}, mockAuth(1))

	req := withParam(httptest.NewRequest(http.MethodDelete, "/lists/1", nil), "id", "1")
	rr := httptest.NewRecorder()
	controller.Delete(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d", rr.Code)
	}
}

func TestListController_ImportErrorsAndOwnership(t *testing.T) {
	repo := &MockListRepo{FindByIDFunc: func(id int) (*model.List, error) {
		return &model.List{ID: id, UserID: 1, Source: "old.test", IsDefault: false}, nil
	}}
	for _, method := range []string{"PUT", "PATCH"} {
		calls := 0
		svc := &MockListService{load: func(l *model.List) error {
			calls++
			if l.Source != "" || l.IsDefault || l.UserID != 1 || (method == "PATCH" && l.ID != 4) || (method == "PUT" && l.ID != 0) {
				t.Fatalf("untrusted fields: %+v", l)
			}
			return services.ErrListSource
		}}
		ctrl := NewListController(repo, svc, mockAuth(1))
		req := withParam(httptest.NewRequest(method, "/lists", strings.NewReader(`{"source":"","id":99,"isDefault":true,"userId":88}`)), "id", "4")
		w := httptest.NewRecorder()
		if method == "PATCH" {
			ctrl.Update(w, req)
		} else {
			ctrl.Create(w, req)
		}
		if w.Code != 400 || calls != 1 {
			t.Errorf("%s: status %d calls %d", method, w.Code, calls)
		}
	}
	svc := &MockListService{del: func(int) error { return fmt.Errorf("delete failed") }}
	w := httptest.NewRecorder()
	NewListController(repo, svc, mockAuth(1)).Delete(w, withParam(httptest.NewRequest("DELETE", "/lists/4", nil), "id", "4"))
	if w.Code != 500 {
		t.Errorf("failed deletion status %d", w.Code)
	}
}

func TestListController_CommittedChangeAwaitingDNS(t *testing.T) {
	repo := &MockListRepo{FindByIDFunc: func(id int) (*model.List, error) {
		return &model.List{ID: id, UserID: 1}, nil
	}}
	pending := fmt.Errorf("%w: temporary database read failure", services.ErrDNSReloadPending)
	svc := &MockListService{load: func(l *model.List) error {
		l.ID = 4
		return pending
	}, del: func(int) error { return pending }}
	ctrl := NewListController(repo, svc, mockAuth(1))
	for _, tc := range []struct {
		method string
		handle http.HandlerFunc
	}{{"PUT", ctrl.Create}, {"PATCH", ctrl.Update}, {"DELETE", ctrl.Delete}} {
		t.Run(tc.method, func(t *testing.T) {
			w := httptest.NewRecorder()
			req := withParam(httptest.NewRequest(tc.method, "/lists/4", strings.NewReader(`{"name":"ads","source":"ads.example"}`)), "id", "4")
			tc.handle(w, req)
			var got struct {
				model.ListDTO
				Message string `json:"message"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusAccepted || !strings.Contains(got.Message, "DNS refresh pending") {
				t.Fatalf("expected a committed change with pending DNS, got %d %s", w.Code, w.Body.String())
			}
			if tc.method != "DELETE" && (got.ID != 4 || got.Name != "ads") {
				t.Fatalf("saved list missing from response: %s", w.Body.String())
			}
		})
	}
}

func TestListController_RequestBodyLimits(t *testing.T) {
	repo := &MockListRepo{FindByIDFunc: func(id int) (*model.List, error) { return &model.List{ID: id, UserID: 1}, nil }}
	ctrl := NewListController(repo, &MockListService{load: func(*model.List) error { t.Fatal("oversize request got through"); return nil }}, mockAuth(1))
	for _, method := range []string{"PUT", "PATCH"} {
		req := withParam(httptest.NewRequest(method, "/lists", strings.NewReader(`{}`)), "id", "1")
		req.ContentLength = maxListRequestBytes + 1
		w := httptest.NewRecorder()
		if method == "PUT" {
			ctrl.Create(w, req)
		} else {
			ctrl.Update(w, req)
		}
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: status %d", method, w.Code)
		}
	}
	// Use the production decoder with a tiny limit to check unknown-length and
	// trailing data without allocating a full-sized blocklist fixture.
	for _, body := range []string{`{"source":"` + strings.Repeat("a", 64) + `"}`, `{}` + strings.Repeat(" ", 64)} {
		req := httptest.NewRequest("PUT", "/lists", strings.NewReader(body))
		req.ContentLength = -1
		w := httptest.NewRecorder()
		if _, ok := decodeListInput(w, req, &model.List{}, 32); ok || w.Code != 413 {
			t.Errorf("streamed body status %d", w.Code)
		}
	}
}

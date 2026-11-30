package controllers

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
)

func TestQueryLogControllerGetLogsFiltersDeviceAndRange(t *testing.T) {
	var gotFilter repos.QueryLogFilter
	repo := &MockQueryLogRepo{
		FindFilteredByUserFn: func(userID int, filter repos.QueryLogFilter) ([]*model.QueryLogDTO, int, error) {
			gotFilter = filter
			return []*model.QueryLogDTO{{ID: 1, DeviceID: 2, DeviceName: "TV", Domain: "example.com"}}, 12, nil
		},
	}
	controller := NewQueryLogController(repo, mockAuth(1))
	req := withParam(httptest.NewRequest(http.MethodGet, "/users/1/logs?deviceId=2&range=7d&limit=8&offset=16", nil), "userId", "1")
	rr := httptest.NewRecorder()

	controller.GetLogs(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if len(gotFilter.DeviceIDs) != 1 || gotFilter.DeviceIDs[0] != 2 || gotFilter.Limit != 8 || gotFilter.Offset != 16 {
		t.Fatalf("unexpected filter: %#v", gotFilter)
	}
	if time.Since(gotFilter.From) < 6*24*time.Hour || time.Since(gotFilter.From) > 8*24*time.Hour {
		t.Fatalf("unexpected range start: %v", gotFilter.From)
	}
	var response struct {
		Items []*model.QueryLogDTO `json:"items"`
		Total int                  `json:"total"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.Total != 12 || len(response.Items) != 1 {
		t.Fatalf("unexpected response: %#v", response)
	}
}

func TestExportLogsNeutralizesFormulaCells(t *testing.T) {
	values := []string{"=1", "+1", "-1", "@x", "\tx", "\rx", `ok,"quoted"`, ""}
	var logs []*model.QueryLogDTO
	for _, v := range values {
		logs = append(logs, &model.QueryLogDTO{DeviceName: v, Domain: v})
	}
	repo := &MockQueryLogRepo{FindFilteredByUserFn: func(int, repos.QueryLogFilter) ([]*model.QueryLogDTO, int, error) { return logs, len(logs), nil }}
	req := withParam(httptest.NewRequest(http.MethodGet, "/users/1/logs/export", nil), "userId", "1")
	rr := httptest.NewRecorder()
	NewQueryLogController(repo, mockAuth(1)).ExportLogs(rr, req)
	rows, err := csv.NewReader(rr.Body).ReadAll()
	if err != nil || rr.Code != 200 || len(rows) != len(values)+1 {
		t.Fatalf("export: status=%d rows=%v err=%v", rr.Code, rows, err)
	}
	for i, v := range values {
		want := v
		if i < 6 {
			want = "'" + v
		}
		if row := rows[i+1]; row[1] != want || row[2] != want {
			t.Errorf("device/domain = %q/%q, want %q", row[1], row[2], want)
		}
	}
}

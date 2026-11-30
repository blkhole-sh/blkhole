package controllers

import (
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	schema "github.com/blkhole-sh/blkhole/internal/db"
	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/mattn/go-sqlite3"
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

func TestQueryLogCountOnlyForJSON(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := schema.Init(db); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		INSERT INTO user(id,name,email,password_hash) VALUES(1,'Owner','a@example.test','hash'),(2,'Other','b@example.test','hash');
		INSERT INTO device(id,hash,name,os,user_id) VALUES(1,'a','Phone','iOS',1),(2,'b','Other','Linux',2);
		INSERT INTO query_log(device_hash,domain,timestamp) VALUES
			('a','first.test',unixepoch()-60),('a','second.test',unixepoch()-60),
			('a','old.test',unixepoch()-7200),('b','private.test',unixepoch()-60);`)
	if err != nil {
		t.Fatal(err)
	}
	// Record COUNT use on the same connection the handlers will use.
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	counts := 0
	err = conn.Raw(func(driverConn any) error {
		driverConn.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, _, name, _ string) int {
			if op == sqlite3.SQLITE_FUNCTION && name == "count" {
				counts++
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	})
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	controller := NewQueryLogController(repos.NewQueryLogRepo(db), mockAuth(1))
	get := func(handler http.HandlerFunc, path string) *httptest.ResponseRecorder {
		t.Helper()
		rr := httptest.NewRecorder()
		handler(rr, withParam(httptest.NewRequest(http.MethodGet, path, nil), "userId", "1"))
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rr.Code, rr.Body)
		}
		return rr
	}
	csvRows, err := csv.NewReader(get(controller.ExportLogs, "/users/1/logs/export?deviceIds=1,2&range=1h").Body).ReadAll()
	if err != nil || len(csvRows) != 3 || csvRows[1][2] != "second.test" || csvRows[2][2] != "first.test" {
		t.Fatalf("CSV: rows=%v err=%v", csvRows, err)
	}
	if empty := get(controller.ExportLogs, "/users/1/logs/export?deviceId=2"); empty.Body.String() != "timestamp,device,domain,verdict\n" {
		t.Fatalf("empty export: %q", empty.Body.String())
	}
	if counts != 0 {
		t.Fatalf("CSV executed COUNT %d time(s), want 0", counts)
	}
	rr := get(controller.GetLogs, "/users/1/logs?deviceIds=1,2&range=1h&limit=1&offset=1")
	var page struct {
		Items []model.QueryLogDTO `json:"items"`
		Total int                 `json:"total"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	if counts != 1 || page.Total != 2 || len(page.Items) != 1 || page.Items[0].Domain != "first.test" {
		t.Fatalf("JSON: count calls=%d page=%+v", counts, page)
	}
}

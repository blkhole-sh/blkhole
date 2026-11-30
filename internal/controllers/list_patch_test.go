package controllers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	appdb "github.com/blkhole-sh/blkhole/internal/db"
	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/blkhole-sh/blkhole/internal/services"
)

// Reproduce a second writer deterministically: the PATCH has already loaded
// the old row and, for imports, parsed the new source, but has not committed.
type interleavedListRepo struct {
	repos.ListRepo
	beforeWrite func()
}

func (r interleavedListRepo) ReplaceRules(l *model.List, entries []repos.ListEntry, patch model.ListMetadataPatch) error {
	r.beforeWrite()
	return r.ListRepo.ReplaceRules(l, entries, patch)
}
func (r interleavedListRepo) Update(l *model.List, patch model.ListMetadataPatch) error {
	r.beforeWrite()
	return r.ListRepo.Update(l, patch)
}

func TestListPatchInterleaving(t *testing.T) {
	for _, tc := range []struct {
		name, body, wantName, wantDescription string
		replace                               bool
	}{
		{"import-replacement", `{"source":"new.test"}`, "", "", true},
		{"metadata-replacement", `{"name":"changed"}`, "", "", true},
		{"import-source-only", `{"source":"new.test"}`, "renamed", "new description", false},
		{"import-explicit-name", `{"name":"explicit","source":"new.test"}`, "explicit", "new description", false},
		{"import-clear-description", `{"description":"","source":"new.test"}`, "renamed", "", false},
		{"metadata-only-clear-name", `{"name":""}`, "", "new description", false},
		{"metadata-only-description", `{"description":"explicit"}`, "renamed", "explicit", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := appdb.Open(filepath.Join(t.TempDir(), "lists.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := appdb.Init(db); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO user (name,email,password_hash) VALUES ('owner','owner@example.org','hash')`); err != nil {
				t.Fatal(err)
			}
			lists := repos.NewListRepo(db)
			original := &model.List{UserID: 1, Name: "original", Description: "original description", Source: "old.test"}
			if _, err := lists.Create(original); err != nil {
				t.Fatal(err)
			}
			replacement := &model.List{UserID: 1, Name: "replacement", Description: "keep", Source: "keep.test"}
			repo := interleavedListRepo{ListRepo: lists, beforeWrite: func() {
				if tc.replace {
					if err := lists.Delete(original.ID); err != nil {
						t.Fatal(err)
					}
					if _, err := lists.Create(replacement); err != nil {
						t.Fatal(err)
					}
					return
				}
				if _, err := db.Exec(`UPDATE list SET name='renamed', description='new description' WHERE id=?`, original.ID); err != nil {
					t.Fatal(err)
				}
			}}
			ctrl := NewListController(repo, services.NewListService(repo, &MockContentBlocker{}), mockAuth(1))
			id := strconv.Itoa(original.ID)
			w := httptest.NewRecorder()
			ctrl.Update(w, withParam(httptest.NewRequest(http.MethodPatch, "/lists/"+id, strings.NewReader(tc.body)), "id", id))
			if tc.replace {
				got, err := lists.FindByID(replacement.ID)
				if err != nil {
					t.Fatal(err)
				}
				if w.Code != http.StatusConflict || got.ID == original.ID || got.Name != replacement.Name || got.Description != replacement.Description || got.Source != replacement.Source || got.RuleCount != 0 {
					t.Fatalf("stale import: status %d, old id %d, replacement %+v", w.Code, original.ID, got)
				}
				return
			}
			if w.Code != http.StatusOK {
				t.Fatalf("PATCH: %d %s", w.Code, w.Body.String())
			}
			var dto model.ListDTO
			if err := json.Unmarshal(w.Body.Bytes(), &dto); err != nil {
				t.Fatal(err)
			}
			got, err := lists.FindByID(original.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Name != tc.wantName || got.Description != tc.wantDescription || dto.Name != got.Name || dto.Description != got.Description {
				t.Fatalf("stored %q/%q, returned %q/%q; want %q/%q", got.Name, got.Description, dto.Name, dto.Description, tc.wantName, tc.wantDescription)
			}
			if strings.Contains(tc.body, `"source"`) && (got.Source != "new.test" || got.RuleCount != 1) {
				t.Fatalf("import not applied: %+v", got)
			}
		})
	}
}

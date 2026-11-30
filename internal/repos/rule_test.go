package repos

import (
	"fmt"
	"path/filepath"
	"testing"

	schema "github.com/blkhole-sh/blkhole/internal/db"

	"github.com/blkhole-sh/blkhole/internal/model"
)

func TestConcurrentCreateOrGet(t *testing.T) {
	db, err := schema.Open(filepath.Join(t.TempDir(), "rules.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := schema.Init(db); err != nil {
		t.Fatal(err)
	}
	domains, rules := NewDomainRepo(db), NewRuleRepo(db)
	start := make(chan struct{})
	results := make(chan error, 12)
	for range cap(results) {
		go func() {
			<-start
			domainID, err := domains.CreateOrGet(&model.Domain{Name: "example.test"})
			if err == nil {
				var id int
				id, err = rules.CreateOrGet(&model.Rule{DomainID: domainID})
				if err == nil && (domainID != 1 || id != 1) {
					err = fmt.Errorf("unexpected IDs %d %d", domainID, id)
				}
			}
			results <- err
		}()
	}
	close(start)
	for range cap(results) {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
}

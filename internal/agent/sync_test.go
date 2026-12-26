package agent_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/blkhole-sh/blkhole/agent"
)

// TestClientArtifactsInSync verifies that every generated file under agent/clients/
// matches the deterministic output computed from canonical agent/ sources.
func TestClientArtifactsInSync(t *testing.T) {
	clientsDir := filepath.Join("..", "..", "agent", "clients")
	want := agent.ClientFiles("")

	got := make(map[string]string, len(want))
	err := filepath.WalkDir(clientsDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(clientsDir, path)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		got[filepath.ToSlash(rel)] = string(b)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v (run `go generate ./agent/...`)", clientsDir, err)
	}

	wantPaths := make([]string, 0, len(want))
	for p := range want {
		wantPaths = append(wantPaths, p)
	}
	slices.Sort(wantPaths)

	for _, p := range wantPaths {
		actual, ok := got[p]
		if !ok {
			t.Errorf("missing generated client artifact agent/clients/%s (run `go generate ./agent/...`)", p)
			continue
		}
		if actual != want[p] {
			t.Errorf("agent/clients/%s is out of sync with canonical agent/ sources (run `go generate ./agent/...`)", p)
		}
	}

	gotPaths := make([]string, 0, len(got))
	for p := range got {
		gotPaths = append(gotPaths, p)
	}
	slices.Sort(gotPaths)

	for _, p := range gotPaths {
		if _, ok := want[p]; !ok {
			t.Errorf("unexpected extra file agent/clients/%s (run `go generate ./agent/...`)", p)
		}
	}
}

//go:build ignore

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/blkhole-sh/blkhole/agent"
)

func main() {
	outDir := "clients"
	if err := os.RemoveAll(outDir); err != nil {
		fmt.Fprintf(os.Stderr, "clean %s: %v\n", outDir, err)
		os.Exit(1)
	}

	files := agent.ClientFiles("")
	paths := make([]string, 0, len(files))
	for rel := range files {
		paths = append(paths, rel)
	}
	slices.Sort(paths)

	for _, rel := range paths {
		dst := filepath.Join(outDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "mkdir %s: %v\n", dst, err)
			os.Exit(1)
		}
		if err := os.WriteFile(dst, []byte(files[rel]), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "write %s: %v\n", dst, err)
			os.Exit(1)
		}
	}
}

// Package main provides the blkhole server and admin CLI binary.
package main

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log"
	"os"

	"github.com/blkhole-sh/blkhole/internal/app"
	"github.com/blkhole-sh/blkhole/internal/cli"
)

var devMode = "false" // Set via ldflags

//go:embed static
var webFS embed.FS

func main() {
	webSubFS, err := fs.Sub(webFS, "static")
	if err != nil {
		log.Fatal(err)
	}

	runner := &cli.Runner{
		Stdout: os.Stdout,
		Stderr: os.Stderr,
		Serve: func(flags app.ServeFlags) error {
			return app.RunServe(flags, webSubFS, devMode)
		},
	}
	if err := runner.Execute(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

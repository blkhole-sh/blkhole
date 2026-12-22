// Package main provides the blkhole server and admin CLI binary.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/blkhole-sh/blkhole/internal/app"
	"github.com/blkhole-sh/blkhole/internal/cli"
)

func main() {
	runner := &cli.Runner{
		Stdout: os.Stdout,
		Stderr: os.Stderr,
		Serve:  app.RunServe,
	}
	if err := runner.Execute(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

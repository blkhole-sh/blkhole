// Package main provides the blkhole server application.
package main

import (
	"embed"
	"io/fs"
	"log"

	"github.com/blkhole-sh/blkhole/internal/app"
)

var devMode = "false" // Set via ldflags

//go:embed static
var webFS embed.FS

func main() {
	webSubFS, err := fs.Sub(webFS, "static")
	if err != nil {
		log.Fatal(err)
	}
	app.Run(webSubFS, devMode)
}

package routes

import (
	"io/fs"
	"log"

	"github.com/blkhole-sh/blkhole/internal/controllers"
	"github.com/blkhole-sh/blkhole/internal/middleware"

	"github.com/go-chi/chi/v5"
)

// InitWeb initializes the static file hosting (SolidJS bundle)
func InitWeb(r *chi.Mux, webController controllers.WebController, webSubFS fs.FS, devMode string) {
	if devMode == "true" {
		log.Printf("dev mode enabled")
	} else {
		// Serve frontend - only in production mode
		// Serve frontend with compression middleware
		// Must be last to avoid catching API routes
		r.With(middleware.CompressionMiddleware(webSubFS)).Get("/*", webController.Serve)
	}
}

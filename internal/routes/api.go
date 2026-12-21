package routes

import (
	"net/http"

	"github.com/blkhole-sh/blkhole/internal/controllers"
	"github.com/blkhole-sh/blkhole/internal/middleware"
	"github.com/go-chi/chi/v5"
)

// InitAPI registers the v0.2 public utility and API endpoints.
func InitAPI(
	r *chi.Mux,
	quoteController controllers.QuoteController,
	caController controllers.CAController,
) {
	// Lightweight liveness probe for Docker and monitoring.
	r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	r.Route("/api", func(r chi.Router) {
		r.Use(middleware.JSONMiddleware)

		// Public endpoints used by the block page and client Root CA installation.
		r.Get("/quote", quoteController.Random)
		r.Get("/ca.cer", caController.DownloadCert)
		r.Head("/ca.cer", caController.DownloadCert)
	})
}

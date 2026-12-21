package routes

import (
	"net/http"

	"github.com/blkhole-sh/blkhole/internal/controllers"
	"github.com/blkhole-sh/blkhole/internal/middleware"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/store"
	"github.com/go-chi/chi/v5"
)

// InitAPI registers the v0.2 public utility, temporary device download, remote
// MCP endpoint (/mcp), Passkey auth, invite/recovery, setup, and Parquet export endpoints.
func InitAPI(
	r *chi.Mux,
	st *store.Store,
	authService services.AuthService,
	quoteController controllers.QuoteController,
	caController controllers.CAController,
	setupController controllers.SetupController,
	deviceDownloadController controllers.DeviceDownloadController,
	logsExportController controllers.LogsExportController,
	mcpHandler http.Handler,
) {
	// Lightweight liveness probe for Docker and monitoring.
	r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	// Remote Streamable-HTTP MCP endpoint (mounted outside /api so JSONMiddleware
	// does not interfere with MCP content negotiation).
	if mcpHandler != nil {
		r.Handle("/mcp", mcpHandler)
	}

	// Temporary 5-minute RAM-backed Apple .mobileconfig download and SVG QR page.
	if deviceDownloadController != nil {
		r.Get("/d/{token}", deviceDownloadController.DownloadProfile)
		r.Get("/d/{token}/qr", deviceDownloadController.QRPage)
	}

	r.Route("/api", func(r chi.Router) {
		r.Use(middleware.JSONMiddleware)

		// Public endpoints used by the block page and client Root CA installation.
		r.Get("/quote", quoteController.Random)
		r.Get("/ca.cer", caController.DownloadCert)
		r.Head("/ca.cer", caController.DownloadCert)

		// Parquet query-log export accepts either a signed session cookie or an MCP Bearer token.
		if logsExportController != nil {
			r.With(middleware.SessionOrMCPAuthMiddleware(authService, st)).Get("/logs/export", logsExportController.Export)
		}

		if setupController == nil {
			return
		}

		// Public invite registration / recovery and Passkey login ceremonies.
		r.Get("/invites/{hash}", setupController.GetInvite)
		r.Post("/invites/{hash}/begin", setupController.BeginInvite)
		r.Post("/invites/{hash}/finish", setupController.FinishInvite)
		r.Get("/login/{username}", setupController.CheckLoginUser)
		r.Post("/login/{username}/begin", setupController.BeginLogin)
		r.Post("/login/{username}/finish", setupController.FinishLogin)

		// Authenticated human-only setup and irreversible account endpoints.
		r.Group(func(r chi.Router) {
			r.Use(middleware.SessionMiddleware(authService))

			r.Get("/me", setupController.Me)
			r.Post("/logout", setupController.Logout)
			r.Post("/mcp/regenerate", setupController.RegenerateMCPToken)
			r.Post("/passkeys/begin", setupController.BeginAddPasskey)
			r.Post("/passkeys/finish", setupController.FinishAddPasskey)
			r.Delete("/passkeys/{id}", setupController.DeletePasskey)
			r.Delete("/devices/{name}", setupController.DeleteDevice)
			r.Put("/logging", setupController.SetLogging)
			r.Delete("/logs", setupController.DeleteLogs)
			r.Post("/account/delete/begin", setupController.BeginDeleteAccount)
			r.Post("/account/delete/finish", setupController.FinishDeleteAccount)
		})
	})
}

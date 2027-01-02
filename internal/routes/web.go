package routes

import (
	"github.com/blkhole-sh/blkhole/internal/controllers"
	"github.com/blkhole-sh/blkhole/internal/middleware"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/go-chi/chi/v5"
)

// InitWeb registers server-rendered HTML pages, HTMX setup partials, and static assets.
func InitWeb(r *chi.Mux, webController controllers.WebController, authService services.AuthService) {
	// Embedded static assets.
	r.Get("/favicon.svg", webController.Favicon)
	r.Get("/assets/{file}", webController.Asset)

	// Public pages.
	r.Get("/", webController.Home)
	r.Get("/blocked", webController.Blocked)
	r.Get("/i/{hash}", webController.Invite)

	// HTMX setup partials.
	r.Route("/setup", func(r chi.Router) {
		r.Use(middleware.WebSessionMiddleware(authService))

		r.Post("/logout", webController.Logout)
		r.Post("/mcp/regenerate", webController.RegenerateMCPToken)
		r.Get("/mcp/client/{client}", webController.MCPClientPartial)
		r.Get("/mcp/download/{client}/{file}", webController.DownloadMCPClientFile)
		r.Delete("/oauth/{grantID}", webController.RevokeOAuthGrant)
		r.Get("/passkeys", webController.PasskeysPartial)
		r.Delete("/passkeys/{id}", webController.DeletePasskey)
		r.Delete("/devices/{name}", webController.DeleteDevice)
		r.Put("/logging", webController.SetLogging)
		r.Delete("/logs", webController.DeleteLogs)
	})

	// User login page (registered last so fixed routes always match first).
	r.Get("/{username}", webController.Login)
}

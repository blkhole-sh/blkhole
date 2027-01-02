package routes

import (
	"github.com/blkhole-sh/blkhole/internal/controllers"
	"github.com/go-chi/chi/v5"
)

// InitOAuth registers RFC 9728 / RFC 8414 discovery, RFC 7591 DCR,
// and OAuth 2.1 authorization/token endpoints (standalone HTTPS mode only).
func InitOAuth(r *chi.Mux, oauthController controllers.OAuthController) {
	if oauthController == nil {
		return
	}

	r.Get("/.well-known/oauth-protected-resource", oauthController.ProtectedResourceMetadata)
	r.Get("/.well-known/oauth-protected-resource/mcp", oauthController.ProtectedResourceMetadata)
	r.Get("/.well-known/oauth-authorization-server", oauthController.AuthorizationServerMetadata)

	r.Post("/oauth/register", oauthController.RegisterClient)
	r.Get("/oauth/authorize", oauthController.AuthorizeGet)
	r.Post("/oauth/authorize", oauthController.AuthorizePost)
	r.Post("/oauth/token", oauthController.Token)
}

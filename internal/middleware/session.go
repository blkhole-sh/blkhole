package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/store"
)

type sessionContextKey struct{}

// SessionUsername returns the authenticated username injected by SessionMiddleware.
func SessionUsername(ctx context.Context) (string, bool) {
	u, ok := ctx.Value(sessionContextKey{}).(string)
	return u, ok && u != ""
}

// WithSessionUsername returns a derived context carrying the authenticated username
// (useful in handler unit tests).
func WithSessionUsername(ctx context.Context, username string) context.Context {
	return context.WithValue(ctx, sessionContextKey{}, username)
}

// SessionMiddleware enforces a valid signed HttpOnly session cookie on protected routes.
func SessionMiddleware(auth services.AuthService) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			username, err := auth.VerifySessionRequest(r)
			if err != nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
				return
			}
			next.ServeHTTP(w, r.WithContext(WithSessionUsername(r.Context(), username)))
		})
	}
}

// SessionOrMCPAuthMiddleware authenticates requests using either an MCP Bearer
// token (Authorization: Bearer <token>) or a signed HttpOnly session cookie.
func SessionOrMCPAuthMiddleware(auth services.AuthService, st *store.Store) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// If an Authorization header is present, authenticate exclusively via Bearer token.
			if authHeader := strings.TrimSpace(r.Header.Get("Authorization")); authHeader != "" {
				scheme, token, found := strings.Cut(authHeader, " ")
				if !found || !strings.EqualFold(scheme, "Bearer") || st == nil {
					writeUnauthorized(w)
					return
				}
				username, ok := st.AuthenticateMCPToken(strings.TrimSpace(token))
				if !ok {
					writeUnauthorized(w)
					return
				}
				next.ServeHTTP(w, r.WithContext(WithSessionUsername(r.Context(), username)))
				return
			}

			// Otherwise fall back to the browser's signed HttpOnly session cookie.
			if auth == nil {
				writeUnauthorized(w)
				return
			}
			username, err := auth.VerifySessionRequest(r)
			if err != nil {
				writeUnauthorized(w)
				return
			}
			next.ServeHTTP(w, r.WithContext(WithSessionUsername(r.Context(), username)))
		})
	}
}

// WebSessionMiddleware enforces a valid session cookie for HTML and HTMX routes.
func WebSessionMiddleware(auth services.AuthService) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if auth == nil {
				redirectUnauthorized(w, r)
				return
			}
			username, err := auth.VerifySessionRequest(r)
			if err != nil {
				redirectUnauthorized(w, r)
				return
			}
			next.ServeHTTP(w, r.WithContext(WithSessionUsername(r.Context(), username)))
		})
	}
}

func redirectUnauthorized(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", "/")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// writeUnauthorized writes a 401 JSON error response.
func writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
}

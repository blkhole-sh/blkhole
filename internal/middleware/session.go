package middleware

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/blkhole-sh/blkhole/internal/services"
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

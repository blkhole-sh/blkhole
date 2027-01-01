// Package mcp implements the embedded Streamable HTTP MCP server at /mcp.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/blkhole-sh/blkhole/agent"
	"github.com/blkhole-sh/blkhole/internal/querylog"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/store"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpUserContextKey struct{}

// BearerVerifier validates an OAuth 2.1 access token and returns its authenticated username.
type BearerVerifier func(token string) (string, bool)

// Config provides external URL, domain, and optional OAuth metadata for MCP handlers.
type Config struct {
	Domain              string
	Port                string
	BaseURL             string
	Version             string
	VerifyOAuthToken    BearerVerifier
	ResourceMetadataURL string
}

// runtime bundles dependencies shared across MCP tool and prompt handlers.
type runtime struct {
	cfg     Config
	store   *store.Store
	blocker services.ContentBlocker
	logs    *querylog.Engine
}

// NewServer creates the MCP server with all 13 non-destructive tools and /onboarding.
func NewServer(cfg Config, st *store.Store, blocker services.ContentBlocker, ql *querylog.Engine) *sdkmcp.Server {
	version := strings.TrimSpace(cfg.Version)
	if version == "" {
		version = "0.2.0"
	}
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.Domain = strings.TrimSpace(cfg.Domain)
	cfg.Port = strings.TrimSpace(cfg.Port)

	rt := &runtime{
		cfg:     cfg,
		store:   st,
		blocker: blocker,
		logs:    ql,
	}

	srv := sdkmcp.NewServer(&sdkmcp.Implementation{
		Name:    "blkhole",
		Version: version,
	}, &sdkmcp.ServerOptions{
		Instructions: agent.ServerInstructions(rt.setupURL()),
	})

	rt.registerTools(srv)
	rt.registerPrompts(srv)
	return srv
}

// setupURL returns the public web setup URL, or empty when BaseURL is unset.
func (rt *runtime) setupURL() string {
	if rt.cfg.BaseURL == "" {
		return ""
	}
	return rt.externalURL("/")
}

// NewHandler returns a stateless Streamable HTTP MCP handler behind Bearer auth.
func NewHandler(cfg Config, st *store.Store, blocker services.ContentBlocker, ql *querylog.Engine) http.Handler {
	srv := NewServer(cfg, st, blocker, ql)
	isStandalone := cfg.Port == "" && cfg.Domain != "" && !strings.EqualFold(strings.TrimSuffix(cfg.Domain, "."), "localhost")
	streamHandler := sdkmcp.NewStreamableHTTPHandler(func(_ *http.Request) *sdkmcp.Server {
		return srv
	}, &sdkmcp.StreamableHTTPOptions{
		Stateless:                  true,
		DisableLocalhostProtection: isStandalone,
	})
	return bearerAuthMiddleware(st, cfg.VerifyOAuthToken, strings.TrimSpace(cfg.ResourceMetadataURL), streamHandler)
}

// bearerAuthMiddleware verifies Authorization: Bearer <token> against static MCP tokens
// and (when enabled) OAuth 2.1 access tokens, attaching the username to ctx.
func bearerAuthMiddleware(st *store.Store, verifyOAuth BearerVerifier, resourceMetadataURL string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := extractBearerToken(r.Header.Get("Authorization"))
		if !ok {
			writeMCPUnauthorized(w, resourceMetadataURL)
			return
		}
		var username string
		var valid bool
		if st != nil {
			username, valid = st.AuthenticateMCPToken(token)
		}
		if (!valid || username == "") && verifyOAuth != nil {
			username, valid = verifyOAuth(token)
		}
		if !valid || username == "" {
			writeMCPUnauthorized(w, resourceMetadataURL)
			return
		}
		ctx := withUsername(r.Context(), username)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// extractBearerToken parses an "Authorization: Bearer <token>" header value.
func extractBearerToken(header string) (string, bool) {
	header = strings.TrimSpace(header)
	if header == "" {
		return "", false
	}
	scheme, token, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}

// writeMCPUnauthorized responds with 401 Unauthorized and a Bearer challenge header.
func writeMCPUnauthorized(w http.ResponseWriter, resourceMetadataURL string) {
	challenge := `Bearer realm="blkhole"`
	if resourceMetadataURL != "" {
		challenge = fmt.Sprintf(`Bearer realm="blkhole", resource_metadata=%q`, resourceMetadataURL)
	}
	w.Header().Set("WWW-Authenticate", challenge)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
}

// withUsername attaches the authenticated username to ctx.
func withUsername(ctx context.Context, username string) context.Context {
	return context.WithValue(ctx, mcpUserContextKey{}, username)
}

// authenticatedUsername retrieves the acting username strictly from ctx.
func authenticatedUsername(ctx context.Context) (string, bool) {
	u, ok := ctx.Value(mcpUserContextKey{}).(string)
	return u, ok && u != ""
}

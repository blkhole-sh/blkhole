package controllers

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/blkhole-sh/blkhole/agent"
	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/middleware"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/store"
	"github.com/blkhole-sh/blkhole/internal/views"
	"github.com/blkhole-sh/blkhole/internal/views/layouts"
	"github.com/blkhole-sh/blkhole/internal/views/pages"
	"github.com/blkhole-sh/blkhole/internal/views/partials"
	"github.com/blkhole-sh/blkhole/internal/views/ui"
	"github.com/go-chi/chi/v5"
)

// WebController serves server-rendered HTML pages, HTMX partials, and embedded static assets.
type WebController interface {
	Asset(w http.ResponseWriter, r *http.Request)
	Favicon(w http.ResponseWriter, r *http.Request)
	Home(w http.ResponseWriter, r *http.Request)
	Blocked(w http.ResponseWriter, r *http.Request)
	Invite(w http.ResponseWriter, r *http.Request)
	Login(w http.ResponseWriter, r *http.Request)

	Logout(w http.ResponseWriter, r *http.Request)
	RegenerateMCPToken(w http.ResponseWriter, r *http.Request)
	MCPClientPartial(w http.ResponseWriter, r *http.Request)
	DownloadMCPClientFile(w http.ResponseWriter, r *http.Request)
	RevokeOAuthGrant(w http.ResponseWriter, r *http.Request)
	PasskeysPartial(w http.ResponseWriter, r *http.Request)
	DeletePasskey(w http.ResponseWriter, r *http.Request)
	DeleteDevice(w http.ResponseWriter, r *http.Request)
	SetLogging(w http.ResponseWriter, r *http.Request)
	DeleteLogs(w http.ResponseWriter, r *http.Request)
}

// WebControllerConfig holds metadata and dependencies for server-rendered pages.
type WebControllerConfig struct {
	BaseURL    string
	Domain     string
	Revision   string
	StaticFS   fs.FS
	DeleteLogs func(username string) error
}

type webController struct {
	store      *store.Store
	auth       services.AuthService
	quotes     QuoteController
	staticFS   fs.FS
	baseURL    string
	domain     string
	revision   string
	deleteLogs func(username string) error
}

// NewWebController creates a WebController backed by templ views and embedded static assets.
func NewWebController(st *store.Store, auth services.AuthService, quotes QuoteController, cfg WebControllerConfig) WebController {
	staticFS := cfg.StaticFS
	if staticFS == nil {
		staticFS = views.StaticFS()
	}
	if quotes == nil {
		quotes = NewQuoteController()
	}
	delLogs := cfg.DeleteLogs
	if delLogs == nil && st != nil {
		delLogs = func(username string) error {
			return os.RemoveAll(st.Paths().UserLogsDir(username))
		}
	}
	return &webController{
		store:      st,
		auth:       auth,
		quotes:     quotes,
		staticFS:   staticFS,
		baseURL:    strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/"),
		domain:     strings.TrimSpace(cfg.Domain),
		revision:   cfg.Revision,
		deleteLogs: delLogs,
	}
}

// Asset serves an embedded static asset from /assets/{file}.
func (c *webController) Asset(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "file")
	c.serveStaticFile(w, r, name)
}

// Favicon serves the embedded /favicon.svg asset.
func (c *webController) Favicon(w http.ResponseWriter, r *http.Request) {
	c.serveStaticFile(w, r, "favicon.svg")
}

func (c *webController) serveStaticFile(w http.ResponseWriter, r *http.Request, name string) {
	if name == "" || strings.Contains(name, "/") || strings.Contains(name, "\\") || strings.Contains(name, "..") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	content, err := fs.ReadFile(c.staticFS, name)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	sum := sha256.Sum256(content)
	etag := fmt.Sprintf(`"%s"`, hex.EncodeToString(sum[:8]))

	setStaticContentType(w, name)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	if r != nil && strings.Contains(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(content)
}

// Home renders the authenticated setup page or the public landing page.
func (c *webController) Home(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if username := strings.TrimSpace(r.URL.Query().Get("username")); username != "" {
		http.Redirect(w, r, "/"+url.PathEscape(username), http.StatusSeeOther)
		return
	}
	if c.auth != nil && c.store != nil {
		if username, err := c.auth.VerifySessionRequest(r); err == nil {
			if userCfg, userAuth, err := c.store.GetUser(username); err == nil {
				views.Render(w, r, http.StatusOK, pages.Home(c.buildHomeData(userCfg, userAuth)))
				return
			}
		}
	}
	views.Render(w, r, http.StatusOK, pages.Landing(layouts.PageProps{
		Revision: c.revision,
		NeedsJS:  true,
	}, c.loginPrefixURL(r)))
}

func (c *webController) loginPrefixURL(r *http.Request) string {
	switch {
	case c.domain != "":
		return c.domain + "/"
	case c.baseURL != "":
		if u, err := url.Parse(c.baseURL); err == nil && u.Host != "" {
			return u.Host + "/"
		}
		return c.baseURL + "/"
	case r.Host != "":
		return r.Host + "/"
	default:
		return "/"
	}
}

// Blocked renders the zero-JS HTTPS block page with a stoic quote.
func (c *webController) Blocked(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	quote := c.quotes.RandomQuote()
	views.Render(w, r, http.StatusOK, pages.Blocked(layouts.PageProps{
		Revision: c.revision,
	}, quote.Quote, quote.Author))
}

// Invite renders the invite or recovery page for /i/{hash}.
func (c *webController) Invite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	hash := chi.URLParam(r, "hash")
	if c.store == nil {
		views.Render(w, r, http.StatusNotFound, pages.Invite(layouts.PageProps{
			Revision: c.revision,
		}, "", "", "", "", true, nil, agent.ClientSetupView{}))
		return
	}
	inv, ok := c.store.PeekInvite(hash)
	if !ok {
		views.Render(w, r, http.StatusNotFound, pages.Invite(layouts.PageProps{
			Revision: c.revision,
		}, "", "", "", "", true, nil, agent.ClientSetupView{}))
		return
	}

	previewHost := c.domain
	if previewHost == "" {
		previewHost = r.Host
	}
	views.Render(w, r, http.StatusOK, pages.Invite(layouts.PageProps{
		Revision: c.revision,
		NeedsJS:  true,
	}, hash, invitePublicMode(inv), inv.Username, previewHost, false, agent.ClientTabs, c.buildMCPClient("raw", "")))
}

// Login renders the Passkey sign-in page for /{username}, or redirects to / when already signed in as that user.
func (c *webController) Login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username := chi.URLParam(r, "username")
	if c.store == nil || !c.store.UserExists(username) {
		views.Render(w, r, http.StatusNotFound, pages.Login(layouts.PageProps{
			Revision: c.revision,
		}, username, true))
		return
	}
	if c.auth != nil {
		if sessionUser, err := c.auth.VerifySessionRequest(r); err == nil && sessionUser == username {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
	}
	views.Render(w, r, http.StatusOK, pages.Login(layouts.PageProps{
		Revision: c.revision,
		NeedsJS:  true,
	}, username, false))
}

// Logout clears the session cookie and redirects to /.
func (c *webController) Logout(w http.ResponseWriter, r *http.Request) {
	if c.auth != nil {
		c.auth.ClearSessionCookie(w)
	}
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", "/")
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// RegenerateMCPToken rotates the user's MCP token and renders the updated MCP partial.
func (c *webController) RegenerateMCPToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	token, err := c.store.RegenerateMCPToken(username)
	if err != nil {
		views.Render(w, r, http.StatusOK, partials.MCP(c.buildMCPData("", err.Error(), true)))
		return
	}
	views.Render(w, r, http.StatusOK, partials.MCP(c.buildMCPData(token, "", true)))
}

// MCPClientPartial renders the client-specific MCP setup panel for HTMX tab switches.
// It always uses the placeholder token and never exposes any stored credentials.
func (c *webController) MCPClientPartial(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := middleware.SessionUsername(r.Context()); !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	clientID := chi.URLParam(r, "client")
	view, ok := agent.ClientSetup(clientID, c.mcpURL(), "")
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	views.Render(w, r, http.StatusOK, ui.MCPClientPanel(agent.ClientTabs, view, false))
}

// DownloadMCPClientFile serves an allowlisted client artifact pre-filled with MCPURL
// and a placeholder token (never real credentials).
func (c *webController) DownloadMCPClientFile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := middleware.SessionUsername(r.Context()); !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	clientID := chi.URLParam(r, "client")
	fileName := chi.URLParam(r, "file")
	content, contentType, downloadName, ok := agent.DownloadableClientFile(clientID, fileName, c.mcpURL())
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", downloadName))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(content))
}

// RevokeOAuthGrant revokes a connected OAuth client grant and renders the updated OAuth partial.
func (c *webController) RevokeOAuthGrant(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	grantID := chi.URLParam(r, "grantID")
	var errMsg string
	if err := c.store.RevokeOAuthGrant(username, grantID); err != nil && !errors.Is(err, store.ErrOAuthGrantNotFound) && !errors.Is(err, store.ErrDirSync) {
		errMsg = err.Error()
	}
	_, userAuth, err := c.store.GetUser(username)
	if err != nil {
		w.Header().Set("HX-Redirect", "/")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	views.Render(w, r, http.StatusOK, partials.OAuth(buildOAuthData(userAuth, errMsg, true)))
}

// PasskeysPartial renders the current user's passkeys section for HTMX refresh.
func (c *webController) PasskeysPartial(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	_, userAuth, err := c.store.GetUser(username)
	if err != nil {
		w.Header().Set("HX-Redirect", "/")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	views.Render(w, r, http.StatusOK, partials.Passkeys(buildPasskeysData(userAuth, "", true)))
}

// DeletePasskey removes a passkey and renders the updated passkeys partial.
func (c *webController) DeletePasskey(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	credID := chi.URLParam(r, "id")
	var errMsg string
	if err := c.store.RemovePasskey(username, credID); err != nil {
		errMsg = err.Error()
	}
	_, userAuth, err := c.store.GetUser(username)
	if err != nil {
		w.Header().Set("HX-Redirect", "/")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	views.Render(w, r, http.StatusOK, partials.Passkeys(buildPasskeysData(userAuth, errMsg, true)))
}

// DeleteDevice removes a device and renders the updated devices partial.
func (c *webController) DeleteDevice(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	deviceName := chi.URLParam(r, "name")
	var errMsg string
	if err := c.store.RemoveDevice(username, deviceName); err != nil && !errors.Is(err, store.ErrDeviceNotFound) {
		errMsg = err.Error()
	}
	userCfg, _, err := c.store.GetUser(username)
	if err != nil {
		w.Header().Set("HX-Redirect", "/")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	views.Render(w, r, http.StatusOK, partials.Devices(buildDevicesData(userCfg, errMsg, true)))
}

// SetLogging toggles settings.logging from the HTMX checkbox and renders the logging partial.
func (c *webController) SetLogging(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	_ = r.ParseForm()
	enabled := r.FormValue("enabled") == "true"

	var errMsg string
	if err := c.store.UpdateUserConfig(username, func(cfg *config.UserConfig) error {
		val := enabled
		cfg.Settings.Logging = &val
		return nil
	}); err != nil {
		errMsg = err.Error()
	}
	userCfg, _, err := c.store.GetUser(username)
	if err != nil {
		w.Header().Set("HX-Redirect", "/")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	views.Render(w, r, http.StatusOK, partials.Logging(partials.LoggingData{
		Enabled: userCfg.Settings.LoggingEnabled(),
		Error:   errMsg,
		Open:    true,
	}))
}

// DeleteLogs removes all query logs for the user and renders the logging partial.
func (c *webController) DeleteLogs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var errMsg, notice string
	if c.deleteLogs != nil {
		if err := c.deleteLogs(username); err != nil {
			errMsg = "failed to delete logs"
		} else {
			notice = "All stored query logs deleted."
		}
	}
	userCfg, _, err := c.store.GetUser(username)
	if err != nil {
		w.Header().Set("HX-Redirect", "/")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	views.Render(w, r, http.StatusOK, partials.Logging(partials.LoggingData{
		Enabled: userCfg.Settings.LoggingEnabled(),
		Notice:  notice,
		Error:   errMsg,
		Open:    true,
	}))
}

func (c *webController) buildHomeData(userCfg *config.UserConfig, userAuth *config.UserAuth) pages.HomeData {
	return pages.HomeData{
		Page: layouts.PageProps{
			Revision: c.revision,
			NeedsJS:  true,
		},
		MCP:      c.buildMCPData("", "", false),
		OAuth:    buildOAuthData(userAuth, "", false),
		Passkeys: buildPasskeysData(userAuth, "", false),
		Devices:  buildDevicesData(userCfg, "", false),
		Logging:  partials.LoggingData{Enabled: userCfg.Settings.LoggingEnabled()},
	}
}

func (c *webController) mcpURL() string {
	if c.baseURL != "" {
		return c.baseURL + "/mcp"
	}
	return "/mcp"
}

func (c *webController) buildMCPClient(clientID, revealedToken string) agent.ClientSetupView {
	view, ok := agent.ClientSetup(clientID, c.mcpURL(), revealedToken)
	if !ok {
		view, _ = agent.ClientSetup("raw", c.mcpURL(), revealedToken)
	}
	return view
}

func buildOAuthData(userAuth *config.UserAuth, errMsg string, open bool) partials.OAuthData {
	grants := slices.Clone(userAuth.OAuth.Grants)
	slices.SortFunc(grants, func(a, b config.OAuthGrant) int {
		if b.CreatedAt.Before(a.CreatedAt) {
			return -1
		}
		if a.CreatedAt.Before(b.CreatedAt) {
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	items := make([]partials.OAuthGrantItem, 0, len(grants))
	for _, g := range grants {
		name := g.ClientName
		if name == "" {
			name = g.ClientID
		}
		created := g.CreatedAt.UTC().Format("2006-01-02 15:04 UTC")
		lastUsed := created
		if !g.LastUsedAt.IsZero() {
			lastUsed = g.LastUsedAt.UTC().Format("2006-01-02 15:04 UTC")
		}
		items = append(items, partials.OAuthGrantItem{
			ID:         g.ID,
			ClientName: name,
			CreatedAt:  created,
			LastUsedAt: lastUsed,
		})
	}
	return partials.OAuthData{Grants: items, Error: errMsg, Open: open}
}

func (c *webController) buildMCPData(revealedToken, errMsg string, open bool) partials.MCPData {
	return partials.MCPData{
		MCPURL:        c.mcpURL(),
		RevealedToken: revealedToken,
		Tabs:          agent.ClientTabs,
		ActiveClient:  c.buildMCPClient("raw", revealedToken),
		Error:         errMsg,
		Open:          open,
	}
}

func buildPasskeysData(userAuth *config.UserAuth, errMsg string, open bool) partials.PasskeysData {
	passkeys := make([]partials.PasskeyItem, 0, len(userAuth.WebAuthn.Passkeys))
	for _, pk := range userAuth.WebAuthn.Passkeys {
		passkeys = append(passkeys, partials.PasskeyItem{ID: pk.ID, Name: pk.Name})
	}
	return partials.PasskeysData{Passkeys: passkeys, Error: errMsg, Open: open}
}

func buildDevicesData(userCfg *config.UserConfig, errMsg string, open bool) partials.DevicesData {
	devices := make([]partials.DeviceItem, 0, len(userCfg.Devices))
	for name, osVal := range userCfg.Devices {
		devices = append(devices, partials.DeviceItem{Name: name, OS: string(osVal)})
	}
	slices.SortFunc(devices, func(a, b partials.DeviceItem) int {
		return strings.Compare(a.Name, b.Name)
	})
	return partials.DevicesData{Devices: devices, Error: errMsg, Open: open}
}

func setStaticContentType(w http.ResponseWriter, name string) {
	switch filepath.Ext(name) {
	case ".css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case ".js":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	case ".svg":
		w.Header().Set("Content-Type", "image/svg+xml")
	case ".ico":
		w.Header().Set("Content-Type", "image/x-icon")
	default:
		if typ := mime.TypeByExtension(filepath.Ext(name)); typ != "" {
			w.Header().Set("Content-Type", typ)
		}
	}
}

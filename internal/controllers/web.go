package controllers

import (
	"encoding/json"
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/middleware"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/store"
	"github.com/blkhole-sh/blkhole/internal/views"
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
	Renderer   *views.Renderer
	StaticFS   fs.FS
	DeleteLogs func(username string) error
}

type webController struct {
	store      *store.Store
	auth       services.AuthService
	quotes     QuoteController
	renderer   *views.Renderer
	staticFS   fs.FS
	baseURL    string
	domain     string
	revision   string
	deleteLogs func(username string) error
}

// NewWebController creates a WebController backed by embedded Go templates and static assets.
func NewWebController(st *store.Store, auth services.AuthService, quotes QuoteController, cfg WebControllerConfig) WebController {
	renderer := cfg.Renderer
	if renderer == nil {
		renderer = views.MustNewRenderer()
	}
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
		renderer:   renderer,
		staticFS:   staticFS,
		baseURL:    strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/"),
		domain:     strings.TrimSpace(cfg.Domain),
		revision:   cfg.Revision,
		deleteLogs: delLogs,
	}
}

type basePageData struct {
	Revision        string
	NeedsJS         bool
	NoExternalFonts bool
}

type landingPageData struct {
	basePageData
	LoginHintURL string
}

type mcpSectionData struct {
	MCPURL        string
	RevealedToken string
	Snippet       string
	Error         string
}

type passkeysSectionData struct {
	Passkeys []passkeyView
	Error    string
}

type devicesSectionData struct {
	Devices []deviceView
	Error   string
}

type loggingSectionData struct {
	Enabled bool
	Notice  string
	Error   string
}

type oauthGrantView struct {
	ID         string
	ClientName string
	CreatedAt  string
	LastUsedAt string
}

type oauthSectionData struct {
	Grants []oauthGrantView
	Error  string
}

type homePageData struct {
	basePageData
	MCP      mcpSectionData
	OAuth    oauthSectionData
	Passkeys passkeysSectionData
	Devices  devicesSectionData
	Logging  loggingSectionData
}

type loginPageData struct {
	basePageData
	Username string
	NotFound bool
}

type invitePageData struct {
	basePageData
	Hash        string
	Mode        string
	Username    string
	PreviewHost string
	Expired     bool
}

type blockedPageData struct {
	basePageData
	Quote Quote
}

// Asset serves an embedded static asset from /assets/{file}.
func (c *webController) Asset(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "file")
	c.serveStaticFile(w, name)
}

// Favicon serves the embedded /favicon.svg asset.
func (c *webController) Favicon(w http.ResponseWriter, _ *http.Request) {
	c.serveStaticFile(w, "favicon.svg")
}

func (c *webController) serveStaticFile(w http.ResponseWriter, name string) {
	if name == "" || strings.Contains(name, "/") || strings.Contains(name, "\\") || strings.Contains(name, "..") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	content, err := fs.ReadFile(c.staticFS, name)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	setStaticContentType(w, name)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(content)
}

// Home renders the authenticated setup page or the public landing page.
func (c *webController) Home(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if c.auth != nil && c.store != nil {
		if username, err := c.auth.VerifySessionRequest(r); err == nil {
			if userCfg, userAuth, err := c.store.GetUser(username); err == nil {
				c.renderer.RenderPage(w, http.StatusOK, "home.html", c.buildHomeData(userCfg, userAuth))
				return
			}
		}
	}
	c.renderer.RenderPage(w, http.StatusOK, "landing.html", landingPageData{
		basePageData: basePageData{
			Revision: c.revision,
			NeedsJS:  false,
		},
		LoginHintURL: c.loginHintURL(r),
	})
}

func (c *webController) loginHintURL(r *http.Request) string {
	switch {
	case c.baseURL != "":
		return c.baseURL + "/<username>"
	case c.domain != "":
		return "https://" + c.domain + "/<username>"
	case r.Host != "":
		scheme := "https"
		if r.TLS == nil {
			scheme = "http"
		}
		return scheme + "://" + r.Host + "/<username>"
	default:
		return "/<username>"
	}
}

// Blocked renders the zero-JS HTTPS block page with a stoic quote.
func (c *webController) Blocked(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	c.renderer.RenderPage(w, http.StatusOK, "blocked.html", blockedPageData{
		basePageData: basePageData{
			Revision: c.revision,
			NeedsJS:  false,
		},
		Quote: c.quotes.RandomQuote(),
	})
}

// Invite renders the invite or recovery page for /i/{hash}.
func (c *webController) Invite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	hash := chi.URLParam(r, "hash")
	if c.store == nil {
		c.renderer.RenderPage(w, http.StatusNotFound, "invite.html", invitePageData{
			basePageData: basePageData{Revision: c.revision, NeedsJS: false},
			Expired:      true,
		})
		return
	}
	inv, ok := c.store.PeekInvite(hash)
	if !ok {
		c.renderer.RenderPage(w, http.StatusNotFound, "invite.html", invitePageData{
			basePageData: basePageData{Revision: c.revision, NeedsJS: false},
			Expired:      true,
		})
		return
	}

	previewHost := c.domain
	if previewHost == "" {
		previewHost = r.Host
	}
	c.renderer.RenderPage(w, http.StatusOK, "invite.html", invitePageData{
		basePageData: basePageData{Revision: c.revision, NeedsJS: true},
		Hash:         hash,
		Mode:         invitePublicMode(inv),
		Username:     inv.Username,
		PreviewHost:  previewHost,
	})
}

// Login renders the Passkey sign-in page for /{username}, or redirects to / when already signed in as that user.
func (c *webController) Login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username := chi.URLParam(r, "username")
	if c.store == nil || !c.store.UserExists(username) {
		c.renderer.RenderPage(w, http.StatusNotFound, "login.html", loginPageData{
			basePageData: basePageData{Revision: c.revision, NeedsJS: false},
			Username:     username,
			NotFound:     true,
		})
		return
	}
	if c.auth != nil {
		if sessionUser, err := c.auth.VerifySessionRequest(r); err == nil && sessionUser == username {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
	}
	c.renderer.RenderPage(w, http.StatusOK, "login.html", loginPageData{
		basePageData: basePageData{Revision: c.revision, NeedsJS: true},
		Username:     username,
	})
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
		c.renderer.RenderPartial(w, http.StatusOK, "partial-mcp", c.buildMCPData("", err.Error()))
		return
	}
	c.renderer.RenderPartial(w, http.StatusOK, "partial-mcp", c.buildMCPData(token, ""))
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
	c.renderer.RenderPartial(w, http.StatusOK, "partial-oauth", buildOAuthData(userAuth, errMsg))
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
	c.renderer.RenderPartial(w, http.StatusOK, "partial-passkeys", buildPasskeysData(userAuth, ""))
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
	c.renderer.RenderPartial(w, http.StatusOK, "partial-passkeys", buildPasskeysData(userAuth, errMsg))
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
	c.renderer.RenderPartial(w, http.StatusOK, "partial-devices", buildDevicesData(userCfg, errMsg))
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
	c.renderer.RenderPartial(w, http.StatusOK, "partial-logging", loggingSectionData{
		Enabled: userCfg.Settings.LoggingEnabled(),
		Error:   errMsg,
	})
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
	c.renderer.RenderPartial(w, http.StatusOK, "partial-logging", loggingSectionData{
		Enabled: userCfg.Settings.LoggingEnabled(),
		Notice:  notice,
		Error:   errMsg,
	})
}

func (c *webController) buildHomeData(userCfg *config.UserConfig, userAuth *config.UserAuth) homePageData {
	return homePageData{
		basePageData: basePageData{
			Revision: c.revision,
			NeedsJS:  true,
		},
		MCP:      c.buildMCPData("", ""),
		OAuth:    buildOAuthData(userAuth, ""),
		Passkeys: buildPasskeysData(userAuth, ""),
		Devices:  buildDevicesData(userCfg, ""),
		Logging:  loggingSectionData{Enabled: userCfg.Settings.LoggingEnabled()},
	}
}

func buildOAuthData(userAuth *config.UserAuth, errMsg string) oauthSectionData {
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
	views := make([]oauthGrantView, 0, len(grants))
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
		views = append(views, oauthGrantView{
			ID:         g.ID,
			ClientName: name,
			CreatedAt:  created,
			LastUsedAt: lastUsed,
		})
	}
	return oauthSectionData{Grants: views, Error: errMsg}
}

type mcpSnippet struct {
	URL       string            `json:"url"`
	Transport string            `json:"transport"`
	Headers   map[string]string `json:"headers"`
}

func (c *webController) buildMCPData(revealedToken, errMsg string) mcpSectionData {
	mcpURL := "/mcp"
	if c.baseURL != "" {
		mcpURL = c.baseURL + "/mcp"
	}
	token := "<YOUR_MCP_TOKEN>"
	if revealedToken != "" {
		token = revealedToken
	}
	snippetBytes, _ := json.MarshalIndent(mcpSnippet{
		URL:       mcpURL,
		Transport: "streamable-http",
		Headers: map[string]string{
			"Authorization": "Bearer " + token,
		},
	}, "", "  ")
	return mcpSectionData{
		MCPURL:        mcpURL,
		RevealedToken: revealedToken,
		Snippet:       string(snippetBytes),
		Error:         errMsg,
	}
}

func buildPasskeysData(userAuth *config.UserAuth, errMsg string) passkeysSectionData {
	passkeys := make([]passkeyView, 0, len(userAuth.WebAuthn.Passkeys))
	for _, pk := range userAuth.WebAuthn.Passkeys {
		passkeys = append(passkeys, passkeyView{ID: pk.ID, Name: pk.Name})
	}
	return passkeysSectionData{Passkeys: passkeys, Error: errMsg}
}

func buildDevicesData(userCfg *config.UserConfig, errMsg string) devicesSectionData {
	devices := make([]deviceView, 0, len(userCfg.Devices))
	for name, osVal := range userCfg.Devices {
		devices = append(devices, deviceView{Name: name, OS: osVal})
	}
	slices.SortFunc(devices, func(a, b deviceView) int {
		return strings.Compare(a.Name, b.Name)
	})
	return devicesSectionData{Devices: devices, Error: errMsg}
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

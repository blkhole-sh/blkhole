package controllers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/middleware"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/store"
	"github.com/go-chi/chi/v5"
)

// maxSetupJSONBytes bounds request bodies accepted by auth and setup endpoints.
const maxSetupJSONBytes = 1 << 20

// SetupController serves the minimal v0.2 Passkey auth, invite/recovery, and
// human-only account setup API endpoints.
type SetupController interface {
	// Public invite and passkey login endpoints.
	GetInvite(w http.ResponseWriter, r *http.Request)
	BeginInvite(w http.ResponseWriter, r *http.Request)
	FinishInvite(w http.ResponseWriter, r *http.Request)
	CheckLoginUser(w http.ResponseWriter, r *http.Request)
	BeginLogin(w http.ResponseWriter, r *http.Request)
	FinishLogin(w http.ResponseWriter, r *http.Request)

	// Session-authenticated setup endpoints.
	Me(w http.ResponseWriter, r *http.Request)
	Logout(w http.ResponseWriter, r *http.Request)
	RegenerateMCPToken(w http.ResponseWriter, r *http.Request)
	BeginAddPasskey(w http.ResponseWriter, r *http.Request)
	FinishAddPasskey(w http.ResponseWriter, r *http.Request)
	DeletePasskey(w http.ResponseWriter, r *http.Request)
	DeleteDevice(w http.ResponseWriter, r *http.Request)
	SetLogging(w http.ResponseWriter, r *http.Request)
	DeleteLogs(w http.ResponseWriter, r *http.Request)
	BeginDeleteAccount(w http.ResponseWriter, r *http.Request)
	FinishDeleteAccount(w http.ResponseWriter, r *http.Request)
}

// SetupControllerConfig holds runtime metadata and optional hooks for SetupController.
type SetupControllerConfig struct {
	BaseURL    string
	Domain     string
	DeleteLogs func(username string) error
}

type setupController struct {
	store      *store.Store
	auth       services.AuthService
	baseURL    string
	domain     string
	deleteLogs func(username string) error
}

// NewSetupController creates a SetupController wired to store and auth services.
func NewSetupController(st *store.Store, auth services.AuthService, cfg SetupControllerConfig) SetupController {
	delLogs := cfg.DeleteLogs
	if delLogs == nil {
		// Default direct directory removal until the Parquet querylog engine (Ticket 6) hooks in.
		delLogs = func(username string) error {
			return os.RemoveAll(st.Paths().UserLogsDir(username))
		}
	}
	return &setupController{
		store:      st,
		auth:       auth,
		baseURL:    strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/"),
		domain:     strings.TrimSpace(cfg.Domain),
		deleteLogs: delLogs,
	}
}

type inviteInfoResponse struct {
	Mode     string `json:"mode"`
	Username string `json:"username,omitempty"`
	Domain   string `json:"domain,omitempty"`
}

type inviteBeginRequest struct {
	Username string `json:"username,omitempty"`
}

type ceremonyBeginResponse struct {
	ChallengeID string `json:"challenge_id"`
	PublicKey   any    `json:"publicKey"`
}

type registrationFinishRequest struct {
	ChallengeID string          `json:"challenge_id"`
	Name        string          `json:"name,omitempty"`
	Credential  json.RawMessage `json:"credential"`
}

type assertionFinishRequest struct {
	ChallengeID string          `json:"challenge_id"`
	Credential  json.RawMessage `json:"credential"`
}

type inviteFinishResponse struct {
	Username string `json:"username"`
	MCPURL   string `json:"mcp_url"`
	MCPToken string `json:"mcp_token"`
}

type passkeyView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type deviceView struct {
	Name string    `json:"name"`
	OS   config.OS `json:"os"`
}

type meResponse struct {
	Username string        `json:"username"`
	MCPURL   string        `json:"mcp_url"`
	Passkeys []passkeyView `json:"passkeys"`
	Devices  []deviceView  `json:"devices"`
	Logging  bool          `json:"logging"`
}

type setLoggingRequest struct {
	Enabled *bool `json:"enabled"`
}

// GetInvite inspects an active RAM invite without consuming it.
func (c *setupController) GetInvite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	hash := chi.URLParam(r, "hash")
	inv, ok := c.store.PeekInvite(hash)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "invite is invalid or expired")
		return
	}

	writeJSON(w, http.StatusOK, inviteInfoResponse{
		Mode:     invitePublicMode(inv),
		Username: inv.Username,
		Domain:   c.domain,
	})
}

// BeginInvite validates the invite and optional username, then returns WebAuthn
// registration options without consuming the invite.
func (c *setupController) BeginInvite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	hash := chi.URLParam(r, "hash")
	inv, ok := c.store.PeekInvite(hash)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "invite is invalid or expired")
		return
	}

	var req inviteBeginRequest
	if err := decodeOptionalJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Reject conflicting username payloads on named or recovery invites.
	chosen := strings.TrimSpace(req.Username)
	if inv.Username != "" && chosen != "" && chosen != inv.Username {
		writeJSONError(w, http.StatusBadRequest, "username is fixed by this invite")
		return
	}

	challengeID, options, err := c.auth.BeginInviteRegistration(inv, chosen)
	if err != nil {
		writeAuthError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, ceremonyBeginResponse{
		ChallengeID: challengeID,
		PublicKey:   options.Response,
	})
}

// FinishInvite verifies the WebAuthn registration response, atomically consumes
// the invite, creates/recovers the account, sets the session cookie, and returns
// the newly generated MCP bearer token once.
func (c *setupController) FinishInvite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	hash := chi.URLParam(r, "hash")

	var req registrationFinishRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.ChallengeID == "" || len(req.Credential) == 0 {
		writeJSONError(w, http.StatusBadRequest, "challenge_id and credential are required")
		return
	}

	username, mcpToken, err := c.auth.FinishInviteRegistration(hash, req.ChallengeID, req.Name, req.Credential)
	if err != nil {
		writeAuthError(w, err)
		return
	}

	if err := c.auth.SetSessionCookie(w, username); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to create session")
		return
	}

	writeJSON(w, http.StatusOK, inviteFinishResponse{
		Username: username,
		MCPURL:   c.mcpURL(),
		MCPToken: mcpToken,
	})
}

// CheckLoginUser reports whether a username exists for the /<username> login page.
func (c *setupController) CheckLoginUser(w http.ResponseWriter, r *http.Request) {
	username := chi.URLParam(r, "username")
	if !c.store.UserExists(username) {
		writeJSONError(w, http.StatusNotFound, "user not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"username": username})
}

// BeginLogin starts a Passkey assertion ceremony for username.
func (c *setupController) BeginLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username := chi.URLParam(r, "username")

	challengeID, options, err := c.auth.BeginLogin(username)
	if err != nil {
		writeAuthError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, ceremonyBeginResponse{
		ChallengeID: challengeID,
		PublicKey:   options.Response,
	})
}

// FinishLogin validates the Passkey assertion, updates sign_count, and sets the
// signed HttpOnly session cookie.
func (c *setupController) FinishLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username := chi.URLParam(r, "username")

	var req assertionFinishRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.ChallengeID == "" || len(req.Credential) == 0 {
		writeJSONError(w, http.StatusBadRequest, "challenge_id and credential are required")
		return
	}

	if err := c.auth.FinishLogin(username, req.ChallengeID, req.Credential); err != nil {
		writeAuthError(w, err)
		return
	}

	if err := c.auth.SetSessionCookie(w, username); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to create session")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"username": username})
}

// Me returns the authenticated user's setup state (MCP URL, passkeys, devices, logging).
func (c *setupController) Me(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	userCfg, userAuth, err := c.store.GetUser(username)
	if err != nil {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	// Build deterministic slices for passkeys and devices.
	passkeys := make([]passkeyView, 0, len(userAuth.WebAuthn.Passkeys))
	for _, pk := range userAuth.WebAuthn.Passkeys {
		passkeys = append(passkeys, passkeyView{ID: pk.ID, Name: pk.Name})
	}

	devices := make([]deviceView, 0, len(userCfg.Devices))
	for name, osVal := range userCfg.Devices {
		devices = append(devices, deviceView{Name: name, OS: osVal})
	}
	slices.SortFunc(devices, func(a, b deviceView) int {
		return strings.Compare(a.Name, b.Name)
	})

	writeJSON(w, http.StatusOK, meResponse{
		Username: username,
		MCPURL:   c.mcpURL(),
		Passkeys: passkeys,
		Devices:  devices,
		Logging:  userCfg.Settings.LoggingEnabled(),
	})
}

// Logout clears the authenticated user's session cookie.
func (c *setupController) Logout(w http.ResponseWriter, _ *http.Request) {
	c.auth.ClearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// RegenerateMCPToken rotates the user's MCP bearer token hash immediately and
// returns the new plaintext token once.
func (c *setupController) RegenerateMCPToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	token, err := c.store.RegenerateMCPToken(username)
	if err != nil {
		writeAuthError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"mcp_url":   c.mcpURL(),
		"mcp_token": token,
	})
}

// BeginAddPasskey starts a registration ceremony to add another passkey.
func (c *setupController) BeginAddPasskey(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	challengeID, options, err := c.auth.BeginAddPasskey(username)
	if err != nil {
		writeAuthError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, ceremonyBeginResponse{
		ChallengeID: challengeID,
		PublicKey:   options.Response,
	})
}

// FinishAddPasskey validates and stores an additional passkey for the user.
func (c *setupController) FinishAddPasskey(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req registrationFinishRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.ChallengeID == "" || len(req.Credential) == 0 {
		writeJSONError(w, http.StatusBadRequest, "challenge_id and credential are required")
		return
	}

	pk, err := c.auth.FinishAddPasskey(username, req.ChallengeID, req.Name, req.Credential)
	if err != nil {
		writeAuthError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, map[string]passkeyView{
		"passkey": {ID: pk.ID, Name: pk.Name},
	})
}

// DeletePasskey removes a passkey by ID, refusing to delete the last remaining one.
func (c *setupController) DeletePasskey(w http.ResponseWriter, r *http.Request) {
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	credID := chi.URLParam(r, "id")
	if err := c.store.RemovePasskey(username, credID); err != nil {
		switch {
		case errors.Is(err, store.ErrLastPasskey):
			writeJSONError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, store.ErrPasskeyNotFound):
			writeJSONError(w, http.StatusNotFound, err.Error())
		default:
			writeAuthError(w, err)
		}
		return
	}

	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// DeleteDevice removes a device from auth.yml and users/<name>.yml, cleans up
// schedule references, and triggers an immediate DNS snapshot rebuild.
func (c *setupController) DeleteDevice(w http.ResponseWriter, r *http.Request) {
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	deviceName := chi.URLParam(r, "name")
	if err := c.store.RemoveDevice(username, deviceName); err != nil {
		if errors.Is(err, store.ErrDeviceNotFound) {
			writeJSONError(w, http.StatusNotFound, err.Error())
			return
		}
		writeAuthError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// SetLogging toggles settings.logging in users/<name>.yml.
func (c *setupController) SetLogging(w http.ResponseWriter, r *http.Request) {
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req setLoggingRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Enabled == nil {
		writeJSONError(w, http.StatusBadRequest, "enabled is required")
		return
	}

	enabled := *req.Enabled
	if err := c.store.UpdateUserConfig(username, func(cfg *config.UserConfig) error {
		val := enabled
		cfg.Settings.Logging = &val
		return nil
	}); err != nil {
		writeAuthError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]bool{"logging": enabled})
}

// DeleteLogs permanently deletes all stored query logs for the authenticated user.
func (c *setupController) DeleteLogs(w http.ResponseWriter, r *http.Request) {
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	if err := c.deleteLogs(username); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to delete logs")
		return
	}

	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// BeginDeleteAccount starts the fresh Passkey re-verification required before
// permanently deleting the user's account.
func (c *setupController) BeginDeleteAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	challengeID, options, err := c.auth.BeginDeleteAccount(username)
	if err != nil {
		writeAuthError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, ceremonyBeginResponse{
		ChallengeID: challengeID,
		PublicKey:   options.Response,
	})
}

// FinishDeleteAccount verifies the fresh Passkey assertion, deletes all user
// data and logs (rebuilding the DNS snapshot immediately), and clears the session.
func (c *setupController) FinishDeleteAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	username, ok := middleware.SessionUsername(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req assertionFinishRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.ChallengeID == "" || len(req.Credential) == 0 {
		writeJSONError(w, http.StatusBadRequest, "challenge_id and credential are required")
		return
	}

	verifiedUserID, err := c.auth.FinishDeleteAccount(username, req.ChallengeID, req.Credential)
	if err != nil {
		writeAuthError(w, err)
		return
	}

	if err := c.store.DeleteUserIfMatch(username, verifiedUserID); err != nil {
		writeAuthError(w, err)
		return
	}

	c.auth.ClearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// mcpURL builds the external MCP Streamable HTTP endpoint URL for this instance.
func (c *setupController) mcpURL() string {
	if c.baseURL == "" {
		return "/mcp"
	}
	return c.baseURL + "/mcp"
}

// invitePublicMode maps internal store invite modes to the minimal UI contract
// ("open", "named", or "recovery").
func invitePublicMode(inv store.Invite) string {
	if inv.Mode == store.InviteResetAuth {
		return "recovery"
	}
	if inv.Username == "" {
		return "open"
	}
	return "named"
}

// decodeJSONBody decodes a required JSON request body with a strict size limit.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxSetupJSONBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return errors.New("invalid JSON request body")
	}
	return nil
}

// decodeOptionalJSONBody decodes a JSON request body when present, allowing empty bodies.
func decodeOptionalJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSetupJSONBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return errors.New("invalid JSON request body")
	}
	return nil
}

// writeAuthError maps service and store errors to clean HTTP status codes without
// exposing internal paths or stack details.
func writeAuthError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrInviteInvalid):
		writeJSONError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrUserNotFound):
		writeJSONError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrUserExists), errors.Is(err, store.ErrDeletionInProgress):
		writeJSONError(w, http.StatusConflict, err.Error())
	case errors.Is(err, services.ErrDuplicatePasskey):
		writeJSONError(w, http.StatusConflict, err.Error())
	case errors.Is(err, services.ErrNoPasskeys):
		writeJSONError(w, http.StatusForbidden, "passkey login unavailable; ask your admin for a reset")
	case errors.Is(err, services.ErrChallengeInvalid):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	default:
		// Validation and WebAuthn verification failures surface as 400 Bad Request.
		writeJSONError(w, http.StatusBadRequest, err.Error())
	}
}

// writeJSON writes a JSON payload with the given HTTP status code.
func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// writeJSONError writes a standardized JSON error object.
func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

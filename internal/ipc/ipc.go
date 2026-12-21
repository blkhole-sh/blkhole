// Package ipc implements local HTTP-over-Unix-domain-socket communication
// between the blkhole admin CLI and a running blkhole server.
package ipc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/blkhole-sh/blkhole/internal/store"
	"github.com/go-chi/chi/v5"
)

// ErrServerNotRunning indicates that admin.sock does not exist or refuses connections.
var ErrServerNotRunning = errors.New("blkhole server is not running")

// StatusResponse summarizes the running blkhole instance for `blkhole status`.
type StatusResponse struct {
	UptimeSeconds int64     `json:"uptime_seconds"`
	Mode          string    `json:"mode"`
	Domain        string    `json:"domain,omitempty"`
	Port          string    `json:"port,omitempty"`
	Upstream      string    `json:"upstream"`
	Users         int       `json:"users"`
	Devices       int       `json:"devices"`
	GlobalLists   int       `json:"global_lists"`
	ActiveInvites int       `json:"active_invites"`
	LastReload    time.Time `json:"last_reload"`
}

// InviteRequest asks the running server to issue an invite or reset link.
type InviteRequest struct {
	Mode       store.InviteMode `json:"mode"`
	Username   string           `json:"username,omitempty"`
	TTLSeconds int64            `json:"ttl_seconds,omitempty"`
}

// InviteResponse returns the created invite metadata and clickable registration URL.
type InviteResponse struct {
	Hash      string           `json:"hash"`
	Mode      store.InviteMode `json:"mode"`
	Username  string           `json:"username,omitempty"`
	URL       string           `json:"url"`
	ExpiresAt time.Time        `json:"expires_at"`
}

// UsersResponse returns all registered users and active RAM invites.
type UsersResponse struct {
	Users   []store.UserSummary `json:"users"`
	Invites []store.Invite      `json:"invites"`
}

type errorBody struct {
	Error string `json:"error"`
}

// ServerConfig configures the local admin Unix-socket server.
type ServerConfig struct {
	SocketPath string
	BaseURL    string
	Mode       string
	Domain     string
	Port       string
}

// Server exposes internal admin mutations over a 0600 Unix domain socket so the
// running blkhole process stays the single writer for YAML and RAM state.
type Server struct {
	cfg       ServerConfig
	store     *store.Store
	startedAt time.Time

	mu         sync.Mutex
	listener   net.Listener
	httpSrv    *http.Server
	socketInfo os.FileInfo
	done       chan struct{}
}

// NewServer constructs an admin IPC server backed by st.
func NewServer(cfg ServerConfig, st *store.Store) *Server {
	return &Server{
		cfg:       cfg,
		store:     st,
		startedAt: time.Now(),
	}
}

// Start binds the Unix socket with 0600 permissions and serves admin requests in the background.
// It refuses startup if another live instance is already listening at SocketPath or if a non-socket
// file occupies the path, removing only verified stale sockets before binding.
func (s *Server) Start() error {
	if err := os.MkdirAll(filepath.Dir(s.cfg.SocketPath), 0o700); err != nil {
		return fmt.Errorf("create socket directory: %w", err)
	}

	// Verify any existing path at SocketPath before removing it so we never
	// unlink a regular file or hijack a live socket from another instance.
	if err := removeStaleSocket(s.cfg.SocketPath); err != nil {
		return err
	}

	// Create the socket with owner-only permissions from bind(2) onward.
	ln, err := listenUnixOwnerOnly(s.cfg.SocketPath)
	if err != nil {
		return err
	}

	// Record the created socket's file identity so Close only unlinks our own socket.
	sockInfo, statErr := os.Lstat(s.cfg.SocketPath)
	if statErr != nil {
		_ = ln.Close()
		_ = os.Remove(s.cfg.SocketPath)
		return fmt.Errorf("stat socket %q: %w", s.cfg.SocketPath, statErr)
	}

	srv := &http.Server{
		Handler:           s.router(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	done := make(chan struct{})
	s.mu.Lock()
	s.listener = ln
	s.httpSrv = srv
	s.socketInfo = sockInfo
	s.done = done
	s.mu.Unlock()

	go func() {
		defer close(done)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			// Listener closed during shutdown is expected; other errors are ignored on exit.
			_ = err
		}
	}()

	return nil
}

// removeStaleSocket inspects an existing path at socketPath and removes it only
// when it is a Unix domain socket whose listener is confirmed unreachable (ECONNREFUSED/ENOENT).
func removeStaleSocket(socketPath string) error {
	fi, err := os.Lstat(socketPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat socket %q: %w", socketPath, err)
	}

	// Never remove regular files, symlinks, or directories at the configured socket path.
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("socket path %q exists and is not a Unix socket", socketPath)
	}

	// Probe whether an active server is accepting connections on this socket.
	conn, dialErr := net.DialTimeout("unix", socketPath, 500*time.Millisecond)
	if dialErr == nil {
		_ = conn.Close()
		return fmt.Errorf("admin socket %q is already in use by a running blkhole instance", socketPath)
	}

	// Only unlink sockets proven stale (no listening peer); refuse on permission or timeout errors.
	if !errors.Is(dialErr, syscall.ECONNREFUSED) && !errors.Is(dialErr, syscall.ENOENT) {
		return fmt.Errorf("cannot verify existing socket %q is stale: %w", socketPath, dialErr)
	}

	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale socket %q: %w", socketPath, err)
	}
	return nil
}

// Close gracefully shuts down the IPC HTTP server and removes the socket file
// if it still refers to the socket created by this Server instance.
func (s *Server) Close(ctx context.Context) error {
	s.mu.Lock()
	srv := s.httpSrv
	sockInfo := s.socketInfo
	done := s.done
	s.httpSrv = nil
	s.listener = nil
	s.socketInfo = nil
	s.done = nil
	s.mu.Unlock()

	var shutdownErr error
	if srv != nil {
		shutdownErr = srv.Shutdown(ctx)
	}
	if done != nil {
		<-done
	}

	var removeErr error
	if sockInfo != nil {
		cur, err := os.Lstat(s.cfg.SocketPath)
		if err == nil && os.SameFile(sockInfo, cur) {
			removeErr = os.Remove(s.cfg.SocketPath)
			if errors.Is(removeErr, os.ErrNotExist) {
				removeErr = nil
			}
		}
	}
	return errors.Join(shutdownErr, removeErr)
}

// router wires the internal admin IPC endpoints.
func (s *Server) router() http.Handler {
	r := chi.NewRouter()
	r.Get("/status", s.handleStatus)
	r.Post("/config/reload", s.handleConfigReload)
	r.Get("/users", s.handleListUsers)
	r.Post("/users/invite", s.handleCreateInvite)
	r.Delete("/users/{name}", s.handleDeleteUser)
	return r
}

func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	global := s.store.GlobalConfig()
	users := s.store.ListUsers()
	invites := s.store.ListInvites()

	totalDevices := 0
	for _, u := range users {
		totalDevices += u.Devices
	}

	writeJSON(w, http.StatusOK, StatusResponse{
		UptimeSeconds: int64(time.Since(s.startedAt).Seconds()),
		Mode:          s.cfg.Mode,
		Domain:        s.cfg.Domain,
		Port:          s.cfg.Port,
		Upstream:      global.Settings.EffectiveUpstream(),
		Users:         len(users),
		Devices:       totalDevices,
		GlobalLists:   len(global.Lists),
		ActiveInvites: len(invites),
		LastReload:    s.store.LastReload(),
	})
}

func (s *Server) handleConfigReload(w http.ResponseWriter, _ *http.Request) {
	if err := s.store.ReloadConfig(); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "reloaded"})
}

func (s *Server) handleListUsers(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, UsersResponse{
		Users:   s.store.ListUsers(),
		Invites: s.store.ListInvites(),
	})
}

func (s *Server) handleCreateInvite(w http.ResponseWriter, r *http.Request) {
	var req InviteRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid request body"})
		return
	}

	var ttl time.Duration
	if req.TTLSeconds > 0 {
		ttl = time.Duration(req.TTLSeconds) * time.Second
	}

	// Dispatch by mode: new invite, auth-only reset, or full user reset.
	var (
		inv store.Invite
		err error
	)
	switch req.Mode {
	case store.InviteNew, "":
		inv, err = s.store.CreateInvite(store.InviteNew, req.Username, ttl)
	case store.InviteResetAuth:
		inv, err = s.store.ResetUserAuth(req.Username, ttl)
	case store.InviteResetAll:
		inv, err = s.store.ResetUserAll(req.Username, ttl)
	default:
		writeJSON(w, http.StatusBadRequest, errorBody{Error: fmt.Sprintf("unsupported invite mode %q", req.Mode)})
		return
	}
	if err != nil {
		writeJSON(w, mapStoreErrorStatus(err), errorBody{Error: err.Error()})
		return
	}

	base := strings.TrimRight(s.cfg.BaseURL, "/")
	writeJSON(w, http.StatusCreated, InviteResponse{
		Hash:      inv.Hash,
		Mode:      inv.Mode,
		Username:  inv.Username,
		URL:       base + "/i/" + inv.Hash,
		ExpiresAt: inv.ExpiresAt,
	})
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	username := chi.URLParam(r, "name")
	if err := s.store.DeleteUser(username); err != nil {
		writeJSON(w, mapStoreErrorStatus(err), errorBody{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": username})
}

// mapStoreErrorStatus translates store sentinel errors into appropriate HTTP status codes.
func mapStoreErrorStatus(err error) int {
	switch {
	case errors.Is(err, store.ErrUserNotFound):
		return http.StatusNotFound
	case errors.Is(err, store.ErrUserExists):
		return http.StatusConflict
	default:
		return http.StatusBadRequest
	}
}

// writeJSON serializes payload as JSON with the given HTTP status code.
func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// Client talks to a running blkhole server over its local Unix domain socket.
type Client struct {
	socketPath string
	httpClient *http.Client
}

// NewClient constructs an IPC client targeting socketPath.
func NewClient(socketPath string) *Client {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	return &Client{
		socketPath: socketPath,
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return dialer.DialContext(ctx, "unix", socketPath)
				},
			},
		},
	}
}

// Status queries GET /status on the running server.
func (c *Client) Status(ctx context.Context) (*StatusResponse, error) {
	var out StatusResponse
	if err := c.doJSON(ctx, http.MethodGet, "/status", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ReloadConfig triggers POST /config/reload on the running server.
func (c *Client) ReloadConfig(ctx context.Context) error {
	return c.doJSON(ctx, http.MethodPost, "/config/reload", nil, nil)
}

// ListUsers queries GET /users on the running server.
func (c *Client) ListUsers(ctx context.Context) (*UsersResponse, error) {
	var out UsersResponse
	if err := c.doJSON(ctx, http.MethodGet, "/users", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateInvite sends POST /users/invite to create a new invite or reset link.
func (c *Client) CreateInvite(ctx context.Context, req InviteRequest) (*InviteResponse, error) {
	var out InviteResponse
	if err := c.doJSON(ctx, http.MethodPost, "/users/invite", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteUser sends DELETE /users/{username} to remove a user live.
func (c *Client) DeleteUser(ctx context.Context, username string) error {
	return c.doJSON(ctx, http.MethodDelete, "/users/"+url.PathEscape(username), nil, nil)
}

// doJSON performs one HTTP request over the Unix socket and decodes the response or error body.
func (c *Client) doJSON(ctx context.Context, method, path string, body any, dst any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(ctx, method, "http://blkhole.local"+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		// Distinguish unreachable socket from unexpected transport failures.
		if isSocketUnavailable(err) {
			return fmt.Errorf("%w (%s)", ErrServerNotRunning, c.socketPath)
		}
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		var eb errorBody
		if err := json.NewDecoder(resp.Body).Decode(&eb); err == nil && eb.Error != "" {
			return errors.New(eb.Error)
		}
		return fmt.Errorf("server returned HTTP %d", resp.StatusCode)
	}

	if dst != nil {
		return json.NewDecoder(resp.Body).Decode(dst)
	}
	return nil
}

// isSocketUnavailable reports whether err means admin.sock is missing or not accepting connections.
func isSocketUnavailable(err error) bool {
	return errors.Is(err, os.ErrNotExist) ||
		errors.Is(err, syscall.ENOENT) ||
		errors.Is(err, syscall.ECONNREFUSED)
}

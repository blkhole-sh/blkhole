// Package app wires blkhole's YAML store, lock-free DNS engine, HTTP router, and server lifecycle.
package app

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/blkhole-sh/blkhole/internal/controllers"
	"github.com/blkhole-sh/blkhole/internal/ipc"
	"github.com/blkhole-sh/blkhole/internal/mcp"
	"github.com/blkhole-sh/blkhole/internal/middleware"
	"github.com/blkhole-sh/blkhole/internal/querylog"
	"github.com/blkhole-sh/blkhole/internal/routes"
	"github.com/blkhole-sh/blkhole/internal/servers"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/store"
	"github.com/blkhole-sh/blkhole/internal/views"
	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"golang.org/x/sync/errgroup"
)

// App holds the wired application dependencies for a blkhole server instance.
type App struct {
	cfg   *Config
	store *store.Store

	contentBlocker services.ManagedContentBlocker
	queryLog       *querylog.Engine
	resolver       services.Resolver
	authService    services.AuthService
	oauthService   services.OAuthService

	dohController            controllers.DoHController
	caController             controllers.CAController
	quoteController          controllers.QuoteController
	setupController          controllers.SetupController
	deviceDownloadController controllers.DeviceDownloadController
	logsExportController     controllers.LogsExportController
	oauthController          controllers.OAuthController
	mcpHandler               http.Handler
	webController            controllers.WebController
}

// initBlockIPs resolves block-page target IPs for production startup and falls
// back to NXDOMAIN when lookup fails or no block IP is available.
func initBlockIPs(cfg *Config) services.BlockIPs {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ips, err := services.ResolveBlockIPs(ctx, cfg.Domain, cfg.BlockIPs, nil)
	if err != nil {
		log.Printf("DNS: failed to resolve block IPs for %s, falling back to NXDOMAIN: %v", cfg.Domain, err)
		return services.BlockIPs{}
	}
	if ips.Enabled() {
		log.Printf("DNS: redirecting blocked queries to IPv4=%v IPv6=%v", ips.IPv4, ips.IPv6)
	}
	return ips
}

// newApp wires blkhole's DNS engine, Parquet query log engine, WebAuthn auth, and HTTP controllers.
func newApp(cfg *Config, st *store.Store) (*App, error) {
	blocker := services.NewContentBlocker(st, nil)
	ql := querylog.NewEngine(querylog.Options{
		LogsDir:    cfg.Paths.LogsDir,
		UserExists: st.UserExists,
		RetentionDays: func() int {
			return st.GlobalConfig().Settings.EffectiveLogRetentionDays()
		},
		UserTimezone: func(username string) string {
			userCfg, _, err := st.GetUser(username)
			if err != nil {
				return "UTC"
			}
			return userCfg.Settings.EffectiveTimezone()
		},
	})
	resolver := services.NewResolver(blocker, ql, cfg.BlockIPs)

	authSvc, err := services.NewAuthService(st, services.AuthConfig{
		Domain:     cfg.Domain,
		Port:       cfg.Port,
		SessionKey: cfg.SessionKey,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize auth service: %w", err)
	}

	renderer, err := views.NewRenderer()
	if err != nil {
		return nil, fmt.Errorf("initialize views: %w", err)
	}
	rev := buildRevision()
	quoteCtrl := controllers.NewQuoteController()

	setupCtrl := controllers.NewSetupController(st, authSvc, controllers.SetupControllerConfig{
		BaseURL:    cfg.BaseURL(),
		Domain:     cfg.Domain,
		DeleteLogs: ql.DeleteUserLogs,
	})
	dlCtrl := controllers.NewDeviceDownloadController(st, cfg.RootCA, controllers.DeviceDownloadConfig{
		BaseURL:  cfg.BaseURL(),
		Domain:   cfg.Domain,
		Port:     cfg.Port,
		Revision: rev,
		Renderer: renderer,
	})
	webCtrl := controllers.NewWebController(st, authSvc, quoteCtrl, controllers.WebControllerConfig{
		BaseURL:    cfg.BaseURL(),
		Domain:     cfg.Domain,
		Revision:   rev,
		Renderer:   renderer,
		StaticFS:   views.StaticFS(),
		DeleteLogs: ql.DeleteUserLogs,
	})
	logsExportCtrl := controllers.NewLogsExportController(ql)

	mcpCfg := mcp.Config{
		Domain:  cfg.Domain,
		Port:    cfg.Port,
		BaseURL: cfg.BaseURL(),
	}
	var oauthSvc services.OAuthService
	var oauthCtrl controllers.OAuthController
	if cfg.Mode() == "standalone" {
		oauthSvc, err = services.NewOAuthService(st, services.OAuthConfig{
			Domain:      cfg.Domain,
			ClientsPath: st.Paths().OAuthClientsPath,
			SessionKey:  cfg.SessionKey,
		})
		if err != nil {
			return nil, fmt.Errorf("initialize oauth service: %w", err)
		}
		oauthCtrl = controllers.NewOAuthController(oauthSvc, authSvc, controllers.OAuthControllerConfig{
			Revision: rev,
			Renderer: renderer,
		})
		mcpCfg.VerifyOAuthToken = oauthSvc.VerifyAccessToken
		mcpCfg.ResourceMetadataURL = oauthSvc.ResourceMetadataURL()
	}

	mcpHandler := mcp.NewHandler(mcpCfg, st, blocker, ql)

	return &App{
		cfg:                      cfg,
		store:                    st,
		contentBlocker:           blocker,
		queryLog:                 ql,
		resolver:                 resolver,
		authService:              authSvc,
		oauthService:             oauthSvc,
		dohController:            controllers.NewDoHController(resolver),
		caController:             controllers.NewCAController(cfg.RootCA),
		quoteController:          quoteCtrl,
		setupController:          setupCtrl,
		deviceDownloadController: dlCtrl,
		logsExportController:     logsExportCtrl,
		oauthController:          oauthCtrl,
		mcpHandler:               mcpHandler,
		webController:            webCtrl,
	}, nil
}

func (a *App) router() *chi.Mux {
	r := chi.NewRouter()

	// Intercept foreign hosts before logging so intercepted third-party paths,
	// query parameters, and cookies are never written to server logs.
	r.Use(middleware.BlockedHostRedirect(a.cfg.Domain))

	// Log requests with invite hashes, download tokens, and query strings redacted.
	r.Use(chimw.RequestLogger(&redactingLogFormatter{}))
	r.Use(chimw.Recoverer)

	// Determine allowed CORS origins based on mode.
	var allowedOrigins []string
	if a.cfg.Domain != "" && a.cfg.Domain != "localhost" {
		allowedOrigins = []string{"https://" + a.cfg.Domain}
	} else if a.cfg.Port != "" {
		allowedOrigins = []string{"http://localhost:" + a.cfg.Port}
	}

	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   allowedOrigins,
		AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-CSRF-Token", "Mcp-Session-Id", "MCP-Protocol-Version"},
		ExposedHeaders:   []string{"Link", "Mcp-Session-Id"},
		AllowCredentials: true,
		MaxAge:           300,
	}))

	routes.InitAPI(r, a.store, a.authService, a.quoteController, a.caController, a.setupController, a.deviceDownloadController, a.logsExportController, a.mcpHandler)
	routes.InitOAuth(r, a.oauthController)
	routes.InitDoH(r, a.dohController, a.cfg.Domain)
	routes.InitWeb(r, a.webController, a.authService)

	return r
}

// RunServe initializes the process lock, YAML store, admin Unix socket,
// lock-free DNS engine, and serves HTTP/HTTPS, DoH, DoT, and DoQ until signaled.
func RunServe(flags ServeFlags) error {
	// Resolve paths and acquire blkhole.lock BEFORE loading the store so an
	// offline CLI mutation (e.g. `user remove`) cannot race between store load
	// and lock acquisition and leave stale in-memory state.
	paths, err := store.ResolvePaths(flags.DataDir, flags.ConfigPath, flags.SocketPath, nil)
	if err != nil {
		return err
	}

	procLock, err := store.AcquireProcessLock(paths.LockPath)
	if err != nil {
		return err
	}
	defer func() { _ = procLock.Release() }()

	cfg, st, err := initRuntimeConfig(paths, flags)
	if err != nil {
		return err
	}

	log.Println("initializing blkhole ...")

	// Resolve block-page IPs, Root CA, and TLS configs before serving.
	cfg.BlockIPs = initBlockIPs(cfg)
	cfg.RootCA = servers.InitRootCA(cfg.Domain, cfg.Paths.TLSCADir)
	cfg.HTTPTLSConfig, cfg.DNSTLSConfig = servers.InitTLS(cfg.Domain, cfg.Paths.TLSACMEDir, cfg.RootCA)

	a, err := newApp(cfg, st)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Build initial immutable DNS snapshot from YAML configs and remote/local lists.
	if err := a.contentBlocker.Init(ctx); err != nil {
		return fmt.Errorf("failed to initialize content blocker: %w", err)
	}

	// Rebuild DNS snapshot whenever store mutations or fsnotify reloads occur.
	st.SetOnChange(func() {
		reloadCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := a.contentBlocker.Reload(reloadCtx); err != nil {
			log.Printf("DNS snapshot reload failed: %v", err)
		}
	})

	// Drop buffered query logs and delete logs/<user>/ atomically on user deletion/reset --all.
	st.SetOnUserDeleted(func(username string) {
		if err := a.queryLog.DeleteUserLogs(username); err != nil {
			log.Printf("querylog: delete logs for %q failed: %v", username, err)
		}
	})

	// Start non-blocking Parquet query log batching, periodic flushing, and daily compaction.
	// Use context.Background() rather than the signal context so Stop() performs the single
	// final drain AFTER g.Wait() finishes quiescing all DNS and HTTP servers.
	a.queryLog.Start(context.Background())

	// Start local admin Unix-socket IPC server (0600) now that blkhole.lock is held.
	ipcSrv := ipc.NewServer(ipc.ServerConfig{
		SocketPath: cfg.Paths.SocketPath,
		BaseURL:    cfg.BaseURL(),
		Mode:       cfg.Mode(),
		Domain:     cfg.Domain,
		Port:       cfg.Port,
	}, st)
	if err := ipcSrv.Start(); err != nil {
		return fmt.Errorf("failed to start admin socket: %w", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if closeErr := ipcSrv.Close(shutCtx); closeErr != nil {
			log.Printf("admin socket close error: %v", closeErr)
		}
	}()

	// Start directory watcher for config.yml, local lists, and external user edits.
	watcher, err := store.NewWatcher(st, store.DefaultWatchDebounce)
	if err != nil {
		log.Printf("watcher: disabled (%v)", err)
	} else {
		watcher.Start(ctx)
		defer func() { _ = watcher.Close() }()
	}

	// Support manual reload via SIGHUP (fallback for Docker single-file mounts).
	sighup := make(chan os.Signal, 1)
	signal.Notify(sighup, syscall.SIGHUP)
	defer signal.Stop(sighup)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-sighup:
				if err := st.ReloadConfig(); err != nil {
					log.Printf("SIGHUP reload failed: %v", err)
				}
			}
		}
	}()

	// Start background periodic remote blocklist refresh loop.
	a.contentBlocker.StartRefreshLoop(ctx)

	r := a.router()
	g, serverCtx := errgroup.WithContext(ctx)

	log.Println("supernova detected, collapsing star in progress ...")

	g.Go(func() error {
		err := servers.StartHTTP(serverCtx, r, cfg.Domain, cfg.Port, cfg.HTTPTLSConfig)
		if err != nil {
			log.Printf("http server error: %v", err)
		}
		return err
	})

	if cfg.DNSTLSConfig != nil {
		g.Go(func() error {
			err := servers.StartDoT(serverCtx, a.resolver, cfg.Domain, cfg.DNSTLSConfig)
			if err != nil {
				log.Printf("dot server error: %v", err)
			}
			return err
		})

		g.Go(func() error {
			err := servers.StartDoQ(serverCtx, a.resolver, cfg.Domain, cfg.DNSTLSConfig)
			if err != nil {
				log.Printf("doq server error: %v", err)
			}
			return err
		})
	}

	err = g.Wait()
	a.contentBlocker.Stop()
	a.queryLog.Stop()
	if err != nil && ctx.Err() == nil {
		return fmt.Errorf("server error: %w", err)
	}
	return nil
}

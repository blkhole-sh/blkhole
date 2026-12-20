// Package app wires blkhole's dependencies, HTTP router, and server lifecycle.
package app

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/blkhole-sh/blkhole/internal/cache"
	"github.com/blkhole-sh/blkhole/internal/controllers"
	schema "github.com/blkhole-sh/blkhole/internal/db"
	"github.com/blkhole-sh/blkhole/internal/middleware"
	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/blkhole-sh/blkhole/internal/routes"
	"github.com/blkhole-sh/blkhole/internal/servers"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/go-chi/jwtauth/v5"
	_ "github.com/mattn/go-sqlite3"
	"golang.org/x/sync/errgroup"
)

// App holds the wired application dependencies for a blkhole server instance.
type App struct {
	cfg      *Config
	webSubFS fs.FS
	devMode  string

	// Repos
	factors   repos.TwoFactorRepo
	users     repos.UserRepo
	devices   repos.DeviceRepo
	rules     repos.RuleRepo
	lists     repos.ListRepo
	schedules repos.ScheduleRepo
	domains   repos.DomainRepo
	queryLogs repos.QueryLogRepo
	settings  repos.SettingsRepo

	// Services
	contentBlocker services.ManagedContentBlocker
	resolver       services.MutableResolver
	cryptoService  services.CryptoService
	listService    services.ListService
	authService    services.AuthService
	queryLogBuffer *services.QueryLogBuffer
	tokenAuth      *jwtauth.JWTAuth

	// Caches
	statsCache  cache.StatsCache
	deviceCache cache.DeviceCache

	// Controllers
	deviceController       controllers.DeviceController
	userController         controllers.UserController
	dohController          controllers.DoHController
	listController         controllers.ListController
	mobileConfigController controllers.MobileConfigController
	caController           controllers.CAController
	scheduleController     controllers.ScheduleController
	quoteController        controllers.QuoteController
	authController         controllers.AuthController
	statsController        controllers.StatsController
	settingsController     controllers.SettingsController
	webController          controllers.WebController
	queryLogController     controllers.QueryLogController
}

func initDatabase() *sql.DB {
	dbPath := configPath("blkhole.db")
	os.MkdirAll(filepath.Dir(dbPath), 0o755)

	db, err := schema.Open(dbPath)
	if err != nil {
		log.Fatal(err)
	}

	err = schema.Init(db)
	if err != nil {
		log.Fatalf("failed to initialize schema: %v", err)
	}

	return db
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

func newApp(cfg *Config, db *sql.DB, webSubFS fs.FS, devMode string) *App {
	upstreamDNS, err := services.ValidateUpstreamDNS(cfg.UpstreamDNS)
	if err != nil {
		log.Fatalf("failed to initialize upstream dns server: %v", err)
	}

	a := &App{
		cfg:       cfg,
		webSubFS:  webSubFS,
		devMode:   devMode,
		devices:   repos.NewDeviceRepo(db),
		rules:     repos.NewRuleRepo(db),
		lists:     repos.NewListRepo(db),
		schedules: repos.NewScheduleRepo(db),
		users:     repos.NewUserRepo(db),
		factors:   repos.NewTwoFactorRepo(db),
		domains:   repos.NewDomainRepo(db),
		queryLogs: repos.NewQueryLogRepo(db),
		settings:  repos.NewSettingsRepo(db),
	}

	upstreamDNS, err = a.settings.GetUpstreamDNS(upstreamDNS)
	if err != nil {
		log.Fatalf("failed to load upstream dns setting: %v", err)
	}
	upstreamDNS, err = services.ValidateUpstreamDNS(upstreamDNS)
	if err != nil {
		log.Fatalf("invalid persisted upstream dns setting: %v", err)
	}

	a.deviceCache = cache.NewDeviceCache()
	a.statsCache = cache.NewStatsCache(a.deviceCache)

	a.contentBlocker = services.NewContentBlocker(a.devices, a.rules, a.schedules, a.domains, a.deviceCache)
	a.queryLogBuffer = services.NewQueryLogBuffer(a.queryLogs)
	a.resolver = services.NewResolver(a.contentBlocker, a.statsCache, a.deviceCache, upstreamDNS, a.queryLogBuffer, cfg.BlockIPs)
	a.cryptoService = services.NewCryptoService(cfg.Secret)
	a.listService = services.NewListService(a.lists, a.contentBlocker)
	a.tokenAuth = jwtauth.New("HS256", cfg.Secret, nil)
	a.authService = services.NewAuthService(a.users, a.schedules, a.cryptoService, a.tokenAuth, a.factors, cfg.Secret)

	// Production mode serves over HTTPS, so auth cookies must be Secure
	secureCookies := cfg.Domain != "" && cfg.Domain != "localhost"

	a.deviceController = controllers.NewDeviceController(cfg.Domain, a.devices, a.contentBlocker, a.schedules, a.cryptoService, a.authService)
	a.userController = controllers.NewUserController(a.users, a.contentBlocker, a.authService, a.cryptoService, secureCookies)
	a.dohController = controllers.NewDoHController(a.resolver)
	a.listController = controllers.NewListController(a.lists, a.listService, a.authService)
	a.mobileConfigController = controllers.NewMobileConfigController(cfg.Domain, a.devices, a.authService, cfg.RootCA)
	a.caController = controllers.NewCAController(cfg.RootCA)
	a.scheduleController = controllers.NewScheduleController(a.schedules, a.devices, a.lists, a.contentBlocker, a.authService)
	a.quoteController = controllers.NewQuoteController()
	a.authController = controllers.NewAuthController(a.authService, a.listService, secureCookies)
	a.statsController = controllers.NewStatsController(a.statsCache, a.devices, a.queryLogs, a.authService)
	a.settingsController = controllers.NewSettingsController(a.settings, a.resolver, a.authService)
	a.queryLogController = controllers.NewQueryLogController(a.queryLogs, a.authService)
	a.webController = controllers.NewWebController(webSubFS, buildRevision())

	return a
}

func (a *App) router() *chi.Mux {
	r := chi.NewRouter()

	// Intercept foreign hosts before logging so intercepted third-party paths,
	// query parameters, and cookies are never written to server logs.
	r.Use(middleware.BlockedHostRedirect(a.cfg.Domain))

	r.Use(chimw.Logger)
	r.Use(chimw.Recoverer)

	// Determine allowed origins based on mode
	var allowedOrigins []string
	if a.devMode == "true" {
		allowedOrigins = []string{"http://localhost:5173"}
	} else {
		if a.cfg.Domain != "" && a.cfg.Domain != "localhost" {
			allowedOrigins = []string{"https://" + a.cfg.Domain}
		} else if a.cfg.Port != "" {
			allowedOrigins = []string{"http://localhost:" + a.cfg.Port}
		}
	}

	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   allowedOrigins,
		AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-CSRF-Token"},
		ExposedHeaders:   []string{"Link"},
		AllowCredentials: true,
		MaxAge:           300, // Max cache time for preflight requests
	}))

	routes.InitAPI(r, a.authController, a.userController, a.deviceController, a.listController, a.scheduleController, a.statsController, a.quoteController, a.caController, a.mobileConfigController, a.settingsController, a.webController, a.queryLogController, a.tokenAuth)
	routes.InitWeb(r, a.webController, a.webSubFS, a.devMode)
	routes.InitDoH(r, a.dohController, a.cfg.Domain)

	return r
}

// Run parses configuration, initializes dependencies, and serves HTTP/HTTPS, DoT, and DoQ.
func Run(webSubFS fs.FS, devMode string) {
	cfg, err := initConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}

	log.Println("inizializing blkhole ...")

	// Resolve block-page IPs before initializing the DNS resolver
	cfg.BlockIPs = initBlockIPs(cfg)

	db := initDatabase()
	cfg.RootCA = servers.InitRootCA(cfg.Domain, configPath("ca"))
	a := newApp(cfg, db, webSubFS, devMode)

	// Initialize TLS configurations (for production mode with domain)
	cfg.HTTPTLSConfig, cfg.DNSTLSConfig = servers.InitTLS(cfg.Domain, configPath("certs"), cfg.RootCA)

	if err = a.contentBlocker.Init(); err != nil {
		log.Fatalf("failed to initialize content blocker: %v", err)
	}

	// Seed default lists and schedules for existing users in the background
	go func() {
		ids, err := a.users.FindAllIDs()
		if err != nil {
			log.Printf("failed to load user IDs for default seeding: %v", err)
			return
		}
		for _, id := range ids {
			if err := a.listService.SeedDefaults(id); err != nil {
				log.Printf("failed to seed default lists for user %d: %v", id, err)
			}
			if err := a.schedules.SeedDefaults(id); err != nil {
				log.Printf("failed to seed default schedule for user %d: %v", id, err)
			}
		}
		if len(ids) > 0 {
			if err := a.contentBlocker.Reload(); err != nil {
				log.Printf("failed to reload content blocker after default seeding: %v", err)
			}
		}
	}()

	a.statsCache.Start()

	// Prune query logs older than 90 days, repeating daily
	go func() {
		for {
			if err := a.queryLogs.DeleteOlderThan(90); err != nil {
				log.Printf("failed to prune old query logs: %v", err)
			}
			time.Sleep(24 * time.Hour)
		}
	}()

	r := a.router()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	a.queryLogBuffer.Start()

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

	// Stop cache retries and flush the last log transaction before closing SQLite.
	err = g.Wait()
	a.contentBlocker.Stop()
	a.queryLogBuffer.Stop()
	if closeErr := db.Close(); closeErr != nil {
		log.Printf("failed to close database: %v", closeErr)
	}
	if err != nil && ctx.Err() == nil {
		log.Fatalf("server error: %v", err)
	}
}

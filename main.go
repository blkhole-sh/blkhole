// Package main provides the blkhole server application.
package main

import (
	"context"
	"crypto/tls"
	"database/sql"
	"embed"
	"encoding/hex"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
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
	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
	"golang.org/x/sync/errgroup"

	_ "github.com/mattn/go-sqlite3"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/go-chi/jwtauth/v5"
)

var devMode = "false" // Set via ldflags

var pseudoVersionHash = regexp.MustCompile(`^v\d+\.\d+\.\d+.*[-.]\d{8}(?:\d{6})?-([0-9a-fA-F]+)(?:\+incompatible)?$`)

// Config defines the blkhole configuration
type Config struct {
	Domain        string
	Port          string
	UpstreamDNS   string
	Secret        []byte
	BlockIPs      services.BlockIPs
	HTTPTLSConfig *tls.Config
	DNSTLSConfig  *tls.Config
}

var (
	// Static file server
	//go:embed static
	webFS embed.FS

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
	scheduleController     controllers.ScheduleController
	quoteController        controllers.QuoteController
	authController         controllers.AuthController
	statsController        controllers.StatsController
	settingsController     controllers.SettingsController
	webController          controllers.WebController
	queryLogController     controllers.QueryLogController
)

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func initConfig() (*Config, error) {
	var cfg Config
	var secretHex string
	var blockIPv4 string
	var blockIPv6 string

	flag.StringVar(&cfg.Port, "p", envOrDefault("BLKHOLE_PORT", ""), "HTTP port (local mode only, mutually exclusive with -d)")
	flag.StringVar(&cfg.Domain, "d", envOrDefault("BLKHOLE_DOMAIN", "localhost"), "Domain for HTTPS with autocert (production mode, mutually exclusive with -p)")
	flag.StringVar(&cfg.UpstreamDNS, "u", envOrDefault("BLKHOLE_UPSTREAM_DNS", "9.9.9.9:53"), "Upstream DNS server")
	flag.StringVar(&secretHex, "s", envOrDefault("BLKHOLE_SECRET", ""), "Instance secret for sessions and authenticator keys (32–64 hex-encoded bytes)")
	flag.StringVar(&blockIPv4, "block-ipv4", envOrDefault("BLKHOLE_BLOCK_IPV4", ""), "IPv4 address returned for blocked DNS A queries")
	flag.StringVar(&blockIPv6, "block-ipv6", envOrDefault("BLKHOLE_BLOCK_IPV6", ""), "Optional IPv6 address returned for blocked DNS AAAA queries")

	flag.Parse()

	// Validate mode flags
	if cfg.Domain == "" && cfg.Port == "" {
		return nil, fmt.Errorf("either -p (local mode) or -d (production mode) is required")
	}
	if cfg.Port != "" && cfg.Domain != "" && cfg.Domain != "localhost" {
		return nil, fmt.Errorf("-p (local mode) and -d (production mode) are mutually exclusive")
	}

	// Validate common required flags
	var missing []string
	if cfg.UpstreamDNS == "" {
		missing = append(missing, "-u / BLKHOLE_UPSTREAM_DNS")
	}
	if secretHex == "" {
		missing = append(missing, "-s / BLKHOLE_SECRET")
	}

	if len(missing) > 0 {
		return nil, fmt.Errorf("missing required flags: %v", missing)
	}

	secret, err := decodeSecret(secretHex)
	if err != nil {
		return nil, err
	}
	cfg.Secret = secret

	blockIPs, err := services.ParseBlockIPs(blockIPv4, blockIPv6)
	if err != nil {
		return nil, err
	}
	cfg.BlockIPs = blockIPs
	return &cfg, nil
}

func initUpstreamDNS(addr string) (string, error) {
	return services.ValidateUpstreamDNS(addr)
}

// configPath resolves a path inside the blkhole config directory. It exits
// rather than falling back to a relative path, which would silently point at a
// different database or certificate cache depending on the working directory.
func configPath(elem ...string) string {
	configDir, err := os.UserConfigDir()
	if err != nil {
		log.Fatalf("failed to locate config directory: %v (set HOME or XDG_CONFIG_HOME)", err)
	}
	return filepath.Join(append([]string{configDir, "blkhole"}, elem...)...)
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

func decodeSecret(secretHex string) ([]byte, error) {
	secret, err := hex.DecodeString(secretHex)
	if err != nil {
		return nil, fmt.Errorf("-s / BLKHOLE_SECRET must be hex-encoded: %w", err)
	}
	if len(secret) < 32 || len(secret) > 64 {
		return nil, fmt.Errorf("-s / BLKHOLE_SECRET must decode to 32–64 bytes (got %d)", len(secret))
	}
	return secret, nil
}

func initRepos(db *sql.DB) {
	devices = repos.NewDeviceRepo(db)
	rules = repos.NewRuleRepo(db)
	lists = repos.NewListRepo(db)
	schedules = repos.NewScheduleRepo(db)
	users = repos.NewUserRepo(db)
	factors = repos.NewTwoFactorRepo(db)
	domains = repos.NewDomainRepo(db)
	queryLogs = repos.NewQueryLogRepo(db)
	settings = repos.NewSettingsRepo(db)
}

func initCaches() {
	deviceCache = cache.NewDeviceCache()
	statsCache = cache.NewStatsCache(deviceCache)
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

func initServices(secret []byte, upstreamDNS string, blockIPs services.BlockIPs) {
	contentBlocker = services.NewContentBlocker(devices, rules, schedules, domains, deviceCache)
	queryLogBuffer = services.NewQueryLogBuffer(queryLogs)
	resolver = services.NewResolver(contentBlocker, statsCache, deviceCache, upstreamDNS, queryLogBuffer, blockIPs)
	cryptoService = services.NewCryptoService(secret)
	listService = services.NewListService(lists, contentBlocker)

	tokenAuth = jwtauth.New("HS256", secret, nil)
	authService = services.NewAuthService(users, schedules, cryptoService, tokenAuth, factors, secret)
}

func initControllers(domain string) {
	// Production mode serves over HTTPS, so auth cookies must be Secure
	secureCookies := domain != "" && domain != "localhost"

	deviceController = controllers.NewDeviceController(domain, devices, contentBlocker, schedules, cryptoService, authService)
	userController = controllers.NewUserController(users, contentBlocker, authService, cryptoService, secureCookies)
	dohController = controllers.NewDoHController(resolver)
	listController = controllers.NewListController(lists, listService, authService)
	mobileConfigController = controllers.NewMobileConfigController(domain, devices, authService)
	scheduleController = controllers.NewScheduleController(schedules, devices, lists, contentBlocker, authService)
	quoteController = controllers.NewQuoteController()
	authController = controllers.NewAuthController(authService, listService, secureCookies)
	statsController = controllers.NewStatsController(statsCache, devices, queryLogs, authService)
	settingsController = controllers.NewSettingsController(settings, resolver, authService)
	queryLogController = controllers.NewQueryLogController(queryLogs, authService)
}

func initWeb() {
	// Initialize frontend controller with embedded assets
	webSubFS, err := fs.Sub(webFS, "static")
	if err != nil {
		log.Fatal(err)
	}
	webController = controllers.NewWebController(webSubFS, buildRevision())
}

// buildRevision reports the short VCS revision of the running binary. Empty
// when unavailable.
func buildRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return revisionFromBuildInfo(info)
}

func revisionFromBuildInfo(info *debug.BuildInfo) string {
	if revision := revisionFromSettings(info.Settings); revision != "" {
		return revision
	}
	return revisionFromModuleVersion(info.Main.Version)
}

func revisionFromSettings(settings []debug.BuildSetting) string {
	for _, s := range settings {
		if s.Key == "vcs.revision" {
			if len(s.Value) > 7 {
				return s.Value[:7]
			}
			return s.Value
		}
	}
	return ""
}

func revisionFromModuleVersion(version string) string {
	matches := pseudoVersionHash.FindStringSubmatch(version)
	if len(matches) != 2 {
		return ""
	}
	if len(matches[1]) > 7 {
		return matches[1][:7]
	}
	return matches[1]
}

// canonicalDomain lowercases a configured instance domain and strips any
// trailing root dot so it matches dotless client TLS SNIs (RFC 6066).
func canonicalDomain(domain string) string {
	return strings.TrimSuffix(strings.ToLower(domain), ".")
}

// instanceHostPolicy restricts autocert issuance to the instance root domain
// and single-level device subdomains (<device>.<domain>).
func instanceHostPolicy(domain string) autocert.HostPolicy {
	domain = canonicalDomain(domain)
	return func(_ context.Context, host string) error {
		host = strings.ToLower(host)
		if host == domain {
			return nil
		}
		suffix := "." + domain
		if strings.HasSuffix(host, suffix) {
			prefix := host[:len(host)-len(suffix)]
			if prefix != "" && !strings.Contains(prefix, ".") {
				return nil
			}
		}
		return fmt.Errorf("host %q not authorized for TLS certificate", host)
	}
}

// acmeHTTPHandler serves ACME HTTP-01 challenges directly, applies the foreign
// host 302/204 handling to plain-HTTP requests, and preserves autocert's
// default HTTP-to-HTTPS redirect for own hostnames.
func acmeHTTPHandler(m *autocert.Manager, domain string) http.Handler {
	return m.HTTPHandler(middleware.BlockedHostRedirect(domain)(m.HTTPHandler(nil)))
}

// isOwnDomainScope reports whether host belongs to the instance's own domain
// hierarchy so unauthorized subdomains are rejected by autocert instead of
// falling back to the private Root CA.
func isOwnDomainScope(host, domain string) bool {
	host = strings.ToLower(host)
	domain = canonicalDomain(domain)
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// isACMETLSALPN reports whether the TLS handshake is an ACME TLS-ALPN-01
// challenge, matching autocert's requirement that acme-tls/1 is the sole offer.
func isACMETLSALPN(hello *tls.ClientHelloInfo) bool {
	return len(hello.SupportedProtos) == 1 && hello.SupportedProtos[0] == acme.ALPNProto
}

// newHTTPGetCertificate dispatches instance hosts and ACME challenges to
// autocert and falls back to the private Root CA for third-party SNIs when
// available.
func newHTTPGetCertificate(
	domain string,
	autocertGetCert func(*tls.ClientHelloInfo) (*tls.Certificate, error),
	ca services.RootCAService,
) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	domain = canonicalDomain(domain)
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if ca == nil || isACMETLSALPN(hello) || isOwnDomainScope(hello.ServerName, domain) {
			return autocertGetCert(hello)
		}
		return ca.CertificateForHost(hello.ServerName)
	}
}

// wrapGetCertificateLogging logs TLS certificate lookups and errors per listener.
func wrapGetCertificateLogging(
	listener string,
	getCert func(*tls.ClientHelloInfo) (*tls.Certificate, error),
) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		remote := "unknown"
		if hello.Conn != nil && hello.Conn.RemoteAddr() != nil {
			remote = hello.Conn.RemoteAddr().String()
		}
		log.Printf("TLS (%s): GetCertificate called for domain: %s (remote: %s)", listener, hello.ServerName, remote)
		cert, err := getCert(hello)
		if err != nil {
			log.Printf("TLS (%s): GetCertificate error for %s (remote: %s): %v", listener, hello.ServerName, remote, err)
			return nil, err
		}
		log.Printf("TLS (%s): GetCertificate success for %s (remote: %s)", listener, hello.ServerName, remote)
		return cert, nil
	}
}

// splitTLSConfigs derives separate TLS configs from autocert's base config:
// HTTPS (:443) falls back to the private Root CA for third-party hosts, while
// DoT/DoQ (:853) remain strictly autocert-only.
func splitTLSConfigs(domain string, base *tls.Config, ca services.RootCAService) (*tls.Config, *tls.Config) {
	domain = canonicalDomain(domain)
	autocertGetCert := base.GetCertificate

	dnsTLS := base.Clone()
	dnsTLS.GetCertificate = wrapGetCertificateLogging("dns", autocertGetCert)

	httpTLS := base.Clone()
	httpTLS.GetCertificate = wrapGetCertificateLogging("https", newHTTPGetCertificate(domain, autocertGetCert, ca))

	return httpTLS, dnsTLS
}

func initTLS(domain string) (*tls.Config, *tls.Config) {
	domain = canonicalDomain(domain)
	// Only initialize TLS for production mode (when domain is set and not localhost)
	if domain == "" || domain == "localhost" {
		return nil, nil
	}

	certDir := configPath("certs")
	caDir := configPath("ca")
	log.Printf("TLS: using certificate cache directory: %s", certDir)
	log.Printf("TLS: using Root CA directory: %s", caDir)
	log.Printf("TLS: allowing root domain and single-level subdomains for: %s", domain)

	// Keep autocert HTTPS, DoT, and DoQ available even if private CA init fails.
	ca, err := services.NewRootCAService(caDir)
	if err != nil {
		log.Printf("TLS: Root CA initialization failed, third-party TLS signing disabled: %v", err)
	}

	m := &autocert.Manager{
		Cache:      autocert.DirCache(certDir),
		Prompt:     autocert.AcceptTOS,
		HostPolicy: instanceHostPolicy(domain),
	}

	// Start ACME HTTP Challenge server on :80 for Let's Encrypt certificate verification
	go func() {
		log.Println("starting acme http server on :80")
		if err := servers.NewHTTPServer(":80", acmeHTTPHandler(m, domain)).ListenAndServe(); err != nil {
			log.Printf("acme http server error: %v", err)
		}
	}()

	return splitTLSConfigs(domain, m.TLSConfig(), ca)
}

func initDependencies(cfg *Config, db *sql.DB) {
	upstreamDNS, err := initUpstreamDNS(cfg.UpstreamDNS)
	if err != nil {
		log.Fatalf("failed to initialize upstream dns server: %v", err)
	}

	initRepos(db)
	upstreamDNS, err = settings.GetUpstreamDNS(upstreamDNS)
	if err != nil {
		log.Fatalf("failed to load upstream dns setting: %v", err)
	}
	upstreamDNS, err = initUpstreamDNS(upstreamDNS)
	if err != nil {
		log.Fatalf("invalid persisted upstream dns setting: %v", err)
	}
	initCaches()
	initServices(cfg.Secret, upstreamDNS, cfg.BlockIPs)
	initControllers(cfg.Domain)
	initWeb()
}

func initRouter(cfg *Config) *chi.Mux {
	// Create a new router using chi
	r := chi.NewRouter()

	// Intercept foreign hosts before logging so intercepted third-party paths,
	// query parameters, and cookies are never written to server logs.
	r.Use(middleware.BlockedHostRedirect(cfg.Domain))

	// Add some middleware for better logging and recovery
	r.Use(chimw.Logger)
	r.Use(chimw.Recoverer)

	// Determine allowed origins based on mode
	var allowedOrigins []string
	if devMode == "true" {
		allowedOrigins = []string{"http://localhost:5173"}
	} else {
		if cfg.Domain != "" && cfg.Domain != "localhost" {
			allowedOrigins = []string{"https://" + cfg.Domain}
		} else if cfg.Port != "" {
			allowedOrigins = []string{"http://localhost:" + cfg.Port}
		}
	}

	// Configure CORS
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   allowedOrigins,
		AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "X-CSRF-Token"},
		ExposedHeaders:   []string{"Link"},
		AllowCredentials: true,
		MaxAge:           300, // Max cache time for preflight requests
	}))

	// Initialize routes
	routes.InitAPI(r, authController, userController, deviceController, listController, scheduleController, statsController, quoteController, mobileConfigController, settingsController, webController, queryLogController, tokenAuth)
	routes.InitWeb(r, webController, &webFS, devMode)
	routes.InitDoH(r, dohController, cfg.Domain)

	return r
}

func main() {
	// Initialize config
	cfg, err := initConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}

	log.Println("inizializing blkhole ...")

	// Resolve block-page IPs before initializing the DNS resolver
	cfg.BlockIPs = initBlockIPs(cfg)

	// Initialize dependencies
	db := initDatabase()
	initDependencies(cfg, db)

	// Initialize TLS configurations (for production mode with domain)
	cfg.HTTPTLSConfig, cfg.DNSTLSConfig = initTLS(cfg.Domain)

	// Initialize content blocker
	if err = contentBlocker.Init(); err != nil {
		log.Fatalf("failed to initialize content blocker: %v", err)
	}

	// Seed default lists and schedules for existing users in the background
	go func() {
		ids, err := users.FindAllIDs()
		if err != nil {
			log.Printf("failed to load user IDs for default seeding: %v", err)
			return
		}
		for _, id := range ids {
			if err := listService.SeedDefaults(id); err != nil {
				log.Printf("failed to seed default lists for user %d: %v", id, err)
			}
			if err := schedules.SeedDefaults(id); err != nil {
				log.Printf("failed to seed default schedule for user %d: %v", id, err)
			}
		}
		if len(ids) > 0 {
			if err := contentBlocker.Reload(); err != nil {
				log.Printf("failed to reload content blocker after default seeding: %v", err)
			}
		}
	}()

	// Start background tasks
	statsCache.Start()

	// Prune query logs older than 90 days, repeating daily
	go func() {
		for {
			if err := queryLogs.DeleteOlderThan(90); err != nil {
				log.Printf("failed to prune old query logs: %v", err)
			}
			time.Sleep(24 * time.Hour)
		}
	}()

	// Initialize HTTP router
	r := initRouter(cfg)

	// Initialize context for graceful shutdown
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	queryLogBuffer.Start()

	// Initialize error group
	g, serverCtx := errgroup.WithContext(ctx)

	log.Println("supernova detected, collapsing star in progress ...")

	// Start servers
	g.Go(func() error {
		err := servers.StartHTTP(serverCtx, r, cfg.Domain, cfg.Port, cfg.HTTPTLSConfig)
		if err != nil {
			log.Printf("http server error: %v", err)
		}
		return err
	})

	if cfg.DNSTLSConfig != nil {
		g.Go(func() error {
			err := servers.StartDoT(serverCtx, resolver, cfg.Domain, cfg.DNSTLSConfig)
			if err != nil {
				log.Printf("dot server error: %v", err)
			}

			return err
		})

		g.Go(func() error {
			err := servers.StartDoQ(serverCtx, resolver, cfg.Domain, cfg.DNSTLSConfig)
			if err != nil {
				log.Printf("doq server error: %v", err)
			}

			return err
		})
	}

	// Stop cache retries and flush the last log transaction before closing SQLite.
	err = g.Wait()
	contentBlocker.Stop()
	queryLogBuffer.Stop()
	if closeErr := db.Close(); closeErr != nil {
		log.Printf("failed to close database: %v", closeErr)
	}
	if err != nil && ctx.Err() == nil {
		log.Fatalf("server error: %v", err)
	}
}

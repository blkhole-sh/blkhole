// Package cli implements blkhole's idiomatic admin CLI subcommands
// (serve, status, config validate|reload, user|u new|list|remove|reset).
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/blkhole-sh/blkhole/internal/app"
	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/ipc"
	"github.com/blkhole-sh/blkhole/internal/store"
)

// ServeFunc launches the blkhole server for `blkhole serve`.
type ServeFunc func(flags app.ServeFlags) error

// Runner executes blkhole CLI invocations with injectable I/O and env lookup for tests.
type Runner struct {
	Stdout    io.Writer
	Stderr    io.Writer
	LookupEnv func(string) (string, bool)
	Serve     ServeFunc
}

type globalFlags struct {
	dataDir    string
	configPath string
	socketPath string
}

// Execute parses args (os.Args[1:]) and runs the selected subcommand.
func (r *Runner) Execute(ctx context.Context, args []string) error {
	if r.Stdout == nil {
		r.Stdout = os.Stdout
	}
	if r.Stderr == nil {
		r.Stderr = os.Stderr
	}
	if r.LookupEnv == nil {
		r.LookupEnv = os.LookupEnv
	}

	// Extract global path flags anywhere in the leading args before dispatching subcommands.
	g, rest, err := extractGlobalFlags(args)
	if err != nil {
		return err
	}
	if len(rest) == 0 || isHelpArg(rest[0]) {
		r.printRootUsage()
		return nil
	}

	cmd := rest[0]
	subArgs := rest[1:]

	switch cmd {
	case "serve":
		return r.runServe(g, subArgs)
	case "status":
		return r.runStatus(ctx, g, subArgs)
	case "reload":
		// Top-level shorthand alias for `blkhole config reload`.
		return r.runConfigReload(ctx, g, subArgs)
	case "config":
		return r.runConfig(ctx, g, subArgs)
	case "user", "u":
		return r.runUser(ctx, g, subArgs)
	default:
		r.printRootUsage()
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func (r *Runner) runServe(g globalFlags, args []string) error {
	if len(args) > 0 && isHelpArg(args[0]) {
		fmt.Fprint(r.Stdout, serveUsage)
		return nil
	}
	if r.Serve == nil {
		return errors.New("serve handler not configured")
	}

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(r.Stderr)

	f := app.ServeFlags{
		DataDir:    g.dataDir,
		ConfigPath: g.configPath,
		SocketPath: g.socketPath,
	}
	fs.StringVar(&f.DataDir, "data-dir", f.DataDir, "Data directory")
	fs.StringVar(&f.ConfigPath, "config", f.ConfigPath, "Explicit path to config.yml")
	fs.StringVar(&f.SocketPath, "socket", f.SocketPath, "Admin Unix socket path")
	fs.StringVar(&f.Domain, "d", "", "Standalone HTTPS/DoT/DoQ domain")
	fs.StringVar(&f.Domain, "domain", "", "Standalone HTTPS/DoT/DoQ domain")
	fs.StringVar(&f.Port, "p", "", "Plain HTTP port")
	fs.StringVar(&f.Port, "port", "", "Plain HTTP port")
	fs.StringVar(&f.Upstream, "u", "", "Upstream DNS server (host:port)")
	fs.StringVar(&f.Upstream, "upstream", "", "Upstream DNS server (host:port)")
	fs.StringVar(&f.BlockIPv4, "block-ipv4", "", "IPv4 returned for blocked A queries")
	fs.StringVar(&f.BlockIPv6, "block-ipv6", "", "IPv6 returned for blocked AAAA queries")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments for serve: %v", fs.Args())
	}
	return r.Serve(f)
}

func (r *Runner) runStatus(ctx context.Context, g globalFlags, args []string) error {
	if len(args) > 0 && isHelpArg(args[0]) {
		fmt.Fprintln(r.Stdout, "Usage: blkhole status")
		return nil
	}
	paths, err := store.ResolvePaths(g.dataDir, g.configPath, g.socketPath, r.LookupEnv)
	if err != nil {
		return err
	}

	st, err := ipc.NewClient(paths.SocketPath).Status(ctx)
	if err != nil {
		return err
	}

	// Render a concise, aligned summary of the running server.
	fmt.Fprintf(r.Stdout, "Status:         running (%s)\n", st.Mode)
	if st.Domain != "" {
		fmt.Fprintf(r.Stdout, "Domain:         %s\n", st.Domain)
	}
	if st.Port != "" {
		fmt.Fprintf(r.Stdout, "Port:           %s\n", st.Port)
	}
	fmt.Fprintf(r.Stdout, "Upstream:       %s\n", st.Upstream)
	fmt.Fprintf(r.Stdout, "Users:          %d\n", st.Users)
	fmt.Fprintf(r.Stdout, "Devices:        %d\n", st.Devices)
	fmt.Fprintf(r.Stdout, "Global lists:   %d\n", st.GlobalLists)
	fmt.Fprintf(r.Stdout, "Active invites: %d\n", st.ActiveInvites)
	fmt.Fprintf(r.Stdout, "Uptime:         %s\n", (time.Duration(st.UptimeSeconds) * time.Second).String())
	if !st.LastReload.IsZero() {
		fmt.Fprintf(r.Stdout, "Last reload:    %s\n", st.LastReload.Format(time.RFC3339))
	}
	return nil
}

func (r *Runner) runConfig(ctx context.Context, g globalFlags, args []string) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		fmt.Fprint(r.Stdout, configUsage)
		return nil
	}
	switch args[0] {
	case "validate":
		return r.runConfigValidate(g, args[1:])
	case "reload":
		return r.runConfigReload(ctx, g, args[1:])
	default:
		fmt.Fprint(r.Stderr, configUsage)
		return fmt.Errorf("unknown config subcommand %q", args[0])
	}
}

// runConfigValidate performs offline validation of config.yml and all users/*.yml files.
func (r *Runner) runConfigValidate(g globalFlags, args []string) error {
	if len(args) > 0 && isHelpArg(args[0]) {
		fmt.Fprintln(r.Stdout, "Usage: blkhole config validate")
		return nil
	}
	paths, err := store.ResolvePaths(g.dataDir, g.configPath, g.socketPath, r.LookupEnv)
	if err != nil {
		return err
	}

	// 1. Parse and validate global config.yml (or default config if file does not exist yet).
	var global *config.GlobalConfig
	data, err := os.ReadFile(paths.ConfigPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("read %s: %w", paths.ConfigPath, err)
		}
		global = config.DefaultGlobalConfig()
	} else {
		global, err = config.ParseGlobalConfig(data)
		if err != nil {
			return fmt.Errorf("%s: %w", paths.ConfigPath, err)
		}
	}
	if err := global.Settings.ApplyEnvOverrides(r.LookupEnv); err != nil {
		return err
	}
	if err := config.ValidateGlobalConfig(global); err != nil {
		return fmt.Errorf("%s: %w", paths.ConfigPath, err)
	}

	// 2. Validate every users/<name>.yml file against the loaded global config.
	userCount := 0
	entries, err := os.ReadDir(paths.UsersDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read %s: %w", paths.UsersDir, err)
	}
	for _, de := range entries {
		name := de.Name()
		if de.IsDir() || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".auth.yml") || !strings.HasSuffix(name, ".yml") {
			continue
		}
		username := strings.TrimSuffix(name, ".yml")
		if err := config.ValidateUsername(username); err != nil {
			return fmt.Errorf("users/%s: %w", name, err)
		}
		uData, err := os.ReadFile(filepath.Join(paths.UsersDir, name))
		if err != nil {
			return fmt.Errorf("read users/%s: %w", name, err)
		}
		uCfg, err := config.ParseUserConfig(uData)
		if err != nil {
			return fmt.Errorf("users/%s: %w", name, err)
		}
		if err := config.ValidateUserConfig(uCfg, global); err != nil {
			return fmt.Errorf("users/%s: %w", name, err)
		}
		userCount++
	}

	fmt.Fprintf(r.Stdout, "Config valid (%d global lists, %d users).\n", len(global.Lists), userCount)
	return nil
}

func (r *Runner) runConfigReload(ctx context.Context, g globalFlags, args []string) error {
	if len(args) > 0 && isHelpArg(args[0]) {
		fmt.Fprintln(r.Stdout, "Usage: blkhole config reload")
		return nil
	}
	paths, err := store.ResolvePaths(g.dataDir, g.configPath, g.socketPath, r.LookupEnv)
	if err != nil {
		return err
	}
	if err := ipc.NewClient(paths.SocketPath).ReloadConfig(ctx); err != nil {
		return err
	}
	fmt.Fprintln(r.Stdout, "Configuration reloaded.")
	return nil
}

func (r *Runner) runUser(ctx context.Context, g globalFlags, args []string) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		fmt.Fprint(r.Stdout, userUsage)
		return nil
	}
	switch args[0] {
	case "new", "invite":
		return r.runUserNew(ctx, g, args[1:])
	case "list", "ls":
		return r.runUserList(ctx, g, args[1:])
	case "remove", "rm":
		return r.runUserRemove(ctx, g, args[1:])
	case "reset":
		return r.runUserReset(ctx, g, args[1:])
	default:
		fmt.Fprint(r.Stderr, userUsage)
		return fmt.Errorf("unknown user subcommand %q", args[0])
	}
}

func (r *Runner) runUserNew(ctx context.Context, g globalFlags, args []string) error {
	if len(args) > 0 && isHelpArg(args[0]) {
		fmt.Fprintln(r.Stdout, "Usage: blkhole user new [username] [--ttl 24h] [--qr]")
		return nil
	}

	// Reorder flags before positional args so both `u new ari --qr` and `u new --qr ari` work.
	reordered := reorderFlagsFirst(args, map[string]bool{"ttl": true})
	fs := flag.NewFlagSet("user new", flag.ContinueOnError)
	fs.SetOutput(r.Stderr)
	var (
		ttlStr string
		showQR bool
	)
	fs.StringVar(&ttlStr, "ttl", "", "Invite lifetime (e.g. 24h)")
	fs.BoolVar(&showQR, "qr", false, "Render invite URL as a terminal QR code")
	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 1 {
		return fmt.Errorf("expected at most one username argument, got %d", fs.NArg())
	}

	username := ""
	if fs.NArg() == 1 {
		username = fs.Arg(0)
	}
	ttlSec, err := parseInviteTTLSeconds(ttlStr)
	if err != nil {
		return err
	}

	paths, err := store.ResolvePaths(g.dataDir, g.configPath, g.socketPath, r.LookupEnv)
	if err != nil {
		return err
	}

	resp, err := ipc.NewClient(paths.SocketPath).CreateInvite(ctx, ipc.InviteRequest{
		Mode:       store.InviteNew,
		Username:   username,
		TTLSeconds: ttlSec,
	})
	if err != nil {
		if errors.Is(err, ipc.ErrServerNotRunning) {
			return fmt.Errorf("%w: start `blkhole serve` before creating invites (invites live in RAM)", err)
		}
		return err
	}
	return r.printInviteOutput(resp, showQR)
}

func (r *Runner) runUserList(ctx context.Context, g globalFlags, args []string) error {
	if len(args) > 0 && isHelpArg(args[0]) {
		fmt.Fprintln(r.Stdout, "Usage: blkhole user list")
		return nil
	}
	paths, err := store.ResolvePaths(g.dataDir, g.configPath, g.socketPath, r.LookupEnv)
	if err != nil {
		return err
	}

	// Prefer querying the running server via admin.sock (includes active RAM invites).
	resp, err := ipc.NewClient(paths.SocketPath).ListUsers(ctx)
	if err != nil {
		if !errors.Is(err, ipc.ErrServerNotRunning) {
			return err
		}
		// Offline fallback: acquire blkhole.lock so we never race with a starting server.
		lock, lockErr := store.AcquireProcessLock(paths.LockPath)
		if lockErr != nil {
			return fmt.Errorf("admin socket unreachable and process lock held: %w", lockErr)
		}
		defer func() { _ = lock.Release() }()

		st, openErr := store.Open(paths, store.Options{LookupEnv: r.LookupEnv})
		if openErr != nil {
			return openErr
		}
		resp = &ipc.UsersResponse{Users: st.ListUsers()}
	}

	if len(resp.Users) == 0 {
		fmt.Fprintln(r.Stdout, "No users registered.")
	} else {
		fmt.Fprintln(r.Stdout, "USERNAME\tDEVICES\tPASSKEYS\tLOGGING")
		for _, u := range resp.Users {
			fmt.Fprintf(r.Stdout, "%s\t%d\t%d\t%t\n", u.Username, u.Devices, u.Passkeys, u.Logging)
		}
	}
	if len(resp.Invites) > 0 {
		fmt.Fprintln(r.Stdout, "\nACTIVE INVITES")
		for _, inv := range resp.Invites {
			target := inv.Username
			if target == "" {
				target = "<open>"
			}
			fmt.Fprintf(r.Stdout, "%s\t%s\t%s\texpires %s\n", inv.Hash, inv.Mode, target, inv.ExpiresAt.Format(time.RFC3339))
		}
	}
	return nil
}

func (r *Runner) runUserRemove(ctx context.Context, g globalFlags, args []string) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		fmt.Fprintln(r.Stdout, "Usage: blkhole user remove <username>")
		return nil
	}
	if len(args) != 1 {
		return fmt.Errorf("expected exactly one username, got %d arguments", len(args))
	}
	username := args[0]

	paths, err := store.ResolvePaths(g.dataDir, g.configPath, g.socketPath, r.LookupEnv)
	if err != nil {
		return err
	}

	// Prefer deleting live via admin.sock so the DNS snapshot updates immediately.
	err = ipc.NewClient(paths.SocketPath).DeleteUser(ctx, username)
	if err != nil {
		if !errors.Is(err, ipc.ErrServerNotRunning) {
			return err
		}
		// Offline fallback: require exclusive blkhole.lock before touching disk.
		lock, lockErr := store.AcquireProcessLock(paths.LockPath)
		if lockErr != nil {
			return fmt.Errorf("admin socket unreachable and process lock held: %w", lockErr)
		}
		defer func() { _ = lock.Release() }()

		st, openErr := store.Open(paths, store.Options{LookupEnv: r.LookupEnv})
		if openErr != nil {
			return openErr
		}
		if delErr := st.DeleteUser(username); delErr != nil {
			return delErr
		}
	}

	fmt.Fprintf(r.Stdout, "Removed user %q.\n", username)
	return nil
}

func (r *Runner) runUserReset(ctx context.Context, g globalFlags, args []string) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		fmt.Fprintln(r.Stdout, "Usage: blkhole user reset <username> --auth | --all [--ttl 24h] [--qr]")
		return nil
	}

	reordered := reorderFlagsFirst(args, map[string]bool{"ttl": true})
	fs := flag.NewFlagSet("user reset", flag.ContinueOnError)
	fs.SetOutput(r.Stderr)
	var (
		resetAuth bool
		resetAll  bool
		ttlStr    string
		showQR    bool
	)
	fs.BoolVar(&resetAuth, "auth", false, "Reset passkeys and MCP token (keeps devices and rules)")
	fs.BoolVar(&resetAll, "all", false, "Reset entire user (config, auth, and logs)")
	fs.StringVar(&ttlStr, "ttl", "", "Recovery/invite link lifetime (e.g. 24h)")
	fs.BoolVar(&showQR, "qr", false, "Render link as a terminal QR code")
	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("expected exactly one username")
	}
	if resetAuth == resetAll {
		return fmt.Errorf("specify exactly one of --auth or --all")
	}

	mode := store.InviteResetAuth
	if resetAll {
		mode = store.InviteResetAll
	}
	ttlSec, err := parseInviteTTLSeconds(ttlStr)
	if err != nil {
		return err
	}

	paths, err := store.ResolvePaths(g.dataDir, g.configPath, g.socketPath, r.LookupEnv)
	if err != nil {
		return err
	}

	resp, err := ipc.NewClient(paths.SocketPath).CreateInvite(ctx, ipc.InviteRequest{
		Mode:       mode,
		Username:   fs.Arg(0),
		TTLSeconds: ttlSec,
	})
	if err != nil {
		if errors.Is(err, ipc.ErrServerNotRunning) {
			return fmt.Errorf("%w: start `blkhole serve` before resetting users (recovery links live in RAM)", err)
		}
		return err
	}
	return r.printInviteOutput(resp, showQR)
}

// printInviteOutput displays the invite/recovery URL, short hash, expiry, and optional QR code.
func (r *Runner) printInviteOutput(resp *ipc.InviteResponse, showQR bool) error {
	if resp.Username != "" {
		fmt.Fprintf(r.Stdout, "User:    %s\n", resp.Username)
	}
	fmt.Fprintf(r.Stdout, "Mode:    %s\n", resp.Mode)
	fmt.Fprintf(r.Stdout, "Link:    %s\n", resp.URL)
	fmt.Fprintf(r.Stdout, "Hash:    %s\n", resp.Hash)
	fmt.Fprintf(r.Stdout, "Expires: %s\n", resp.ExpiresAt.Format(time.RFC3339))

	if showQR {
		qr, err := RenderTerminalQR(resp.URL)
		if err != nil {
			return fmt.Errorf("render qr code: %w", err)
		}
		fmt.Fprintf(r.Stdout, "\n%s", qr)
	}
	return nil
}

// extractGlobalFlags strips --data-dir, --config, and --socket anywhere in args
// while preserving the remaining subcommand and its flags in original order.
func extractGlobalFlags(args []string) (globalFlags, []string, error) {
	var (
		g    globalFlags
		rest []string
	)
	for i := 0; i < len(args); i++ {
		a := args[i]
		// Stop inspecting after "--" terminator.
		if a == "--" {
			rest = append(rest, args[i:]...)
			break
		}

		// Match --flag=value or --flag value for the three global path flags.
		if name, val, hasEq := splitLongFlag(a); isGlobalFlag(name) {
			if !hasEq {
				if i+1 >= len(args) {
					return g, nil, fmt.Errorf("flag --%s requires a value", name)
				}
				i++
				val = args[i]
			}
			switch name {
			case "data-dir":
				g.dataDir = val
			case "config":
				g.configPath = val
			case "socket":
				g.socketPath = val
			}
			continue
		}
		rest = append(rest, a)
	}
	return g, rest, nil
}

// splitLongFlag parses "--name" or "--name=val" (and "-name") into its bare flag name and optional value.
func splitLongFlag(arg string) (name, val string, hasEq bool) {
	if !strings.HasPrefix(arg, "-") || arg == "-" {
		return "", "", false
	}
	trimmed := strings.TrimLeft(arg, "-")
	if n, v, ok := strings.Cut(trimmed, "="); ok {
		return n, v, true
	}
	return trimmed, "", false
}

// isGlobalFlag reports whether name is one of the path flags accepted across all subcommands.
func isGlobalFlag(name string) bool {
	return name == "data-dir" || name == "config" || name == "socket"
}

// parseInviteTTLSeconds validates an optional --ttl flag and converts it to
// whole seconds. Positive durations below 1s are rejected rather than truncated
// to 0 (which the server interprets as "use default invite TTL").
func parseInviteTTLSeconds(raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid --ttl %q", raw)
	}
	if d < time.Second {
		return 0, fmt.Errorf("invalid --ttl %q: must be at least 1s", raw)
	}
	return int64(d / time.Second), nil
}

// reorderFlagsFirst moves flag tokens ahead of positional arguments so Go's stdlib
// flag.FlagSet accepts idiomatic forms like `blkhole u new ari --qr`.
func reorderFlagsFirst(args []string, valueFlags map[string]bool) []string {
	var flags, positionals []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			// Preserve the "--" terminator so downstream flag.FlagSet treats all
			// following dash-prefixed tokens strictly as positional arguments.
			positionals = append(positionals, "--")
			positionals = append(positionals, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			name, _, hasEq := splitLongFlag(a)
			if !hasEq && valueFlags[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		positionals = append(positionals, a)
	}
	return slices.Concat(flags, positionals)
}

func isHelpArg(arg string) bool {
	return arg == "-h" || arg == "--help" || arg == "help"
}

func (r *Runner) printRootUsage() {
	fmt.Fprint(r.Stdout, rootUsage)
}

const rootUsage = `blkhole - self-hosted encrypted DNS blocker

Usage:
  blkhole [--data-dir <dir>] [--config <file>] [--socket <path>] <command> [args]

Commands:
  serve                   Start the DNS, HTTPS, and admin IPC server
  status                  Show running server status
  config validate         Validate config.yml and users/*.yml offline
  config reload           Reload config.yml in the running server (alias: reload)
  user (alias: u)         Manage users and invites (new, list, remove, reset)
`

const serveUsage = `Usage: blkhole serve [flags]

Flags:
  -d, --domain <domain>   Standalone HTTPS/DoT/DoQ mode
  -p, --port <port>       Plain HTTP mode (mutually exclusive with -d)
  -u, --upstream <addr>   Upstream DNS server (host:port)
      --block-ipv4 <ip>   IPv4 returned for blocked A queries
      --block-ipv6 <ip>   IPv6 returned for blocked AAAA queries
      --data-dir <dir>    Data directory (default ~/.config/blkhole)
      --config <file>     Explicit config.yml path
      --socket <path>     Admin Unix socket path
`

const configUsage = `Usage: blkhole config <subcommand>

Subcommands:
  validate                Validate config.yml and users/*.yml offline
  reload                  Reload config.yml in the running server
`

const userUsage = `Usage: blkhole user <subcommand> [args]   (alias: u)

Subcommands:
  new [username] [--ttl 24h] [--qr]       Create a single-use invite link (alias: invite)
  list                                    List users and active invites (alias: ls)
  remove <username>                       Delete user config, auth, and logs (alias: rm)
  reset <username> --auth | --all [--qr]  Reset credentials or full account and issue a link
`

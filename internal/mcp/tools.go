package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/querylog"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/store"
	"github.com/google/jsonschema-go/jsonschema"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	qrcode "github.com/skip2/go-qrcode"
)

// registerTools attaches all 13 surgical, non-destructive tools to srv.
// Destructive or security-critical actions (remove_device, delete_logs,
// set_logging, delete_account, passkeys, token rotation) are intentionally
// excluded from MCP and remain human-only in the Web Setup UI.
func (rt *runtime) registerTools(srv *sdkmcp.Server) {
	// Read & Diagnose tools (3).
	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name:        "get_config",
		Description: "Return the authenticated user's configuration (timezone, logging, devices, lists, baseline, schedules), inherited admin lists and baseline, and server capabilities.",
	}, rt.handleGetConfig)

	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name:        "get_device_setup",
		Description: "Return DNS setup endpoints (DoH, DoT, DoQ, Root CA), OS-specific instructions, and (for macOS/iOS) 5-minute Apple .mobileconfig download and QR links plus an image/png QR code.",
	}, rt.handleGetDeviceSetup)

	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name:        "check_domain",
		Description: "Evaluate a domain live against the active DNS snapshot for all user devices or one specific device, reporting blocked/allowed status and the exact winning rule source.",
	}, rt.handleCheckDomain)

	// Reversible mutation tools (7).
	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name:        "set_timezone",
		Description: "Update the user's IANA timezone (e.g. Europe/Berlin, America/New_York, UTC) used for schedules and log statistics.",
	}, rt.handleSetTimezone)

	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name:        "add_device",
		Description: "Add a new device (macos, ios, android, linux, windows, other), generate its DNS hash, update the live DNS snapshot, and immediately return full setup instructions and Apple QR code.",
	}, rt.handleAddDevice)

	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name:        "set_list",
		Description: "Create or replace a custom user blocklist using an HTTPS source URL and/or inline block/allow domain rules. Local file paths are not allowed.",
	}, rt.handleSetList)

	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name:        "delete_list",
		Description: "Delete a custom user list. Fails if the list is still referenced by baseline or any schedule.",
	}, rt.handleDeleteList)

	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name:        "set_baseline",
		Description: "Set the user's baseline list names (pass lists=[] to disable baseline blocking, or inherit=true to clear the override and live-inherit config.yml baseline).",
	}, rt.handleSetBaseline)

	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name:        "set_schedule",
		Description: "Create or replace a time-based blocking schedule targeting specific devices or \"all\".",
		InputSchema: setScheduleSchema(),
	}, rt.handleSetSchedule)

	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name:        "delete_schedule",
		Description: "Delete a named time-based blocking schedule.",
	}, rt.handleDeleteSchedule)

	// Read-only log & analytics tools (3).
	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name:        "get_logs",
		Description: "Query the user's DNS query logs in Pure Go with optional filters (device, domain substring, blocked, from, to, limit up to 500), ordered newest-first.",
	}, rt.handleGetLogs)

	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name:        "get_stats",
		Description: "Aggregate the user's DNS query counts by domain, device, hour, or day (using the user's timezone for hour/day buckets).",
	}, rt.handleGetStats)

	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name:        "query_logs",
		Description: "Execute a read-only SELECT or WITH SQL query against the user's Parquet logs view logs(ts, device, domain, blocked) inside a sandboxed duckdb subprocess (capped at 500 rows).",
	}, rt.handleQueryLogs)
}

// ---- Tool 1: get_config ----

type emptyInput struct{}

type adminListView struct {
	Type   string `json:"type"` // "remote", "local", or "inline"
	Source string `json:"source,omitempty"`
}

type scheduleView struct {
	Enabled bool              `json:"enabled"`
	Devices any               `json:"devices"` // "all" or []string
	Lists   []string          `json:"lists"`
	When    map[string]string `json:"when"`
}

type userConfigView struct {
	Timezone          string                    `json:"timezone"`
	Logging           bool                      `json:"logging"`
	Devices           map[string]config.OS      `json:"devices"`
	Lists             map[string]config.ListDef `json:"lists"`
	BaselineInherited bool                      `json:"baseline_inherited"`
	Baseline          []string                  `json:"baseline"`
	EffectiveBaseline []string                  `json:"effective_baseline"`
	Schedules         map[string]scheduleView   `json:"schedules"`
}

type serverCapabilitiesView struct {
	Domain           string `json:"domain"`
	BaseURL          string `json:"base_url"`
	DuckDBAvailable  bool   `json:"duckdb_available"`
	LogRetentionDays int    `json:"log_retention_days"`
	LogsExportURL    string `json:"logs_export_url"`
}

type getConfigOutput struct {
	Username      string                   `json:"username"`
	Config        userConfigView           `json:"config"`
	AdminLists    map[string]adminListView `json:"admin_lists"`
	AdminBaseline []string                 `json:"admin_baseline"`
	Capabilities  serverCapabilitiesView   `json:"capabilities"`
}

func (rt *runtime) handleGetConfig(ctx context.Context, _ *sdkmcp.CallToolRequest, _ emptyInput) (*sdkmcp.CallToolResult, getConfigOutput, error) {
	username, err := requireUsername(ctx)
	if err != nil {
		return nil, getConfigOutput{}, err
	}

	userCfg, _, err := rt.store.GetUser(username)
	if err != nil {
		return nil, getConfigOutput{}, err
	}
	globalCfg := rt.store.GlobalConfig()

	// Summarize admin lists without exposing internal host filesystem paths.
	adminLists := make(map[string]adminListView, len(globalCfg.Lists))
	for name, def := range globalCfg.Lists {
		view := adminListView{Type: "inline"}
		if def.Source != "" {
			if strings.HasPrefix(def.Source, "https://") {
				view.Type = "remote"
				view.Source = def.Source
			} else {
				view.Type = "local"
			}
		}
		adminLists[name] = view
	}

	// Render schedules cleanly with "all" or []string device targets.
	schedules := make(map[string]scheduleView, len(userCfg.Schedules))
	for name, s := range userCfg.Schedules {
		var devs any = s.Devices.Names
		if s.Devices.All {
			devs = "all"
		}
		schedules[name] = scheduleView{
			Enabled: s.IsEnabled(),
			Devices: devs,
			Lists:   s.Lists,
			When:    s.When,
		}
	}

	devices := userCfg.Devices
	if devices == nil {
		devices = map[string]config.OS{}
	}
	lists := userCfg.Lists
	if lists == nil {
		lists = map[string]config.ListDef{}
	}

	inherited := userCfg.Baseline == nil
	var explicitBaseline []string
	if userCfg.Baseline != nil {
		explicitBaseline = slices.Clone(*userCfg.Baseline)
	}
	effectiveBaseline := config.EffectiveBaseline(globalCfg, userCfg)
	if effectiveBaseline == nil {
		effectiveBaseline = []string{}
	}

	duckAvail := false
	if rt.logs != nil {
		duckAvail = rt.logs.DuckDBAvailable()
	}

	out := getConfigOutput{
		Username: username,
		Config: userConfigView{
			Timezone:          userCfg.Settings.EffectiveTimezone(),
			Logging:           userCfg.Settings.LoggingEnabled(),
			Devices:           devices,
			Lists:             lists,
			BaselineInherited: inherited,
			Baseline:          explicitBaseline,
			EffectiveBaseline: effectiveBaseline,
			Schedules:         schedules,
		},
		AdminLists:    adminLists,
		AdminBaseline: slices.Clone(globalCfg.Baseline),
		Capabilities: serverCapabilitiesView{
			Domain:           rt.cfg.Domain,
			BaseURL:          rt.cfg.BaseURL,
			DuckDBAvailable:  duckAvail,
			LogRetentionDays: globalCfg.Settings.EffectiveLogRetentionDays(),
			LogsExportURL:    rt.externalURL("/api/logs/export"),
		},
	}
	return nil, out, nil
}

// ---- Tool 2: get_device_setup ----

type getDeviceSetupInput struct {
	Name string `json:"name" jsonschema:"Device name configured in your blkhole account"`
}

type deviceSetupOutput struct {
	Device           string    `json:"device"`
	OS               config.OS `json:"os"`
	DoHURL           string    `json:"doh_url"`
	DoTHost          string    `json:"dot_host,omitempty"`
	DoQHost          string    `json:"doq_host,omitempty"`
	RootCAURL        string    `json:"root_ca_url,omitempty"`
	ProfileURL       string    `json:"profile_url,omitempty"`
	QRURL            string    `json:"qr_url,omitempty"`
	ExpiresInSeconds int       `json:"expires_in_seconds,omitempty"`
	Instructions     []string  `json:"instructions"`
}

func (rt *runtime) handleGetDeviceSetup(ctx context.Context, _ *sdkmcp.CallToolRequest, in getDeviceSetupInput) (*sdkmcp.CallToolResult, deviceSetupOutput, error) {
	username, err := requireUsername(ctx)
	if err != nil {
		return nil, deviceSetupOutput{}, err
	}
	return rt.buildDeviceSetupResult(username, strings.TrimSpace(in.Name))
}

// buildDeviceSetupResult constructs the JSON setup details and, for Apple OSes,
// issues a 5-minute RAM download token plus an MCP image/png QR content block.
func (rt *runtime) buildDeviceSetupResult(username, deviceName string) (*sdkmcp.CallToolResult, deviceSetupOutput, error) {
	if deviceName == "" {
		return nil, deviceSetupOutput{}, errors.New("device name is required")
	}

	userCfg, userAuth, err := rt.store.GetUser(username)
	if err != nil {
		return nil, deviceSetupOutput{}, err
	}
	osVal, exists := userCfg.Devices[deviceName]
	if !exists {
		return nil, deviceSetupOutput{}, fmt.Errorf("device %q not found", deviceName)
	}
	devHash := userAuth.Devices[deviceName]
	if devHash == "" {
		return nil, deviceSetupOutput{}, fmt.Errorf("device %q has no endpoint hash", deviceName)
	}

	httpsMode := rt.hasPublicHTTPSDomain()
	out := deviceSetupOutput{
		Device: deviceName,
		OS:     osVal,
		DoHURL: rt.deviceDoHURL(devHash),
	}
	if httpsMode {
		dotHost := fmt.Sprintf("%s.%s:853", devHash, strings.TrimSuffix(rt.effectiveDomain(), "."))
		out.DoTHost = dotHost
		out.DoQHost = dotHost
		out.RootCAURL = rt.externalURL("/api/ca.cer")
	}

	var qrPNG []byte
	// Issue temporary 5-minute Apple .mobileconfig download + QR links only when
	// standalone HTTPS mode is active (matching DeviceDownloadController).
	if (osVal == config.OSMacOS || osVal == config.OSIOS) && httpsMode {
		dl, err := rt.store.CreateDownloadToken(username, deviceName, store.DefaultDownloadTokenTTL)
		if err != nil {
			return nil, deviceSetupOutput{}, fmt.Errorf("create device profile link: %w", err)
		}
		out.ProfileURL = rt.externalURL("/d/" + dl.Token)
		out.QRURL = rt.externalURL("/d/" + dl.Token + "/qr")
		out.ExpiresInSeconds = int(store.DefaultDownloadTokenTTL.Seconds())

		if pngBytes, err := qrcode.Encode(out.ProfileURL, qrcode.Medium, 256); err == nil {
			qrPNG = pngBytes
		}
	}

	out.Instructions = deviceSetupInstructions(osVal, out)

	// Return structured text JSON alongside a crisp PNG QR image block for Apple devices.
	// Never include ASCII QR art in text content.
	textBytes, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return nil, deviceSetupOutput{}, err
	}
	contents := []sdkmcp.Content{
		&sdkmcp.TextContent{Text: string(textBytes)},
	}
	if len(qrPNG) > 0 {
		contents = append(contents, &sdkmcp.ImageContent{
			MIMEType: "image/png",
			Data:     qrPNG,
		})
	}
	return &sdkmcp.CallToolResult{Content: contents}, out, nil
}

// ---- Tool 3: check_domain ----

type checkDomainInput struct {
	Domain string `json:"domain" jsonschema:"Domain name to check (e.g. doubleclick.net)"`
	Device string `json:"device,omitempty" jsonschema:"Optional device name to check; omit to evaluate all your devices"`
}

type checkDomainOutput struct {
	Domain  string                       `json:"domain"`
	Results []services.DomainCheckResult `json:"results"`
}

func (rt *runtime) handleCheckDomain(ctx context.Context, _ *sdkmcp.CallToolRequest, in checkDomainInput) (*sdkmcp.CallToolResult, checkDomainOutput, error) {
	username, err := requireUsername(ctx)
	if err != nil {
		return nil, checkDomainOutput{}, err
	}
	if rt.blocker == nil {
		return nil, checkDomainOutput{}, errors.New("content blocker is unavailable")
	}
	results, err := rt.blocker.CheckDomain(username, strings.TrimSpace(in.Domain), strings.TrimSpace(in.Device))
	if err != nil {
		return nil, checkDomainOutput{}, err
	}
	return nil, checkDomainOutput{
		Domain:  strings.TrimSpace(in.Domain),
		Results: results,
	}, nil
}

// ---- Tool 4: set_timezone ----

type setTimezoneInput struct {
	Timezone string `json:"timezone" jsonschema:"IANA timezone identifier (e.g. Europe/Berlin, America/New_York, UTC)"`
}

type setTimezoneOutput struct {
	Timezone string `json:"timezone"`
}

func (rt *runtime) handleSetTimezone(ctx context.Context, _ *sdkmcp.CallToolRequest, in setTimezoneInput) (*sdkmcp.CallToolResult, setTimezoneOutput, error) {
	username, err := requireUsername(ctx)
	if err != nil {
		return nil, setTimezoneOutput{}, err
	}
	tz := strings.TrimSpace(in.Timezone)
	if tz == "" {
		return nil, setTimezoneOutput{}, errors.New("timezone is required")
	}
	if err := rt.store.UpdateUserConfig(username, func(cfg *config.UserConfig) error {
		cfg.Settings.Timezone = tz
		return nil
	}); err != nil {
		return nil, setTimezoneOutput{}, err
	}
	return nil, setTimezoneOutput{Timezone: tz}, nil
}

// ---- Tool 5: add_device ----

type addDeviceInput struct {
	Name string `json:"name" jsonschema:"Unique device name (lowercase alphanumeric and hyphens, 1-32 chars, starting with a letter or digit; cannot be \"all\")"`
	OS   string `json:"os" jsonschema:"Operating system: macos, ios, android, linux, windows, or other"`
}

func (rt *runtime) handleAddDevice(ctx context.Context, _ *sdkmcp.CallToolRequest, in addDeviceInput) (*sdkmcp.CallToolResult, deviceSetupOutput, error) {
	username, err := requireUsername(ctx)
	if err != nil {
		return nil, deviceSetupOutput{}, err
	}
	name := strings.TrimSpace(in.Name)
	osVal := config.OS(strings.ToLower(strings.TrimSpace(in.OS)))
	if _, err := rt.store.AddDevice(username, name, osVal); err != nil {
		return nil, deviceSetupOutput{}, err
	}
	return rt.buildDeviceSetupResult(username, name)
}

// ---- Tool 6: set_list ----

type setListInput struct {
	Name   string   `json:"name" jsonschema:"Custom list name (lowercase alphanumeric and hyphens, 1-63 chars, starting with a letter or digit)"`
	Source string   `json:"source,omitempty" jsonschema:"Optional HTTPS URL to a remote blocklist (local file paths are rejected)"`
	Block  []string `json:"block,omitempty" jsonschema:"Optional inline domains to block"`
	Allow  []string `json:"allow,omitempty" jsonschema:"Optional inline domains to allow (overrides blocks)"`
}

type setListOutput struct {
	Name string         `json:"name"`
	List config.ListDef `json:"list"`
}

func (rt *runtime) handleSetList(ctx context.Context, _ *sdkmcp.CallToolRequest, in setListInput) (*sdkmcp.CallToolResult, setListOutput, error) {
	username, err := requireUsername(ctx)
	if err != nil {
		return nil, setListOutput{}, err
	}
	name := strings.TrimSpace(in.Name)
	if err := config.ValidateListName(name); err != nil {
		return nil, setListOutput{}, err
	}

	source := strings.TrimSpace(in.Source)
	if source != "" {
		// Enforce HTTPS-only public URLs (rejecting local file paths and private/loopback hosts).
		if err := services.ValidateRemoteListURL(source); err != nil {
			return nil, setListOutput{}, err
		}
	}

	def := config.ListDef{
		Source: source,
		Block:  slices.Clone(in.Block),
		Allow:  slices.Clone(in.Allow),
	}

	if err := rt.store.UpdateUserConfig(username, func(cfg *config.UserConfig) error {
		if cfg.Lists == nil {
			cfg.Lists = make(map[string]config.ListDef)
		}
		cfg.Lists[name] = def
		return nil
	}); err != nil {
		return nil, setListOutput{}, err
	}

	return nil, setListOutput{Name: name, List: def}, nil
}

// ---- Tool 7: delete_list ----

type deleteListInput struct {
	Name string `json:"name" jsonschema:"Name of the custom user list to delete"`
}

type deleteListOutput struct {
	Deleted string `json:"deleted"`
}

func (rt *runtime) handleDeleteList(ctx context.Context, _ *sdkmcp.CallToolRequest, in deleteListInput) (*sdkmcp.CallToolResult, deleteListOutput, error) {
	username, err := requireUsername(ctx)
	if err != nil {
		return nil, deleteListOutput{}, err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, deleteListOutput{}, errors.New("list name is required")
	}

	if err := rt.store.UpdateUserConfig(username, func(cfg *config.UserConfig) error {
		if _, exists := cfg.Lists[name]; !exists {
			return fmt.Errorf("user list %q not found", name)
		}
		// Reject deletion while referenced by baseline or any schedule so rules never silently break.
		if cfg.Baseline != nil && slices.Contains(*cfg.Baseline, name) {
			return fmt.Errorf("cannot delete list %q: still referenced by baseline (update baseline first)", name)
		}
		for schedName, sched := range cfg.Schedules {
			if slices.Contains(sched.Lists, name) {
				return fmt.Errorf("cannot delete list %q: still referenced by schedule %q (update or delete the schedule first)", name, schedName)
			}
		}
		delete(cfg.Lists, name)
		return nil
	}); err != nil {
		return nil, deleteListOutput{}, err
	}

	return nil, deleteListOutput{Deleted: name}, nil
}

// ---- Tool 8: set_baseline ----

type setBaselineInput struct {
	Lists   []string `json:"lists,omitempty" jsonschema:"Ordered list names for your always-on baseline (pass [] to disable baseline blocking)"`
	Inherit bool     `json:"inherit,omitempty" jsonschema:"Set true to clear your custom baseline override and live-inherit config.yml baseline"`
}

type setBaselineOutput struct {
	Inherited         bool     `json:"inherited"`
	Baseline          []string `json:"baseline"`
	EffectiveBaseline []string `json:"effective_baseline"`
}

func (rt *runtime) handleSetBaseline(ctx context.Context, _ *sdkmcp.CallToolRequest, in setBaselineInput) (*sdkmcp.CallToolResult, setBaselineOutput, error) {
	username, err := requireUsername(ctx)
	if err != nil {
		return nil, setBaselineOutput{}, err
	}
	if in.Inherit && len(in.Lists) > 0 {
		return nil, setBaselineOutput{}, errors.New("cannot specify both inherit=true and non-empty lists")
	}
	if !in.Inherit && in.Lists == nil {
		return nil, setBaselineOutput{}, errors.New("specify lists (use [] to disable baseline) or inherit=true")
	}

	if err := rt.store.UpdateUserConfig(username, func(cfg *config.UserConfig) error {
		if in.Inherit {
			cfg.Baseline = nil
			return nil
		}
		copied := make([]string, len(in.Lists))
		copy(copied, in.Lists)
		cfg.Baseline = &copied
		return nil
	}); err != nil {
		return nil, setBaselineOutput{}, err
	}

	userCfg, _, err := rt.store.GetUser(username)
	if err != nil {
		return nil, setBaselineOutput{}, err
	}
	globalCfg := rt.store.GlobalConfig()
	eff := config.EffectiveBaseline(globalCfg, userCfg)
	if eff == nil {
		eff = []string{}
	}

	var explicit []string
	if userCfg.Baseline != nil {
		explicit = slices.Clone(*userCfg.Baseline)
	}
	return nil, setBaselineOutput{
		Inherited:         userCfg.Baseline == nil,
		Baseline:          explicit,
		EffectiveBaseline: eff,
	}, nil
}

// ---- Tool 9: set_schedule ----

type setScheduleInput struct {
	Name    string            `json:"name"`
	Devices any               `json:"devices"`
	Lists   []string          `json:"lists"`
	When    map[string]string `json:"when"`
	Enabled *bool             `json:"enabled,omitempty"`
}

type setScheduleOutput struct {
	Name     string       `json:"name"`
	Schedule scheduleView `json:"schedule"`
}

// setScheduleSchema builds the JSON Schema for set_schedule so devices accepts
// either the literal string "all" or an array of device names.
func setScheduleSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:     "object",
		Required: []string{"name", "devices", "lists", "when"},
		Properties: map[string]*jsonschema.Schema{
			"name": {
				Type:        "string",
				Description: "Schedule name (lowercase alphanumeric and hyphens, 1-63 chars, starting with a letter or digit)",
			},
			"devices": {
				Description: `Target devices: either "all" or an array of device names`,
				AnyOf: []*jsonschema.Schema{
					{Type: "string", Enum: []any{"all"}},
					{Type: "array", Items: &jsonschema.Schema{Type: "string"}, MinItems: ptrInt(1)},
				},
			},
			"lists": {
				Type:        "array",
				Description: "List names to enforce when this schedule is active",
				Items:       &jsonschema.Schema{Type: "string"},
				MinItems:    ptrInt(1),
			},
			"when": {
				Type:                 "object",
				Description:          `Map of day specs ("daily", "weekdays", "weekend", "mon".."sun") to HH:MM-HH:MM time ranges (supports comma-separated ranges and overnight spans like "22:00-07:00")`,
				AdditionalProperties: &jsonschema.Schema{Type: "string"},
			},
			"enabled": {
				Type:        "boolean",
				Description: "Whether the schedule is active (defaults to true)",
			},
		},
	}
}

func (rt *runtime) handleSetSchedule(ctx context.Context, _ *sdkmcp.CallToolRequest, in setScheduleInput) (*sdkmcp.CallToolResult, setScheduleOutput, error) {
	username, err := requireUsername(ctx)
	if err != nil {
		return nil, setScheduleOutput{}, err
	}
	name := strings.TrimSpace(in.Name)
	if err := config.ValidateScheduleName(name); err != nil {
		return nil, setScheduleOutput{}, err
	}

	targets, err := parseDeviceTargetsArg(in.Devices)
	if err != nil {
		return nil, setScheduleOutput{}, err
	}

	sched := config.ScheduleDef{
		Enabled: in.Enabled,
		Devices: targets,
		Lists:   slices.Clone(in.Lists),
		When:    in.When,
	}

	if err := rt.store.UpdateUserConfig(username, func(cfg *config.UserConfig) error {
		if cfg.Schedules == nil {
			cfg.Schedules = make(map[string]config.ScheduleDef)
		}
		cfg.Schedules[name] = sched
		return nil
	}); err != nil {
		return nil, setScheduleOutput{}, err
	}

	var devsOut any = sched.Devices.Names
	if sched.Devices.All {
		devsOut = "all"
	}
	return nil, setScheduleOutput{
		Name: name,
		Schedule: scheduleView{
			Enabled: sched.IsEnabled(),
			Devices: devsOut,
			Lists:   sched.Lists,
			When:    sched.When,
		},
	}, nil
}

// ---- Tool 10: delete_schedule ----

type deleteScheduleInput struct {
	Name string `json:"name" jsonschema:"Name of the schedule to delete"`
}

type deleteScheduleOutput struct {
	Deleted string `json:"deleted"`
}

func (rt *runtime) handleDeleteSchedule(ctx context.Context, _ *sdkmcp.CallToolRequest, in deleteScheduleInput) (*sdkmcp.CallToolResult, deleteScheduleOutput, error) {
	username, err := requireUsername(ctx)
	if err != nil {
		return nil, deleteScheduleOutput{}, err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, deleteScheduleOutput{}, errors.New("schedule name is required")
	}

	if err := rt.store.UpdateUserConfig(username, func(cfg *config.UserConfig) error {
		if _, exists := cfg.Schedules[name]; !exists {
			return fmt.Errorf("schedule %q not found", name)
		}
		delete(cfg.Schedules, name)
		return nil
	}); err != nil {
		return nil, deleteScheduleOutput{}, err
	}

	return nil, deleteScheduleOutput{Deleted: name}, nil
}

// ---- Tool 11: get_logs ----

type getLogsInput struct {
	Device  string `json:"device,omitempty" jsonschema:"Optional exact device name filter"`
	Domain  string `json:"domain,omitempty" jsonschema:"Optional case-insensitive domain substring filter"`
	Blocked *bool  `json:"blocked,omitempty" jsonschema:"Optional filter: true for blocked only, false for allowed only"`
	From    string `json:"from,omitempty" jsonschema:"Optional start time (RFC3339, YYYY-MM-DD, or Unix seconds)"`
	To      string `json:"to,omitempty" jsonschema:"Optional end time (RFC3339, YYYY-MM-DD, or Unix seconds)"`
	Limit   int    `json:"limit,omitempty" jsonschema:"Maximum entries to return (default 100, max 500)"`
}

type getLogsOutput struct {
	Count   int              `json:"count"`
	Entries []querylog.Entry `json:"entries"`
}

func (rt *runtime) handleGetLogs(ctx context.Context, _ *sdkmcp.CallToolRequest, in getLogsInput) (*sdkmcp.CallToolResult, getLogsOutput, error) {
	username, err := requireUsername(ctx)
	if err != nil {
		return nil, getLogsOutput{}, err
	}
	if rt.logs == nil {
		return nil, getLogsOutput{}, errors.New("query logs are unavailable")
	}

	from, err := parseMCPTime(in.From, false)
	if err != nil {
		return nil, getLogsOutput{}, fmt.Errorf("invalid from: %w", err)
	}
	to, err := parseMCPTime(in.To, true)
	if err != nil {
		return nil, getLogsOutput{}, fmt.Errorf("invalid to: %w", err)
	}

	entries, err := rt.logs.GetLogs(username, querylog.LogFilter{
		Device:  in.Device,
		Domain:  in.Domain,
		Blocked: in.Blocked,
		From:    from,
		To:      to,
		Limit:   in.Limit,
	})
	if err != nil {
		return nil, getLogsOutput{}, err
	}
	return nil, getLogsOutput{Count: len(entries), Entries: entries}, nil
}

// ---- Tool 12: get_stats ----

type getStatsInput struct {
	GroupBy     string `json:"group_by" jsonschema:"Grouping dimension: domain, device, hour, or day"`
	Device      string `json:"device,omitempty" jsonschema:"Optional exact device name filter"`
	From        string `json:"from,omitempty" jsonschema:"Optional start time (RFC3339, YYYY-MM-DD, or Unix seconds)"`
	To          string `json:"to,omitempty" jsonschema:"Optional end time (RFC3339, YYYY-MM-DD, or Unix seconds)"`
	BlockedOnly bool   `json:"blocked_only,omitempty" jsonschema:"Count only blocked DNS queries"`
	Limit       int    `json:"limit,omitempty" jsonschema:"Maximum buckets to return (default 50, max 500)"`
}

func (rt *runtime) handleGetStats(ctx context.Context, _ *sdkmcp.CallToolRequest, in getStatsInput) (*sdkmcp.CallToolResult, *querylog.StatsResult, error) {
	username, err := requireUsername(ctx)
	if err != nil {
		return nil, nil, err
	}
	if rt.logs == nil {
		return nil, nil, errors.New("query logs are unavailable")
	}

	from, err := parseMCPTime(in.From, false)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid from: %w", err)
	}
	to, err := parseMCPTime(in.To, true)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid to: %w", err)
	}

	res, err := rt.logs.GetStats(username, querylog.StatsOptions{
		GroupBy:     in.GroupBy,
		Device:      in.Device,
		From:        from,
		To:          to,
		BlockedOnly: in.BlockedOnly,
		Limit:       in.Limit,
	})
	if err != nil {
		return nil, nil, err
	}
	return nil, res, nil
}

// ---- Tool 13: query_logs ----

type queryLogsInput struct {
	SQL string `json:"sql" jsonschema:"Single read-only SELECT or WITH SQL query against the logs(ts, device, domain, blocked) view"`
}

func (rt *runtime) handleQueryLogs(ctx context.Context, _ *sdkmcp.CallToolRequest, in queryLogsInput) (*sdkmcp.CallToolResult, *querylog.SQLResult, error) {
	username, err := requireUsername(ctx)
	if err != nil {
		return nil, nil, err
	}
	if rt.logs == nil {
		return nil, nil, errors.New("query logs are unavailable")
	}

	res, err := rt.logs.QuerySQL(ctx, username, in.SQL)
	if err != nil {
		return nil, nil, err
	}
	return nil, res, nil
}

// ---- Shared Helpers ----

// requireUsername enforces that the request context carries a Bearer-authenticated user.
func requireUsername(ctx context.Context) (string, error) {
	username, ok := authenticatedUsername(ctx)
	if !ok {
		return "", errors.New("unauthorized")
	}
	return username, nil
}

// effectiveDomain returns the configured domain or "localhost" in local HTTP mode.
func (rt *runtime) effectiveDomain() string {
	if rt.cfg.Domain != "" {
		return rt.cfg.Domain
	}
	return "localhost"
}

// externalURL joins BaseURL and a leading-slash path.
func (rt *runtime) externalURL(path string) string {
	if rt.cfg.BaseURL == "" {
		return path
	}
	return rt.cfg.BaseURL + path
}

// hasPublicHTTPSDomain reports whether the server is configured in standalone
// HTTPS/DoT/DoQ mode with a public domain (not port mode or localhost).
func (rt *runtime) hasPublicHTTPSDomain() bool {
	domain := strings.TrimSpace(rt.cfg.Domain)
	if strings.TrimSpace(rt.cfg.Port) != "" || domain == "" {
		return false
	}
	return !strings.EqualFold(strings.TrimSuffix(domain, "."), "localhost")
}

// deviceDoHURL builds the per-device DNS-over-HTTPS endpoint URL, matching the
// actual HTTP/HTTPS listener selected by StartHTTP.
func (rt *runtime) deviceDoHURL(deviceHash string) string {
	domain := strings.TrimSuffix(rt.effectiveDomain(), ".")
	if rt.cfg.Port != "" {
		return fmt.Sprintf("http://%s.%s:%s/dns-query", deviceHash, domain, rt.cfg.Port)
	}
	if !rt.hasPublicHTTPSDomain() {
		return fmt.Sprintf("http://%s.%s/dns-query", deviceHash, domain)
	}
	return fmt.Sprintf("https://%s.%s/dns-query", deviceHash, domain)
}

// deviceSetupInstructions returns concise, actionable OS-specific setup steps
// tailored to whether standalone HTTPS/DoT/DoQ or local HTTP-only mode is active.
func deviceSetupInstructions(osVal config.OS, out deviceSetupOutput) []string {
	switch osVal {
	case config.OSIOS:
		if out.ProfileURL == "" {
			return []string{
				"Apple .mobileconfig profiles and QR links require standalone HTTPS mode (-d <domain>).",
				fmt.Sprintf("For local development testing, the HTTP DoH endpoint is: %s", out.DoHURL),
			}
		}
		return []string{
			fmt.Sprintf("Scan the QR code or open %s (valid for 5 minutes) in Safari on iOS.", out.ProfileURL),
			fmt.Sprintf("Or open %s on another screen to scan with the iOS camera.", out.QRURL),
			"Go to Settings -> General -> VPN & Device Management to install the blkhole profile.",
			"To display HTTPS block pages cleanly, enable the blkhole Root CA under Settings -> General -> About -> Certificate Trust Settings.",
		}
	case config.OSMacOS:
		if out.ProfileURL == "" {
			return []string{
				"Apple .mobileconfig profiles require standalone HTTPS mode (-d <domain>).",
				fmt.Sprintf("For local development testing, the HTTP DoH endpoint is: %s", out.DoHURL),
			}
		}
		return []string{
			fmt.Sprintf("Download and open %s (valid for 5 minutes) on macOS.", out.ProfileURL),
			"Go to System Settings -> Privacy & Security -> Profiles and install the blkhole profile.",
			"Trust the installed blkhole Root CA in Keychain Access if you want HTTPS block pages instead of browser TLS warnings.",
		}
	case config.OSAndroid:
		if out.DoTHost == "" {
			return []string{
				"Android Private DNS (DoT on port 853) requires standalone HTTPS mode (-d <domain>).",
				fmt.Sprintf("For local development testing, use a DoH-capable browser or client with: %s", out.DoHURL),
			}
		}
		return []string{
			"Open Settings -> Network & internet -> Private DNS.",
			fmt.Sprintf("Select Private DNS provider hostname and enter: %s", strings.TrimSuffix(out.DoTHost, ":853")),
			fmt.Sprintf("Optional for HTTPS block pages: download and install the Root CA from %s.", out.RootCAURL),
		}
	case config.OSWindows:
		steps := []string{
			fmt.Sprintf("Configure DNS-over-HTTPS in Windows Network Settings or your browser using: %s", out.DoHURL),
		}
		if out.RootCAURL != "" {
			steps = append(steps, fmt.Sprintf("Optional for HTTPS block pages: download and trust the Root CA from %s.", out.RootCAURL))
		}
		return steps
	case config.OSLinux:
		if out.DoTHost == "" {
			return []string{
				fmt.Sprintf("Configure your browser or DNS client with the local DoH endpoint: %s (DoT/DoQ require standalone HTTPS mode -d <domain>).", out.DoHURL),
			}
		}
		return []string{
			fmt.Sprintf("Configure systemd-resolved or your browser/DNS client with DoH (%s) or DoT/DoQ (%s).", out.DoHURL, out.DoTHost),
			fmt.Sprintf("Optional for HTTPS block pages: download and trust the Root CA from %s.", out.RootCAURL),
		}
	default:
		if out.DoTHost == "" {
			return []string{
				fmt.Sprintf("Configure your DNS client with the local DoH endpoint: %s (DoT/DoQ require standalone HTTPS mode -d <domain>).", out.DoHURL),
			}
		}
		return []string{
			fmt.Sprintf("Configure DNS-over-HTTPS (%s) or DNS-over-TLS/QUIC (%s).", out.DoHURL, out.DoTHost),
			fmt.Sprintf("Optional Root CA certificate: %s.", out.RootCAURL),
		}
	}
}

// parseDeviceTargetsArg converts the flexible "all" | []string MCP argument into config.DeviceTargets.
func parseDeviceTargetsArg(v any) (config.DeviceTargets, error) {
	switch val := v.(type) {
	case string:
		if strings.EqualFold(strings.TrimSpace(val), "all") {
			return config.DeviceTargets{All: true}, nil
		}
		return config.DeviceTargets{}, fmt.Errorf(`devices must be "all" or a list of device names, got %q`, val)
	case []any:
		names := make([]string, 0, len(val))
		for _, item := range val {
			s, ok := item.(string)
			if !ok {
				return config.DeviceTargets{}, errors.New("devices array must contain strings")
			}
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			names = append(names, s)
		}
		if len(names) == 1 && strings.EqualFold(names[0], "all") {
			return config.DeviceTargets{All: true}, nil
		}
		return config.DeviceTargets{Names: names}, nil
	case []string:
		if len(val) == 1 && strings.EqualFold(strings.TrimSpace(val[0]), "all") {
			return config.DeviceTargets{All: true}, nil
		}
		return config.DeviceTargets{Names: slices.Clone(val)}, nil
	default:
		return config.DeviceTargets{}, errors.New(`devices must be "all" or a list of device names`)
	}
}

// parseMCPTime parses optional RFC3339, YYYY-MM-DD, or Unix seconds strings.
func parseMCPTime(raw string, endOfDay bool) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		utc := t.UTC()
		return &utc, nil
	}
	if d, err := time.Parse("2006-01-02", raw); err == nil {
		utc := d.UTC()
		if endOfDay {
			utc = utc.Add(24*time.Hour - time.Second)
		}
		return &utc, nil
	}
	if sec, err := strconv.ParseInt(raw, 10, 64); err == nil {
		utc := time.Unix(sec, 0).UTC()
		return &utc, nil
	}
	return nil, errors.New("expected RFC3339, YYYY-MM-DD, or Unix seconds")
}

// ptrInt returns a pointer to n for JSON Schema MinItems fields.
func ptrInt(n int) *int { return &n }

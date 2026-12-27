package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/blkhole-sh/blkhole/internal/config"
	"github.com/blkhole-sh/blkhole/internal/querylog"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/store"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// bearerRoundTripper injects an Authorization: Bearer header onto every MCP HTTP request.
type bearerRoundTripper struct {
	base  http.RoundTripper
	token string
}

func (b *bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if b.token != "" {
		clone.Header.Set("Authorization", "Bearer "+b.token)
	}
	return b.base.RoundTrip(clone)
}

// mcpTestEnv bundles a live Store, ContentBlocker, QueryLog Engine, and HTTP test server.
type mcpTestEnv struct {
	store   *store.Store
	blocker services.ManagedContentBlocker
	logs    *querylog.Engine
	server  *httptest.Server
	ariTok  string
	bobTok  string
}

func newMCPTestEnv(t *testing.T) *mcpTestEnv {
	t.Helper()
	dataDir := t.TempDir()
	paths, err := store.ResolvePaths(dataDir, "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.ListsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localListPath := filepath.Join(paths.ListsDir, "local-secret.hosts")
	if err := os.WriteFile(localListPath, []byte("0.0.0.0 local-blocked.example\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Write a self-contained config.yml (no external network fetches needed in unit tests).
	cfgYAML := `settings:
  domain: blkhole.example
  log_retention_days: 30
lists:
  admin-ads:
    block:
      - admin-ad.example
  admin-local: ./lists/local-secret.hosts
baseline:
  - admin-ads
`
	if err := os.WriteFile(paths.ConfigPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(paths, store.Options{})
	if err != nil {
		t.Fatal(err)
	}

	blocker := services.NewContentBlocker(st, nil)
	if err := blocker.Init(context.Background()); err != nil {
		t.Fatalf("blocker.Init: %v", err)
	}
	st.SetOnChange(func() {
		if err := blocker.Reload(context.Background()); err != nil {
			t.Errorf("blocker.Reload: %v", err)
		}
	})

	ql := querylog.NewEngine(querylog.Options{
		LogsDir:    paths.LogsDir,
		UserExists: st.UserExists,
		UserTimezone: func(u string) string {
			cfg, _, err := st.GetUser(u)
			if err != nil {
				return "UTC"
			}
			return cfg.Settings.EffectiveTimezone()
		},
		DuckDBPath: filepath.Join(t.TempDir(), "nonexistent-duckdb"),
	})

	// Register two users ("ari" and "bob") to test full tool flows and tenant isolation.
	invAri, _ := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	_, ariTok, err := st.CompleteInviteRegistration(invAri.Hash, "ari", "", config.PasskeyRecord{
		ID: "cred-ari", Name: "Mac", PublicKey: "pk-ari",
	})
	if err != nil {
		t.Fatal(err)
	}
	invBob, _ := st.CreateInvite(store.InviteNew, "bob", time.Hour)
	_, bobTok, err := st.CompleteInviteRegistration(invBob.Hash, "bob", "", config.PasskeyRecord{
		ID: "cred-bob", Name: "Mac", PublicKey: "pk-bob",
	})
	if err != nil {
		t.Fatal(err)
	}

	handler := NewHandler(Config{
		Domain:  "blkhole.example",
		BaseURL: "https://blkhole.example",
	}, st, blocker, ql)

	mux := http.NewServeMux()
	mux.Handle("/mcp", handler)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return &mcpTestEnv{
		store:   st,
		blocker: blocker,
		logs:    ql,
		server:  srv,
		ariTok:  ariTok,
		bobTok:  bobTok,
	}
}

func (e *mcpTestEnv) connect(t *testing.T, token string) *sdkmcp.ClientSession {
	t.Helper()
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test-agent", Version: "1.0.0"}, nil)
	httpClient := &http.Client{
		Transport: &bearerRoundTripper{
			base:  e.server.Client().Transport,
			token: token,
		},
	}
	transport := &sdkmcp.StreamableClientTransport{
		Endpoint:             e.server.URL + "/mcp",
		HTTPClient:           httpClient,
		DisableStandaloneSSE: true,
	}
	sess, err := client.Connect(context.Background(), transport, nil)
	if err != nil {
		t.Fatalf("MCP client connect failed: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func callToolJSON[T any](t *testing.T, sess *sdkmcp.ClientSession, name string, args map[string]any) (*sdkmcp.CallToolResult, T) {
	t.Helper()
	res, err := sess.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(%s) protocol error: %v", name, err)
	}
	if res.IsError {
		t.Fatalf("CallTool(%s) returned tool error: %+v", name, res.Content)
	}
	var out T
	for _, c := range res.Content {
		if tc, ok := c.(*sdkmcp.TextContent); ok {
			if err := json.Unmarshal([]byte(tc.Text), &out); err != nil {
				t.Fatalf("CallTool(%s) unmarshal JSON %q: %v", name, tc.Text, err)
			}
			return res, out
		}
	}
	t.Fatalf("CallTool(%s) returned no text content", name)
	return res, out
}

func TestMCPAuthRejectionAndTokenRotation(t *testing.T) {
	env := newMCPTestEnv(t)

	// Missing, malformed, and invalid Bearer tokens receive 401.
	for _, header := range []string{"", "Basic dXNlcjpwYXNz", "Bearer ", "Bearer blk_invalid"} {
		req, _ := http.NewRequest(http.MethodPost, env.server.URL+"/mcp", strings.NewReader(`{}`))
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		resp, err := env.server.Client().Do(req)
		if err != nil {
			t.Fatalf("request error: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("header %q status = %d, want 401", header, resp.StatusCode)
		}
		if !strings.Contains(resp.Header.Get("WWW-Authenticate"), "Bearer") {
			t.Fatalf("expected WWW-Authenticate Bearer header, got %q", resp.Header.Get("WWW-Authenticate"))
		}
	}

	// Rotating the user's MCP token immediately invalidates the old token.
	newTok, err := env.store.RegenerateMCPToken("ari")
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, env.server.URL+"/mcp", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+env.ariTok)
	resp, err := env.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("rotated old token status = %d, want 401", resp.StatusCode)
	}

	// New token connects cleanly.
	sess := env.connect(t, newTok)
	_, cfg := callToolJSON[getConfigOutput](t, sess, "get_config", nil)
	if cfg.Username != "ari" {
		t.Fatalf("username = %q, want ari", cfg.Username)
	}
}

func TestMCPToolInventoryAndOnboardingPrompt(t *testing.T) {
	env := newMCPTestEnv(t)
	sess := env.connect(t, env.ariTok)

	// Verify initialize handshake returns canonical blkhole ServerOptions.Instructions.
	initRes := sess.InitializeResult()
	if initRes == nil || initRes.Instructions == "" {
		t.Fatalf("expected non-empty InitializeResult.Instructions, got %+v", initRes)
	}
	for _, want := range []string{
		"blkhole",
		`storage: "file"`,
		"ASCII QR",
		"onboarding",
		"https://blkhole.example/",
	} {
		if !strings.Contains(initRes.Instructions, want) {
			t.Fatalf("InitializeResult.Instructions missing %q", want)
		}
	}

	// Verify exact set of 13 surgical non-destructive tools.
	toolsRes, err := sess.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	gotNames := make([]string, 0, len(toolsRes.Tools))
	for _, tool := range toolsRes.Tools {
		gotNames = append(gotNames, tool.Name)
	}
	slices.Sort(gotNames)

	wantNames := []string{
		"add_device",
		"check_domain",
		"delete_list",
		"delete_schedule",
		"get_config",
		"get_device_setup",
		"get_logs",
		"get_stats",
		"query_logs",
		"set_baseline",
		"set_list",
		"set_schedule",
		"set_timezone",
	}
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("registered tools = %v, want %v", gotNames, wantNames)
	}

	// Verify /onboarding prompt is listed, strips YAML frontmatter, injects session context, and enforces cadence.
	promptsRes, err := sess.ListPrompts(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListPrompts: %v", err)
	}
	if len(promptsRes.Prompts) != 1 || promptsRes.Prompts[0].Name != "onboarding" {
		t.Fatalf("unexpected prompts: %+v", promptsRes.Prompts)
	}
	getPromptRes, err := sess.GetPrompt(context.Background(), &sdkmcp.GetPromptParams{Name: "onboarding"})
	if err != nil {
		t.Fatalf("GetPrompt(onboarding): %v", err)
	}
	if len(getPromptRes.Messages) == 0 {
		t.Fatal("expected onboarding prompt message")
	}
	tc, ok := getPromptRes.Messages[0].Content.(*sdkmcp.TextContent)
	if !ok {
		t.Fatalf("unexpected onboarding prompt content: %+v", getPromptRes.Messages[0].Content)
	}
	if strings.Contains(tc.Text, "\nname: onboarding\n") || strings.HasPrefix(tc.Text, "---") {
		t.Fatalf("onboarding prompt should not leak YAML frontmatter: %q", tc.Text[:min(len(tc.Text), 120)])
	}
	for _, want := range []string{
		"- User: ari",
		"- Web setup page: https://blkhole.example/",
		"one step and one question per turn",
		"get_config",
		"set_timezone",
		"add_device",
		"set_baseline",
		"set_list",
		"set_schedule",
		"get_logs",
		"check_domain",
	} {
		if !strings.Contains(tc.Text, want) {
			t.Fatalf("onboarding prompt missing %q", want)
		}
	}
}

func TestMCPAllToolsAndTenantIsolation(t *testing.T) {
	env := newMCPTestEnv(t)
	ari := env.connect(t, env.ariTok)
	bob := env.connect(t, env.bobTok)

	// 1. get_config returns admin lists (without leaking local host path) and capabilities.
	_, cfgOut := callToolJSON[getConfigOutput](t, ari, "get_config", nil)
	if cfgOut.Username != "ari" || !cfgOut.Config.BaselineInherited || cfgOut.Capabilities.LogRetentionDays != 30 {
		t.Fatalf("unexpected get_config: %+v", cfgOut)
	}
	if localView, ok := cfgOut.AdminLists["admin-local"]; !ok || localView.Type != "local" || localView.Source != "" {
		t.Fatalf("admin-local should hide host path, got %+v", localView)
	}

	// 2. set_timezone validates IANA timezone.
	_, tzOut := callToolJSON[setTimezoneOutput](t, ari, "set_timezone", map[string]any{"timezone": "Europe/Berlin"})
	if tzOut.Timezone != "Europe/Berlin" {
		t.Fatalf("set_timezone = %+v", tzOut)
	}
	badTZ, _ := ari.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name:      "set_timezone",
		Arguments: map[string]any{"timezone": "Mars/Olympus"},
	})
	if !badTZ.IsError {
		t.Fatal("expected invalid timezone to fail")
	}

	// 3. add_device returns working 5-min /d/<token>, /d/<token>/qr, and decodable image/png QR for iOS.
	addRes, iosSetup := callToolJSON[deviceSetupOutput](t, ari, "add_device", map[string]any{
		"name": "iphone",
		"os":   "ios",
	})
	if iosSetup.Device != "iphone" || !strings.Contains(iosSetup.ProfileURL, "https://blkhole.example/d/") || !strings.HasSuffix(iosSetup.QRURL, "/qr") {
		t.Fatalf("unexpected iOS setup output: %+v", iosSetup)
	}
	// Verify the issued /d/<token> exists in RAM store.
	tok := strings.TrimPrefix(iosSetup.ProfileURL, "https://blkhole.example/d/")
	if dl, ok := env.store.LookupDownloadToken(tok); !ok || dl.Username != "ari" || dl.DeviceName != "iphone" {
		t.Fatalf("expected active RAM download token for ari/iphone, got ok=%v dl=%+v", ok, dl)
	}
	// Verify decodable PNG QR ImageContent block is attached.
	var foundPNG bool
	for _, c := range addRes.Content {
		if img, ok := c.(*sdkmcp.ImageContent); ok && img.MIMEType == "image/png" {
			if _, err := png.Decode(bytes.NewReader(img.Data)); err != nil {
				t.Fatalf("QR ImageContent is not valid PNG: %v", err)
			}
			foundPNG = true
		}
	}
	if !foundPNG {
		t.Fatal("expected image/png QR content block for iOS add_device")
	}

	// Non-Apple device omits Apple profile links and PNG QR.
	linuxRes, linuxSetup := callToolJSON[deviceSetupOutput](t, ari, "add_device", map[string]any{
		"name": "workstation",
		"os":   "linux",
	})
	if linuxSetup.ProfileURL != "" || len(linuxRes.Content) != 1 {
		t.Fatalf("expected no Apple profile/QR for linux device, got setup=%+v blocks=%d", linuxSetup, len(linuxRes.Content))
	}

	// get_device_setup returns fresh links + PNG QR for existing iOS device.
	getSetupRes, getSetupOut := callToolJSON[deviceSetupOutput](t, ari, "get_device_setup", map[string]any{"name": "iphone"})
	if getSetupOut.ProfileURL == "" || len(getSetupRes.Content) != 2 {
		t.Fatalf("unexpected get_device_setup: out=%+v blocks=%d", getSetupOut, len(getSetupRes.Content))
	}

	// 4. set_list rejects local file paths, HTTP, and private/localhost URLs; accepts inline rules.
	for _, badSource := range []string{"/etc/hosts", "./lists/local.hosts", "http://example.com/list.txt", "https://127.0.0.1/list.txt", "https://localhost/list.txt", "https://10.0.0.1/list.txt"} {
		res, _ := ari.CallTool(context.Background(), &sdkmcp.CallToolParams{
			Name:      "set_list",
			Arguments: map[string]any{"name": "bad", "source": badSource},
		})
		if !res.IsError {
			t.Fatalf("expected set_list to reject source %q", badSource)
		}
	}

	_, _ = callToolJSON[setListOutput](t, ari, "set_list", map[string]any{
		"name":  "custom",
		"block": []string{"ads.example.com"},
		"allow": []string{"ok.ads.example.com"},
	})

	// 5. set_baseline: explicit list -> live check_domain -> empty [] -> inherit: true.
	_, baseOut := callToolJSON[setBaselineOutput](t, ari, "set_baseline", map[string]any{
		"lists": []string{"admin-ads", "custom"},
	})
	if baseOut.Inherited || !slices.Equal(baseOut.EffectiveBaseline, []string{"admin-ads", "custom"}) {
		t.Fatalf("unexpected set_baseline explicit: %+v", baseOut)
	}

	_, chkBlocked := callToolJSON[checkDomainOutput](t, ari, "check_domain", map[string]any{
		"domain": "ads.example.com",
		"device": "iphone",
	})
	if len(chkBlocked.Results) != 1 || !chkBlocked.Results[0].Blocked || chkBlocked.Results[0].ListName != "custom" || chkBlocked.Results[0].Source != "baseline" {
		t.Fatalf("unexpected check_domain blocked: %+v", chkBlocked)
	}

	_, chkAllowed := callToolJSON[checkDomainOutput](t, ari, "check_domain", map[string]any{
		"domain": "ok.ads.example.com",
		"device": "iphone",
	})
	if len(chkAllowed.Results) != 1 || chkAllowed.Results[0].Blocked {
		t.Fatalf("unexpected check_domain allowed: %+v", chkAllowed)
	}

	// 6. set_schedule (both "all" and explicit device array) + delete_list reference guard.
	_, schedOut := callToolJSON[setScheduleOutput](t, ari, "set_schedule", map[string]any{
		"name":    "focus",
		"devices": "all",
		"lists":   []string{"custom"},
		"when":    map[string]any{"weekdays": "09:00-17:00"},
	})
	if schedOut.Name != "focus" || schedOut.Schedule.Devices != "all" {
		t.Fatalf("unexpected set_schedule: %+v", schedOut)
	}

	// delete_list must fail while referenced by baseline or schedule.
	delListErr, _ := ari.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name:      "delete_list",
		Arguments: map[string]any{"name": "custom"},
	})
	if !delListErr.IsError {
		t.Fatal("expected delete_list to reject deletion while referenced by baseline/schedule")
	}

	// Omitting both lists and inherit must be rejected (must pass lists: [] explicitly to disable).
	emptyBaseRes, _ := ari.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name:      "set_baseline",
		Arguments: map[string]any{},
	})
	if !emptyBaseRes.IsError {
		t.Fatal("expected set_baseline({}) without lists or inherit to return an error")
	}

	// Clear baseline to [] then restore inherit: true, delete schedule, then delete_list succeeds.
	_, disabledBase := callToolJSON[setBaselineOutput](t, ari, "set_baseline", map[string]any{"lists": []string{}})
	if disabledBase.Inherited || len(disabledBase.EffectiveBaseline) != 0 {
		t.Fatalf("expected disabled baseline [], got %+v", disabledBase)
	}
	_, inheritedBase := callToolJSON[setBaselineOutput](t, ari, "set_baseline", map[string]any{"inherit": true})
	if !inheritedBase.Inherited || !slices.Equal(inheritedBase.EffectiveBaseline, []string{"admin-ads"}) {
		t.Fatalf("expected inherited baseline [admin-ads], got %+v", inheritedBase)
	}

	// Case-insensitive and trailing-dot local hostnames must be rejected by set_list.
	for _, badURL := range []string{
		"https://LOCALHOST/list.txt",
		"https://foo.local./list.txt",
		"https://x.localhost./list.txt",
	} {
		badListRes, _ := ari.CallTool(context.Background(), &sdkmcp.CallToolParams{
			Name:      "set_list",
			Arguments: map[string]any{"name": "bad-local", "source": badURL},
		})
		if !badListRes.IsError {
			t.Fatalf("expected set_list to reject local URL %q", badURL)
		}
	}

	_, _ = callToolJSON[deleteScheduleOutput](t, ari, "delete_schedule", map[string]any{"name": "focus"})
	_, delListOK := callToolJSON[deleteListOutput](t, ari, "delete_list", map[string]any{"name": "custom"})
	if delListOK.Deleted != "custom" {
		t.Fatalf("unexpected delete_list output: %+v", delListOK)
	}

	// 7. Logs tools: get_logs, get_stats, query_logs + cross-user isolation with bob.
	env.logs.Enqueue("ari", 0, "iphone", "ads.example.com", true, "ads", "baseline", "example.com")
	env.logs.Enqueue("ari", 0, "iphone", "docs.example.com", false, "", "", "")
	env.logs.Enqueue("bob", 0, "bob-phone", "bob-private.example", false, "", "", "")

	logsRes, logsOut := callToolJSON[getLogsOutput](t, ari, "get_logs", map[string]any{"device": "iphone"})
	if logsOut.Count != 2 {
		t.Fatalf("ari get_logs count = %d, want 2", logsOut.Count)
	}
	// Verify rule context is present on matched entries and omitted (omitempty) on unmatched allowed entries.
	var rawLogs struct {
		Entries []map[string]any `json:"entries"`
	}
	for _, c := range logsRes.Content {
		if tc, ok := c.(*sdkmcp.TextContent); ok {
			if err := json.Unmarshal([]byte(tc.Text), &rawLogs); err != nil {
				t.Fatalf("unmarshal raw get_logs JSON: %v", err)
			}
			break
		}
	}
	seenDomains := map[string]int{}
	for _, entry := range rawLogs.Entries {
		domain, _ := entry["domain"].(string)
		seenDomains[domain]++
		switch domain {
		case "ads.example.com":
			if entry["list"] != "ads" || entry["source"] != "baseline" || entry["rule"] != "example.com" {
				t.Fatalf("blocked entry missing rule context: %+v", entry)
			}
		case "docs.example.com":
			for _, field := range []string{"list", "source", "rule"} {
				if _, exists := entry[field]; exists {
					t.Fatalf("unmatched allowed entry should omit %q via omitempty: %+v", field, entry)
				}
			}
		default:
			t.Fatalf("unexpected get_logs entry: %+v", entry)
		}
	}
	if seenDomains["ads.example.com"] != 1 || seenDomains["docs.example.com"] != 1 {
		t.Fatalf("expected one get_logs entry per fixture domain, got %v", seenDomains)
	}
	_, statsOut := callToolJSON[querylog.StatsResult](t, ari, "get_stats", map[string]any{"group_by": "domain"})
	if statsOut.TotalQueries != 2 || statsOut.BlockedTotal != 1 || statsOut.Timezone != "Europe/Berlin" {
		t.Fatalf("ari get_stats = %+v", statsOut)
	}

	// query_logs surfaces clear fallback error when duckdb binary is absent.
	qlRes, _ := ari.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name:      "query_logs",
		Arguments: map[string]any{"sql": "SELECT count(*) FROM logs"},
	})
	if !qlRes.IsError {
		t.Fatal("expected query_logs to return clear error when duckdb binary is unavailable")
	}

	// Tenant isolation: bob cannot see ari's devices or logs.
	_, bobCfg := callToolJSON[getConfigOutput](t, bob, "get_config", nil)
	if bobCfg.Username != "bob" || len(bobCfg.Config.Devices) != 0 {
		t.Fatalf("bob saw unexpected config: %+v", bobCfg)
	}
	bobDevRes, _ := bob.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name:      "get_device_setup",
		Arguments: map[string]any{"name": "iphone"},
	})
	if !bobDevRes.IsError {
		t.Fatal("bob should not be able to inspect ari's device")
	}
	_, bobLogs := callToolJSON[getLogsOutput](t, bob, "get_logs", nil)
	if bobLogs.Count != 1 || bobLogs.Entries[0].Domain != "bob-private.example" {
		t.Fatalf("bob logs isolation failed: %+v", bobLogs)
	}
}

func TestMCPLocalhostAndPortModeSuppressesTLSAndAppleProfiles(t *testing.T) {
	paths, err := store.ResolvePaths(t.TempDir(), "", "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(paths, store.Options{AutoSeedConfig: true})
	if err != nil {
		t.Fatal(err)
	}
	inv, _ := st.CreateInvite(store.InviteNew, "ari", time.Hour)
	if _, _, err := st.CompleteInviteRegistration(inv.Hash, "ari", "", config.PasskeyRecord{
		ID: "cred-1", Name: "Mac", PublicKey: "pk",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddDevice("ari", "iphone", config.OSIOS); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddDevice("ari", "pixel", config.OSAndroid); err != nil {
		t.Fatal(err)
	}

	modes := []struct {
		name      string
		cfg       Config
		wantPrefx string
	}{
		{
			name:      "localhost without port",
			cfg:       Config{BaseURL: "http://localhost", Domain: "localhost"},
			wantPrefx: "http://",
		},
		{
			name:      "port mode 8080",
			cfg:       Config{BaseURL: "http://localhost:8080", Domain: "localhost", Port: "8080"},
			wantPrefx: "http://",
		},
	}

	for _, tc := range modes {
		t.Run(tc.name, func(t *testing.T) {
			rt := &runtime{store: st, cfg: tc.cfg}

			// Apple device in local/port mode must NOT emit profile/QR links, PNG image, or DoT/DoQ.
			res, out, err := rt.buildDeviceSetupResult("ari", "iphone")
			if err != nil {
				t.Fatalf("buildDeviceSetupResult(iphone): %v", err)
			}
			if !strings.HasPrefix(out.DoHURL, tc.wantPrefx) || strings.HasPrefix(out.DoHURL, "https://") {
				t.Fatalf("DoHURL = %q, want http:// scheme", out.DoHURL)
			}
			if out.ProfileURL != "" || out.QRURL != "" || out.DoTHost != "" || out.DoQHost != "" || out.RootCAURL != "" {
				t.Fatalf("unexpected standalone-only fields in local mode: %+v", out)
			}
			if len(res.Content) != 1 {
				t.Fatalf("expected only text content (no PNG QR image) in local mode, got %d blocks", len(res.Content))
			}

			// Android device in local/port mode must NOT advertise DoT port 853.
			_, androidOut, err := rt.buildDeviceSetupResult("ari", "pixel")
			if err != nil {
				t.Fatalf("buildDeviceSetupResult(pixel): %v", err)
			}
			if androidOut.DoTHost != "" || androidOut.DoQHost != "" {
				t.Fatalf("android in local mode advertised DoT/DoQ: %+v", androidOut)
			}
		})
	}
}

func TestMCPFileBackedUserLists(t *testing.T) {
	env := newMCPTestEnv(t)
	ari := env.connect(t, env.ariTok)

	_, _ = callToolJSON[deviceSetupOutput](t, ari, "add_device", map[string]any{
		"name": "macbook",
		"os":   "macos",
	})

	// 1. Validation: storage="file" rejects remote source, empty rules, and invalid storage values.
	for _, args := range []map[string]any{
		{"name": "bad", "storage": "file", "source": "https://example.com/list.txt", "block": []string{"a.example"}},
		{"name": "bad", "storage": "file"},
		{"name": "bad", "storage": "disk", "block": []string{"a.example"}},
	} {
		res, _ := ari.CallTool(context.Background(), &sdkmcp.CallToolParams{
			Name:      "set_list",
			Arguments: args,
		})
		if !res.IsError {
			t.Fatalf("expected set_list to reject args %+v", args)
		}
	}

	// 2. Create a file-backed user list via MCP.
	_, fileOut := callToolJSON[setListOutput](t, ari, "set_list", map[string]any{
		"name":    "deep-work",
		"storage": "file",
		"block":   []string{"youtube.com", "reddit.com"},
		"allow":   []string{"music.youtube.com"},
	})
	if fileOut.Name != "deep-work" || fileOut.List.Storage != "file" || fileOut.List.Source != "" ||
		!slices.Equal(fileOut.List.Block, []string{"youtube.com", "reddit.com"}) ||
		!slices.Equal(fileOut.List.Allow, []string{"music.youtube.com"}) {
		t.Fatalf("unexpected set_list(file) output: %+v", fileOut)
	}

	// Verify file exists at config/users/ari/lists/deep-work.yml (0600).
	listFilePath := filepath.Join(env.store.Paths().UserListsDir("ari"), "deep-work.yml")
	if info, err := os.Stat(listFilePath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("lists/deep-work.yml stat err=%v perms=%v", err, info)
	}

	// Also add an inline list so get_config exercises inline and file views.
	_, inlineOut := callToolJSON[setListOutput](t, ari, "set_list", map[string]any{
		"name":  "quick",
		"block": []string{"quick.example"},
	})
	if inlineOut.List.Storage != "inline" || inlineOut.List.Source != "" {
		t.Fatalf("unexpected inline set_list output: %+v", inlineOut)
	}

	// 3. get_config returns storage="file" + loaded block/allow rules without leaking host paths.
	_, cfgOut := callToolJSON[getConfigOutput](t, ari, "get_config", nil)
	dwView, ok := cfgOut.Config.Lists["deep-work"]
	if !ok || dwView.Storage != "file" || dwView.Source != "" ||
		!slices.Equal(dwView.Block, []string{"youtube.com", "reddit.com"}) ||
		!slices.Equal(dwView.Allow, []string{"music.youtube.com"}) {
		t.Fatalf("unexpected get_config view for deep-work: %+v", dwView)
	}
	if qView, ok := cfgOut.Config.Lists["quick"]; !ok || qView.Storage != "inline" {
		t.Fatalf("unexpected get_config view for quick: %+v", qView)
	}

	// 4. Enable deep-work in baseline and verify live DNS snapshot evaluation via check_domain.
	_, _ = callToolJSON[setBaselineOutput](t, ari, "set_baseline", map[string]any{
		"lists": []string{"deep-work"},
	})
	_, chkBlock := callToolJSON[checkDomainOutput](t, ari, "check_domain", map[string]any{
		"domain": "youtube.com",
		"device": "macbook",
	})
	if len(chkBlock.Results) != 1 || !chkBlock.Results[0].Blocked || chkBlock.Results[0].ListName != "deep-work" {
		t.Fatalf("expected youtube.com blocked by deep-work, got %+v", chkBlock)
	}
	_, chkAllow := callToolJSON[checkDomainOutput](t, ari, "check_domain", map[string]any{
		"domain": "music.youtube.com",
		"device": "macbook",
	})
	if len(chkAllow.Results) != 1 || chkAllow.Results[0].Blocked {
		t.Fatalf("expected music.youtube.com allowed by deep-work, got %+v", chkAllow)
	}

	// 5. delete_list refuses while referenced by baseline (file stays on disk).
	delErr, _ := ari.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name:      "delete_list",
		Arguments: map[string]any{"name": "deep-work"},
	})
	if !delErr.IsError {
		t.Fatal("expected delete_list to fail while deep-work is in baseline")
	}
	if _, err := os.Stat(listFilePath); err != nil {
		t.Fatalf("lists/deep-work.yml should remain after rejected delete: %v", err)
	}

	// 6. Switching deep-work from storage="file" to storage="inline" cleans up lists/deep-work.yml and updates snapshot.
	_, switched := callToolJSON[setListOutput](t, ari, "set_list", map[string]any{
		"name":    "deep-work",
		"storage": "inline",
		"block":   []string{"news.example"},
	})
	if switched.List.Storage != "inline" {
		t.Fatalf("expected switched storage=inline, got %+v", switched)
	}
	if _, err := os.Stat(listFilePath); !os.IsNotExist(err) {
		t.Fatalf("expected lists/deep-work.yml deleted when switching to inline, err=%v", err)
	}
	_, chkAfterSwitch := callToolJSON[checkDomainOutput](t, ari, "check_domain", map[string]any{
		"domain": "news.example",
		"device": "macbook",
	})
	if len(chkAfterSwitch.Results) != 1 || !chkAfterSwitch.Results[0].Blocked {
		t.Fatalf("expected news.example blocked after switching deep-work to inline, got %+v", chkAfterSwitch)
	}

	// 7. Recreate as file-backed, clear baseline, then delete_list removes both config entry and YAML file.
	_, _ = callToolJSON[setListOutput](t, ari, "set_list", map[string]any{
		"name":    "deep-work",
		"storage": "file",
		"block":   []string{"youtube.com"},
	})
	if _, err := os.Stat(listFilePath); err != nil {
		t.Fatalf("lists/deep-work.yml not recreated: %v", err)
	}
	_, _ = callToolJSON[setBaselineOutput](t, ari, "set_baseline", map[string]any{"lists": []string{}})
	_, delOK := callToolJSON[deleteListOutput](t, ari, "delete_list", map[string]any{"name": "deep-work"})
	if delOK.Deleted != "deep-work" {
		t.Fatalf("unexpected delete_list output: %+v", delOK)
	}
	if _, err := os.Stat(listFilePath); !os.IsNotExist(err) {
		t.Fatalf("expected lists/deep-work.yml deleted by delete_list, err=%v", err)
	}
}

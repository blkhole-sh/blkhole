package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const sampleGlobalYAML = `
settings:
  domain: blkhole.sh
  upstream: 1.1.1.1:53
  log_retention_days: 90
  list_refresh: 6h
  invite_ttl: 24h

lists:
  ads: https://raw.githubusercontent.com/StevenBlack/hosts/master/hosts
  gambling: https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/gambling/hosts
  custom: ./lists/custom.hosts

  social:
    source: https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/social/hosts
    allow:
      - linkedin.com

  streaming:
    block:
      - netflix.com
      - twitch.tv
      - primevideo.com

baseline: [ads, gambling]
`

const sampleUserYAML = `
settings:
  timezone: Europe/Berlin
  logging: true

devices:
  macbook: macos
  iphone: ios
  ipad: ios

lists:
  deep-work:
    block:
      - youtube.com
      - reddit.com
      - news.ycombinator.com
    allow:
      - music.youtube.com

baseline: [ads, gambling]

schedules:
  work:
    devices: [macbook, iphone]
    lists: [social, deep-work]
    when:
      mon, tue, wed, thu: 09:00-17:00
      fri: 09:00-15:00

  sleep:
    devices: [iphone, ipad]
    lists: [social, streaming]
    when:
      mon, tue, wed, thu, sun: 22:00-07:00

  weekend-detox:
    devices: [iphone]
    lists: [social]
    when:
      sat, sun: 24h
`

const sampleAuthYAML = `# Managed by blkhole — do not edit manually
devices:
  macbook: "a8f3c91d"
  iphone: "01234567"
  ipad: "1234e567"

mcp_token: sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855

webauthn:
  user_id: "9f8c2a1e7b4d0f3a6e5c8b2d1a4f7e90"
  passkeys:
    - id: ARg7kP9mQ2xL8vN4wT1yZ6bC3dF5hJ0kM2nP8qR4sV6w
      name: MacBook Touch ID
      public_key: pQECAyYgASFYIK8x3mN9pQ2rS5tU8vW1xY4zA7bC0dE3fG6hI9jK2lM5IlggP4qR7sT0uV3wX6yZ9aB2cD5eF8gH1iJ4kL7mN0oP3q=
      sign_count: 14
      backup_eligible: true
      backup_state: true
      transports: [internal, hybrid]
`

func TestPlaygroundFixturesParseAndValidate(t *testing.T) {
	global, err := ParseGlobalConfig([]byte(sampleGlobalYAML))
	if err != nil {
		t.Fatalf("ParseGlobalConfig: %v", err)
	}
	if err := ValidateGlobalConfig(global); err != nil {
		t.Fatalf("ValidateGlobalConfig: %v", err)
	}
	if global.Settings.Domain != "blkhole.sh" || global.Settings.EffectiveUpstream() != "1.1.1.1:53" {
		t.Fatalf("unexpected global settings: %+v", global.Settings)
	}
	if global.Lists["ads"].Source != "https://raw.githubusercontent.com/StevenBlack/hosts/master/hosts" {
		t.Fatalf("unexpected ads list: %+v", global.Lists["ads"])
	}
	if global.Lists["custom"].Source != "./lists/custom.hosts" {
		t.Fatalf("unexpected custom local list: %+v", global.Lists["custom"])
	}

	user, err := ParseUserConfig([]byte(sampleUserYAML))
	if err != nil {
		t.Fatalf("ParseUserConfig: %v", err)
	}
	if err := ValidateUserConfig(user, global); err != nil {
		t.Fatalf("ValidateUserConfig: %v", err)
	}
	if user.Settings.EffectiveTimezone() != "Europe/Berlin" || !user.Settings.LoggingEnabled() {
		t.Fatalf("unexpected user settings: %+v", user.Settings)
	}
	if len(user.Devices) != 3 || len(user.Schedules) != 3 {
		t.Fatalf("unexpected devices/schedules counts: %d / %d", len(user.Devices), len(user.Schedules))
	}

	auth, err := ParseUserAuth([]byte(sampleAuthYAML))
	if err != nil {
		t.Fatalf("ParseUserAuth: %v", err)
	}
	if auth.Devices["iphone"] != "01234567" || auth.Devices["ipad"] != "1234e567" {
		t.Fatalf("hex device hashes corrupted: %+v", auth.Devices)
	}
	if len(auth.WebAuthn.Passkeys) != 1 || !auth.WebAuthn.Passkeys[0].BackupEligible || auth.WebAuthn.Passkeys[0].SignCount != 14 {
		t.Fatalf("unexpected passkeys: %+v", auth.WebAuthn.Passkeys)
	}
}

func TestDefaultSeedConfig(t *testing.T) {
	cfg := DefaultGlobalConfig()
	if err := ValidateGlobalConfig(cfg); err != nil {
		t.Fatalf("DefaultGlobalConfig invalid: %v", err)
	}
	for _, name := range []string{"ads", "social", "gambling", "fakenews", "porn"} {
		if _, ok := cfg.Lists[name]; !ok {
			t.Errorf("missing default seed list %q", name)
		}
	}
	if !slices.Equal(cfg.Baseline, []string{"ads"}) {
		t.Errorf("default baseline = %v, want [ads]", cfg.Baseline)
	}

	parsed, err := ParseGlobalConfig(DefaultConfigYAML())
	if err != nil {
		t.Fatalf("ParseGlobalConfig(DefaultConfigYAML): %v", err)
	}
	if err := ValidateGlobalConfig(parsed); err != nil {
		t.Fatalf("ValidateGlobalConfig(DefaultConfigYAML): %v", err)
	}
	if len(parsed.Lists) != 5 || !slices.Equal(parsed.Baseline, []string{"ads"}) {
		t.Fatalf("unexpected parsed default config: %+v", parsed)
	}
}

func TestStrictDecodingRejectsUnknownAndDuplicateKeys(t *testing.T) {
	cases := []struct {
		name  string
		parse func([]byte) error
		yaml  string
	}{
		{
			name:  "unknown top-level global key",
			parse: func(b []byte) error { _, err := ParseGlobalConfig(b); return err },
			yaml:  "unknown_key: true\n",
		},
		{
			name:  "unknown settings key",
			parse: func(b []byte) error { _, err := ParseGlobalConfig(b); return err },
			yaml:  "settings:\n  upstrem: 1.1.1.1:53\n",
		},
		{
			name:  "unknown list field",
			parse: func(b []byte) error { _, err := ParseGlobalConfig(b); return err },
			yaml:  "lists:\n  ads:\n    url: https://example.com/hosts\n",
		},
		{
			name:  "duplicate list key",
			parse: func(b []byte) error { _, err := ParseGlobalConfig(b); return err },
			yaml:  "lists:\n  ads: https://a.example/hosts\n  ads: https://b.example/hosts\n",
		},
		{
			name:  "unknown user key",
			parse: func(b []byte) error { _, err := ParseUserConfig(b); return err },
			yaml:  "shedule: {}\n",
		},
		{
			name:  "duplicate user schedule key",
			parse: func(b []byte) error { _, err := ParseUserConfig(b); return err },
			yaml:  "schedules:\n  work:\n    devices: all\n    lists: [ads]\n    when:\n      mon: 24h\n  work:\n    devices: all\n    lists: [ads]\n    when:\n      tue: 24h\n",
		},
		{
			name:  "unknown auth key",
			parse: func(b []byte) error { _, err := ParseUserAuth(b); return err },
			yaml:  "extra_secret: foo\n",
		},
		{
			name:  "multi-document global config",
			parse: func(b []byte) error { _, err := ParseGlobalConfig(b); return err },
			yaml:  "baseline: [ads]\n---\nbaseline: []\n",
		},
		{
			name:  "multi-document user config",
			parse: func(b []byte) error { _, err := ParseUserConfig(b); return err },
			yaml:  "baseline: []\n---\nunknown_in_second_doc: true\n",
		},
		{
			name:  "multi-document user auth",
			parse: func(b []byte) error { _, err := ParseUserAuth(b); return err },
			yaml:  "mcp_token: sha256:abc\n---\nmcp_token: sha256:def\n",
		},
		{
			name:  "multi-document list file",
			parse: func(b []byte) error { _, err := ParseListFile(b); return err },
			yaml:  "block: [a.com]\n---\nblock: [b.com]\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.parse([]byte(tc.yaml)); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestLiveInheritanceBaselineAndLists(t *testing.T) {
	global, err := ParseGlobalConfig([]byte(sampleGlobalYAML))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Omitted baseline inherits global baseline.
	uInherit, err := ParseUserConfig([]byte("devices:\n  macbook: macos\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateUserConfig(uInherit, global); err != nil {
		t.Fatalf("ValidateUserConfig(inherit): %v", err)
	}
	if got := EffectiveBaseline(global, uInherit); !slices.Equal(got, []string{"ads", "gambling"}) {
		t.Fatalf("inherited baseline = %v, want [ads gambling]", got)
	}

	// 2. Empty baseline [] explicitly disables inherited baseline.
	uDisabled, err := ParseUserConfig([]byte("baseline: []\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateUserConfig(uDisabled, global); err != nil {
		t.Fatalf("ValidateUserConfig(disabled): %v", err)
	}
	if got := EffectiveBaseline(global, uDisabled); len(got) != 0 {
		t.Fatalf("disabled baseline = %v, want empty", got)
	}

	// 3. User list overrides same-named global list completely; baseline override works.
	uOverride, err := ParseUserConfig([]byte(`
lists:
  ads:
    block:
      - custom-ad.example.com
baseline: [ads]
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateUserConfig(uOverride, global); err != nil {
		t.Fatalf("ValidateUserConfig(override): %v", err)
	}
	effLists := EffectiveLists(global, uOverride)
	if effLists["ads"].Source != "" || !slices.Equal(effLists["ads"].Block, []string{"custom-ad.example.com"}) {
		t.Fatalf("expected user ads list to replace admin ads list, got %+v", effLists["ads"])
	}
	if _, ok := effLists["gambling"]; !ok {
		t.Fatalf("expected non-overridden admin list gambling to remain inherited")
	}
	if got := EffectiveBaseline(global, uOverride); !slices.Equal(got, []string{"ads"}) {
		t.Fatalf("overridden baseline = %v, want [ads]", got)
	}
}

func TestSecurityBoundaryLocalPathsAndURLs(t *testing.T) {
	global := DefaultGlobalConfig()

	// Local paths rejected in user config (except strictly scoped ./lists/<valid-list-name>.yml).
	for _, src := range []string{
		"./lists/custom.hosts",
		"./lists/custom.yaml",
		"./lists/sub/a.yml",
		"./lists/../other.yml",
		"./lists/..yml",
		"./lists/BadUpper.yml",
		"./lists/-bad.yml",
		"./lists\\foo.yml",
		"lists\\foo.yml",
		"../bob/lists/foo.yml",
		"/etc/passwd",
		"/lists/foo.yml",
		"../config.yml",
		"custom.txt",
		"custom.yml",
		"./lists/foo\x00.yml",
		"./lists/foo\n.yml",
	} {
		if _, ok := ParseUserListSource(src); ok {
			t.Errorf("ParseUserListSource accepted invalid path %q", src)
		}
		u := &UserConfig{Lists: map[string]ListDef{"mine": {Source: src}}}
		if err := ValidateUserConfig(u, global); err == nil {
			t.Errorf("user config accepted invalid local path %q", src)
		}
	}

	// Valid user-scoped YAML list paths accepted in user config.
	for _, src := range []string{"./lists/deep-work.yml", "lists/deep-work.yml", "./lists/a1-b2.yml"} {
		fn, ok := ParseUserListSource(src)
		if !ok || !strings.HasSuffix(fn, ".yml") {
			t.Fatalf("ParseUserListSource(%q) = (%q, %v), want valid .yml", src, fn, ok)
		}
		u, err := ParseUserConfig([]byte("lists:\n  mine: " + src + "\n"))
		if err != nil {
			t.Fatalf("parse %s: %v", src, err)
		}
		if err := ValidateUserConfig(u, global); err != nil {
			t.Errorf("user config rejected valid user list path %q: %v", src, err)
		}
	}

	// ValidateListFile & MarshalListFile round-trip.
	if err := ValidateListFile(&ListFile{}); err == nil {
		t.Error("expected empty ListFile to fail validation")
	}
	if err := ValidateListFile(&ListFile{Block: []string{"not a domain"}}); err == nil {
		t.Error("expected invalid domain in ListFile to fail validation")
	}
	lf := &ListFile{Block: []string{"ads.example.com"}, Allow: []string{"ok.ads.example.com"}}
	if err := ValidateListFile(lf); err != nil {
		t.Fatalf("ValidateListFile(valid): %v", err)
	}
	rawLF, err := MarshalListFile(lf)
	if err != nil {
		t.Fatalf("MarshalListFile: %v", err)
	}
	parsedLF, err := ParseListFile(rawLF)
	if err != nil || !slices.Equal(parsedLF.Block, lf.Block) || !slices.Equal(parsedLF.Allow, lf.Allow) {
		t.Fatalf("MarshalListFile round-trip failed: parsed=%+v err=%v", parsedLF, err)
	}

	// Non-HTTPS or credentialed URLs rejected in both global and user configs.
	for _, badURL := range []string{"http://example.com/hosts", "file:///etc/passwd", "https://user:pass@example.com/hosts"} {
		g, err := ParseGlobalConfig([]byte("lists:\n  bad: " + badURL + "\n"))
		if err != nil {
			t.Fatalf("parse %s: %v", badURL, err)
		}
		if err := ValidateGlobalConfig(g); err == nil {
			t.Errorf("global config accepted bad URL %q", badURL)
		}
	}

	// Local paths accepted in global config.
	g, err := ParseGlobalConfig([]byte("lists:\n  local: ./lists/custom.yml\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateGlobalConfig(g); err != nil {
		t.Fatalf("global config rejected valid local path: %v", err)
	}
}

func TestValidationRejectsInvalidReferencesAndReservedNames(t *testing.T) {
	for reserved := range ReservedUsernames {
		if err := ValidateUsername(reserved); err == nil {
			t.Errorf("reserved username %q was accepted", reserved)
		}
	}
	if err := ValidateUsername("oauth"); err == nil {
		t.Error("reserved username 'oauth' was accepted")
	}
	for _, bad := range []string{"", "a", "Ari", "ari.sh", "-ari", strings.Repeat("a", 33)} {
		if err := ValidateUsername(bad); err == nil {
			t.Errorf("invalid username %q was accepted", bad)
		}
	}
	for _, good := range []string{"ari", "user_1", "a-b"} {
		if err := ValidateUsername(good); err != nil {
			t.Errorf("valid username %q rejected: %v", good, err)
		}
	}
	if err := ValidateDeviceName("all"); err == nil {
		t.Error("device name 'all' should be rejected")
	}

	// Mutual exclusion domain + port.
	g, _ := ParseGlobalConfig([]byte("settings:\n  domain: blkhole.sh\n  port: 8080\n"))
	if err := ValidateGlobalConfig(g); err == nil {
		t.Error("expected error when both domain and port are set")
	}

	// Unknown list reference in user baseline.
	global := DefaultGlobalConfig()
	u, _ := ParseUserConfig([]byte("baseline: [nonexistent]\n"))
	if err := ValidateUserConfig(u, global); err == nil {
		t.Error("expected error for unknown list in baseline")
	}

	// Unknown device in schedule.
	u2, _ := ParseUserConfig([]byte(`
devices:
  macbook: macos
schedules:
  work:
    devices: [iphone]
    lists: [ads]
    when:
      mon: 09:00-17:00
`))
	if err := ValidateUserConfig(u2, global); err == nil {
		t.Error("expected error for unknown device in schedule")
	}

	// devices: all is valid even with explicit device list.
	uAll, err := ParseUserConfig([]byte(`
devices:
  macbook: macos
schedules:
  focus:
    enabled: false
    devices: all
    lists: [ads]
    when:
      weekdays: 09:00-12:00, 14:00-17:00
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateUserConfig(uAll, global); err != nil {
		t.Fatalf("expected devices: all schedule to be valid, got: %v", err)
	}
	if uAll.Schedules["focus"].IsEnabled() {
		t.Fatal("expected focus schedule to be disabled")
	}
}

func TestParseWhenOvernightAndAliases(t *testing.T) {
	// Sunday 22:00-07:00 wraps into Monday 00:00-07:00.
	compiled, err := ParseWhen(map[string]string{
		"sun":      "22:00-07:00",
		"weekdays": "09:00-12:00, 14:00-17:00",
		"sat":      "24h",
	})
	if err != nil {
		t.Fatalf("ParseWhen: %v", err)
	}

	// 2026-12-20 is Sunday.
	sun2159 := time.Date(2026, 12, 20, 21, 59, 0, 0, time.UTC)
	sun2200 := time.Date(2026, 12, 20, 22, 0, 0, 0, time.UTC)
	mon0659 := time.Date(2026, 12, 21, 6, 59, 0, 0, time.UTC)
	mon0700 := time.Date(2026, 12, 21, 7, 0, 0, 0, time.UTC)
	mon1000 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	mon1300 := time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)
	mon1430 := time.Date(2026, 12, 21, 14, 30, 0, 0, time.UTC)
	sat0000 := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	sat2359 := time.Date(2026, 12, 26, 23, 59, 0, 0, time.UTC)

	checks := []struct {
		t    time.Time
		want bool
	}{
		{sun2159, false},
		{sun2200, true},
		{mon0659, true},
		{mon0700, false},
		{mon1000, true},
		{mon1300, false},
		{mon1430, true},
		{sat0000, true},
		{sat2359, true},
	}
	for _, c := range checks {
		if got := compiled.ActiveAt(c.t); got != c.want {
			t.Errorf("ActiveAt(%s) = %v, want %v", c.t.Format(time.RFC3339), got, c.want)
		}
	}

	// Invalid when specs (including signed clock fields like "+9:00").
	for _, bad := range []map[string]string{
		{},
		{"mon": "12:00-12:00"},
		{"mon": "25:00-01:00"},
		{"mon": "+9:00-10:00"},
		{"mon": "09:+0-10:00"},
		{"mon": "09:00--1:00"},
		{"funday": "09:00-17:00"},
		{"mon": "09:00"},
	} {
		if _, err := ParseWhen(bad); err == nil {
			t.Errorf("expected error for invalid when %v", bad)
		}
	}
}

func TestUserAuthRoundTripPreservesHexHashes(t *testing.T) {
	orig := &UserAuth{
		Devices: map[string]string{
			"macbook": "a8f3c91d",
			"iphone":  "01234567",
			"ipad":    "1234e567",
		},
		MCPToken: "sha256:abcdef",
		WebAuthn: WebAuthnAuth{
			UserID: "001234e9",
			Passkeys: []PasskeyRecord{{
				ID:             "cred-1",
				Name:           "Touch ID",
				PublicKey:      "pk-base64",
				SignCount:      3,
				BackupEligible: true,
				BackupState:    true,
				Transports:     []string{"internal", "hybrid"},
			}},
		},
	}

	data, err := MarshalUserAuth(orig)
	if err != nil {
		t.Fatalf("MarshalUserAuth: %v", err)
	}
	if !strings.HasPrefix(string(data), AuthFileHeader) {
		t.Fatalf("expected AuthFileHeader prefix, got:\n%s", string(data))
	}

	parsed, err := ParseUserAuth(data)
	if err != nil {
		t.Fatalf("ParseUserAuth: %v", err)
	}
	if parsed.Devices["iphone"] != "01234567" || parsed.Devices["ipad"] != "1234e567" || parsed.WebAuthn.UserID != "001234e9" {
		t.Fatalf("hex string corrupted on round-trip: %+v", parsed)
	}
}

func TestApplyEnvOverrides(t *testing.T) {
	cfg := DefaultGlobalConfig()
	env := map[string]string{
		"BLKHOLE_DOMAIN":             "dns.example.com",
		"BLKHOLE_UPSTREAM":           "1.1.1.1:53",
		"BLKHOLE_LOG_RETENTION_DAYS": "30",
		"BLKHOLE_LIST_REFRESH":       "12h",
		"BLKHOLE_INVITE_TTL":         "48h",
	}
	err := cfg.Settings.ApplyEnvOverrides(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	})
	if err != nil {
		t.Fatalf("ApplyEnvOverrides: %v", err)
	}
	if cfg.Settings.Domain != "dns.example.com" ||
		cfg.Settings.EffectiveUpstream() != "1.1.1.1:53" ||
		cfg.Settings.EffectiveLogRetentionDays() != 30 ||
		cfg.Settings.EffectiveListRefresh() != 12*time.Hour ||
		cfg.Settings.EffectiveInviteTTL() != 48*time.Hour {
		t.Fatalf("unexpected settings after env overrides: %+v", cfg.Settings)
	}

	// Switching listener mode via BLKHOLE_PORT clears Domain from config.yml.
	if err := cfg.Settings.ApplyEnvOverrides(func(k string) (string, bool) {
		if k == "BLKHOLE_PORT" {
			return "8080", true
		}
		return "", false
	}); err != nil {
		t.Fatalf("ApplyEnvOverrides(port): %v", err)
	}
	if cfg.Settings.Port != 8080 || cfg.Settings.Domain != "" {
		t.Fatalf("expected BLKHOLE_PORT to clear Domain, got port=%d domain=%q", cfg.Settings.Port, cfg.Settings.Domain)
	}
	if err := ValidateGlobalConfig(cfg); err != nil {
		t.Fatalf("ValidateGlobalConfig after BLKHOLE_PORT override: %v", err)
	}

	// Supplying both BLKHOLE_DOMAIN and BLKHOLE_PORT simultaneously keeps both for mutual-exclusion validation.
	if err := cfg.Settings.ApplyEnvOverrides(func(k string) (string, bool) {
		switch k {
		case "BLKHOLE_DOMAIN":
			return "blkhole.sh", true
		case "BLKHOLE_PORT":
			return "8080", true
		default:
			return "", false
		}
	}); err != nil {
		t.Fatalf("ApplyEnvOverrides(both): %v", err)
	}
	if err := ValidateGlobalConfig(cfg); err == nil {
		t.Fatal("expected mutual-exclusion error when both BLKHOLE_DOMAIN and BLKHOLE_PORT are set")
	}
}

func TestValidateListFileMaxEntries(t *testing.T) {
	over := make([]string, MaxListEntries+1)
	for i := range over {
		over[i] = "a.co"
	}
	if err := ValidateListFile(&ListFile{Block: over}); err == nil {
		t.Fatalf("expected ValidateListFile to reject %d entries", len(over))
	}
	exact := over[:MaxListEntries]
	if err := ValidateListFile(&ListFile{Block: exact[:MaxListEntries-1], Allow: exact[MaxListEntries-1:]}); err != nil {
		t.Fatalf("expected ValidateListFile to accept %d combined entries, got: %v", MaxListEntries, err)
	}
}

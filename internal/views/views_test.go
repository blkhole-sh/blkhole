package views_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/blkhole-sh/blkhole/agent"
	"github.com/blkhole-sh/blkhole/internal/views"
	"github.com/blkhole-sh/blkhole/internal/views/layouts"
	"github.com/blkhole-sh/blkhole/internal/views/pages"
	"github.com/blkhole-sh/blkhole/internal/views/partials"
	"github.com/blkhole-sh/blkhole/internal/views/ui"
)

func TestBlockedTemplPageRender(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/blocked", nil)
	rec := httptest.NewRecorder()

	views.Render(rec, req, http.StatusOK, pages.Blocked(layouts.PageProps{
		Revision: "rev123",
	}, "Stay focused.", "Marcus"))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`content="rev123"`,
		`href="/"`,
		`aria-label="blkhole"`,
		`THIS PAGE HAS BEEN BLOCKED.`,
		`Stay focused.`,
		`~Marcus`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("rendered body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<script") {
		t.Fatalf("blocked page should not contain scripts")
	}

	var logoBuf strings.Builder
	if err := ui.Logo("").Render(req.Context(), &logoBuf); err != nil {
		t.Fatalf("ui.Logo: %v", err)
	}
	if !strings.Contains(logoBuf.String(), `class="inline-block text-black"`) {
		t.Fatalf("unexpected default logo class: %s", logoBuf.String())
	}
}

func TestLoginTemplPageRender(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/ari", nil)
	rec := httptest.NewRecorder()

	views.Render(rec, req, http.StatusOK, pages.Login(layouts.PageProps{
		Revision: "rev123",
		NeedsJS:  true,
	}, "ari", false))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`href="/"`,
		`aria-label="blkhole"`,
		`data-wa-prompt`,
		`<h1>Hi, ari. Please `,
		`data-wa="assertion"`,
		`data-begin="/api/login/ari/begin"`,
		`data-finish="/api/login/ari/finish"`,
		`>confirm</button> it’s you.</h1>`,
		`data-wa-failed`,
		`That didn’t work. `,
		`>Try again</button>.`,
		`/assets/webauthn.js`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("rendered body missing %q:\n%s", want, body)
		}
	}
}

func TestInviteTemplPageRender(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/i/abc", nil)
	rawClient, _ := agent.ClientSetup("raw", "https://blkhole.example/mcp", "")

	rec := httptest.NewRecorder()
	views.Render(rec, req, http.StatusNotFound, pages.Invite(layouts.PageProps{
		Revision: "rev123",
	}, "", "", "", "", true, nil, agent.ClientSetupView{}))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `<h1 class="font-display text-2xl">Too late. That invite is gone.</h1>`) {
		t.Fatalf("expired invite = %d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	views.Render(rec, req, http.StatusOK, pages.Invite(layouts.PageProps{
		Revision: "rev123",
		NeedsJS:  true,
	}, "hash1", "named", "maya", "blkhole.example", false, agent.ClientTabs, rawClient))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<h1>Hi, maya. You’ve been invited by admin. ") || !strings.Contains(rec.Body.String(), ">Continue</button></h1>") {
		t.Fatalf("named invite = %d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	views.Render(rec, req, http.StatusOK, pages.Invite(layouts.PageProps{
		Revision: "rev123",
		NeedsJS:  true,
	}, "hash2", "open", "", "blkhole.example", false, agent.ClientTabs, rawClient))
	openBody := rec.Body.String()
	for _, want := range []string{
		`blkhole.example/`,
		`data-autosize`,
		`data-autosize-mirror`,
		`id="invite-username"`,
		`enterkeyhint="go"`,
		`class="sr-only">Continue</button>`,
		`id="mcp-client-panel"`,
		`data-mcp-snippet`,
	} {
		if !strings.Contains(openBody, want) {
			t.Fatalf("open invite missing %q:\n%s", want, openBody)
		}
	}
}

func TestQRTemplPageRender(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/d/tok/qr", nil)
	rec := httptest.NewRecorder()

	views.Render(rec, req, http.StatusOK, pages.QR(layouts.PageProps{
		Revision:        "rev123",
		NoExternalFonts: true,
	}, "iPhone", "/d/tok", `<svg viewBox="0 0 1 1"></svg>`))

	body := rec.Body.String()
	for _, want := range []string{
		`href="/"`,
		`APPLE DNS PROFILE`,
		`iPhone`,
		`/d/tok`,
		`download the profile`,
		`Link expires in 5 minutes.`,
		`<svg viewBox="0 0 1 1"></svg>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("rendered body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "fonts.googleapis.com") || strings.Contains(body, "<script") {
		t.Fatalf("qr page should not load external fonts or scripts")
	}
}

func TestLandingTemplPageRender(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()

	views.Render(rec, req, http.StatusOK, pages.Landing(layouts.PageProps{
		Revision: "rev123",
		NeedsJS:  true,
	}, "blkhole.example/"))

	body := rec.Body.String()
	for _, want := range []string{
		`href="/"`,
		`class="h-8"`,
		`Self-hosted encrypted DNS blocker.`,
		`Sign in at `,
		`blkhole.example/`,
		`id="landing-username"`,
		`data-autosize`,
		`data-autosize-mirror`,
		`data-username-nav`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("rendered body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `md:left-24`) {
		t.Fatalf("landing page should center logo instead of rendering top-left header logo")
	}
}

func TestHomeTemplPageRender(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()

	rawClient, _ := agent.ClientSetup("raw", "https://blkhole.example/mcp", "")
	views.Render(rec, req, http.StatusOK, pages.Home(pages.HomeData{
		Page: layouts.PageProps{Revision: "rev123", NeedsJS: true},
		MCP: partials.MCPData{
			MCPURL:       "https://blkhole.example/mcp",
			Tabs:         agent.ClientTabs,
			ActiveClient: rawClient,
		},
		Passkeys: partials.PasskeysData{
			Passkeys: []partials.PasskeyItem{{ID: "pk1", Name: "MacBook Touch ID"}},
		},
		Devices: partials.DevicesData{
			Devices: []partials.DeviceItem{{Name: "macbook", OS: "macos"}},
		},
		Logging: partials.LoggingData{Enabled: true},
	}))

	body := rec.Body.String()
	for _, want := range []string{
		`Sign out`,
		`id="section-mcp"`,
		`id="section-passkeys"`,
		`id="section-devices"`,
		`id="section-logging"`,
		`id="section-danger"`,
		`MacBook Touch ID`,
		`macbook (macos)`,
		`Logging is on.`,
		`>Turn off</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("home page missing %q:\n%s", want, body)
		}
	}
	// All collapsible sections start closed on initial page load.
	if strings.Contains(body, `<details class="group/section" open`) {
		t.Fatalf("expected setup sections to start collapsed on initial render")
	}

	// HTMX partial swap renders the updated section open.
	partRec := httptest.NewRecorder()
	views.Render(partRec, req, http.StatusOK, partials.Logging(partials.LoggingData{
		Enabled: false,
		Open:    true,
	}))
	if !strings.Contains(partRec.Body.String(), `<details class="group/section" open`) {
		t.Fatalf("expected HTMX partial to render open:\n%s", partRec.Body.String())
	}
}

func TestOAuthTemplViewsRender(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil)

	loginRec := httptest.NewRecorder()
	views.Render(loginRec, req, http.StatusOK, pages.OAuthAuthorize(pages.OAuthAuthorizeData{
		Page:        layouts.PageProps{Revision: "rev123", NeedsJS: true},
		Step:        "login",
		ClientName:  "Claude",
		LoginPrefix: "blkhole.example/",
		ReturnURL:   "/oauth/authorize?client_id=c1",
	}))
	for _, want := range []string{
		`Sign in to connect Claude.`,
		`blkhole.example/`,
		`id="oauth-username"`,
		`data-begin="/api/login/{username}/begin"`,
		`data-redirect="/oauth/authorize?client_id=c1"`,
	} {
		if !strings.Contains(loginRec.Body.String(), want) {
			t.Fatalf("oauth login missing %q:\n%s", want, loginRec.Body.String())
		}
	}

	consentRec := httptest.NewRecorder()
	views.Render(consentRec, req, http.StatusOK, pages.OAuthAuthorize(pages.OAuthAuthorizeData{
		Page:         layouts.PageProps{Revision: "rev123"},
		Step:         "consent",
		ClientName:   "Claude",
		RedirectHost: "claude.ai",
		Username:     "ari",
		CSRFToken:    "tok123",
		Params:       pages.OAuthAuthorizeParams{ClientID: "c1", Scope: "mcp"},
	}))
	for _, want := range []string{
		`Allow claude.ai?`,
		`Claude`,
		`(unverified)`,
		`Grants MCP access`,
		`Signed in as `,
		`ari`,
		`name="csrf_token" value="tok123"`,
		`value="approve"`,
		`value="deny"`,
	} {
		if !strings.Contains(consentRec.Body.String(), want) {
			t.Fatalf("oauth consent missing %q:\n%s", want, consentRec.Body.String())
		}
	}

	partialRec := httptest.NewRecorder()
	views.Render(partialRec, req, http.StatusOK, partials.OAuth(partials.OAuthData{
		Grants: []partials.OAuthGrantItem{{ID: "g1", ClientName: "Claude", CreatedAt: "2026-12-25", LastUsedAt: "2026-12-26"}},
		Open:   true,
	}))
	for _, want := range []string{`id="section-oauth"`, `Connected clients`, `Claude`, `hx-delete="/setup/oauth/g1"`} {
		if !strings.Contains(partialRec.Body.String(), want) {
			t.Fatalf("oauth partial missing %q:\n%s", want, partialRec.Body.String())
		}
	}
}

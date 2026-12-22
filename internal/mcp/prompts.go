package mcp

import (
	"context"
	"fmt"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// registerPrompts registers the guided /onboarding MCP prompt on srv.
func (rt *runtime) registerPrompts(srv *sdkmcp.Server) {
	srv.AddPrompt(&sdkmcp.Prompt{
		Name:        "onboarding",
		Title:       "blkhole Onboarding",
		Description: "Guided 5-step setup for timezone, devices, blocklists, schedules, and live DNS verification.",
	}, rt.handleOnboardingPrompt)
}

// handleOnboardingPrompt returns the 5-step onboarding workflow instructions
// for the connected AI agent.
func (rt *runtime) handleOnboardingPrompt(ctx context.Context, _ *sdkmcp.GetPromptRequest) (*sdkmcp.GetPromptResult, error) {
	username, _ := authenticatedUsername(ctx)
	setupURL := rt.externalURL("/")
	if setupURL == "/" {
		setupURL = "the blkhole web setup page"
	}

	userLine := ""
	if username != "" {
		userLine = fmt.Sprintf("You are onboarding blkhole user %q.\n\n", username)
	}

	promptText := userLine + fmt.Sprintf(`Guide the user through setting up blkhole step by step. Keep responses concise, calm, and actionable.

Follow these 5 steps in order:

1. Inspect current configuration silently:
   - Call get_config immediately before replying so you know the available admin lists, default baseline, current timezone, and any existing devices.

2. Timezone & goals:
   - Ask the user for their timezone (IANA format, e.g. Europe/Berlin, America/New_York) if it is still UTC, and update it with set_timezone.
   - Briefly ask what they want to block (ads, social media, focus schedules, etc.).

3. Add devices:
   - Ask which devices they want to protect and their OS (macos, ios, android, linux, windows, other).
   - Call add_device for each device and hand over the exact setup instructions, DoH/DoT/DoQ endpoints, and for Apple devices the 5-minute profile_url, qr_url, and image QR code.
   - Never generate raw ASCII QR art in text.

4. Baseline, custom lists, and schedules:
   - Summarize the inherited baseline lists from get_config and confirm whether the user wants to keep inheriting them, customize baseline via set_baseline, add custom lists via set_list, or create time-based schedules via set_schedule.

5. Verify live DNS traffic:
   - Once the user has configured their first device, ask them to make a fresh DNS request from that device, then call get_logs filtered by that device name and a recent "from" timestamp to confirm live queries are arriving, and optionally test a blocked domain with check_domain.

Note on account security:
- Destructive or security-critical actions (removing devices, toggling or deleting query logs, rotating MCP tokens, managing passkeys, deleting the account) are intentionally unavailable over MCP. If the user asks for any of those, direct them to %s.`, setupURL)

	return &sdkmcp.GetPromptResult{
		Description: "Guided 5-step blkhole onboarding flow",
		Messages: []*sdkmcp.PromptMessage{
			{
				Role:    "user",
				Content: &sdkmcp.TextContent{Text: promptText},
			},
		},
	}, nil
}

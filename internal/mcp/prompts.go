package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/blkhole-sh/blkhole/agent"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// registerPrompts registers the /onboarding MCP prompt on srv.
func (rt *runtime) registerPrompts(srv *sdkmcp.Server) {
	srv.AddPrompt(&sdkmcp.Prompt{
		Name:        "onboarding",
		Title:       "blkhole Onboarding",
		Description: "Calm, one-step-at-a-time setup for timezone, devices, blocklists, schedules, and live DNS verification.",
	}, rt.handleOnboardingPrompt)
}

// handleOnboardingPrompt renders the canonical onboarding skill with live session context.
func (rt *runtime) handleOnboardingPrompt(ctx context.Context, _ *sdkmcp.GetPromptRequest) (*sdkmcp.GetPromptResult, error) {
	username, _ := authenticatedUsername(ctx)
	setupURL := rt.setupURL()
	if setupURL == "" {
		setupURL = "the blkhole web setup page"
	}

	var b strings.Builder
	b.WriteString("Session context:\n")
	if username != "" {
		fmt.Fprintf(&b, "- User: %s\n", username)
	}
	fmt.Fprintf(&b, "- Web setup page: %s\n\n", setupURL)
	b.WriteString(agent.OnboardingPrompt())

	return &sdkmcp.GetPromptResult{
		Description: "Calm, one-step-at-a-time blkhole onboarding",
		Messages: []*sdkmcp.PromptMessage{
			{
				Role:    "user",
				Content: &sdkmcp.TextContent{Text: b.String()},
			},
		},
	}, nil
}

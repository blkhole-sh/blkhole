package mcp

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"strings"
	"text/template"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

//go:embed onboarding.md.tmpl
var onboardingPromptSource string

var onboardingPromptTemplate = template.Must(template.New("onboarding").Parse(onboardingPromptSource))

type onboardingPromptData struct {
	Username string
	SetupURL string
}

// registerPrompts registers the /onboarding MCP prompt on srv.
func (rt *runtime) registerPrompts(srv *sdkmcp.Server) {
	srv.AddPrompt(&sdkmcp.Prompt{
		Name:        "onboarding",
		Title:       "blkhole Onboarding",
		Description: "Guided 5-step setup for timezone, devices, blocklists, schedules, and live DNS verification.",
	}, rt.handleOnboardingPrompt)
}

// handleOnboardingPrompt renders the 5-step onboarding prompt for the connected agent.
func (rt *runtime) handleOnboardingPrompt(ctx context.Context, _ *sdkmcp.GetPromptRequest) (*sdkmcp.GetPromptResult, error) {
	username, _ := authenticatedUsername(ctx)
	setupURL := rt.externalURL("/")
	if setupURL == "/" {
		setupURL = "the blkhole web setup page"
	}

	var buf bytes.Buffer
	if err := onboardingPromptTemplate.Execute(&buf, onboardingPromptData{
		Username: username,
		SetupURL: setupURL,
	}); err != nil {
		return nil, fmt.Errorf("render onboarding prompt: %w", err)
	}

	return &sdkmcp.GetPromptResult{
		Description: "Guided 5-step blkhole onboarding flow",
		Messages: []*sdkmcp.PromptMessage{
			{
				Role:    "user",
				Content: &sdkmcp.TextContent{Text: strings.TrimRight(buf.String(), "\n")},
			},
		},
	}, nil
}

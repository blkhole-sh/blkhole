package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	// PlaceholderMCPURL is used in checked-in repo client artifacts.
	PlaceholderMCPURL = "https://<your-blkhole-domain>/mcp"
	// PlaceholderMCPToken is always used in generated and persistent client configs.
	PlaceholderMCPToken = "<YOUR_MCP_TOKEN>"
)

// ClientTab identifies a selectable client in the web setup UI.
type ClientTab struct {
	ID    string
	Label string
}

// ClientTabs defines the display order for the web setup client selector.
var ClientTabs = []ClientTab{
	{ID: "raw", Label: "Raw MCP"},
	{ID: "fx", Label: "fx"},
	{ID: "claude", Label: "Claude"},
	{ID: "chatgpt", Label: "ChatGPT"},
	{ID: "gemini", Label: "Gemini"},
}

// ClientSetupView holds copy-ready snippets and download links for one web UI client tab.
type ClientSetupView struct {
	ID             string
	Label          string
	Summary        string
	ConfigLabel    string
	ConfigSnippet  string
	ConfigDownload string
	PromptLabel    string
	PromptContent  string
	PromptDownload string
	ExtraNote      string
}

// ClientFiles deterministically renders all client-specific artifacts under agent/clients/
// from canonical Persona, Instructions, OnboardingSkill, and VerifySkill sources.
// It always uses PlaceholderMCPToken and never embeds real credentials.
func ClientFiles(mcpURL string) map[string]string {
	url := strings.TrimSpace(mcpURL)
	if url == "" {
		url = PlaceholderMCPURL
	}

	persona := strings.TrimSpace(Persona)
	instructions := strings.TrimSpace(Instructions)
	onboardingSkill := strings.TrimSpace(OnboardingSkill) + "\n"
	verifySkill := strings.TrimSpace(VerifySkill) + "\n"
	onboardingBody := OnboardingPrompt()
	verifyBody := VerifyPrompt()

	personaAndInstructions := persona + "\n\n" + instructions
	fullPrompt := personaAndInstructions + "\n\n" + onboardingBody + "\n\n" + verifyBody

	return map[string]string{
		// fx (generic Markdown profile + generic MCP JSON until fx native profile schema is finalized)
		"fx/blkhole.md": "# blkhole Agent Profile (fx)\n\n" +
			"> Generic Markdown agent profile for `fx` (portable format until `fx`'s native profile schema is finalized).\n" +
			"> Pair with `mcp.json` to connect blkhole's Streamable HTTP MCP server.\n\n" +
			fullPrompt + "\n",
		"fx/mcp.json": mustJSON(struct {
			MCPServers map[string]struct {
				URL       string            `json:"url"`
				Transport string            `json:"transport"`
				Headers   map[string]string `json:"headers"`
			} `json:"mcpServers"`
		}{
			MCPServers: map[string]struct {
				URL       string            `json:"url"`
				Transport string            `json:"transport"`
				Headers   map[string]string `json:"headers"`
			}{
				"blkhole": {
					URL:       url,
					Transport: "streamable-http",
					Headers: map[string]string{
						"Authorization": "Bearer " + PlaceholderMCPToken,
					},
				},
			},
		}),

		// Claude (Claude Code plugin + Claude Web/Desktop/Mobile Project instructions)
		"claude/.claude-plugin/plugin.json": mustJSON(struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Version     string `json:"version"`
		}{
			Name:        "blkhole",
			Description: "blkhole encrypted DNS blocker agent persona with calm one-step onboarding and read-only local verification skills.",
			Version:     "1.0.0",
		}),
		"claude/agents/blkhole.md": "---\n" +
			"name: blkhole\n" +
			"description: Manage your blkhole encrypted DNS blocker in blkhole's voice—onboarding, devices, lists, schedules, logs, and read-only verification.\n" +
			"---\n\n" +
			personaAndInstructions + "\n",
		"claude/skills/onboarding/SKILL.md": onboardingSkill,
		"claude/skills/verify/SKILL.md":     verifySkill,
		"claude/.mcp.json": mustJSON(struct {
			MCPServers map[string]struct {
				Type    string            `json:"type"`
				URL     string            `json:"url"`
				Headers map[string]string `json:"headers"`
			} `json:"mcpServers"`
		}{
			MCPServers: map[string]struct {
				Type    string            `json:"type"`
				URL     string            `json:"url"`
				Headers map[string]string `json:"headers"`
			}{
				"blkhole": {
					Type: "http",
					URL:  url,
					Headers: map[string]string{
						"Authorization": "Bearer " + PlaceholderMCPToken,
					},
				},
			},
		}),
		"claude/project-instructions.md": fullPrompt + "\n",
		"claude/README.md": fmt.Sprintf(`# blkhole for Claude

## Claude Code (Plugin + Bearer Token)

1. Point Claude Code at `+"`agent/clients/claude`"+` (contains `+"`.claude-plugin/plugin.json`"+`, `+"`agents/blkhole.md`"+`, `+"`skills/onboarding/SKILL.md`"+`, `+"`skills/verify/SKILL.md`"+`, and `+"`.mcp.json`"+`).
2. Replace `+"`%s`"+` in `+"`.mcp.json`"+` with your Bearer token from invite completion or token regeneration (or run `+"`claude mcp add --transport http blkhole %s --header \"Authorization: Bearer %s\"`"+`).
3. Start with `+"`/onboarding`"+` or `+"`/verify`"+`, or talk to the `+"`blkhole`"+` agent directly.

## Claude Web, Desktop, and Mobile (Remote Connector + Project)

1. Add `+"`%s`"+` as a remote MCP connector in Claude Settings (uses OAuth 2.1 when enabled on your server — see issue #216).
2. Create a Claude Project and paste `+"`project-instructions.md`"+` into the Project instructions.
3. Ask "set up blkhole" to run onboarding or "verify my blkhole setup" for guided read-only verification.
`, PlaceholderMCPToken, url, PlaceholderMCPToken, url),

		// ChatGPT (Custom GPT / Project instructions + remote MCP connector guide)
		"chatgpt/instructions.md": personaAndInstructions + "\n\n" +
			onboardingBody + "\n\n" +
			"## Verification (Non-Shell Workflow)\n\n" +
			"ChatGPT does not have local shell access on the user's device. Always follow the non-shell fallback below: run all MCP checks directly (`get_config`, `get_device_setup`, `check_domain`, `get_logs`), give one short OS-specific copy-paste block of read-only commands, and interpret the user's pasted output.\n\n" +
			verifyBody + "\n",
		"chatgpt/README.md": fmt.Sprintf(`# blkhole for ChatGPT

## Remote MCP Connector + Project / Custom GPT

1. Connect `+"`%s`"+` as a remote MCP server in ChatGPT (uses OAuth 2.1 when enabled on your server — see issue #216).
2. Create a ChatGPT Project or Custom GPT and paste `+"`instructions.md`"+` into its instructions.
3. Ask "set up blkhole" to run onboarding or "verify my blkhole setup" to run MCP checks and receive read-only local diagnostic commands.
`, url),

		// Gemini (Gemini CLI extension + Gemini Gems instructions)
		"gemini/gemini-extension.json": mustJSON(struct {
			Name            string `json:"name"`
			Version         string `json:"version"`
			Description     string `json:"description"`
			ContextFileName string `json:"contextFileName"`
			MCPServers      map[string]struct {
				HTTPURL string            `json:"httpUrl"`
				Headers map[string]string `json:"headers"`
			} `json:"mcpServers"`
		}{
			Name:            "blkhole",
			Version:         "1.0.0",
			Description:     "blkhole encrypted DNS blocker agent persona with calm one-step onboarding and read-only local verification skills.",
			ContextFileName: "GEMINI.md",
			MCPServers: map[string]struct {
				HTTPURL string            `json:"httpUrl"`
				Headers map[string]string `json:"headers"`
			}{
				"blkhole": {
					HTTPURL: url,
					Headers: map[string]string{
						"Authorization": "Bearer " + PlaceholderMCPToken,
					},
				},
			},
		}),
		"gemini/GEMINI.md":                  personaAndInstructions + "\n",
		"gemini/skills/onboarding/SKILL.md": onboardingSkill,
		"gemini/skills/verify/SKILL.md":     verifySkill,
		"gemini/gem-instructions.md": personaAndInstructions + "\n\n" +
			onboardingBody + "\n\n" +
			"## Verification (Gemini Gems)\n\n" +
			"In Gemini Gems without local shell access, always use the non-shell fallback below: run all MCP checks directly and give one short OS-specific copy-paste block of read-only commands.\n\n" +
			verifyBody + "\n",
	}
}

// RawMCPSnippet formats the generic Streamable HTTP MCP JSON config.
// Pass revealedToken only for one-time reveal responses; pass "" to use PlaceholderMCPToken.
func RawMCPSnippet(mcpURL, revealedToken string) string {
	url := strings.TrimSpace(mcpURL)
	if url == "" {
		url = "/mcp"
	}
	token := PlaceholderMCPToken
	if revealedToken != "" {
		token = revealedToken
	}
	return strings.TrimRight(mustJSON(struct {
		URL       string            `json:"url"`
		Transport string            `json:"transport"`
		Headers   map[string]string `json:"headers"`
	}{
		URL:       url,
		Transport: "streamable-http",
		Headers: map[string]string{
			"Authorization": "Bearer " + token,
		},
	}), "\n")
}

// ClientSetup builds the web setup UI view for a client ID ("raw", "fx", "claude", "chatgpt", "gemini").
// Only "raw" may substitute a one-time revealedToken; all other client views strictly use PlaceholderMCPToken.
func ClientSetup(id, mcpURL, revealedToken string) (ClientSetupView, bool) {
	url := strings.TrimSpace(mcpURL)
	if url == "" {
		url = "/mcp"
	}
	files := ClientFiles(url)

	switch id {
	case "raw":
		return ClientSetupView{
			ID:            "raw",
			Label:         "Raw MCP",
			Summary:       "Generic Streamable HTTP MCP config for any compatible client.",
			ConfigLabel:   "JSON config",
			ConfigSnippet: RawMCPSnippet(url, revealedToken),
		}, true
	case "fx":
		return ClientSetupView{
			ID:             "fx",
			Label:          "fx",
			Summary:        "Generic Markdown profile and Streamable HTTP MCP JSON (portable format until fx's native profile schema is finalized).",
			ConfigLabel:    "MCP config (mcp.json)",
			ConfigSnippet:  strings.TrimRight(files["fx/mcp.json"], "\n"),
			ConfigDownload: "/setup/mcp/download/fx/mcp.json",
			PromptLabel:    "Agent profile (blkhole.md)",
			PromptContent:  strings.TrimRight(files["fx/blkhole.md"], "\n"),
			PromptDownload: "/setup/mcp/download/fx/blkhole.md",
		}, true
	case "claude":
		return ClientSetupView{
			ID:             "claude",
			Label:          "Claude",
			Summary:        "Claude Code: use the plugin bundle under agent/clients/claude with .mcp.json and your Bearer token. Claude Web/Desktop/Mobile: add the MCP URL as a remote connector (OAuth 2.1, #216) and paste the Project instructions.",
			ConfigLabel:    "Claude Code (.mcp.json)",
			ConfigSnippet:  strings.TrimRight(files["claude/.mcp.json"], "\n"),
			ConfigDownload: "/setup/mcp/download/claude/mcp.json",
			PromptLabel:    "Claude Project instructions",
			PromptContent:  strings.TrimRight(files["claude/project-instructions.md"], "\n"),
			PromptDownload: "/setup/mcp/download/claude/project-instructions.md",
		}, true
	case "chatgpt":
		return ClientSetupView{
			ID:             "chatgpt",
			Label:          "ChatGPT",
			Summary:        "Connect " + url + " as a remote MCP connector in ChatGPT (OAuth 2.1, #216) and paste these instructions into a ChatGPT Project or Custom GPT.",
			PromptLabel:    "Project / Custom GPT instructions",
			PromptContent:  strings.TrimRight(files["chatgpt/instructions.md"], "\n"),
			PromptDownload: "/setup/mcp/download/chatgpt/instructions.md",
		}, true
	case "gemini":
		return ClientSetupView{
			ID:             "gemini",
			Label:          "Gemini",
			Summary:        "Gemini CLI: install the extension bundle under agent/clients/gemini with gemini-extension.json. Gemini Gems: paste the Gem instructions below.",
			ConfigLabel:    "Gemini CLI (gemini-extension.json)",
			ConfigSnippet:  strings.TrimRight(files["gemini/gemini-extension.json"], "\n"),
			ConfigDownload: "/setup/mcp/download/gemini/gemini-extension.json",
			PromptLabel:    "Gemini Gem instructions",
			PromptContent:  strings.TrimRight(files["gemini/gem-instructions.md"], "\n"),
			PromptDownload: "/setup/mcp/download/gemini/gem-instructions.md",
		}, true
	default:
		return ClientSetupView{}, false
	}
}

type downloadSpec struct {
	key         string
	contentType string
	filename    string
}

var downloadableClientFiles = map[string]map[string]downloadSpec{
	"fx": {
		"mcp.json":   {key: "fx/mcp.json", contentType: "application/json; charset=utf-8", filename: "mcp.json"},
		"blkhole.md": {key: "fx/blkhole.md", contentType: "text/markdown; charset=utf-8", filename: "blkhole.md"},
	},
	"claude": {
		"mcp.json":                {key: "claude/.mcp.json", contentType: "application/json; charset=utf-8", filename: ".mcp.json"},
		"project-instructions.md": {key: "claude/project-instructions.md", contentType: "text/markdown; charset=utf-8", filename: "project-instructions.md"},
		"blkhole.md":              {key: "claude/agents/blkhole.md", contentType: "text/markdown; charset=utf-8", filename: "blkhole.md"},
	},
	"chatgpt": {
		"instructions.md": {key: "chatgpt/instructions.md", contentType: "text/markdown; charset=utf-8", filename: "instructions.md"},
	},
	"gemini": {
		"gemini-extension.json": {key: "gemini/gemini-extension.json", contentType: "application/json; charset=utf-8", filename: "gemini-extension.json"},
		"gem-instructions.md":   {key: "gemini/gem-instructions.md", contentType: "text/markdown; charset=utf-8", filename: "gem-instructions.md"},
		"GEMINI.md":             {key: "gemini/GEMINI.md", contentType: "text/markdown; charset=utf-8", filename: "GEMINI.md"},
	},
}

// DownloadableClientFile returns a strictly allowlisted client artifact rendered for mcpURL
// with PlaceholderMCPToken (never real tokens).
func DownloadableClientFile(clientID, name, mcpURL string) (content, contentType, filename string, ok bool) {
	byName, exists := downloadableClientFiles[clientID]
	if !exists {
		return "", "", "", false
	}
	spec, exists := byName[name]
	if !exists {
		return "", "", "", false
	}
	files := ClientFiles(mcpURL)
	content, exists = files[spec.key]
	if !exists {
		return "", "", "", false
	}
	return content, spec.contentType, spec.filename, true
}

func mustJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		panic(err)
	}
	return buf.String()
}

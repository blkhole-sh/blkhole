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

// ClientArtifact represents one copyable and optionally downloadable snippet in the setup UI.
type ClientArtifact struct {
	ID           string
	Label        string
	Content      string
	File         string
	IsMCPSnippet bool
}

// ClientSetupView holds summary copy and artifacts for one web UI client tab.
type ClientSetupView struct {
	ID        string
	Label     string
	Summary   string
	Artifacts []ClientArtifact
}

type canonicalSources struct {
	personaAndInstructions string
	fullPrompt             string
	onboardingSkill        string
	verifySkill            string
	onboardingBody         string
	verifyBody             string
}

func loadCanonicalSources() canonicalSources {
	persona := strings.TrimSpace(Persona)
	instructions := strings.TrimSpace(Instructions)
	onboardingBody := OnboardingPrompt()
	verifyBody := VerifyPrompt()
	personaAndInstructions := persona + "\n\n" + instructions
	return canonicalSources{
		personaAndInstructions: personaAndInstructions,
		fullPrompt:             personaAndInstructions + "\n\n" + onboardingBody + "\n\n" + verifyBody,
		onboardingSkill:        strings.TrimSpace(OnboardingSkill) + "\n",
		verifySkill:            strings.TrimSpace(VerifySkill) + "\n",
		onboardingBody:         onboardingBody,
		verifyBody:             verifyBody,
	}
}

type rawMCPConfig struct {
	URL       string            `json:"url"`
	Transport string            `json:"transport"`
	Headers   map[string]string `json:"headers"`
}

type fxProfileConfig struct {
	Description string   `json:"description"`
	Tools       []string `json:"tools"`
	MCPServers  []string `json:"mcp_servers"`
}

type fxMCPConfig struct {
	MCPServers map[string]rawMCPConfig `json:"mcpServers"`
}

type claudePluginMeta struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Version     string `json:"version"`
}

type claudeMCPServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

type claudeMCPConfig struct {
	MCPServers map[string]claudeMCPServer `json:"mcpServers"`
}

type geminiMCPServer struct {
	HTTPURL string            `json:"httpUrl"`
	Headers map[string]string `json:"headers"`
}

type geminiExtensionConfig struct {
	Name            string                     `json:"name"`
	Version         string                     `json:"version"`
	Description     string                     `json:"description"`
	ContextFileName string                     `json:"contextFileName"`
	MCPServers      map[string]geminiMCPServer `json:"mcpServers"`
}

func normalizeMCPURL(mcpURL, fallback string) string {
	if u := strings.TrimSpace(mcpURL); u != "" {
		return u
	}
	return fallback
}

func bearerHeaders(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

func fxFiles(url string, src canonicalSources) map[string]string {
	return map[string]string{
		"profile.json": mustJSON(fxProfileConfig{
			Description: "blkhole DNS agent with MCP and read-only local verification",
			Tools:       []string{"toolbox", "shell", "read_file", "!skill"},
			MCPServers:  []string{"blkhole"},
		}),
		"prompt.md": src.fullPrompt + "\n",
		"mcp.json": mustJSON(fxMCPConfig{
			MCPServers: map[string]rawMCPConfig{
				"blkhole": {
					URL:       url,
					Transport: "streamable-http",
					Headers:   bearerHeaders(PlaceholderMCPToken),
				},
			},
		}),
		"README.md": fmt.Sprintf(`# blkhole for fx

## Agent Profile + Bearer Token

1. Copy `+"`profile.json`"+` and `+"`prompt.md`"+` into `+"`~/.fx/agents/blkhole/`"+`. Do not edit credentials in place inside the repository checkout—`+"`just agent-sync`"+` regenerates `+"`agent/clients/`"+`.
2. Add the `+"`blkhole`"+` entry from `+"`mcp.json`"+` to `+"`~/.fx/mcp.json`"+`, replacing both `+"`%s`"+` (unless downloaded pre-filled from your blkhole web setup page) and `+"`%s`"+` with your server's MCP URL and Bearer token.
3. Start with `+"`fx --profile blkhole`"+` and ask to set up or verify blkhole.
`, PlaceholderMCPURL, PlaceholderMCPToken),
	}
}

func claudeFiles(url string, src canonicalSources) map[string]string {
	return map[string]string{
		".claude-plugin/plugin.json": mustJSON(claudePluginMeta{
			Name:        "blkhole",
			Description: "blkhole encrypted DNS blocker agent persona with calm one-step onboarding and read-only local verification skills.",
			Version:     "1.0.0",
		}),
		"agents/blkhole.md": "---\n" +
			"name: blkhole\n" +
			"description: Manage your blkhole encrypted DNS blocker in blkhole's voice—onboarding, devices, lists, schedules, logs, and read-only verification.\n" +
			"---\n\n" +
			src.personaAndInstructions + "\n",
		"skills/onboarding/SKILL.md": src.onboardingSkill,
		"skills/verify/SKILL.md":     src.verifySkill,
		".mcp.json": mustJSON(claudeMCPConfig{
			MCPServers: map[string]claudeMCPServer{
				"blkhole": {
					Type:    "http",
					URL:     url,
					Headers: bearerHeaders(PlaceholderMCPToken),
				},
			},
		}),
		"project-instructions.md": src.fullPrompt + "\n",
		"README.md": fmt.Sprintf(`# blkhole for Claude

## Claude Code (Plugin + Bearer Token)

1. Copy `+"`agent/clients/claude`"+` to a private directory outside this repository (contains `+"`.claude-plugin/plugin.json`"+`, `+"`agents/blkhole.md`"+`, `+"`skills/onboarding/SKILL.md`"+`, `+"`skills/verify/SKILL.md`"+`, and `+"`.mcp.json`"+`). Do not edit credentials in place inside the repository checkout—`+"`just agent-sync`"+` regenerates `+"`agent/clients/`"+`.
2. In your copied `+"`.mcp.json`"+`, replace both `+"`%s`"+` (unless downloaded pre-filled from your blkhole web setup page) and `+"`%s`"+` with your server's MCP URL and Bearer token from invite completion or token regeneration (or run `+"`claude mcp add --transport http blkhole %s --header \"Authorization: Bearer %s\"`"+`).
3. Point Claude Code at your copied plugin directory and start with `+"`/blkhole:onboarding`"+` or `+"`/blkhole:verify`"+`, or talk to the `+"`blkhole`"+` agent directly.

## Claude Web, Desktop, and Mobile (Remote Connector + Project)

> **Prerequisite:** Native remote OAuth 2.1 connectors are tracked in issue #216 and are not yet enabled in this revision (this server currently authenticates `+"`/mcp`"+` via Bearer token only). Until OAuth 2.1 is enabled in standalone HTTPS mode, use Claude Code or another Bearer-token MCP client for live tool access.

1. Once OAuth 2.1 (#216) is enabled on your standalone HTTPS server, add `+"`%s`"+` as a remote MCP connector in Claude Settings.
2. Create a Claude Project and paste `+"`project-instructions.md`"+` into the Project instructions.
3. Ask "set up blkhole" to run onboarding or "verify my blkhole setup" for guided read-only verification.
`, PlaceholderMCPURL, PlaceholderMCPToken, url, PlaceholderMCPToken, url),
	}
}

func chatgptFiles(url string, src canonicalSources) map[string]string {
	return map[string]string{
		"instructions.md": src.personaAndInstructions + "\n\n" +
			src.onboardingBody + "\n\n" +
			"## Verification (Non-Shell Workflow)\n\n" +
			"ChatGPT does not have local shell access on the user's device. Always follow the non-shell fallback below: run all MCP checks directly (`get_config`, `get_device_setup`, `check_domain`, `get_logs`), give one short OS-specific copy-paste block of read-only commands, and interpret the user's pasted output.\n\n" +
			src.verifyBody + "\n",
		"README.md": fmt.Sprintf(`# blkhole for ChatGPT

## Remote MCP Connector + Project / Custom GPT

> **Prerequisite:** Native remote OAuth 2.1 connectors are tracked in issue #216 and are not yet enabled in this revision (this server currently authenticates `+"`/mcp`"+` via Bearer token only). Until OAuth 2.1 is enabled in standalone HTTPS mode, use a Bearer-token MCP client such as `+"`fx`"+`, Claude Code, or Gemini CLI.

1. Once OAuth 2.1 (#216) is enabled on your standalone HTTPS server, connect `+"`%s`"+` as a remote MCP server in ChatGPT.
2. Create a ChatGPT Project or Custom GPT and add `+"`instructions.md`"+` (if a Custom GPT hits the ~8,000-character instruction limit, attach `+"`instructions.md`"+` as a Knowledge file instead).
3. Ask "set up blkhole" to run onboarding or "verify my blkhole setup" to run MCP checks and receive read-only local diagnostic commands.
`, url),
	}
}

func geminiFiles(url string, src canonicalSources) map[string]string {
	return map[string]string{
		"gemini-extension.json": mustJSON(geminiExtensionConfig{
			Name:            "blkhole",
			Version:         "1.0.0",
			Description:     "blkhole encrypted DNS blocker agent persona with calm one-step onboarding and read-only local verification skills.",
			ContextFileName: "GEMINI.md",
			MCPServers: map[string]geminiMCPServer{
				"blkhole": {
					HTTPURL: url,
					Headers: bearerHeaders(PlaceholderMCPToken),
				},
			},
		}),
		"GEMINI.md":                  src.personaAndInstructions + "\n",
		"skills/onboarding/SKILL.md": src.onboardingSkill,
		"skills/verify/SKILL.md":     src.verifySkill,
		"gem-instructions.md": "## Gemini Gems (No-MCP Mode)\n\n" +
			"A Gemini Gem without an attached MCP server has neither local shell access nor live blkhole MCP tools (`get_config`, `set_timezone`, `add_device`, `get_device_setup`, `check_domain`, `get_logs`). Do not require or claim MCP tool calls in no-MCP mode:\n" +
			"- **Onboarding:** explain the setup steps in blkhole's voice, guide the user through the web setup page or local config, and direct them to Gemini CLI (with `gemini-extension.json`) or another supported live-MCP client for automated onboarding.\n" +
			"- **Verification:** give one short OS-specific copy-paste block of read-only commands, interpret the user's pasted output, and direct them to Gemini CLI for live MCP log and rule verification.\n\n" +
			src.personaAndInstructions + "\n\n" +
			src.onboardingBody + "\n\n" +
			src.verifyBody + "\n",
	}
}

func clientFilesFor(clientID, url string) (map[string]string, bool) {
	src := loadCanonicalSources()
	switch clientID {
	case "fx":
		return fxFiles(url, src), true
	case "claude":
		return claudeFiles(url, src), true
	case "chatgpt":
		return chatgptFiles(url, src), true
	case "gemini":
		return geminiFiles(url, src), true
	default:
		return nil, false
	}
}

// ClientFiles deterministically renders all client-specific artifacts under agent/clients/
// from canonical Persona, Instructions, OnboardingSkill, and VerifySkill sources.
// It always uses PlaceholderMCPToken and never embeds real credentials.
func ClientFiles(mcpURL string) map[string]string {
	url := normalizeMCPURL(mcpURL, PlaceholderMCPURL)
	src := loadCanonicalSources()
	out := make(map[string]string, 18)
	for _, group := range []struct {
		prefix string
		files  map[string]string
	}{
		{"fx/", fxFiles(url, src)},
		{"claude/", claudeFiles(url, src)},
		{"chatgpt/", chatgptFiles(url, src)},
		{"gemini/", geminiFiles(url, src)},
	} {
		for name, body := range group.files {
			out[group.prefix+name] = body
		}
	}
	return out
}

// RawMCPSnippet formats the generic Streamable HTTP MCP JSON config.
// Pass revealedToken only for one-time reveal responses; pass "" to use PlaceholderMCPToken.
func RawMCPSnippet(mcpURL, revealedToken string) string {
	url := normalizeMCPURL(mcpURL, "/mcp")
	token := PlaceholderMCPToken
	if revealedToken != "" {
		token = revealedToken
	}
	return strings.TrimRight(mustJSON(rawMCPConfig{
		URL:       url,
		Transport: "streamable-http",
		Headers:   bearerHeaders(token),
	}), "\n")
}

// ClientSetup builds the web setup UI view for a client ID ("raw", "fx", "claude", "chatgpt", "gemini").
// Only "raw" may substitute a one-time revealedToken; all other client views strictly use PlaceholderMCPToken.
func ClientSetup(id, mcpURL, revealedToken string) (ClientSetupView, bool) {
	url := normalizeMCPURL(mcpURL, "/mcp")
	if id == "raw" {
		return ClientSetupView{
			ID:      "raw",
			Label:   "Raw MCP",
			Summary: "Generic Streamable HTTP MCP config for any compatible client.",
			Artifacts: []ClientArtifact{
				{
					ID:           "mcp-snippet",
					Label:        "JSON config",
					Content:      RawMCPSnippet(url, revealedToken),
					IsMCPSnippet: true,
				},
			},
		}, true
	}

	files, ok := clientFilesFor(id, url)
	if !ok {
		return ClientSetupView{}, false
	}

	switch id {
	case "fx":
		return ClientSetupView{
			ID:      "fx",
			Label:   "fx",
			Summary: "Copy profile.json and prompt.md into ~/.fx/agents/blkhole/, add the MCP entry below to ~/.fx/mcp.json with your Bearer token, and run fx --profile blkhole.",
			Artifacts: []ClientArtifact{
				{ID: "mcp-snippet", Label: "MCP config (mcp.json)", Content: strings.TrimRight(files["mcp.json"], "\n"), File: "mcp.json"},
				{ID: "mcp-fx-profile", Label: "Agent profile (profile.json)", Content: strings.TrimRight(files["profile.json"], "\n"), File: "profile.json"},
				{ID: "mcp-client-prompt", Label: "Agent prompt (prompt.md)", Content: strings.TrimRight(files["prompt.md"], "\n"), File: "prompt.md"},
			},
		}, true
	case "claude":
		return ClientSetupView{
			ID:      "claude",
			Label:   "Claude",
			Summary: "Claude Code: copy the plugin bundle under agent/clients/claude outside the repo, replace the MCP URL (or download .mcp.json below) and Bearer token. Claude Web/Desktop/Mobile remote connectors require OAuth 2.1 in standalone HTTPS mode (tracked in #216; not yet enabled in this revision).",
			Artifacts: []ClientArtifact{
				{ID: "mcp-snippet", Label: "Claude Code (.mcp.json)", Content: strings.TrimRight(files[".mcp.json"], "\n"), File: "mcp.json"},
				{ID: "mcp-client-prompt", Label: "Claude Project instructions", Content: strings.TrimRight(files["project-instructions.md"], "\n"), File: "project-instructions.md"},
			},
		}, true
	case "chatgpt":
		return ClientSetupView{
			ID:      "chatgpt",
			Label:   "ChatGPT",
			Summary: "ChatGPT remote MCP connectors (" + url + ") require OAuth 2.1 in standalone HTTPS mode (tracked in #216; not yet enabled in this revision—use a Bearer-token client until enabled). Paste or attach these instructions in a ChatGPT Project or Custom GPT.",
			Artifacts: []ClientArtifact{
				{ID: "mcp-client-prompt", Label: "Project / Custom GPT instructions", Content: strings.TrimRight(files["instructions.md"], "\n"), File: "instructions.md"},
			},
		}, true
	case "gemini":
		return ClientSetupView{
			ID:      "gemini",
			Label:   "Gemini",
			Summary: "Gemini CLI: copy agent/clients/gemini outside the repo, use the pre-filled gemini-extension.json below with your Bearer token, run gemini extensions link <copied-dir>, and restart Gemini CLI. Gemini Gems (without MCP): paste the Gem instructions for local-only guidance.",
			Artifacts: []ClientArtifact{
				{ID: "mcp-snippet", Label: "Gemini CLI (gemini-extension.json)", Content: strings.TrimRight(files["gemini-extension.json"], "\n"), File: "gemini-extension.json"},
				{ID: "mcp-client-prompt", Label: "Gemini Gem instructions", Content: strings.TrimRight(files["gem-instructions.md"], "\n"), File: "gem-instructions.md"},
			},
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
		"mcp.json":     {key: "mcp.json", contentType: "application/json; charset=utf-8", filename: "mcp.json"},
		"profile.json": {key: "profile.json", contentType: "application/json; charset=utf-8", filename: "profile.json"},
		"prompt.md":    {key: "prompt.md", contentType: "text/markdown; charset=utf-8", filename: "prompt.md"},
	},
	"claude": {
		"mcp.json":                {key: ".mcp.json", contentType: "application/json; charset=utf-8", filename: ".mcp.json"},
		"project-instructions.md": {key: "project-instructions.md", contentType: "text/markdown; charset=utf-8", filename: "project-instructions.md"},
	},
	"chatgpt": {
		"instructions.md": {key: "instructions.md", contentType: "text/markdown; charset=utf-8", filename: "instructions.md"},
	},
	"gemini": {
		"gemini-extension.json": {key: "gemini-extension.json", contentType: "application/json; charset=utf-8", filename: "gemini-extension.json"},
		"gem-instructions.md":   {key: "gem-instructions.md", contentType: "text/markdown; charset=utf-8", filename: "gem-instructions.md"},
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
	files, exists := clientFilesFor(clientID, normalizeMCPURL(mcpURL, PlaceholderMCPURL))
	if !exists {
		return "", "", "", false
	}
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

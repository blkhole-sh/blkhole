//go:generate go run gen.go

// Package agent embeds blkhole's canonical persona, MCP instructions, and agent skills.
package agent

import (
	_ "embed"
	"strings"
)

//go:embed persona.md
var Persona string

//go:embed instructions.md
var Instructions string

//go:embed skills/onboarding/SKILL.md
var OnboardingSkill string

//go:embed skills/verify/SKILL.md
var VerifySkill string

// ServerInstructions composes blkhole's canonical MCP ServerOptions.Instructions
// from persona.md and instructions.md, optionally appending the server's web setup URL.
func ServerInstructions(setupURL string) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(Persona))
	b.WriteString("\n\n")
	b.WriteString(strings.TrimSpace(Instructions))
	if u := strings.TrimSpace(setupURL); u != "" && u != "/" {
		b.WriteString("\n\nWeb setup page: ")
		b.WriteString(u)
	}
	return b.String()
}

// OnboardingPrompt returns the onboarding skill body with YAML frontmatter stripped.
func OnboardingPrompt() string {
	return strings.TrimSpace(StripFrontmatter(OnboardingSkill))
}

// VerifyPrompt returns the verify skill body with YAML frontmatter stripped.
func VerifyPrompt() string {
	return strings.TrimSpace(StripFrontmatter(VerifySkill))
}

// StripFrontmatter removes a leading YAML frontmatter block delimited by "---" lines.
// If no valid frontmatter block is present, it returns s unchanged.
func StripFrontmatter(s string) string {
	var rest string
	switch {
	case strings.HasPrefix(s, "---\n"):
		rest = s[len("---\n"):]
	case strings.HasPrefix(s, "---\r\n"):
		rest = s[len("---\r\n"):]
	default:
		return s
	}

	idx := 0
	for idx < len(rest) {
		lineEnd := strings.IndexByte(rest[idx:], '\n')
		var line string
		var next int
		if lineEnd == -1 {
			line = rest[idx:]
			next = len(rest)
		} else {
			line = rest[idx : idx+lineEnd]
			next = idx + lineEnd + 1
		}
		if strings.TrimSuffix(line, "\r") == "---" {
			return strings.TrimLeft(rest[next:], "\r\n")
		}
		idx = next
	}
	return s
}

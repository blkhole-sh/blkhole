package agent

import (
	"strings"
	"testing"
)

func TestStripFrontmatter(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "standard LF frontmatter",
			in:   "---\nname: onboarding\ndescription: test\n---\n\n# Body\n---\nMore\n",
			want: "# Body\n---\nMore\n",
		},
		{
			name: "CRLF frontmatter",
			in:   "---\r\nname: onboarding\r\n---\r\n\r\nBody",
			want: "Body",
		},
		{
			name: "no frontmatter",
			in:   "# Heading\nBody",
			want: "# Heading\nBody",
		},
		{
			name: "unclosed frontmatter returns unchanged",
			in:   "---\nname: onboarding\n# Body",
			want: "---\nname: onboarding\n# Body",
		},
		{
			name: "closing delimiter at EOF",
			in:   "---\nname: onboarding\n---",
			want: "",
		},
		{
			name: "prefix dash line is not closing delimiter",
			in:   "---\nname: onboarding\n---extra\n---\nBody",
			want: "Body",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := StripFrontmatter(tc.in); got != tc.want {
				t.Fatalf("StripFrontmatter() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEmbeddedCanonicalAssets(t *testing.T) {
	if !strings.HasPrefix(OnboardingSkill, "---\n") {
		t.Fatal("OnboardingSkill should begin with YAML frontmatter")
	}
	if !strings.Contains(OnboardingSkill, "name: onboarding") {
		t.Fatal("OnboardingSkill frontmatter should declare name: onboarding")
	}

	prompt := OnboardingPrompt()
	if strings.HasPrefix(prompt, "---") {
		t.Fatalf("OnboardingPrompt should strip frontmatter, got: %q", prompt[:min(len(prompt), 40)])
	}
	for _, want := range []string{"get_config", "set_timezone", "add_device", "set_baseline", "set_list", "set_schedule", "get_logs", "check_domain", `storage: "file"`} {
		if !strings.Contains(prompt, want) {
			t.Errorf("OnboardingPrompt missing %q", want)
		}
	}

	inst := ServerInstructions("https://blkhole.example/")
	for _, want := range []string{"blkhole", `storage: "file"`, "onboarding", "https://blkhole.example/"} {
		if !strings.Contains(inst, want) {
			t.Errorf("ServerInstructions missing %q", want)
		}
	}

	instNoURL := ServerInstructions("")
	if strings.Contains(instNoURL, "Web setup page:") {
		t.Error("ServerInstructions(\"\") should omit Web setup page suffix")
	}

	if !strings.HasPrefix(VerifySkill, "---\n") {
		t.Fatal("VerifySkill should begin with YAML frontmatter")
	}
	if !strings.Contains(VerifySkill, "name: verify") {
		t.Fatal("VerifySkill frontmatter should declare name: verify")
	}
	verifyBody := StripFrontmatter(VerifySkill)
	if strings.HasPrefix(verifyBody, "---") {
		t.Fatalf("StripFrontmatter(VerifySkill) should strip frontmatter")
	}
	for _, want := range []string{
		"read-only",
		"Manual check required",
		"scutil --dns",
		"resolvectl status",
		"Get-DnsClientServerAddress",
		"/api/ca.cer",
		"SHA-256",
		"RawContentStream.ToArray()",
		"ca-certificates.crt",
		"config.logging",
		"security.enterprise_roots.enabled",
		"network.trr.mode",
		"dns_over_https.mode",
		"iCloud Private Relay",
		"get_config",
		"get_device_setup",
		"get_logs",
		"check_domain",
	} {
		if !strings.Contains(verifyBody, want) {
			t.Errorf("VerifySkill missing %q", want)
		}
	}
}

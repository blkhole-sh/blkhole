package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

func TestConfigPathIsAbsolute(t *testing.T) {
	// A relative path would resolve against the working directory, so a service
	// started from / and a shell session would use different databases.
	got := configPath("blkhole.db")
	if !filepath.IsAbs(got) {
		t.Errorf("configPath() = %q; want an absolute path", got)
	}
	if want := filepath.Join("blkhole", "blkhole.db"); !strings.HasSuffix(got, want) {
		t.Errorf("configPath() = %q; want it to end in %q", got, want)
	}
}

func TestConfigPathExitsWithoutConfigDir(t *testing.T) {
	if os.Getenv("BLKHOLE_TEST_CONFIG_PATH") == "1" {
		configPath("blkhole.db")
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestConfigPathExitsWithoutConfigDir")
	// os.UserConfigDir only fails when it has neither variable to work from.
	cmd.Env = append(os.Environ(), "BLKHOLE_TEST_CONFIG_PATH=1", "HOME=", "XDG_CONFIG_HOME=")
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("configPath returned a path without a config directory: %s", output)
	}
	if !strings.Contains(string(output), "failed to locate config directory") {
		t.Errorf("unexpected failure output: %s", output)
	}
}

func TestRevisionFromBuildInfoIgnoresModuleVersion(t *testing.T) {
	info := &debug.BuildInfo{
		Main: debug.Module{Version: "v0.0.0-20230613-abc1234f"},
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "abcdef1234567890"},
		},
	}

	if got := revisionFromBuildInfo(info); got != "abcdef1" {
		t.Errorf("revisionFromBuildInfo() = %q; want %q", got, "abcdef1")
	}
}

func TestRevisionFromBuildInfoUsesPseudoVersionHashFallback(t *testing.T) {
	info := &debug.BuildInfo{
		Main: debug.Module{Version: "v0.0.0-20230613-abc1234f"},
	}

	if got := revisionFromBuildInfo(info); got != "abc1234" {
		t.Errorf("revisionFromBuildInfo() = %q; want %q", got, "abc1234")
	}
}

func TestRevisionFromSettings(t *testing.T) {
	tests := []struct {
		name     string
		settings []debug.BuildSetting
		want     string
	}{
		{
			name: "shortens full vcs revision",
			settings: []debug.BuildSetting{
				{Key: "vcs.revision", Value: "abcdef1234567890"},
			},
			want: "abcdef1",
		},
		{
			name: "keeps short vcs revision",
			settings: []debug.BuildSetting{
				{Key: "vcs.revision", Value: "abc1234"},
			},
			want: "abc1234",
		},
		{
			name: "empty without vcs revision",
			settings: []debug.BuildSetting{
				{Key: "other", Value: "v0.0.0-20230613-abc1234f"},
			},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := revisionFromSettings(tt.settings); got != tt.want {
				t.Errorf("revisionFromSettings() = %q; want %q", got, tt.want)
			}
		})
	}
}

func TestRevisionFromModuleVersion(t *testing.T) {
	tests := []struct {
		name    string
		version string
		want    string
	}{
		{
			name:    "shortens example pseudo-version hash",
			version: "v0.0.0-20230613-abc1234f",
			want:    "abc1234",
		},
		{
			name:    "shortens go pseudo-version hash",
			version: "v0.0.0-20230613123456-abcdef123456",
			want:    "abcdef1",
		},
		{
			name:    "shortens prerelease pseudo-version hash",
			version: "v1.2.3-pre.0.20230613123456-abcdef123456",
			want:    "abcdef1",
		},
		{
			name:    "shortens incompatible pseudo-version hash",
			version: "v2.0.1-0.20190915032832-14c0d48ead0c+incompatible",
			want:    "14c0d48",
		},
		{
			name:    "ignores release version",
			version: "v1.2.3",
			want:    "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := revisionFromModuleVersion(tt.version); got != tt.want {
				t.Errorf("revisionFromModuleVersion(%q) = %q; want %q", tt.version, got, tt.want)
			}
		})
	}
}

func TestDecodeSecretChecksByteLength(t *testing.T) {
	for _, size := range []int{0, 31, 32, 48, 64, 65} {
		secret, err := decodeSecret(strings.Repeat("ab", size))
		if size < 32 || size > 64 {
			if err == nil || !strings.Contains(err.Error(), "BLKHOLE_SECRET") {
				t.Errorf("%d bytes: expected secret length error, got %v", size, err)
			}
		} else if err != nil || len(secret) != size {
			t.Errorf("%d bytes: len=%d err=%v", size, len(secret), err)
		}
	}
	if _, err := decodeSecret(strings.Repeat("zz", 32)); err == nil {
		t.Error("accepted invalid hex")
	}
}

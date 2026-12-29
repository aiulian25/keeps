package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// pinnedImage is the default every published compose file must run: one
// release by version and digest, so the same file always runs the same image.
var pinnedImage = regexp.MustCompile(`image: \$\{KEEPS_IMAGE:-(ghcr\.io/aiulian25/keeps:\d+\.\d+\.\d+@sha256:[0-9a-f]{64})\}`)

var publishedComposeFiles = []string{"docker-compose.yml", "deploy/proxy/compose.yaml", "deploy/direct-tls/compose.yaml"}

func TestComposeFilesPinOneImmutableRelease(t *testing.T) {
	repository := filepath.Join("..", "..")
	pins := map[string]bool{}
	for _, name := range publishedComposeFiles {
		content, err := os.ReadFile(filepath.Join(repository, name))
		if err != nil {
			t.Fatal(err)
		}
		match := pinnedImage.FindSubmatch(content)
		if match == nil {
			t.Errorf("%s doesn't default to a release pinned by version and digest", name)
			continue
		}
		pins[string(match[1])] = true
	}
	if len(pins) != 1 {
		t.Fatalf("the compose files should pin one and the same release: %v", pins)
	}
	upgradeGuide, err := os.ReadFile(filepath.Join(repository, "docs", "upgrade.md"))
	if err != nil {
		t.Fatal(err)
	}
	for pin := range pins {
		if !strings.Contains(string(upgradeGuide), pin) {
			t.Errorf("docs/upgrade.md doesn't list the pinned release %s", pin)
		}
	}
}

// The published image already honours TMPDIR. It must have room for a
// database larger than the intentionally small /tmp mount, even on first use.
func TestComposeVerificationScratch(t *testing.T) {
	for _, name := range publishedComposeFiles {
		t.Run(name, func(t *testing.T) {
			content, err := os.ReadFile(filepath.Join("..", "..", name))
			if err != nil {
				t.Fatal(err)
			}
			keeps, _, _ := strings.Cut(string(content), "\n  caddy:")
			for _, setting := range []string{
				"      TMPDIR: ${TMPDIR:-/data}",
				"      - keeps_data:/data",
				"    user: \"74532:74532\"",
				"    read_only: true",
				"      - /tmp:rw,noexec,nosuid,nodev,size=64m,mode=1777",
			} {
				if !strings.Contains(keeps, "\n"+setting+"\n") {
					t.Errorf("missing Keeps setting %q", setting)
				}
			}
		})
	}
}

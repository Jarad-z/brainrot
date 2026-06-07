package handler

import (
	"strings"
	"testing"
)

// resolveContentType upgrades the Content-Type served for a blob when the stored
// mime_type is empty or the legacy application/octet-stream (which the daemon
// historically stored for every artifact). Without this, a <video>/<img> whose
// bytes arrive as octet-stream won't render in the browser.
func TestResolveContentType(t *testing.T) {
	cases := []struct {
		stored, filename, want string
	}{
		// octet-stream upgrades from the extension (the already-stored Kling mp4)
		{"application/octet-stream", "892525816545300514.mp4", "video/mp4"},
		{"application/octet-stream", "01_white.png", "image/png"},
		{"application/octet-stream", "clip.MOV", "video/quicktime"},
		// empty stored type also upgrades
		{"", "out.webp", "image/webp"},
		// a real, specific stored type is always honored, never overridden
		{"image/png", "whatever.bin", "image/png"},
		{"video/mp4", "892525816545300514.mp4", "video/mp4"},
		// octet-stream with a non-media or unknown extension stays octet-stream
		{"application/octet-stream", "noext", "application/octet-stream"},
	}
	for _, c := range cases {
		if got := resolveContentType(c.stored, c.filename); got != c.want {
			t.Errorf("resolveContentType(%q, %q) = %q, want %q", c.stored, c.filename, got, c.want)
		}
	}
}

// A stored non-media type that the daemon set (e.g. text/plain) must pass through
// unchanged and never be reclassified as media.
func TestResolveContentType_HonorsSpecificNonMedia(t *testing.T) {
	got := resolveContentType("text/markdown", "report.md")
	if got != "text/markdown" {
		t.Errorf("resolveContentType honored type = %q, want text/markdown", got)
	}
	if strings.HasPrefix(got, "image/") || strings.HasPrefix(got, "video/") {
		t.Errorf("must not reclassify a specific stored type as media")
	}
}

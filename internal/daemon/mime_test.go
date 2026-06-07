package daemon

import (
	"strings"
	"testing"
)

// detectMIME is what UploadArtifact uses to set the multipart part's Content-Type
// (instead of multipart.CreateFormFile's hardcoded application/octet-stream),
// which is what the server stores as the artifact's mime_type. Wrong MIME → the
// frontend classifies media as "other" and never previews it (the Kling .mp4 bug).
func TestDetectMIME_MediaPinnedAcrossHosts(t *testing.T) {
	// These MUST be exact regardless of the host's MIME registry — the daemon
	// runs on bare Windows where mime.TypeByExtension(".mp4") returns "".
	cases := map[string]string{
		"892525816545300514.mp4": "video/mp4",
		"clip.MOV":               "video/quicktime",
		"shot.webm":              "video/webm",
		"x.m4v":                  "video/x-m4v",
		"01_white.png":           "image/png",
		"photo.JPG":              "image/jpeg",
		"a.jpeg":                 "image/jpeg",
		"b.webp":                 "image/webp",
		"c.gif":                  "image/gif",
		"d.avif":                 "image/avif",
	}
	for name, want := range cases {
		if got := detectMIME(name); got != want {
			t.Errorf("detectMIME(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestDetectMIME_NonMediaNeverBecomesMedia(t *testing.T) {
	// Whatever the host registry returns for these, it must never be image/* or
	// video/* — else a .txt/.py would render as a broken media thumbnail.
	for _, name := range []string{"prompt.txt", "generate_whitebg.py", "items.json", "noextension"} {
		got := detectMIME(name)
		if strings.HasPrefix(got, "image/") || strings.HasPrefix(got, "video/") {
			t.Errorf("detectMIME(%q) = %q, must not be media", name, got)
		}
	}
	// A bare name with no recognizable extension falls back to octet-stream.
	if got := detectMIME("noextension"); got != "application/octet-stream" {
		t.Errorf("detectMIME(noextension) = %q, want application/octet-stream", got)
	}
}

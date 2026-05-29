package claude

import (
	"path/filepath"
	"testing"
)

// TestEncodeClaudeCwd_NewLayoutPath locks the encoding contract for the
// post-refactor card-level cwd. claude derives the jsonl directory as
// $HOME/.claude/projects/<encodeClaudeCwd(cwd)>/<sessionID>.jsonl, replacing
// every non-[A-Za-z0-9] byte with '-'. The daemon's stat at claude.go:65-69
// reconstructs this exact path to decide --resume vs --session-id, so the
// encoding MUST stay byte-identical to claude's own. Verified empirically
// against claude 2.1.156 in Step 0 of this refactor.
//
// This is the hard-cutover safety net: because the new cwd is STABLE across
// runs of the same card, the encoded path is stable, so a session created on
// the first run (--session-id) is found and resumed on the second run
// (--resume). Old (pre-refactor) jsonl files live under the OLD encoded cwd
// and are intentionally NOT migrated — they simply won't be found, and the
// first post-cutover run for each card starts a fresh session.
func TestEncodeClaudeCwd_NewLayoutPath(t *testing.T) {
	// Representative new-layout cwd (Windows-style absolute path, as the
	// daemon spawns claude with this as cmd.Dir).
	cwd := `C:\Users\dev\.brainrot\workspaces\65fc698e\_projects\c5b83f13\cards\0c1bd78a`
	got := encodeClaudeCwd(cwd)

	// Every non-alphanumeric byte -> '-'. No ':' '\' '.' '_' may survive.
	for i := 0; i < len(got); i++ {
		c := got[i]
		alnum := (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		if !alnum && c != '-' {
			t.Fatalf("encoded cwd contains non-[A-Za-z0-9-] byte %q at %d: %s", c, i, got)
		}
	}
	// Spot-check known segments survive as alnum runs separated by '-'.
	for _, seg := range []string{"Users", "dev", "brainrot", "workspaces", "65fc698e", "projects", "c5b83f13", "cards", "0c1bd78a"} {
		if !contains(got, seg) {
			t.Errorf("encoded cwd should preserve alnum segment %q; got: %s", seg, got)
		}
	}
}

// TestEncodeClaudeCwd_StableAcrossRunsForSameCard asserts the encoding is a
// pure function of the path: the same card cwd always encodes identically, so
// --resume can always relocate the jsonl. (Trivially true for a pure function;
// the test documents the invariant the resume logic depends on.)
func TestEncodeClaudeCwd_StableAcrossRunsForSameCard(t *testing.T) {
	// Two independently-built strings that denote the same cwd must encode
	// identically — that identity is what lets run 2's --resume relocate the
	// jsonl run 1 created.
	run1 := filepath.Join(`D:\root`, "_projects", "pid", "cards", "abcd1234")
	run2 := `D:\root` + string(filepath.Separator) + filepath.Join("_projects", "pid", "cards", "abcd1234")
	if encodeClaudeCwd(run1) != encodeClaudeCwd(run2) {
		t.Fatalf("same cwd must encode identically across runs:\n run1=%s\n run2=%s",
			encodeClaudeCwd(run1), encodeClaudeCwd(run2))
	}
}

func contains(haystack, needle string) bool {
	return len(needle) > 0 && len(haystack) >= len(needle) && indexOf(haystack, needle) >= 0
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

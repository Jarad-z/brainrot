package service

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// dangerArgs lists CLI flags that the daemon must never pass to the
// underlying agent process — they bypass safety controls.
var dangerArgs = map[string]struct{}{
	"--dangerously-skip-permissions": {},
}

// allowedEnvPrefixes restricts custom_env to vendor-namespaced keys only.
// We allow ANTHROPIC_*, MCP_*, CLAUDE_* and reject everything else so
// agents can't override PATH, LD_PRELOAD, etc.
var allowedEnvPrefixes = []string{"ANTHROPIC_", "MCP_", "CLAUDE_"}

var bannedEnvKeys = map[string]struct{}{
	"PATH":              {},
	"HOME":              {},
	"USER":              {},
	"LD_PRELOAD":        {},
	"LD_LIBRARY_PATH":   {},
	"DYLD_LIBRARY_PATH": {},
}

func validateAgentArgs(args []string) error {
	for _, a := range args {
		if _, bad := dangerArgs[a]; bad {
			return fmt.Errorf("agent: argument %q is forbidden (danger)", a)
		}
	}
	return nil
}

func validateAgentEnv(env map[string]string) error {
	for k := range env {
		if _, bad := bannedEnvKeys[k]; bad {
			return fmt.Errorf("agent: env key %q is forbidden", k)
		}
		ok := false
		for _, p := range allowedEnvPrefixes {
			if strings.HasPrefix(k, p) {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("agent: env key %q not in allow-list (must start with one of %v)", k, allowedEnvPrefixes)
		}
	}
	return nil
}

func validateHandle(h string) error {
	if h == "" || len(h) > 32 {
		return errors.New("agent: handle must be 1..32 chars")
	}
	for _, r := range h {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			continue
		}
		return fmt.Errorf("agent: handle has invalid char %q", r)
	}
	return nil
}

// validatePluginName accepts the same alphabet as handle (so a handle is
// always a legal default plugin name), plus permits empty string ("derive
// from handle at the daemon"). Length cap 64 matches the daemon-side
// regex defense and is comfortably under any realistic CLI limit.
func validatePluginName(s string) error {
	if s == "" {
		return nil
	}
	if len(s) > 64 {
		return fmt.Errorf("agent: plugin_name must be 1..64 chars")
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			continue
		}
		return fmt.Errorf("agent: plugin_name has invalid char %q", r)
	}
	return nil
}

// Package assets embeds built-in templates compiled into the server binary.
package assets

import (
	_ "embed"
)

//go:embed agents/jeff/CLAUDE.md
var jeffInstructions string

// JeffInstructions returns the built-in Jeff manager agent's CLAUDE.md
// instructions, embedded at build time. Used by Project.Create to provision
// a per-project Jeff agent.
func JeffInstructions() string {
	return jeffInstructions
}

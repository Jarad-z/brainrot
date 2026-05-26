// brainrot is the official CLI for brainrot.
//
// It talks to a brainrot server over /api/v1, authenticated with either a
// Personal Access Token ("brp_..." via $BRAINROT_TOKEN or ~/.brainrot/cli.json)
// or an interactive `brainrot auth login` flow.
//
// Two modes share one binary:
//   - Human interactive: a developer types `brainrot task list ...`
//   - Agent embedded:    a SKILL.md in a daemon-spawned `claude` workdir
//                        shells out to `brainrot message append ...`
//
// Output mode auto-detects: tty → human table, otherwise → json.
// Pass --output to override.
package main

import (
	"fmt"
	"os"

	"github.com/zhangtema/brainrot/cmd/brainrot/cmd"
)

func main() {
	if err := cmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

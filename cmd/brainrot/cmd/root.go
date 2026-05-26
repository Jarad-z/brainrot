package cmd

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

// Global flag values, populated by Cobra before any RunE.
var (
	flagServer    string
	flagToken     string
	flagWorkspace string
	flagOutput    string
)

// cliState holds shared state between commands; child commands look up the
// configured client through here. We construct it lazily in PersistentPreRunE
// so config file + env are loaded exactly once.
type cliState struct {
	cli *client
}

var rt = &cliState{}

var rootCmd = &cobra.Command{
	Use:   "brainrot",
	Short: "Official CLI for brainrot — operate workspaces, tasks, messages, and plugins.",
	Long: `brainrot is the CLI driver for brainrot.

It is usable two ways:

  1. As a human, after running 'brainrot auth login' to mint a PAT.
  2. From bash inside an agent workdir; daemon pre-populates $BRAINROT_TOKEN.

Resources operated:

  workspaces, projects, tasks, messages, runs, approvals, agents, plugins.

Every command supports --output json (default in non-tty) for scripting.`,
	SilenceUsage:  true,
	SilenceErrors: true,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		// Skip config loading for `auth login` — it's the bootstrap.
		if cmd.Name() == "login" {
			return nil
		}
		cfg, err := loadConfig()
		if err != nil {
			return fmt.Errorf("could not load config: %w", err)
		}
		// Flag > env > config-file precedence.
		if flagServer == "" {
			flagServer = firstNonEmpty(os.Getenv("BRAINROT_SERVER_URL"), cfg.Server, "http://localhost:8080")
		}
		if flagToken == "" {
			flagToken = firstNonEmpty(os.Getenv("BRAINROT_TOKEN"), cfg.Token)
		}
		if flagWorkspace == "" {
			flagWorkspace = firstNonEmpty(os.Getenv("BRAINROT_WORKSPACE_ID"), cfg.Workspace)
		}
		if flagOutput == "" {
			if isTTY(os.Stdout) {
				flagOutput = "table"
			} else {
				flagOutput = "json"
			}
		}
		rt.cli = newClient(flagServer, flagToken)
		return nil
	},
}

func init() {
	rootCmd.PersistentFlags().StringVar(&flagServer, "server", "", "brainrot server base URL (env: BRAINROT_SERVER_URL)")
	rootCmd.PersistentFlags().StringVar(&flagToken, "token", "", "PAT used for Bearer auth (env: BRAINROT_TOKEN)")
	rootCmd.PersistentFlags().StringVar(&flagWorkspace, "workspace", "", "workspace UUID (env: BRAINROT_WORKSPACE_ID)")
	rootCmd.PersistentFlags().StringVar(&flagOutput, "output", "", "output format: json or table (default: table on tty, json otherwise)")
}

// Execute is the package entry point invoked by main().
func Execute() error {
	return rootCmd.Execute()
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

// agentView mirrors backend/docs/API.md §Agent. Heavy fields (skills/commands/
// subagents/hooks/mcp_config) are kept as RawMessage because the human table
// view only shows summary cols; --output json shows everything.
type agentView struct {
	ID                string          `json:"id"`
	WorkspaceID       string          `json:"workspace_id"`
	RuntimeID         string          `json:"runtime_id"`
	Handle            string          `json:"handle"`
	Name              string          `json:"name"`
	Description       string          `json:"description"`
	Instructions      string          `json:"instructions"`
	InstructionsBytes int             `json:"instructions_bytes"`
	PluginName        string          `json:"plugin_name,omitempty"`
	BackendType       string          `json:"backend_type"`
	Model             string          `json:"model,omitempty"`
	Visibility        string          `json:"visibility,omitempty"`
	PublishedAt       *string         `json:"published_at,omitempty"`
	CustomEnv         json.RawMessage `json:"custom_env,omitempty"`
	CustomArgs        json.RawMessage `json:"custom_args,omitempty"`
	McpConfig         json.RawMessage `json:"mcp_config,omitempty"`
	Skills            json.RawMessage `json:"skills,omitempty"`
	Commands          json.RawMessage `json:"commands,omitempty"`
	Subagents         json.RawMessage `json:"subagents,omitempty"`
	Hooks             json.RawMessage `json:"hooks,omitempty"`
	Archived          bool            `json:"archived"`
	CreatedAt         string          `json:"created_at"`
	UpdatedAt         string          `json:"updated_at"`
}

var agentCmd = &cobra.Command{
	Use:   "agent",
	Short: "Read agents.",
}

var agentListCmd = &cobra.Command{
	Use:   "list",
	Short: "List agents in a workspace.",
	RunE: func(cmd *cobra.Command, args []string) error {
		ws := flagWorkspace
		if ws == "" {
			return errors.New("--workspace or BRAINROT_WORKSPACE_ID is required")
		}
		var rows []agentView
		if err := rt.cli.get("/api/v1/workspaces/"+ws+"/agents", &rows); err != nil {
			return err
		}
		return emit(rows, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "ID\tHANDLE\tNAME\tMODEL\tARCHIVED")
			for _, r := range rows {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%t\n", r.ID, r.Handle, r.Name, r.Model, r.Archived)
			}
		})
	},
}

var agentGetCmd = &cobra.Command{
	Use:   "get <agent-id>",
	Short: "Show a single agent.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var a agentView
		if err := rt.cli.get("/api/v1/agents/"+args[0], &a); err != nil {
			return err
		}
		return emit(a, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "FIELD\tVALUE")
			fmt.Fprintf(w, "ID\t%s\n", a.ID)
			fmt.Fprintf(w, "Handle\t%s\n", a.Handle)
			fmt.Fprintf(w, "Name\t%s\n", a.Name)
			fmt.Fprintf(w, "Model\t%s\n", a.Model)
			fmt.Fprintf(w, "Description\t%s\n", a.Description)
			fmt.Fprintf(w, "InstructionsBytes\t%d\n", a.InstructionsBytes)
			fmt.Fprintf(w, "Visibility\t%s\n", a.Visibility)
			fmt.Fprintf(w, "Archived\t%t\n", a.Archived)
		})
	},
}

func init() {
	agentCmd.AddCommand(agentListCmd, agentGetCmd)
	rootCmd.AddCommand(agentCmd)
}

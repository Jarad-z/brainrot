package cmd

import (
	"errors"
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

type projectView struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspace_id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	CreatedAt   string `json:"created_at"`
}

var projectCmd = &cobra.Command{
	Use:   "project",
	Short: "Read brainrot projects.",
}

var projectListCmd = &cobra.Command{
	Use:   "list",
	Short: "List projects in a workspace.",
	RunE: func(cmd *cobra.Command, args []string) error {
		ws := flagWorkspace
		if ws == "" {
			return errors.New("--workspace or BRAINROT_WORKSPACE_ID is required")
		}
		var rows []projectView
		if err := rt.cli.get("/api/v1/workspaces/"+ws+"/projects", &rows); err != nil {
			return err
		}
		return emit(rows, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "ID\tNAME\tCREATED")
			for _, r := range rows {
				fmt.Fprintf(w, "%s\t%s\t%s\n", r.ID, r.Name, r.CreatedAt)
			}
		})
	},
}

var projectGetCmd = &cobra.Command{
	Use:   "get <project-id>",
	Short: "Show a single project.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var p projectView
		if err := rt.cli.get("/api/v1/projects/"+args[0], &p); err != nil {
			return err
		}
		return emit(p, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "FIELD\tVALUE")
			fmt.Fprintf(w, "ID\t%s\n", p.ID)
			fmt.Fprintf(w, "Workspace\t%s\n", p.WorkspaceID)
			fmt.Fprintf(w, "Name\t%s\n", p.Name)
			fmt.Fprintf(w, "Description\t%s\n", p.Description)
			fmt.Fprintf(w, "Created\t%s\n", p.CreatedAt)
		})
	},
}

func init() {
	projectCmd.AddCommand(projectListCmd, projectGetCmd)
	rootCmd.AddCommand(projectCmd)
}

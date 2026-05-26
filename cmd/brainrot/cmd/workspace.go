package cmd

import (
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

// workspaceView mirrors the server's Workspace JSON shape. We intentionally
// don't import backend/internal/service types — keeps the CLI's deps light
// and lets the wire schema (snake_case) be the source of truth.
type workspaceView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	OwnerID   string `json:"owner_id"`
	Role      string `json:"role,omitempty"`
	CreatedAt string `json:"created_at"`
}

type memberView struct {
	UserID    string `json:"user_id"`
	Name      string `json:"name,omitempty"`
	Email     string `json:"email,omitempty"`
	Role      string `json:"role"`
	JoinedAt  string `json:"joined_at"`
}

var workspaceCmd = &cobra.Command{
	Use:   "workspace",
	Short: "Operate brainrot workspaces.",
}

var workspaceListCmd = &cobra.Command{
	Use:   "list",
	Short: "List workspaces you can access.",
	RunE: func(cmd *cobra.Command, args []string) error {
		var rows []workspaceView
		if err := rt.cli.get("/api/v1/workspaces", &rows); err != nil {
			return err
		}
		return emit(rows, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "ID\tSLUG\tNAME\tROLE")
			for _, r := range rows {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.ID, r.Slug, r.Name, r.Role)
			}
		})
	},
}

var workspaceGetCmd = &cobra.Command{
	Use:   "get <ws-id>",
	Short: "Show a single workspace.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var ws workspaceView
		if err := rt.cli.get("/api/v1/workspaces/"+args[0], &ws); err != nil {
			return err
		}
		return emit(ws, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "FIELD\tVALUE")
			fmt.Fprintf(w, "ID\t%s\n", ws.ID)
			fmt.Fprintf(w, "Slug\t%s\n", ws.Slug)
			fmt.Fprintf(w, "Name\t%s\n", ws.Name)
			fmt.Fprintf(w, "Owner\t%s\n", ws.OwnerID)
			fmt.Fprintf(w, "Created\t%s\n", ws.CreatedAt)
		})
	},
}

var workspaceMembersCmd = &cobra.Command{
	Use:   "members <ws-id>",
	Short: "List members of a workspace.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var rows []memberView
		if err := rt.cli.get("/api/v1/workspaces/"+args[0]+"/members", &rows); err != nil {
			return err
		}
		return emit(rows, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "USER_ID\tROLE\tNAME\tEMAIL")
			for _, r := range rows {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.UserID, r.Role, r.Name, r.Email)
			}
		})
	},
}

func init() {
	workspaceCmd.AddCommand(workspaceListCmd, workspaceGetCmd, workspaceMembersCmd)
	rootCmd.AddCommand(workspaceCmd)
}

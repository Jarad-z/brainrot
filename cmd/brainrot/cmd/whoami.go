package cmd

import (
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

type meResp struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

var whoamiCmd = &cobra.Command{
	Use:   "whoami",
	Short: "Print the user behind the current PAT.",
	RunE: func(cmd *cobra.Command, args []string) error {
		if rt.cli.token == "" {
			return fmt.Errorf("no token configured — run `brainrot auth login` or set BRAINROT_TOKEN")
		}
		var me meResp
		if err := rt.cli.get("/api/v1/me", &me); err != nil {
			return err
		}
		return emit(me, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "FIELD\tVALUE")
			fmt.Fprintf(w, "ID\t%s\n", me.ID)
			fmt.Fprintf(w, "Email\t%s\n", me.Email)
			fmt.Fprintf(w, "Name\t%s\n", me.Name)
		})
	},
}

func init() {
	rootCmd.AddCommand(whoamiCmd)
}

package cmd

import (
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

type runView struct {
	ID               string  `json:"id"`
	WorkspaceID      string  `json:"workspace_id"`
	TaskCardID       string  `json:"task_card_id"`
	AgentID          string  `json:"agent_id"`
	RuntimeID        string  `json:"runtime_id"`
	TriggerMessageID *string `json:"trigger_message_id"`
	Status           string  `json:"status"`
	Error            string  `json:"error,omitempty"`
	CreatedAt        string  `json:"created_at"`
	ClaimedAt        *string `json:"claimed_at"`
	StartedAt        *string `json:"started_at"`
	FinishedAt       *string `json:"finished_at"`
}

var runCmd = &cobra.Command{
	Use:   "run",
	Short: "Read agent run history on a task.",
}

var runListCmd = &cobra.Command{
	Use:   "list <task-id>",
	Short: "List runs on a task card (newest first).",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var rows []runView
		if err := rt.cli.get("/api/v1/tasks/"+args[0]+"/runs", &rows); err != nil {
			return err
		}
		return emit(rows, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "ID\tSTATUS\tAGENT\tCREATED\tFINISHED")
			for _, r := range rows {
				finished := ""
				if r.FinishedAt != nil {
					finished = *r.FinishedAt
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.ID, r.Status, r.AgentID, r.CreatedAt, finished)
			}
		})
	},
}

func init() {
	runCmd.AddCommand(runListCmd)
	rootCmd.AddCommand(runCmd)
}

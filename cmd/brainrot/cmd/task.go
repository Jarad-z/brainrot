package cmd

import (
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

type taskView struct {
	ID          string `json:"id"`
	ProjectID   string `json:"project_id"`
	Title       string `json:"title"`
	Summary     string `json:"summary"`
	Status      string `json:"status"`
	SortOrder   int    `json:"sort_order"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

var taskCmd = &cobra.Command{
	Use:   "task",
	Short: "Read brainrot tasks.",
}

var taskListCmd = &cobra.Command{
	Use:   "list",
	Short: "List tasks in a project.",
	RunE: func(cmd *cobra.Command, args []string) error {
		pid, _ := cmd.Flags().GetString("project")
		if pid == "" {
			return fmt.Errorf("--project is required")
		}
		var rows []taskView
		if err := rt.cli.get("/api/v1/projects/"+pid+"/tasks", &rows); err != nil {
			return err
		}
		return emit(rows, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "ID\tSTATUS\tTITLE\tCREATED")
			for _, r := range rows {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.ID, r.Status, r.Title, r.CreatedAt)
			}
		})
	},
}

var taskGetCmd = &cobra.Command{
	Use:   "get <task-id>",
	Short: "Show a single task card.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var t taskView
		if err := rt.cli.get("/api/v1/tasks/"+args[0], &t); err != nil {
			return err
		}
		return emit(t, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "FIELD\tVALUE")
			fmt.Fprintf(w, "ID\t%s\n", t.ID)
			fmt.Fprintf(w, "Project\t%s\n", t.ProjectID)
			fmt.Fprintf(w, "Title\t%s\n", t.Title)
			fmt.Fprintf(w, "Status\t%s\n", t.Status)
			fmt.Fprintf(w, "Summary\t%s\n", t.Summary)
			fmt.Fprintf(w, "Created\t%s\n", t.CreatedAt)
		})
	},
}

func init() {
	taskListCmd.Flags().String("project", "", "project UUID")
	taskCmd.AddCommand(taskListCmd, taskGetCmd)
	rootCmd.AddCommand(taskCmd)
}

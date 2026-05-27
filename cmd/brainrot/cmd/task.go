package cmd

import (
	"errors"
	"fmt"
	"text/tabwriter"

	"github.com/google/uuid"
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
	Short: "Read, create, rename, and dispatch task cards.",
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

// task create — POST /api/v1/projects/{pid}/tasks
var (
	tcProject   string
	tcTitle     string
	tcSummary   string
	tcSortOrder float64
)

var taskCreateCmd = &cobra.Command{
	Use:   "create",
	Short: "Create a new task card in a project.",
	RunE: func(cmd *cobra.Command, args []string) error {
		if tcProject == "" {
			return errors.New("--project is required")
		}
		if tcTitle == "" {
			return errors.New("--title is required")
		}
		body := map[string]any{
			"title":      tcTitle,
			"summary":    tcSummary,
			"sort_order": tcSortOrder,
		}
		var out taskView
		if err := rt.cli.post("/api/v1/projects/"+tcProject+"/tasks", body, &out); err != nil {
			return err
		}
		return emit(out, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "FIELD\tVALUE")
			fmt.Fprintf(w, "ID\t%s\n", out.ID)
			fmt.Fprintf(w, "Project\t%s\n", out.ProjectID)
			fmt.Fprintf(w, "Title\t%s\n", out.Title)
			fmt.Fprintf(w, "Summary\t%s\n", out.Summary)
			fmt.Fprintf(w, "Status\t%s\n", out.Status)
		})
	},
}

// task update — PATCH /api/v1/tasks/{id} with {title?, summary?}.
// The server returns 204; we re-GET so the caller sees the new state in one go.
var (
	tuTitle   string
	tuSummary string
)

var taskUpdateCmd = &cobra.Command{
	Use:   "update <task-id>",
	Short: "Rename or re-summarize a task card.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		titleSet := cmd.Flags().Changed("title")
		summarySet := cmd.Flags().Changed("summary")
		if !titleSet && !summarySet {
			return errors.New("nothing to update (set --title and/or --summary)")
		}
		body := map[string]any{}
		if titleSet {
			body["title"] = tuTitle
		}
		if summarySet {
			body["summary"] = tuSummary
		}
		if err := rt.cli.patch("/api/v1/tasks/"+args[0], body, nil); err != nil {
			return err
		}
		var t taskView
		if err := rt.cli.get("/api/v1/tasks/"+args[0], &t); err != nil {
			return err
		}
		return emit(t, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "FIELD\tVALUE")
			fmt.Fprintf(w, "ID\t%s\n", t.ID)
			fmt.Fprintf(w, "Title\t%s\n", t.Title)
			fmt.Fprintf(w, "Summary\t%s\n", t.Summary)
			fmt.Fprintf(w, "Status\t%s\n", t.Status)
		})
	},
}

// task dispatch — thin wrapper for "post a message on another card and
// trigger an agent run there." Same wire shape as `message append
// --mention-agent`; lives under `task` because the cross-card workflow is
// what agents are looking for in `brainrot task --help`.
var (
	tdAgent        string
	tdContent      string
	tdContentFile  string
	tdContentStdin bool
)

var taskDispatchCmd = &cobra.Command{
	Use:   "dispatch <task-id>",
	Short: "Post a message on a (possibly sibling) task card and dispatch an agent run there.",
	Long: `Post a message on the named task card with the given agent mentioned —
the server enqueues a fresh run for that agent on that card.

WARNING: this is the cross-card equivalent of 'message append --mention-agent'.
Use ONLY for the initial dispatch of a sub-task. NEVER use as an
acknowledgment / thanks / final aggregation: it creates agent-to-agent loops
that bill you continuously.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if tdAgent == "" {
			return errors.New("--agent is required")
		}
		// Catch the "I passed a handle instead of a UUID" case client-side.
		// Server-side, internal/service/message.go silently drops mentions
		// that don't parse as UUID — the POST would succeed with RunsEnqueued=0
		// and the operator would think the dispatch worked.
		if _, err := uuid.Parse(tdAgent); err != nil {
			return fmt.Errorf("--agent must be a UUID, got %q (look up the agent's id with `brainrot agent list`)", tdAgent)
		}
		text, err := readContent(tdContent, tdContentFile, tdContentStdin)
		if err != nil {
			return err
		}
		body := map[string]any{
			"content": map[string]any{
				"text":     text,
				"mentions": []string{tdAgent},
			},
		}
		var out struct {
			Message messageView `json:"message"`
			Runs    []struct {
				RunID     string `json:"RunID"`
				AgentID   string `json:"AgentID"`
				RuntimeID string `json:"RuntimeID"`
			} `json:"runs"`
		}
		if err := rt.cli.post("/api/v1/tasks/"+args[0]+"/messages", body, &out); err != nil {
			return err
		}
		for _, run := range out.Runs {
			fmt.Fprintf(cmd.ErrOrStderr(), "note: dispatched run %s to agent %s on task %s\n",
				run.RunID, run.AgentID, args[0])
		}
		// No run enqueued means the message landed but the server didn't act
		// on the mention — usually the agent isn't a member of this card's
		// workspace, or a run is already active. Fail loudly with a non-zero
		// exit so callers (skills, scripts) don't proceed thinking work was
		// dispatched.
		if len(out.Runs) == 0 {
			fmt.Fprintf(cmd.ErrOrStderr(),
				"warning: no run was enqueued — agent %s may not be a member of this card's workspace, or a run is already active on task %s\n",
				tdAgent, args[0])
			return errors.New("dispatch produced no run; see stderr for likely causes")
		}
		return emit(out, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "FIELD\tVALUE")
			fmt.Fprintf(w, "MessageID\t%s\n", out.Message.ID)
			fmt.Fprintf(w, "TaskCard\t%s\n", out.Message.TaskCardID)
			fmt.Fprintf(w, "Created\t%s\n", out.Message.CreatedAt)
			fmt.Fprintf(w, "RunsEnqueued\t%d\n", len(out.Runs))
			for _, r := range out.Runs {
				fmt.Fprintf(w, "  run %s\t agent %s\n", r.RunID, r.AgentID)
			}
		})
	},
}

func init() {
	taskListCmd.Flags().String("project", "", "project UUID")

	taskCreateCmd.Flags().StringVar(&tcProject, "project", "", "project UUID (required)")
	taskCreateCmd.Flags().StringVar(&tcTitle, "title", "", "card title (required)")
	taskCreateCmd.Flags().StringVar(&tcSummary, "summary", "", "card summary")
	taskCreateCmd.Flags().Float64Var(&tcSortOrder, "sort-order", 0, "sort key within project (default 0)")

	taskUpdateCmd.Flags().StringVar(&tuTitle, "title", "", "new title")
	taskUpdateCmd.Flags().StringVar(&tuSummary, "summary", "", "new summary")

	taskDispatchCmd.Flags().StringVar(&tdAgent, "agent", "", "agent UUID to dispatch to (required); enqueues a run on the target card")
	taskDispatchCmd.Flags().StringVar(&tdContent, "content", "", `inline body (escapes \n \t)`)
	taskDispatchCmd.Flags().StringVar(&tdContentFile, "content-file", "", "read body from file (required on Windows for non-ASCII)")
	taskDispatchCmd.Flags().BoolVar(&tdContentStdin, "content-stdin", false, "read body from stdin (heredoc)")

	taskCmd.AddCommand(taskListCmd, taskGetCmd, taskCreateCmd, taskUpdateCmd, taskDispatchCmd)
	rootCmd.AddCommand(taskCmd)
}

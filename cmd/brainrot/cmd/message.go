package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

// messageView mirrors the server's Message shape — content/metadata are
// already JSON objects on the wire (server decodes the jsonb columns in
// MessageView before sending), so we decode them as RawMessage and let the
// user see them as-is in --output json.
type messageView struct {
	ID         string          `json:"id"`
	TaskCardID string          `json:"task_card_id"`
	AuthorID   string          `json:"author_id"`
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	Metadata   json.RawMessage `json:"metadata"`
	ParentID   *string         `json:"parent_id,omitempty"`
	Seq        *int            `json:"seq,omitempty"`
	CreatedAt  string          `json:"created_at"`
}

// messageListResp covers both response shapes the server uses:
//   - No params  → raw []Message
//   - With limit → { messages, next_cursor }
//
// We try the cursored shape first, then fall back to the array form.
type messageListResp struct {
	Messages   []messageView `json:"messages"`
	NextCursor string        `json:"next_cursor"`
}

var messageCmd = &cobra.Command{
	Use:   "message",
	Short: "Read and append task messages.",
}

var messageListCmd = &cobra.Command{
	Use:   "list <task-id>",
	Short: "List messages on a task card (oldest-first; cursor-paginated when --limit set).",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		limit, _ := cmd.Flags().GetString("limit")
		before, _ := cmd.Flags().GetString("before")
		path := withQuery("/api/v1/tasks/"+args[0]+"/messages", map[string]string{
			"limit":  limit,
			"before": before,
		})
		// When --limit is set we expect the cursored shape; otherwise the
		// array shape. Try cursored first.
		if limit != "" {
			var resp messageListResp
			if err := rt.cli.get(path, &resp); err != nil {
				return err
			}
			return emit(resp, func(w *tabwriter.Writer) {
				printMessageTable(w, resp.Messages)
				if resp.NextCursor != "" {
					fmt.Fprintf(w, "\n# next_cursor: %s\n", resp.NextCursor)
				}
			})
		}
		var rows []messageView
		if err := rt.cli.get(path, &rows); err != nil {
			return err
		}
		return emit(rows, func(w *tabwriter.Writer) { printMessageTable(w, rows) })
	},
}

func printMessageTable(w *tabwriter.Writer, rows []messageView) {
	fmt.Fprintln(w, "ID\tROLE\tAUTHOR\tCREATED")
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.ID, r.Role, r.AuthorID, r.CreatedAt)
	}
}

// `brainrot message append` is the v1 write path.
//
// Body shape on the wire (per backend/docs/API.md §消息):
//
//   { "content": { "text": "...", "mentions": ["<agent-uuid>", ...] } }
//
// The CLI builds that envelope from --content / --mention-* flags.
// Members get notified but don't get a run; agents get a run.

var (
	apContent        string
	apContentFile    string
	apContentStdin   bool
	apMentionAgents  []string
	apMentionMembers []string
	apAttachments    []string
	apParent         string
)

var messageAppendCmd = &cobra.Command{
	Use:   "append <task-id>",
	Short: "Append a message to a task card.",
	Long: `Append a message to a task card. Exactly one of --content / --content-file /
--content-stdin must be set.

WARNING: --mention-agent has a SIDE EFFECT — every mentioned agent is
enqueued for a new run on this task card. Use ONLY for the initial dispatch
of a sub-task. NEVER use for acknowledgments, thanks, or final aggregations:
it creates agent-to-agent loops that bill you continuously. When in doubt,
omit this flag and refer to the agent by plain name in the message body.

--mention-member just delivers a notification; no run is enqueued.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(apAttachments) > 0 {
			return errors.New("--attachment is not implemented yet in v1; upload via web UI for now")
		}
		text, err := readContent(apContent, apContentFile, apContentStdin)
		if err != nil {
			return err
		}
		body := map[string]any{
			"content": map[string]any{
				"text":     text,
				"mentions": apMentionAgents,
			},
		}
		if len(apMentionMembers) > 0 {
			body["content"].(map[string]any)["member_mentions"] = apMentionMembers
		}
		if apParent != "" {
			body["parent_id"] = apParent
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

		// Loud side-effect notice on stderr so the calling agent sees it
		// in its conversation history — matches the multica pattern.
		for _, run := range out.Runs {
			fmt.Fprintf(cmd.ErrOrStderr(), "note: enqueued a run for agent %s (run %s)\n", run.AgentID, run.RunID)
		}

		return emit(out, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "FIELD\tVALUE")
			fmt.Fprintf(w, "MessageID\t%s\n", out.Message.ID)
			fmt.Fprintf(w, "Created\t%s\n", out.Message.CreatedAt)
			fmt.Fprintf(w, "RunsEnqueued\t%d\n", len(out.Runs))
			for _, r := range out.Runs {
				fmt.Fprintf(w, "  run %s\t agent %s\n", r.RunID, r.AgentID)
			}
		})
	},
}

func init() {
	messageListCmd.Flags().String("limit", "", "page size (1-500); when set, response is cursor-paginated")
	messageListCmd.Flags().String("before", "", "RFC3339Nano cursor for the next page")

	messageAppendCmd.Flags().StringVar(&apContent, "content", "", `inline body (escapes \n \t)`)
	messageAppendCmd.Flags().StringVar(&apContentFile, "content-file", "", "read body from file (binary-safe; required on Windows for non-ASCII)")
	messageAppendCmd.Flags().BoolVar(&apContentStdin, "content-stdin", false, "read body from stdin (heredoc)")
	messageAppendCmd.Flags().StringSliceVar(&apMentionAgents, "mention-agent", nil, "agent UUID to mention; SIDE EFFECT: enqueues a run (repeatable)")
	messageAppendCmd.Flags().StringSliceVar(&apMentionMembers, "mention-member", nil, "user UUID to notify (repeatable; no run side-effect)")
	messageAppendCmd.Flags().StringSliceVar(&apAttachments, "attachment", nil, "local file path to attach (not implemented in v1)")
	messageAppendCmd.Flags().StringVar(&apParent, "parent", "", "parent message UUID (reply)")

	messageCmd.AddCommand(messageListCmd, messageAppendCmd)
	rootCmd.AddCommand(messageCmd)
}

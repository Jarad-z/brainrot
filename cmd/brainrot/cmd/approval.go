package cmd

import (
	"encoding/json"
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

// approvalView mirrors the TaskApprovalItem shape from backend/docs/API.md.
// tool_input is left as RawMessage because it's base64-encoded jsonb on the
// REST wire — printing it raw is more honest than decoding wrong; agents
// that need the decoded form should hit the WS event (`approval.requested`)
// which delivers the decoded object.
type approvalView struct {
	ID          string          `json:"id"`
	RunID       string          `json:"run_id"`
	ToolName    string          `json:"tool_name"`
	ToolInput   json.RawMessage `json:"tool_input"` // base64 jsonb
	Status      string          `json:"status"`
	Decision    string          `json:"decision,omitempty"`
	Note        string          `json:"note,omitempty"`
	ExpiresAt   string          `json:"expires_at"`
	AgentID     string          `json:"agent_id"`
	AgentHandle string          `json:"agent_handle"`
	CreatedAt   string          `json:"created_at"`
	DecidedAt   *string         `json:"decided_at,omitempty"`
}

var approvalCmd = &cobra.Command{
	Use:   "approval",
	Short: "Read approval requests.",
}

var approvalListCmd = &cobra.Command{
	Use:   "list <task-id>",
	Short: "List approval requests on a task card.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		var rows []approvalView
		if err := rt.cli.get("/api/v1/tasks/"+args[0]+"/approvals", &rows); err != nil {
			return err
		}
		return emit(rows, func(w *tabwriter.Writer) {
			fmt.Fprintln(w, "ID\tSTATUS\tTOOL\tAGENT\tCREATED")
			for _, r := range rows {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.ID, r.Status, r.ToolName, r.AgentHandle, r.CreatedAt)
			}
		})
	},
}

func init() {
	approvalCmd.AddCommand(approvalListCmd)
	rootCmd.AddCommand(approvalCmd)
}

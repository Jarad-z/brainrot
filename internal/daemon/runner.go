package daemon

import (
	"context"
	"log"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

func (d *Daemon) handleTask(parent context.Context, t protocol.ClaimedTask) {
	ctx, cancel := context.WithCancel(parent)
	run := &Run{ID: t.RunID, Cancel: cancel, approvalChans: map[uuid.UUID]chan backend.ApprovalDecision{}}
	d.runs.Store(t.RunID, run)
	defer d.runs.Delete(t.RunID)

	wd, err := d.prepareWorkdir(t.RunID, t.TaskCardID)
	if err != nil {
		_ = d.Client.Complete(ctx, t.RunID, protocol.CompleteReq{Status: "failed", Error: err.Error()})
		return
	}

	bt := backend.Task{
		RunID:        t.RunID.String(),
		WorkspaceID:  t.WorkspaceID.String(),
		TaskCardID:   t.TaskCardID.String(),
		AgentHandle:  t.AgentSnapshot.Handle,
		AgentName:    t.AgentSnapshot.Name,
		Instructions: t.AgentSnapshot.Instructions,
		Model:        t.AgentSnapshot.Model,
		CustomEnv:    t.AgentSnapshot.CustomEnv,
		CustomArgs:   t.AgentSnapshot.CustomArgs,
		MCPConfig:    t.AgentSnapshot.MCPConfig,
		SessionID:    t.SessionID,
		TriggerText:  t.TriggerText,
	}
	b := d.BackendFactory(bt)

	seq := 0
	err = b.Execute(ctx, wd, bt, func(ev backend.Event) {
		if ev.Type == "permission_request" {
			d.handlePermissionRequest(ctx, t.RunID, ev, b)
			return
		}
		seq++
		mr := protocol.MessageReport{Seq: seq, Role: "agent", Content: map[string]any{
			"type":    ev.Type,
			"payload": string(ev.Payload),
		}}
		if e := d.Client.ReportMessage(ctx, t.RunID, mr); e != nil {
			log.Printf("report message run=%s: %v", t.RunID, e)
		}
	})

	status := "done"
	errStr := ""
	if err != nil {
		if ctx.Err() != nil {
			status = "canceled"
		} else {
			status = "failed"
			errStr = err.Error()
		}
	}

	if files, scanErr := d.scanNewFiles(wd); scanErr == nil {
		for _, p := range files {
			if _, e := d.Client.UploadArtifact(ctx, t.RunID, p); e != nil {
				log.Printf("upload artifact %s: %v", p, e)
			}
		}
	}

	sessionID := ""
	if sg, ok := b.(interface{ SessionID() string }); ok {
		sessionID = sg.SessionID()
	}
	_ = d.Client.Complete(ctx, t.RunID, protocol.CompleteReq{Status: status, Error: errStr, SessionID: sessionID})
}

// handlePermissionRequest is wired in Phase 7; placeholder for now.
func (d *Daemon) handlePermissionRequest(ctx context.Context, runID uuid.UUID, ev backend.Event, b backend.Backend) {
	b.WriteApproval("placeholder", backend.ApprovalApproved)
}

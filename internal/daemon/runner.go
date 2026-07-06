package daemon

import (
	"context"
	"encoding/json"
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

	wd, err := d.prepareWorkdir(ctx, t.RunID, t.WorkspaceID, t.ProjectID, t.TaskCardID, t.AgentSnapshot.ID)
	if err != nil {
		log.Printf("handleTask: prepareWorkdir run=%s: %v", t.RunID, err)
		_ = d.Client.Complete(ctx, t.RunID, protocol.CompleteReq{Status: "failed", Error: err.Error()})
		return
	}
	// Mark this card active for the duration of the run so
	// reconcileProjectArtifacts (called below, and by any concurrent run on a
	// SIBLING card) does not prune this card's pooled artifacts — they may be
	// fresh outputs the agent produces during this run but hasn't uploaded
	// yet. Stored AFTER prepareWorkdir succeeds and BEFORE the reconciles, so
	// the about-to-run card is already protected when its own reconcile runs.
	// Deleted on return so a later reconcile can re-align the card to a newer
	// version produced on another daemon. See Daemon.activeCards.
	d.activeCards.Store(t.TaskCardID, struct{}{})
	defer d.activeCards.Delete(t.TaskCardID)

	// The lock is normally released explicitly just before Complete() so the
	// server can promote a queued run on the same (card, agent) immediately
	// without colliding with this run's still-held lock. This deferred release
	// is a safety net for panics / early returns before the explicit release.
	lockReleased := false
	defer func() {
		if !lockReleased {
			releaseWorkdirLock(wd)
		}
	}()
	log.Printf("handleTask: workdir=%s run=%s", wd, t.RunID)

	beforeSnap, snapErr := snapshotWorkdir(wd)
	if snapErr != nil {
		log.Printf("handleTask: snapshot workdir run=%s: %v", t.RunID, snapErr)
		beforeSnap = WorkdirSnapshot{}
	}

	// Reconcile the per-project asset cache. Non-fatal: the agent runs with
	// whatever made it onto disk (possibly nothing), and we log so we notice
	// chronic failures.
	assetsDir, aErr := d.reconcileProjectAssets(ctx, t.ProjectID, t.Assets)
	if aErr != nil {
		log.Printf("handleTask: reconcile assets run=%s project=%s: %v", t.RunID, t.ProjectID, aErr)
	}
	// Same treatment for the cross-card artifact pool: every non-excluded
	// artifact across the project, organized into <cardShort>-<title>/
	// subdirectories so this card's agent can read outputs from sibling
	// cards in the same project.
	artifactsDir, arErr := d.reconcileProjectArtifacts(ctx, t.ProjectID, t.Artifacts)
	if arErr != nil {
		log.Printf("handleTask: reconcile artifacts run=%s project=%s: %v", t.RunID, t.ProjectID, arErr)
	}

	// Fetch any attached plugin zips into the daemon-level cache before
	// invoking the backend. cachedPlugins has CachedZipPath populated for
	// every entry we successfully fetched + sha256-verified; missing entries
	// keep CachedZipPath empty so the backend logs and skips them rather
	// than failing the whole run.
	cachedPlugins := d.reconcilePluginAttachments(ctx, t.Plugins)

	bt := backend.Task{
		RunID:         t.RunID.String(),
		WorkspaceID:   t.WorkspaceID.String(),
		TaskCardID:    t.TaskCardID.String(),
		ProjectID:     t.ProjectID.String(),
		AgentID:       t.AgentSnapshot.ID.String(),
		AgentHandle:   t.AgentSnapshot.Handle,
		AgentName:     t.AgentSnapshot.Name,
		Instructions:  t.AgentSnapshot.Instructions,
		Model:         t.AgentSnapshot.Model,
		CustomEnv:     t.AgentSnapshot.CustomEnv,
		CustomArgs:    t.AgentSnapshot.CustomArgs,
		MCPConfig:     t.AgentSnapshot.MCPConfig,
		Skills:        toBackendSkills(t.AgentSnapshot.Skills),
		Commands:      toBackendCommands(t.AgentSnapshot.Commands),
		Subagents:     toBackendSubagents(t.AgentSnapshot.Subagents),
		Hooks:         t.AgentSnapshot.Hooks,
		PluginName:    t.AgentSnapshot.PluginName,
		SessionID:     t.SessionID,
		TriggerText:   t.TriggerText,
		History:       toBackendHistory(t.History),
		AssetsDir:     assetsDir,
		ArtifactsDir:  artifactsDir,
		Plugins:       cachedPlugins,
		BrainrotToken: t.BrainrotToken,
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
		if e := d.Client.ReportMessageWithRetry(ctx, t.RunID, mr); e != nil {
			log.Printf("report message run=%s: %v (writing to dead-letter)", t.RunID, e)
			if d.DeadLetter != nil {
				_ = d.DeadLetter.Write(t.RunID, mr)
			}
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
		log.Printf("handleTask: execute error run=%s status=%s: %v", t.RunID, status, err)
	} else {
		log.Printf("handleTask: execute done run=%s", t.RunID)
	}

	if files, scanErr := d.scanNewFiles(wd, beforeSnap); scanErr == nil {
		for _, p := range files {
			if _, e := d.Client.UploadArtifact(ctx, t.RunID, p); e != nil {
				log.Printf("upload artifact %s: %v", p, e)
			}
		}
	}

	// session_id is server-assigned at enqueue time (see service.resumeSession)
	// and passed to claude via --session-id; the daemon doesn't surface its own
	// session id anymore. The Complete API still accepts the field for wire
	// compatibility but the server ignores it (FinishRun uses COALESCE).
	// Release the lock BEFORE notifying the server of completion. Otherwise
	// the server can promote a queued run on the same (card, agent) and the
	// daemon's next poll claims it before this handleTask returns — at which
	// point the new run hits a still-held workdir lock and fails to start.
	releaseWorkdirLock(wd)
	lockReleased = true

	log.Printf("handleTask: completing run=%s status=%s", t.RunID, status)
	if err := d.Client.Complete(ctx, t.RunID, protocol.CompleteReq{Status: status, Error: errStr}); err != nil {
		log.Printf("handleTask: complete API error run=%s: %v", t.RunID, err)
	}
}

func (d *Daemon) handlePermissionRequest(ctx context.Context, runID uuid.UUID, ev backend.Event, b backend.Backend) {
	var p struct {
		ToolName  string         `json:"tool_name"`
		Input     map[string]any `json:"input"`
		ToolUseID string         `json:"tool_use_id"`
	}
	_ = json.Unmarshal(ev.Payload, &p)

	approvalID, err := d.Client.ReportApproval(ctx, runID, protocol.ApprovalReq{
		ToolName: p.ToolName, ToolInput: p.Input, ExpiresInSeconds: 3600,
	})
	if err != nil {
		log.Printf("approval request run=%s: %v", runID, err)
		b.WriteApproval(p.ToolUseID, backend.ApprovalDenied)
		return
	}

	ch := make(chan backend.ApprovalDecision, 1)
	if v, ok := d.runs.Load(runID); ok {
		run := v.(*Run)
		run.mu.Lock()
		run.approvalChans[approvalID] = ch
		run.mu.Unlock()
		defer func() {
			run.mu.Lock()
			delete(run.approvalChans, approvalID)
			run.mu.Unlock()
		}()
	}

	select {
	case <-ctx.Done():
		b.WriteApproval(p.ToolUseID, backend.ApprovalDenied)
	case decision := <-ch:
		b.WriteApproval(p.ToolUseID, decision)
	}
}

func toBackendSkills(in []protocol.SkillSpec) []backend.SkillSpec {
	if len(in) == 0 {
		return nil
	}
	out := make([]backend.SkillSpec, len(in))
	for i, s := range in {
		out[i] = backend.SkillSpec{Name: s.Name, Description: s.Description, Content: s.Content}
	}
	return out
}

func toBackendCommands(in []protocol.CommandSpec) []backend.CommandSpec {
	if len(in) == 0 {
		return nil
	}
	out := make([]backend.CommandSpec, len(in))
	for i, c := range in {
		out[i] = backend.CommandSpec{Name: c.Name, Description: c.Description, Content: c.Content}
	}
	return out
}

func toBackendSubagents(in []protocol.SubagentSpec) []backend.SubagentSpec {
	if len(in) == 0 {
		return nil
	}
	out := make([]backend.SubagentSpec, len(in))
	for i, s := range in {
		out[i] = backend.SubagentSpec{Name: s.Name, Description: s.Description, Content: s.Content}
	}
	return out
}

// toBackendHistory maps wire-format history messages to the backend's
// history shape. The wire format carries an Author (display name) that
// the backend does not need — Role already discriminates user vs agent
// for the LLM, and Author is purely a UI affordance.
func toBackendHistory(in []protocol.HistoryMessage) []backend.HistoryMessage {
	if in == nil {
		return nil
	}
	out := make([]backend.HistoryMessage, len(in))
	for i, h := range in {
		out[i] = backend.HistoryMessage{Role: h.Role, Content: h.Content}
	}
	return out
}

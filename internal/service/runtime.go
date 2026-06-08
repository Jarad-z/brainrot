package service

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/auth"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

var (
	ErrInstallTokenInvalid = errors.New("runtime: install token invalid or used")
	ErrRuntimeRevoked      = errors.New("runtime: revoked")
	ErrRuntimeUnknown      = errors.New("runtime: unknown")
)

type Runtime struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	ws   *Workspace // optional; when set, IssueInstallToken enforces owner role
	auth *Auth      // optional; when set, ClaimTasks mints a per-run PAT for the runtime owner
}

func NewRuntime(pool *pgxpool.Pool, q *dbgen.Queries) *Runtime {
	return &Runtime{pool: pool, q: q}
}

// WithWorkspace enables RBAC on IssueInstallToken (owner-only). Wired in
// production; tests that construct Runtime without it skip the check.
func (s *Runtime) WithWorkspace(ws *Workspace) *Runtime { s.ws = ws; return s }

// WithAuth wires the Auth service so ClaimTasks can mint a short-lived PAT
// for the runtime owner (agent_runtime.user_id) on every claim. Without this
// the BrainrotToken field on each ClaimedTask stays empty — the agent will
// spawn but its in-workdir `brainrot ...` calls will get 401 from the server.
// Tests that don't exercise the token path can leave this nil.
func (s *Runtime) WithAuth(a *Auth) *Runtime { s.auth = a; return s }

// agentTokenTTL is how long the per-run PAT minted in ClaimTasks lives.
// Picked to comfortably cover one approval cycle (1h timeout) plus headroom
// for the run itself. Runs longer than this are an edge case — the agent's
// `brainrot ...` calls would start 401-ing partway, which we accept for now
// because the alternative is per-run token renewal plumbing.
const agentTokenTTL = 2 * time.Hour

// IssueInstallToken creates a single-use install token, returning the
// plaintext token and its absolute expiry. The token must be transmitted
// to the daemon out-of-band; only its hash is stored.
//
// Any workspace member (owner / editor / viewer) can issue a token for
// themselves. The model is "each member gets their own daemon on their own
// machine", not "owner authorizes which machines may join" — daemons are a
// per-(user, workspace) resource, not a workspace-shared one.
func (s *Runtime) IssueInstallToken(ctx context.Context, wsID, caller uuid.UUID, ttl time.Duration) (string, time.Time, error) {
	if ttl <= 0 || ttl > 24*time.Hour {
		return "", time.Time{}, ErrInvalidArg
	}
	if s.ws != nil {
		if err := s.ws.requireRole(ctx, wsID, caller, RoleOwner, RoleEditor, RoleViewer); err != nil {
			return "", time.Time{}, err
		}
	}
	tok, err := auth.GenerateInstallToken()
	if err != nil {
		return "", time.Time{}, err
	}
	exp := time.Now().Add(ttl)
	if err := s.q.CreateInstallToken(ctx, dbgen.CreateInstallTokenParams{
		TokenHash:   auth.HashInstallToken(tok),
		WorkspaceID: wsID,
		CreatedBy:   caller,
		ExpiresAt:   exp,
	}); err != nil {
		return "", time.Time{}, err
	}
	return tok, exp, nil
}

// Register consumes the install token and creates (or replaces) the caller's
// runtime row for this workspace. Returns the runtime + the plaintext secret.
// The secret is bcrypt-hashed before storage and is never retrievable again.
//
// Per-(workspace, user) uniqueness: each member has exactly one active runtime
// per workspace. If the same user re-registers (lost credentials, desktop
// reinstall, machine swap), we keep the existing runtime id and just rotate
// the secret + refresh host metadata. This means any agents pinned to that
// runtime keep working without re-publishing — they belong to the user, not
// to a specific install of their daemon.
func (s *Runtime) Register(ctx context.Context, installToken, host, osName, arch, name string) (dbgen.AgentRuntime, string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return dbgen.AgentRuntime{}, "", err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)

	row, err := qtx.ConsumeInstallToken(ctx, dbgen.ConsumeInstallTokenParams{
		TokenHash:         auth.HashInstallToken(installToken),
		ConsumedRuntimeID: nil,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.AgentRuntime{}, "", ErrInstallTokenInvalid
		}
		return dbgen.AgentRuntime{}, "", err
	}

	secret, err := auth.GenerateRuntimeSecret()
	if err != nil {
		return dbgen.AgentRuntime{}, "", err
	}
	hash, err := auth.HashRuntimeSecret(secret)
	if err != nil {
		return dbgen.AgentRuntime{}, "", err
	}

	existing, lookupErr := qtx.GetActiveRuntimeForUser(ctx, dbgen.GetActiveRuntimeForUserParams{
		WorkspaceID: row.WorkspaceID,
		UserID:      row.CreatedBy,
	})
	switch {
	case lookupErr == nil:
		// Re-registration — rotate secret, refresh metadata, keep id.
		updated, err := qtx.ReplaceRuntimeSecret(ctx, dbgen.ReplaceRuntimeSecretParams{
			ID:         existing.ID,
			SecretHash: hash,
			Host:       textOrNull(host),
			Os:         textOrNull(osName),
			Arch:       textOrNull(arch),
			Name:       name,
		})
		if err != nil {
			return dbgen.AgentRuntime{}, "", err
		}
		return updated, secret, tx.Commit(ctx)
	case errors.Is(lookupErr, pgx.ErrNoRows):
		// First registration for this (workspace, user) — fall through.
	default:
		return dbgen.AgentRuntime{}, "", lookupErr
	}

	r, err := qtx.CreateRuntime(ctx, dbgen.CreateRuntimeParams{
		WorkspaceID: row.WorkspaceID,
		UserID:      row.CreatedBy,
		Name:        name,
		Host:        textOrNull(host),
		Os:          textOrNull(osName),
		Arch:        textOrNull(arch),
		SecretHash:  hash,
		Capacity:    8,
	})
	if err != nil {
		return dbgen.AgentRuntime{}, "", err
	}
	return r, secret, tx.Commit(ctx)
}

func (s *Runtime) Get(ctx context.Context, id uuid.UUID) (dbgen.AgentRuntime, error) {
	r, err := s.q.GetRuntime(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.AgentRuntime{}, ErrRuntimeUnknown
		}
		return dbgen.AgentRuntime{}, err
	}
	return r, nil
}

func (s *Runtime) VerifySecret(ctx context.Context, runtimeID uuid.UUID, secret string) error {
	row, err := s.q.GetRuntimeWithSecret(ctx, runtimeID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRuntimeUnknown
		}
		return err
	}
	if row.Revoked {
		return ErrRuntimeRevoked
	}
	if err := auth.VerifyRuntimeSecret(row.SecretHash, secret); err != nil {
		return ErrRuntimeUnknown
	}
	return nil
}

// SetOnline flips agent_runtime.online for the runtime. Called by the daemon
// WS handler on connect (true) and disconnect (false) so list endpoints
// reflect immediate liveness instead of waiting for the next heartbeat.
func (s *Runtime) SetOnline(ctx context.Context, runtimeID uuid.UUID, online bool) error {
	return s.q.SetRuntimeOnline(ctx, dbgen.SetRuntimeOnlineParams{
		ID:     runtimeID,
		Online: online,
	})
}

// Heartbeat updates online + last_heartbeat. If capacity is non-nil, it's
// also updated; otherwise the existing value is preserved via COALESCE.
func (s *Runtime) Heartbeat(ctx context.Context, runtimeID uuid.UUID, online bool, capacity *int32) error {
	cap := pgtype.Int4{}
	if capacity != nil {
		cap = pgtype.Int4{Int32: *capacity, Valid: true}
	}
	return s.q.UpdateRuntimeHeartbeat(ctx, dbgen.UpdateRuntimeHeartbeatParams{
		ID:       runtimeID,
		Online:   online,
		Capacity: cap,
	})
}

// Revoke marks a runtime as revoked. Authz is co-located here, not punted to a
// (currently non-existent) handler: the caller must be the workspace owner, and
// the UPDATE is scoped to wsID so a runtime in a different workspace cannot be
// revoked even with a valid runtime id. When s.ws is nil (tests that skip RBAC)
// the role check is bypassed, mirroring IssueInstallToken.
func (s *Runtime) Revoke(ctx context.Context, runtimeID, caller, wsID uuid.UUID) error {
	if s.ws != nil {
		if err := s.ws.requireRole(ctx, wsID, caller, RoleOwner); err != nil {
			return err
		}
	}
	n, err := s.q.RevokeRuntime(ctx, dbgen.RevokeRuntimeParams{
		ID:          runtimeID,
		WorkspaceID: wsID,
	})
	if err != nil {
		return err
	}
	if n == 0 {
		// No row matched (id, wsID) — unknown runtime or one belonging to a
		// different workspace. Report as unknown rather than silently no-op.
		return ErrRuntimeUnknown
	}
	return nil
}

func (s *Runtime) ListByWorkspace(ctx context.Context, wsID uuid.UUID) ([]dbgen.AgentRuntime, error) {
	return s.q.ListRuntimesByWorkspace(ctx, wsID)
}

// textOrNull converts an empty string to a NULL pgtype.Text. Empty host/os/arch
// are stored as SQL NULL (not "") so distinct() and joins behave intuitively.
func textOrNull(s string) pgtype.Text {
	if s == "" {
		return pgtype.Text{}
	}
	return pgtype.Text{String: s, Valid: true}
}

// ClaimTasks atomically picks up to `max` pending tasks for this runtime and
// marks them claimed. Returns a ClaimedTask payload (agent snapshot, recent
// history, session id) per claimed row.
func (s *Runtime) ClaimTasks(ctx context.Context, runtimeID uuid.UUID, max int32) ([]protocol.ClaimedTask, error) {
	if max <= 0 {
		max = 1
	}
	rows, err := s.q.ClaimPendingTasks(ctx, dbgen.ClaimPendingTasksParams{
		RuntimeID: runtimeID, Limit: max,
	})
	if err != nil {
		return nil, err
	}

	// Resolve the runtime's owning user once for the whole batch — every
	// claimed run will mint a PAT against this user. We don't fail the claim
	// on lookup error; the BrainrotToken just stays empty and `brainrot`
	// calls inside the agent get 401. Logging only.
	var runtimeOwnerID uuid.UUID
	if s.auth != nil && len(rows) > 0 {
		rt, rterr := s.q.GetRuntime(ctx, runtimeID)
		if rterr != nil {
			log.Printf("runtime.ClaimTasks: lookup runtime %s for token mint: %v", runtimeID, rterr)
		} else {
			runtimeOwnerID = rt.UserID
		}
	}

	out := make([]protocol.ClaimedTask, 0, len(rows))
	for _, r := range rows {
		var snap protocol.AgentSnapshot
		_ = json.Unmarshal(r.AgentSnapshot, &snap)
		hist, _ := s.q.ListMessagesByCard(ctx, r.TaskCardID)
		recent := make([]protocol.HistoryMessage, 0, 20)
		triggerText := ""
		for _, m := range hist {
			var c map[string]any
			_ = json.Unmarshal(m.Content, &c)
			text, _ := c["text"].(string)
			if r.TriggerMessageID != nil && m.ID == *r.TriggerMessageID {
				// Strip the leading "@<handle>" that the user typed to route this
				// message — it's a Brainrot-layer dispatch token, not part of the
				// prompt. Leaving it in confuses Claude (it interprets @name as a
				// sub-agent invocation and tries to look it up).
				triggerText = stripLeadingMention(text, snap.Handle)
				continue
			}
			if len(recent) < 20 {
				recent = append(recent, protocol.HistoryMessage{Role: m.Role, Content: text})
			}
		}
		sessionID := ""
		if r.SessionID.Valid {
			sessionID = r.SessionID.String
		}

		// Resolve project_id from the task_card so the daemon knows which
		// per-project asset cache to reconcile, and attach the current asset
		// manifest. Failures here are non-fatal — we still dispatch the run
		// with an empty asset list rather than blocking it, but log so we can
		// notice if it stays broken.
		projectID := uuid.Nil
		var assets []protocol.AssetRef
		var artifacts []protocol.ArtifactRef
		if card, err := s.q.GetTaskCard(ctx, r.TaskCardID); err == nil {
			projectID = card.ProjectID

			arows, lerr := s.q.ListAssetsByProject(ctx, card.ProjectID)
			if lerr == nil {
				assets = make([]protocol.AssetRef, 0, len(arows))
				for _, a := range arows {
					assets = append(assets, protocol.AssetRef{
						ID:       a.ID,
						Filename: a.Filename,
						Sha256:   a.Sha256,
						Size:     a.SizeBytes,
						MimeType: a.MimeType,
					})
				}
			}

			// Build cross-card artifact manifest. We need card titles for
			// human-readable subdirectory names, so list cards once and
			// build an id→title map. excluded=true rows are filtered out
			// by passing IncludeExcluded=false; the daemon then mirrors
			// UI visibility (hidden in UI ⇒ hidden in the shared pool).
			titleByCard := map[uuid.UUID]string{}
			if cards, cerr := s.q.ListTaskCardsByProject(ctx, card.ProjectID); cerr == nil {
				for _, c := range cards {
					titleByCard[c.ID] = c.Title
				}
			}
			artRows, aerr := s.q.ListArtifactsByProject(ctx, dbgen.ListArtifactsByProjectParams{
				ProjectID:       card.ProjectID,
				IncludeExcluded: false,
			})
			if aerr == nil {
				artifacts = make([]protocol.ArtifactRef, 0, len(artRows))
				for _, ar := range artRows {
					if ar.TaskCardID == nil {
						continue // shouldn't happen but be defensive
					}
					artifacts = append(artifacts, protocol.ArtifactRef{
						ID:         ar.ID,
						TaskCardID: *ar.TaskCardID,
						CardTitle:  titleByCard[*ar.TaskCardID],
						Filename:   ar.Filename,
						Sha256:     ar.Sha256,
						Size:       ar.SizeBytes,
						MimeType:   ar.MimeType,
					})
				}
			}
		}

		// Attached plugins overlay (additive, on top of the agent's own
		// skills/commands/subagents/hooks). Daemon pulls each version's
		// zip via /api/daemon/plugins/{ver_id}/blob and verifies sha256.
		// We use the existing in-process Queries — no extra round-trip.
		var attachments []protocol.PluginAttachment
		if pluginRows, perr := s.q.ListEffectivePluginsForAgent(ctx, r.AgentID); perr == nil && len(pluginRows) > 0 {
			attachments = make([]protocol.PluginAttachment, 0, len(pluginRows))
			for _, p := range pluginRows {
				// version_id NULL means the plugin has been attached but has
				// no resolved version yet (no published version, pinned was
				// nil-ed out by SET NULL). Skip it — daemon can't materialize
				// nothing, and the agent author/installer will see the empty
				// "Attached plugins" entry in task_context.md.
				if p.VersionID == nil {
					continue
				}
				attachments = append(attachments, protocol.PluginAttachment{
					PluginID:       p.PluginID,
					VersionID:      *p.VersionID,
					PluginName:     p.PluginName,
					Version:        p.Version.String,
					Manifest:       p.Manifest,
					ChecksumSHA256: p.ChecksumSha256.String,
				})
			}
		}

		// Mint a short-lived PAT for the runtime's owning user. Daemon will
		// inject it as BRAINROT_TOKEN in the spawned agent's env so the
		// agent's `brainrot ...` CLI calls authenticate as that user.
		// Failures here don't fail the claim — agent still runs, but its CLI
		// calls 401. See protocol.ClaimedTask.BrainrotToken doc.
		var brainrotToken string
		if s.auth != nil && runtimeOwnerID != uuid.Nil {
			exp := time.Now().Add(agentTokenTTL)
			name := "agent-run-" + r.ID.String()[:8]
			// Scope the per-run PAT to the run's project so the agent's
			// `brainrot task create/dispatch` CLI calls cannot touch a different
			// project (e.g. the source project a fork was cloned from). A nil
			// scope (unresolved project) leaves the token unscoped — falling back
			// to the prior workspace-RBAC-only behavior rather than blocking.
			var runProjectID *uuid.UUID
			if projectID != uuid.Nil {
				pid := projectID
				runProjectID = &pid
			}
			pat, perr := s.auth.CreatePAT(ctx, runtimeOwnerID, name, &exp, runProjectID)
			if perr != nil {
				log.Printf("runtime.ClaimTasks: mint PAT for run %s user %s: %v", r.ID, runtimeOwnerID, perr)
			} else {
				brainrotToken = pat.Token
			}
		}

		out = append(out, protocol.ClaimedTask{
			RunID:         r.ID,
			TaskCardID:    r.TaskCardID,
			WorkspaceID:   r.WorkspaceID,
			ProjectID:     projectID,
			AgentSnapshot: snap,
			TriggerText:   triggerText,
			History:       recent,
			SessionID:     sessionID,
			Assets:        assets,
			Artifacts:     artifacts,
			Plugins:       attachments,
			BrainrotToken: brainrotToken,
		})
	}
	return out, nil
}

// stripLeadingMention removes a leading "@<handle>" token (plus its trailing
// whitespace) from text. The mention is the Brainrot dispatch token; once the
// run is routed to this agent it has no semantic value for the LLM, and the
// Claude CLI would otherwise interpret @<handle> as a sub-agent invocation.
// Matching is case-insensitive on the handle and only strips ONE leading token.
func stripLeadingMention(text, handle string) string {
	if handle == "" {
		return text
	}
	t := strings.TrimLeft(text, " \t\r\n")
	prefix := "@" + handle
	if len(t) < len(prefix) {
		return text
	}
	if !strings.EqualFold(t[:len(prefix)], prefix) {
		return text
	}
	rest := t[len(prefix):]
	if rest == "" {
		return ""
	}
	// Only strip if the next character is whitespace (otherwise @writer123 isn't a mention of writer).
	switch rest[0] {
	case ' ', '\t', '\r', '\n':
		return strings.TrimLeft(rest, " \t\r\n")
	}
	return text
}

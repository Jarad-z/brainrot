# Project Template Marketplace — Design

**Date:** 2026-05-30
**Status:** Approved (design phase)
**Scope:** Backend (server) + frontend contract. Daemon: zero changes.

## Problem

Today a Brainrot *project* (workspace → project → task cards, with `@agent`
dispatch) is a one-off. There is no way to capture a project's structure and
its agents as a reusable starting point, publish it for others to discover, or
fork it into another workspace. Users who set up a good project layout — the
right task cards staffed by the right agents — must rebuild it by hand every
time.

We want a **project template marketplace**: publish a project as a versioned,
immutable template; let any workspace discover public templates; and fork a
template into a workspace as a fully-owned clone — same cards, same agents, same
chat history — re-grounded so it opens cleanly and runs forward.

## What a template captures

Decision: **a content-complete clone** — structure + agents + the **full chat
history**. A fork reproduces what the publisher sees (every task card, every
message, the card↔agent staffing) and then re-grounds it onto the new
workspace so it opens cleanly and runs forward. It is a clone, not a blank
"starter kit".

Included in the manifest:

- **Project**: `name`, `description`.
- **Task cards**: `title`, `summary`, `status` (reset to `open` on fork —
  `task_card.status` CHECK only permits `('open','done')` at
  `migrations/000004:18`; later migrations expanded it, but `open` is always
  valid), `done_at` cleared, `sort_order`.
- **Agents** (deduped across cards): `handle`, `name`, `description`,
  `instructions`, `model`, `skills`, `commands`, `subagents`, `hooks`,
  `custom_args`.
- **Full chat history** per card: every `message` row (user / agent / system),
  with `content` copied verbatim. See "Chat-history clone" below for the exact
  re-grounding (run rows, id remaps, stripping) that makes copied messages
  insertable and openable in the target workspace.

Deliberately **excluded** / stripped from the manifest:

- `custom_env` — contains secrets (e.g. `ANTHROPIC_API_KEY`). Never serialized
  into a template, public or private. The forker supplies their own env.
- `mcp_config` — MCP server bodies (`{command, args, env}`) can embed
  credentials/endpoints and are never surfaced on `PublicTemplateView`. Stripped
  like `custom_env`; the forker re-supplies it post-fork. (`marketplace.go:69-71`
  already treats live MCP config as non-disclosable.)
- Assets and produced artifacts (file blobs).
- **Runtime references inside history**: `task_run_id`/`seq` are remapped (not
  copied), `session_id` is dropped, `agent_task_queue` run rows are synthesized
  (not copied), `approval_request` rows are not cloned, and `author_user_id` is
  remapped to the forker. See "Chat-history clone".
- `runtime_id` on agents — runtimes are workspace-local; the fork rebinds.
- Attached marketplace plugins (`agent_plugin` rows) are **not** captured —
  plugins are workspace-local installs; the forker re-attaches them post-fork.
  An agent's own inline `skills`/`commands`/`subagents`/`hooks` JSONB *do* carry
  over.

### Chat-history clone (content-complete + re-grounded)

The hard constraint that shapes this: the `message` CHECK
(`migrations/000004:66-67`) requires every `role='agent'` message to have
**non-NULL `task_run_id` AND `seq`**. So agent messages cannot be inserted
without a backing `agent_task_queue` row. Dropping run history is therefore not
an option — the clone **synthesizes** a lightweight terminal run row per
historical run.

**Synthetic run rows.** For each distinct source `task_run_id` referenced by the
cloned agent messages, insert one `agent_task_queue` row **on the same cloned
card** (co-location matters — see the data-model note on `ON DELETE SET NULL`):

```
status              = 'done'                       -- success semantics; UI shows "completed"
finished_at         = now()                        -- self-consistent (not CHECK-required)
session_id          = NULL                         -- next real run mints a fresh session
trigger_message_id  = NULL                          -- no dangling reverse FK
agent_id            = remapped new agent id
runtime_id          = the fork's bound runtime (NULL only if unbound — see data model)
agent_snapshot      = copied verbatim (portable; carries no runtime/workspace id)
metadata            = { "cloned_from_history": true }   -- marker; NOT in the error field
```

`status='done'` (not `failed`) because these runs genuinely completed —
`failed` would lie and surface a red error in the UI. Any terminal status is
inert to the daemon (`ClaimPendingTasks WHERE status='pending'` at
`queue.sql:11`; the active partial unique index `idx_task_queue_card_active`
excludes terminal rows), so `done` prevents re-execution exactly as `failed`
would, while reading correctly.

**Per-role copy/remap/null recipe:**

| role | copy verbatim | remap | null / strip |
| --- | --- | --- | --- |
| `user` | `content` (after `mentions` remap) | `task_card_id`; `author_user_id` → forker | `task_run_id`, `seq` NULL; strip `metadata.queued` + `metadata.promoted_agents` |
| `agent` | `content` (after payload remap); `seq` | `task_card_id`; `author_agent_id` → new agent; `task_run_id` → synthetic run | — |
| `system` | `content` | `task_card_id` | both author fields NULL |

**In-content remaps** (the only id rewrites needed — no session/run/path bytes
live in content):

1. `content.mentions` (user messages, agent UUID strings, `message.go:116-121`)
   — rewrite each old agent id → new via the handle→new-id map; drop unresolved.
2. `content.payload.agent_id` (permission_request agent messages,
   `approval.go:97`) — rewrite old → new.
3. `metadata.promoted_agents` and `metadata.queued` — **strip entirely** (live
   queue state, not history).

**Approvals.** `approval_request` rows are not cloned. A `permission_request`
agent message is kept (it's part of history), but its `content.payload.approval_id`
is **stripped** — it would dangle (no matching row), and the frontend treats it
as opaque (no FK), so stripping only disables the Approve/Deny buttons that would
otherwise 400. `payload.agent_handle` is kept verbatim.

The result: the forked project shows the same readable history the publisher
sees, opens without dangling-reference errors, and the first real post-fork run
on any card starts a fresh session.

## Versioning model

Decision: **immutable versioned snapshots**, mirroring the existing plugin
system (`plugin` / `plugin_version` / `plugin_install`) rather than the agent
marketplace's live `visibility` flag.

Publishing freezes the project's current structure+agents into an immutable
version. The publisher can keep editing their working project freely without
affecting existing forks; they push a new version when ready. Forks pull a
specific version (latest by default, or a pinned `version_id`).

## Visibility & storage

Decision: **global marketplace, inline JSON manifest.**

- Public templates are searchable by any workspace, like the existing agent and
  plugin marketplaces.
- The manifest is structure + agents + chat history — no file blobs — so it
  lives in a `JSONB` column. Chat history makes it larger than a bare starter
  kit, but still text-scale (no asset/artifact blobs). No blob store dependency.
- Minimum-disclosure on the discovery surface (see `PublicTemplateView`).

## Data model

Four new tables, modeled on the plugin triad, plus one change to an existing
table.

```
project_template
  id                  uuid pk
  source_project_id   uuid null  ON DELETE SET NULL  -- working project it was published from
  owner_workspace_id  uuid       ON DELETE CASCADE
  name                text
  description         text default ''
  latest_version_id   uuid null  -- newest pushed version
  visibility          text default 'private'  CHECK (visibility IN ('private','public'))
  published_at        timestamptz null         -- first time set public
  archived            bool default false
  created_at          timestamptz default now()
  updated_at          timestamptz default now()

project_template_version          -- immutable snapshot
  id               uuid pk
  template_id      uuid  ON DELETE CASCADE
  version          text                 -- semver string, e.g. "1.0.0"
  manifest         jsonb                -- see manifest schema below
  checksum_sha256  text                 -- over canonical manifest bytes; tamper check at fork
  created_by       uuid  ON DELETE RESTRICT
  created_at       timestamptz default now()
  UNIQUE(template_id, version)

project_fork                       -- provenance
  id                  uuid pk
  target_workspace_id uuid  ON DELETE CASCADE
  target_project_id   uuid  ON DELETE CASCADE  -- the forked project
  source_template_id  uuid null  ON DELETE SET NULL
  source_version_id   uuid null  ON DELETE SET NULL
  forked_by           uuid  ON DELETE RESTRICT
  forked_at           timestamptz default now()
```

### Change to an existing table (the one risky bit)

`agent.runtime_id` becomes **nullable** to support the "unbound agent" state
(an agent cloned into a workspace that has no daemon yet). It is currently
`UUID NOT NULL REFERENCES agent_runtime(id)` (`migrations/000003:31`); no later
migration relaxes it. The migration is `ALTER TABLE agent ALTER COLUMN
runtime_id DROP NOT NULL`, then regenerate sqlc so `Agent.RuntimeID` becomes
`*uuid.UUID`. Implications:

- **`agent_task_queue.runtime_id` stays `NOT NULL`** (`000004:33`) — it is the
  dispatch guard. An unbound agent can never produce a queue row, so it can
  never be claimed. This is intentional, not a gap.
- The enqueue path must **reject with a clear error** when an agent's
  `runtime_id IS NULL` (e.g. "agent not bound to a daemon"), rather than letting
  the `NOT NULL` violation surface from the DB. `AppendUser`/`EnqueueTask`
  (`message.go:141-149`) currently pass `v.agent.RuntimeID` unconditionally —
  add the guard there.
- Audit the ~9 production read sites once the type becomes `*uuid.UUID`. Two
  need real care: `agent.go:543` (used as a map key — cannot index a map with a
  pointer; nil-check and mark "unbound") and `agent.go:571` (`GetRuntime` nil
  guard). Others: `agent.go:279/349/397/484`, `message.go:145/157`, `run.go:173`,
  `approval.go:211/234`, `task.go:189`.
- Once the forker registers a daemon and assigns it, the agent becomes runnable
  with no further changes.

### Co-location invariant for synthetic run rows (`ON DELETE SET NULL` hazard)

`message.task_run_id` is `ON DELETE SET NULL` (`000004:60`), yet the CHECK
requires it non-NULL for agent messages (`000004:66-67`). Deleting a run row
would set the referencing agent message's `task_run_id` to NULL and violate the
CHECK, leaving an unupdatable row. The clone avoids this **for free** by always
creating each synthetic run row on the **same cloned card** as the messages that
reference it: `agent_task_queue.task_card_id` and `message.task_card_id` are
both `ON DELETE CASCADE` (`000004:31`, `000004:55`), so a card/project delete
removes runs and their messages together — the `SET NULL` path is never the
active one. **Invariant: synthetic runs are never cross-card.** (A future
migration could tighten `task_run_id` to `ON DELETE RESTRICT` to enforce this
structurally; not required for this feature.)

### Manifest schema

```json
{
  "schema": 1,
  "project": { "name": "...", "description": "..." },
  "cards": [
    {
      "title": "...",
      "summary": "...",
      "status": "open",
      "sort_order": 0,
      "messages": [
        {
          "role": "user",
          "content": { "text": "...", "mentions": ["writer"] },
          "run_group": null
        },
        {
          "role": "agent",
          "content": { "type": "assistant_text", "payload": { } },
          "run_group": "r1",
          "seq": 0
        }
      ]
    }
  ],
  "agents": [
    {
      "handle": "writer",
      "name": "...",
      "description": "...",
      "instructions": "...",
      "model": "claude-opus-4-7",
      "skills": [],
      "commands": [],
      "subagents": [],
      "hooks": {},
      "custom_args": []
    }
  ]
}
```

Notes on the manifest:

- **No `mcp_config`** on agents (stripped — see exclusions). **No `custom_env`.**
- `custom_args` is a **JSON array** (`[]`), not an object — the column is
  `JSONB DEFAULT '[]'` (`migrations/000003:40`) and the protocol type is
  `[]string` (`pkg/protocol/tasks.go`).
- Card↔agent staffing is **not a separate field** — it lives in each card's
  `messages[].content.mentions`, in template form keyed by **handle** (not the
  original agent UUID). `PushTemplateVersion` derives these by reading the source
  messages and mapping mentioned agent ids → handles; the message *bodies* are
  carried too (this is a full-history clone), so there is no contradiction with
  any "no history" rule — there is none anymore.
- `run_group` is a manifest-local label (e.g. `"r1"`) that groups agent messages
  that shared a source `task_run_id`, so the fork knows which messages get the
  same synthesized run row, and `seq` ordering within a group survives the
  freeze. `seq` uniqueness is per run (`idx_message_run_seq`, `000004:72-73`), so
  per-group remap preserves it.
- Backend-defaulted fields are intentionally omitted: `backend_type` (DEFAULT
  `'claude'`), `visibility` (DEFAULT `'private'`), `avatar_url`, `plugin_name`
  (nullable). The fork relies on column defaults.

The `checksum_sha256` is computed over the **server's own canonical-serialized
manifest bytes** — the exact bytes the server marshals (stable-key-ordered)
*before* the `INSERT` — not over client-submitted bytes. Postgres `JSONB`
normalizes input (reorders keys, normalizes whitespace), so at fork time the
checksum must be re-verified against the same canonical serialization, never a
raw `unmarshal → re-marshal` round-trip of the stored column. Mirror
`plugin_pack.go` (hash raw bytes, store as `json.RawMessage`). All stripping
(`custom_env`, `mcp_config`, queue metadata) happens **before** that first
canonical marshal, so the hashed bytes already exclude secrets.

## Service layer

New `ProjectMarketplace` service in `internal/service/project_marketplace.go`.
Constructor takes the same dependencies as the existing `Marketplace`
(`pool, q, bus, ws, ag, proj`). It owns **only** the publish/fork lifecycle —
project creation stays on the `Project` service, matching the existing
`Marketplace` ↔ `Agent` boundary.

```
PublishTemplate(ctx, projectID, callerID, name, description) (template, err)
    requires caller is owner/editor of the source project's workspace
    creates (or reuses) the project_template row; visibility defaults 'private'

PushTemplateVersion(ctx, templateID, callerID, version) (version, err)
    freezes the source project's CURRENT state into a manifest:
      - project name/description
      - all non-archived task_cards (status reset to 'open', done_at cleared)
      - per card, the FULL message history (user/agent/system), content copied;
        agent-id mentions/payloads mapped id->handle; run rows grouped by
        run_group; queue metadata (queued, promoted_agents) stripped
      - the agents referenced across those cards' mentions, deduped, serialized
        (strips custom_env, mcp_config, ids, timestamps; custom_args as array)
    computes checksum_sha256 over the canonical-serialized bytes,
    writes project_template_version, updates template.latest_version_id;
    version unique per template

SetVisibility(ctx, templateID, callerID, public bool) err   // list/unlist globally

SearchPublicTemplates(ctx, query, limit, offset) ([]PublicTemplateView, err)
GetPublicTemplate(ctx, templateID) (PublicTemplateView, err)  // + version list + capability summary

ForkTemplate(ctx, sourceTemplateID, targetWsID, callerID, versionID *uuid) (project, err)
```

### ForkTemplate (the core flow) — single transaction

1. Verify caller is owner/editor of `targetWsID`; template must be public (or
   owned by the same workspace).
2. Resolve the version (`versionID` or `template.latest_version_id`); verify
   `checksum_sha256`.
3. Create a new `project` in the target workspace (name from request, else a
   fork-suffixed default).
4. **Resolve agent binding** (decision: bind-to-default, allow no-daemon):
   - 0 daemons → `runtime_id = NULL` (unbound; runnable once a daemon is
     registered and assigned).
   - 1 daemon → bind all cloned agents to it.
   - N daemons → bind all to the default/first; forker can reassign in the UI.
   The fork is **never blocked** on daemon grounds.
5. For each manifest agent, create a new `agent` row (private, owned by the
   forker). On handle conflict, suffix-rename (the `ArchiveAgent` query frees a
   handle slot via `handle='_archived_'||id` at `agents.sql:19-22` — reuse that
   *pattern*, not a literal `ArchiveAgent` call; the fork needs its own rename
   query). Build a `manifest handle -> new agent id` map.
6. Create `task_card` rows from the manifest, `status` reset to `open`.
7. **Clone chat history** per card, in source order (this is where the
   re-grounding from "Chat-history clone" happens):
   - For each `run_group`, synthesize one terminal `agent_task_queue` row **on
     this cloned card** (`status='done'`, `metadata.cloned_from_history=true`,
     `session_id=NULL`, `trigger_message_id=NULL`, `runtime_id`=the bound
     runtime, `agent_snapshot` carried verbatim). Record `run_group -> new run
     id`.
   - Insert cloned messages per the per-role recipe: user (`author_user_id` =
     forker, `mentions` remapped handle→new id, queue metadata stripped); agent
     (`author_agent_id` + `task_run_id` remapped, `seq` verbatim,
     `permission_request.approval_id` stripped, `payload.agent_id` remapped);
     system (author fields NULL).
8. Write a `project_fork` provenance row.
9. Publish `project.forked` on the events bus (scope = target workspace) so
   other members see the new project appear live.

All of steps 3–9 run in **one transaction** via `pool.Begin` + `Queries.WithTx`
(the established multi-write pattern — `plugin.go:122-127`, `workspace.go:41-67`),
calling `qtx.CreateProject` / `qtx.CreateAgent` / `qtx.CreateTaskCard` /
`qtx.EnqueueTask` / message inserts directly. No refactor of `Project.Create` /
`Agent.Create` is needed — the fork composes queries, not services.

### PublicTemplateView (minimum disclosure)

Mirrors `PublicAgentView`. Surfaces only a capability **summary** — agent count;
per-agent skill/command/subagent **names + descriptions**; card titles; version
list. Does **not** surface `instructions`, hook script bodies, or MCP config
bodies. Those materialize only after a fork lands in the forker's own workspace.

## API layer

Thin handlers in `internal/handler/project_marketplace.go`. No business logic.
Same auth (session cookie / PAT) and `requireRole` RBAC as existing routes.
The daemon touches none of these — a forked project is an ordinary project the
daemon claims as usual.

Publish side (template owner):
```
POST   /api/v1/projects/{project_id}/publish        register a project as a template
POST   /api/v1/templates/{template_id}/versions     freeze current project state as a new version
PATCH  /api/v1/templates/{template_id}/visibility   list/unlist globally   { public: bool }
GET    /api/v1/workspaces/{ws_id}/templates          list templates owned by this workspace
```

Discovery side (any workspace):
```
GET    /api/v1/marketplace/projects                  search public templates (q/limit/offset)
GET    /api/v1/marketplace/projects/{template_id}    detail + version list + capability summary
```

Fork side (target workspace):
```
POST   /api/v1/workspaces/{ws_id}/project-forks      fork a template in
         body: { template_id, version_id?, name? }
         returns: the newly created project (frontend navigates to it)
```

`backend/docs/API.md` is updated first, per the cross-side workflow in
`CLAUDE.md`.

## Frontend contract

Order per `CLAUDE.md`: `lib/api/*` types → `lib/api/keys.ts` query key →
`lib/ws/handlers.ts` (`project.forked`) → UI.

- Types: `ProjectTemplate`, `ProjectTemplateVersion`, `PublicTemplateView`,
  `ForkResult` in `lib/api/`. Respect the wire-format codec boundary
  (`lib/codec.ts`) — do not normalize base64-JSON or PascalCase fields.
- UI touchpoints: (1) project detail page — "Publish as template / Push
  version"; (2) global marketplace — a "Projects" tab reusing the existing
  agent/plugin card layout; (3) template detail — "Fork to workspace…" button
  that calls the fork endpoint and navigates to the new project.
- `project.forked` WS event refreshes the target workspace's project list live.
- Visual polish (if undertaken) follows `brainrot-redesign-prompt.md`'s
  Linear/Notion restraint — applied only when the task is UI work.

## Testing & verification

Backend:
- `ProjectMarketplace` service unit tests, including a publish → push version →
  fork round-trip that asserts: forked project's card/agent/message counts match
  the manifest; card statuses reset to `open`; `custom_env` **and `mcp_config`
  env** are absent from the stored manifest; checksum verification fires on
  tamper; handle-conflict rename works; all three daemon-binding paths (0/1/N).
- **History-clone assertions** (the load-bearing new behavior):
  - An agent message clones successfully (proves a synthetic run row backs it —
    the `task_run_id IS NOT NULL` CHECK at `000004:66-67` is satisfied).
  - Synthetic run rows have `status='done'`, `metadata.cloned_from_history=true`,
    `session_id=NULL`, and live on the same card as their messages.
  - The daemon does **not** re-claim cloned history (terminal status is inert);
    a fresh real run on a forked card still enqueues (no active-index conflict).
  - `content.mentions` and `payload.agent_id` are remapped to the new agent ids;
    no mention resolves to a non-existent agent; `permission_request.approval_id`
    is stripped; `metadata.promoted_agents`/`queued` are absent.
  - The first real post-fork run mints a fresh `session_id` (no `--resume` of a
    dead session).
- A dedicated regression test for nullable `agent.runtime_id`: an unbound agent
  cannot be claimed and enqueue returns a clear "unbound" error; once bound, it
  claims normally.
- `go test -short ./...` (no `-race` — no gcc toolchain). DB-touching tests run
  with `-tags=integration` when Docker is up.
- Run the **code-reviewer** agent on the diff before commit (backend CLAUDE.md).

Frontend:
- `pnpm typecheck && pnpm lint && pnpm test`, excluding `.worktrees/` globs to
  avoid phantom failures from worktree copies.

## Summary

A `project_template` marketplace isomorphic to the plugin system: **publish
freezes an immutable version; fork clones the project content-complete — task
cards, agents, AND full chat history — into the target workspace in a single
transaction, fully owned by the forker, with agents bound per the 0/1/N-daemon
policy (unbound allowed); daemon side unchanged.** History is re-grounded, not
copied raw: agent messages are backed by synthesized terminal (`done`) run rows
(the `message` CHECK forbids agent messages without a run), in-content agent-id
mentions are remapped old→new, and runtime references (`session_id`, approval
rows, original run rows, author) are stripped or remapped so the fork opens
cleanly and runs forward. Secrets (`custom_env`, `mcp_config`) never enter the
manifest. The only existing table touched is `agent` (nullable `runtime_id`,
with `agent_task_queue.runtime_id` kept `NOT NULL` as the dispatch guard); its
~9 read sites are audited during implementation.

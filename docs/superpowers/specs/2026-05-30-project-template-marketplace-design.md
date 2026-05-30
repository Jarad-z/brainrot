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
template into a workspace as a fresh, fully-owned project.

## What a template captures

Decision: **structure + agents**, nothing else. A template is a reusable
"starter kit" — the scaffolding and the agents that run it, with a clean slate.

Included in the manifest:

- **Project**: `name`, `description`.
- **Task cards**: `title`, `summary`, `status` (reset to `open` on fork,
  `done_at` cleared), `sort_order`, and the set of agent handles associated
  with the card.
- **Agents** (deduped across cards): `handle`, `name`, `description`,
  `instructions`, `model`, `skills`, `commands`, `subagents`, `hooks`,
  `mcp_config`, `custom_args`.

Deliberately **excluded** from the manifest:

- `custom_env` — contains secrets (e.g. `ANTHROPIC_API_KEY`). Never serialized
  into a template, public or private. The forker supplies their own env.
- Chat message history, assets, produced artifacts, run history.
- All IDs, timestamps, and user attribution.
- `runtime_id` — runtimes are workspace-local; the fork rebinds (see below).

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
- The manifest is structure + agents only — no file blobs — so it lives in a
  `JSONB` column (KB-scale). No blob store dependency.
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
(an agent cloned into a workspace that has no daemon yet). Implications to
audit during implementation:

- Every existing read of `runtime_id` assumes non-null — audit all call sites.
- The claim path (`agent_task_queue`) must refuse to dispatch an unbound agent:
  there is no runtime to claim it. Enqueue should either reject with a clear
  error or hold until a runtime is assigned.
- Once the forker registers a daemon and assigns it, the agent becomes runnable
  with no further changes.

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
      "agent_handles": ["writer"]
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
      "mcp_config": {},
      "custom_args": {}
    }
  ]
}
```

The `checksum_sha256` is computed over the canonical (stable-key-ordered) JSON
bytes of the manifest and re-verified at fork time to guard against tampering.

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
      - the agents @-mentioned across those cards, deduped, serialized
        (strips custom_env, ids, timestamps)
    computes checksum_sha256, writes project_template_version,
    updates template.latest_version_id; version unique per template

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
   forker). On handle conflict, suffix-rename using the same logic as
   `ArchiveAgent`. Build a `manifest handle -> new agent id` map.
6. Create `task_card` rows from the manifest, `status` reset to `open`.
   Re-associate each card's agents via the handle→id map. (Exact card↔agent
   association mechanism — first system/user message @-mention vs. card
   metadata — confirmed against current code during planning.)
7. Write a `project_fork` provenance row.
8. Publish `project.forked` on the events bus (scope = target workspace) so
   other members see the new project appear live.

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
  fork round-trip that asserts: forked project's card/agent counts match the
  manifest; statuses reset to `open`; `custom_env` is absent from the manifest;
  checksum verification fires on tamper; handle-conflict rename works; all three
  daemon-binding paths (0 / 1 / N).
- A dedicated regression test for nullable `agent.runtime_id`: an unbound agent
  cannot be claimed; once bound, it claims normally.
- `go test -short ./...` (no `-race` — no gcc toolchain). DB-touching tests run
  with `-tags=integration` when Docker is up.
- Run the **code-reviewer** agent on the diff before commit (backend CLAUDE.md).

Frontend:
- `pnpm typecheck && pnpm lint && pnpm test`, excluding `.worktrees/` globs to
  avoid phantom failures from worktree copies.

## Summary

A `project_template` marketplace isomorphic to the plugin system: **publish
freezes an immutable version; fork clones structure (task cards) + agents into
the target workspace in a single transaction, fully owned by the forker, with
agents bound per the 0/1/N-daemon policy (unbound allowed); daemon side
unchanged.** The only existing table touched is `agent` (nullable
`runtime_id`), whose read sites are audited during implementation.

# Brainrot CLI + Plugin system

**Status:** Design approved 2026-05-26 (revised after reality-check 2026-05-26)
**Author:** brainrot platform team
**Builds on:** `2026-05-23-bare-plugin-dir-isolation-design.md` (daemon already spawns `claude --bare --plugin-dir <path>` and writes `.brainrot-plugin/` from `agent.skills/commands/subagents/hooks`; this spec extends that path to additionally overlay attached plugins).

## Revision history

**2026-05-26 rev 2** — Reality check before implementation discovered that the agent table already has `skills/commands/subagents/hooks/plugin_name/visibility/published_at` columns (migrations 000007/000009/000011/000012) and the daemon already writes `.brainrot-plugin/` from those columns (`backend/internal/daemon/backend/claude/claude.go:408-540` `writeAgentPlugin`). The original spec proposed building a parallel plugin storage system from scratch. The user clarified that plugins are **not** a replacement for the existing agent-as-plugin-tree model — they are an **additive overlay**: a plugin is an independent resource, attachable to multiple agents, whose skills/commands/subagents/hooks merge on top of the agent's own. This revision rewrites §Design §3.2–§3.4 and §File changes accordingly. Phase 1 (CLI + PAT) is unchanged.

## Problem

Brainrot agents (the `claude` subprocesses daemon spawns per task card) cannot operate on brainrot's own resources. There is no CLI for them to invoke. Per-agent extensions today are baked directly into the `agent` row (its own skills/commands/subagents/hooks JSONB columns) and cannot be reused across agents or distributed.

Three concrete gaps:

1. **No CLI.** The daemon writes nothing the agent could shell out to. If we want an agent to fetch the task it's working on, list pending approvals, or post a coordinated reply, it has no programmatic surface. The frontend talks to the server via REST; the daemon talks to it via WS — neither contract is callable from an agent's bash.
2. **No reusable extension unit.** Per-agent skills/commands/hooks live as inline JSONB on `agent` and are not shareable. To give five agents the same coordination skill today you copy it five times. There's no marketplace shape for "a plugin I built once and let multiple agents pick up."
3. **No long-lived credential.** Server today recognizes only browser session cookies (30-day, human-only) and runtime secrets (machine-only, daemon-scoped). A CLI that runs both interactively (for humans) and inside an agent subprocess has no auth path it can use.

Result: agents are mute. They can read the user prompt and reply to it, but cannot coordinate, cannot consult task state, cannot delegate. This blocks the platform's core proposition — self-hosted multi-agent collaboration on a task card.

The reference design for plugging this gap is the multica platform's skill-injection model, documented in `D:\brainrot-workspace\SKILL_AUTHORING_GUIDE.md`. That doc is **not** brainrot code; it's a known-good pattern. This spec adopts the pattern, named for brainrot's domain, on top of brainrot's existing primitives.

## Goals

- A single Go binary `brainrot(.exe)` (located at `backend/cmd/brainrot/`) that operates the full read surface of brainrot (`workspace / project / task / message / run / approval / agent`) plus one write path (`brainrot message append`). Usable both interactively by humans and from bash inside an agent subprocess.
- A plugin distribution system structurally identical to upstream Claude Code plugins (`plugin.json` + `skills/` + `commands/` + `agents/` + `hooks/`). Plugins are workspace-scoped installs and attach to one or more agents. Marketplace surface for discovery.
- Daemon **overlays attached plugins on top of the agent's own skills/commands/subagents/hooks** when materializing `.brainrot-plugin/` at task claim. The agent's own JSONB columns continue to act as its core personality; attached plugins are additive. Same-named items get a `<plugin>__<name>` prefix on disk to avoid collision; the agent's own (un-prefixed) entries win on identical names.
- Daemon also writes a stable `.agent_context/task_context.md` so the agent can identify the current task without relying on environment variables (which `--bare` mode does not propagate reliably).
- A PAT (Personal Access Token) scheme so the CLI has a long-lived credential to send on Bearer.

## Non-goals (v1)

- **Write surface beyond `message append`.** No `task create/cancel`, no `approval decide`, no `artifact upload`, no `agent install` from CLI. These are easy to add later under the same auth and command-tree shape; they're cut for scope.
- **`brainrot watch` WS subscription command.** Polling with `brainrot run list` in a `sleep` loop is sufficient for v1 coordination patterns.
- **Plugin dependency resolution.** A plugin in v1 has a version, no inter-plugin deps. Conflicts (two plugins with the same skill name) are resolved by namespace prefix at injection time; no warning or override mechanism.
- **Hook merge semantics.** Multiple plugins' hooks are concatenated in attach order. No de-dup, no priority, no override. If conflicts emerge in practice, that's a follow-up spec.
- **Browser-OAuth-in-CLI polish.** Brainrot has no third-party OAuth surface — login is email/password against `POST /api/v1/auth/login`. `brainrot auth login` therefore prompts for email + password directly in the terminal, calls the existing login endpoint to obtain a session cookie, then uses that session to mint a PAT, writes the PAT to `~/.brainrot/cli.json`, and discards the session. No browser involvement. (Device-flow OAuth is a follow-up if/when SSO lands.)
- **Shell completion, Windows MSI, Homebrew tap.** Out of scope.

## Design

The system has three pieces that ship in three sequential phases. Each phase is independently testable and useful.

```
                          ┌─────────────────────────┐
                          │   brainrot server :8080 │
                          │                         │
   Bearer PAT ────────────┼──► /api/v1/auth/tokens  │ (new)
   Bearer PAT ────────────┼──► /api/v1/plugins      │ (new)
   Bearer PAT ────────────┼──► /api/v1/marketplace/ │ (new)
                          │      plugins            │
   X-Runtime headers ─────┼──► /api/daemon/plugins/ │ (new)
                          │      {ver}/blob         │
                          │                         │
                          │ Existing /api/v1/*  /ws │ (unchanged)
                          └────────────┬────────────┘
                                       │
        ┌──────────────────────────────┼───────────────────────────────┐
        │                              │                               │
        ▼ Bearer PAT                   ▼ X-Runtime                     │
┌─────────────────────┐    ┌──────────────────────────┐                │
│ brainrot CLI (Go)   │    │ daemon (existing,        │                │
│ backend/cmd/        │    │  + new plugin_inject)    │                │
│   brainrot          │    │                          │                │
│                     │    │ on task claim:           │                │
│ workspace/project/  │    │  1. load attached        │                │
│   task/message/run/ │    │     plugins              │                │
│   approval/agent    │    │  2. cache zips by ver_id │                │
│   read                   │  3. unpack + merge into  │                │
│ message append      │    │     .brainrot-plugin/    │                │
│ plugin push/install/│    │  4. write task_context.md│                │
│   attach            │    │  5. spawn claude --bare  │                │
│ auth tokens CRUD    │    │     --plugin-dir ...     │                │
└─────────────────────┘    └────────────┬─────────────┘                │
        ▲                               │                              │
        │                               ▼                              │
        │              ┌─────────────────────────────────┐             │
        │ bash         │ claude subprocess in workdir/   │             │
        └──────────────┤  reads SKILL.md (loaded by      │             │
                       │   --plugin-dir), shells out to  │             │
                       │   `brainrot ...`                │             │
                       └─────────────────────────────────┘             │
                                                                       │
                       phase 3: official `brainrot-coordination`        │
                       plugin published to marketplace via CLI ────────┘
```

### Phase 1 — CLI + PAT

The CLI runs in two contexts that look identical to the server:

- **Human interactive.** Operator runs `brainrot auth login` once, gets a PAT, drops it in `~/.brainrot/cli.json`, then uses subcommands.
- **Agent subprocess.** Daemon pre-populates `$BRAINROT_TOKEN` and `$BRAINROT_WORKSPACE_ID` in the environment of the spawned claude. SKILL.md scripts inside plugins shell out to `brainrot ...` with no token plumbing.

#### Global flags

```
--server URL          $BRAINROT_SERVER_URL    default http://localhost:8080
--token TOKEN         $BRAINROT_TOKEN         required except for `auth login`
--workspace WS_ID     $BRAINROT_WORKSPACE_ID  required for agent-scoped commands
--output json|table   default: table on tty, json otherwise
```

#### Command tree

```
auth login                              browser-assisted PAT mint
auth tokens list | create --name <n> [--expires 30d|never] | revoke <id>
whoami

workspace list | get <ws> | members <ws>
project   list [--workspace <ws>] | get <pid>
task      list [--project <pid> --status <s> --assignee <name> --limit N] | get <tid>
message   list <tid> [--before RFC3339 --limit N]
run       list <tid>
approval  list <tid>
agent     list [--workspace <ws>] | get <aid>

message append <tid>
    [--content "..." | --content-stdin | --content-file <path>]
    [--mention-agent <agent-id>] ...      side effect: enqueues a run for that agent
    [--mention-member <user-id>] ...      notification only, no run
    [--attachment <path>] ...
    [--parent <message-id>]

plugin init <dir>                         local scaffold (plugin.json + skills/)
plugin validate <dir>                     local manifest + frontmatter check
plugin push <dir>                         upload as new version
plugin publish <plugin-id>                set published_at, marketplace-visible
plugin list                               my plugins
plugin search <kw>                        marketplace
plugin install <plugin-id> [--workspace <ws>] [--pin <version>]
plugin attach <agent-id> <plugin-id>
plugin detach <agent-id> <plugin-id>
```

#### Hard rules (carried over from the multica reference)

1. **`--output json` is always supported.** Agent bash MUST parse json, never table. Table is a tty convenience.
2. **Message body has three modes**: `--content` (single-line ASCII, escapes `\n \t`), `--content-stdin` (here-doc), `--content-file` (binary-safe). On Windows or for any non-ASCII content the file mode is the only safe path; PowerShell's ASCIIEncoding silently drops Chinese / emoji on stdin. Documented in the CLI README and reiterated in every error path.
3. **`--mention-agent` is a side-effecting flag.** Help text and stderr after each invocation MUST surface this — see the `--mention-agent` warning in §3 below. It's the single biggest footgun for agent-to-agent loops.
4. **No `watch` command in v1.** Coordination uses `for { sleep; brainrot run list ... }`.
5. **`auth login` writes PAT only, never session.** Session cookies are short-lived (30d) and tied to a browser; they have no place in a CLI config that gets copied between machines.

#### Reuse, don't reimplement

- DTOs: `backend/pkg/protocol/*` (the daemon↔server wire types). CLI imports these directly.
- Codec quirks: `Message.content`, `Message.metadata`, and `ApprovalRequest.tool_input` are base64-encoded JSON on the REST wire (documented in `backend/docs/API.md` §5 and `frontend/lib/codec.ts`). The decoding logic lives in handler code today; this spec moves it to a shared `backend/internal/codec/` package consumed by both CLI and handlers. **Do not** add a second encoder in the CLI.
- Errors: `backend/docs/API.md` defines plain-text error bodies + HTTP status codes. CLI surfaces stderr text + matching exit codes (0 ok, 1 usage, 2 auth, 3 not found, 4 server error).
- Pagination: cursor on `before` (RFC3339Nano), `next_cursor` in response, `limit` default 50 cap 500. Same as frontend.

#### PAT scheme

- Token format: `brp_` prefix + 32 bytes base64url. Prefix lets middleware distinguish from session bearer tokens and lets `auth tokens list` show the prefix without revealing the secret.
- Storage: `auth_tokens` table holds sha256(token), `prefix` (first 8 chars of base64 part for UI), `expires_at` nullable, `revoked_at` nullable, `last_used_at`.
- `POST /api/v1/auth/tokens` requires session cookie auth (you must be a logged-in human to mint). Response includes plaintext token **once only**; subsequent GETs only return prefix + metadata.
- Middleware: extend `backend/internal/handler/middleware/auth.go` so the Bearer header branch detects `brp_` prefix and validates against `auth_tokens` (vs the existing session-token Bearer code path). On hit, set `last_used_at`.
- Auth scope: a PAT acts as the owning user — same RBAC as that user's session. No per-token scopes in v1 (deferred; would map to a `scopes` jsonb column later).

### Phase 2 — Plugin system (additive overlay model)

#### Conceptual model

A **plugin** is an independent, reusable, distributable bundle of skills/commands/subagents/hooks. An agent **attaches** zero or more plugins. At task spawn the daemon **overlays** all attached plugins' content on top of the agent's own (already-existing) `skills`/`commands`/`subagents`/`hooks` JSONB columns. Same name on both sides → agent's own wins; same name across two plugins → first-attached wins; cross-side same names also get a filesystem prefix to keep claude's loader happy (see invariants).

This is a deliberate departure from the agent-as-plugin model (`writeAgentPlugin` in `backend/internal/daemon/backend/claude/claude.go:408-540`). Agent intrinsics stay where they are. Plugins are the new layer.

#### Plugin on-disk layout (identical to upstream Claude Code)

```
brainrot-coordination/
├── plugin.json
├── README.md
├── skills/
│   └── <skill-name>/
│       ├── SKILL.md
│       └── (any supporting files)
├── commands/
│   └── <command>.md
├── agents/
│   └── <sub-agent>.md
└── hooks/
    └── hooks.json
```

`plugin.json` minimum:

```json
{
  "name": "brainrot-coordination",
  "version": "0.3.0",
  "description": "Coordinate multiple brainrot agents on one task card — dispatch sub-tasks via @mentions, poll runs, aggregate results.",
  "license": "MIT",
  "homepage": "https://...",
  "claude_code_min": "2.1.150"
}
```

Validation rules (server-side enforced; CLI validates locally as a courtesy):

- `name`: `^[a-z][a-z0-9-]{1,63}$`. Same regex on every skill/command/sub-agent file name. Prevents path traversal.
- `version`: semver.
- SKILL.md frontmatter must have `name` + `description`. Description matters most — it's how claude picks which skill to invoke (see `SKILL_AUTHORING_GUIDE.md` §5 for the rationale).
- Aggregate caps **per plugin version**, mirroring existing per-agent caps in `backend/internal/service/agent.go:24-47`: `skillsMaxCount=20`, `skillContentMaxBytes=64KB`, same for commands/subagents; `hooks.json` ≤32KB; total uncompressed zip ≤2MB.
- Zip entries with `..`, absolute paths, symlinks, or paths outside the four allowed top-level directories (`skills/`, `commands/`, `agents/`, `hooks/`) plus `plugin.json` and `README.md` are rejected.

#### Database schema

Five new tables. Each gets a `golang-migrate` pair (`NNNNNN_<name>.up.sql` / `.down.sql`) under `migrations/`, queries in `pkg/db/queries/*.sql`, regenerated via sqlc. `auth_tokens` ships in Phase 1; the other four in Phase 2.

| Table              | Key columns                                                                                                                                                                          |
| ------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `auth_tokens`      | id, user_id, name, token_hash, prefix, expires_at (nullable), revoked_at (nullable), last_used_at (nullable), created_at                                                            |
| `plugin`           | id, owner_workspace_id (FK workspace), name (unique per owner_workspace_id), description TEXT, latest_version_id (nullable FK), visibility ('private'/'public'), published_at, created_at, archived bool default false |
| `plugin_version`   | id, plugin_id, version (semver text), manifest (jsonb), blob_id (FK into existing blob store), checksum_sha256, created_at, UNIQUE(plugin_id, version)                                                                       |
| `plugin_install`   | id, workspace_id (FK workspace), source_plugin_id (FK plugin), pinned_version_id (nullable; null = follow latest), installed_by (FK app_user, ON DELETE SET NULL), installed_at, UNIQUE(workspace_id, source_plugin_id) |
| `agent_plugin`     | agent_id (FK agent, ON DELETE CASCADE), plugin_install_id (FK plugin_install, ON DELETE CASCADE), enabled bool default true, attached_at, PRIMARY KEY(agent_id, plugin_install_id)                                            |

Naming choices:

- Table names are **singular** to match the existing convention in this repo (`agent`, `agent_install`, `workspace`, `app_user`).
- Plugin owner is a workspace, not a user — matches agents being workspace-scoped, lets workspace members co-edit/publish, simplifies RBAC.
- `plugin_install` row name is `source_plugin_id` (the source/publisher's plugin id), parallel to `agent_install.source_agent_id`.

Cascade rules:

- Delete `plugin_install` → cascade-delete matching `agent_plugin` rows.
- Delete `agent` → cascade-delete matching `agent_plugin` rows. Plugin survives (other agents may still attach it).
- Delete `plugin` → blocked if any `plugin_install` references it; user must uninstall first. (Soft-archive via `archived=true` for v1 is enough; hard delete is admin-only.)
- Delete `workspace` → cascade-delete plugins **owned by** it, AND cascade-delete plugin installs **in** it.

#### HTTP routes (naming parallels existing Agent / Agent Installs surface)

```
# PAT (Phase 1)
POST   /api/v1/auth/tokens                                  session-only; returns plaintext token once
GET    /api/v1/auth/tokens
DELETE /api/v1/auth/tokens/{id}

# Plugin CRUD (workspace-scoped, like agents)
POST   /api/v1/workspaces/{ws}/plugins                      multipart: plugin.zip + form field manifest_json (creates v1)
GET    /api/v1/workspaces/{ws}/plugins                      list plugins this ws owns
GET    /api/v1/plugins/{id}
PATCH  /api/v1/plugins/{id}                                 update description, no content edits here
POST   /api/v1/plugins/{id}/versions                        upload new version (multipart, same shape as create)
GET    /api/v1/plugins/{id}/versions
GET    /api/v1/plugins/{id}/versions/{ver_id}/download      authenticated humans only
DELETE /api/v1/plugins/{id}                                 sets archived=true; refuses if installs exist
PATCH  /api/v1/plugins/{id}/publish                         visibility='public', published_at=now()
PATCH  /api/v1/plugins/{id}/unpublish

# Marketplace browse (mirrors /marketplace/agents)
GET    /api/v1/marketplace/plugins?q=...&limit=N&offset=O
GET    /api/v1/marketplace/plugins/{id}                     same shape as /plugins/{id} but visibility-filtered

# Install (ws-level, mirrors /workspaces/{ws}/agent-installs)
POST   /api/v1/workspaces/{ws}/plugin-installs              body: { source_plugin_id, pinned_version: "1.2.3" | null }
GET    /api/v1/workspaces/{ws}/plugin-installs              list ws's installed plugins
DELETE /api/v1/workspaces/{ws}/plugin-installs/{install_id} cascade detach agents

# Attach (agent-level, the new bit)
POST   /api/v1/agents/{id}/plugins                          body: { plugin_install_id }
GET    /api/v1/agents/{id}/plugins                          list attachments
DELETE /api/v1/agents/{id}/plugins/{install_id}             detach
PATCH  /api/v1/agents/{id}/plugins/{install_id}             body: { enabled: bool } — soft-disable without detach

# Daemon-only: zip fetch (X-Runtime auth)
GET    /api/daemon/plugins/{ver_id}/blob                    streams the zip; sha256 returned in ETag
```

Middleware matrix:

- `POST /api/v1/auth/tokens` — **session cookie only**. Refuse PAT to prevent PAT→PAT escalation.
- All other `/api/v1/*` routes — session **or** PAT. Existing `RequireSession` middleware is updated to accept either, falling through to PAT validation when the Bearer header has the `brp_` prefix.
- `/api/daemon/plugins/{ver_id}/blob` — `X-Runtime-Id` + `X-Runtime-Secret`, same as existing daemon routes (`backend/internal/handler/daemon_ws.go`). Server checks the runtime's workspace has the plugin install before serving.

#### `plugin push` upload flow

`brainrot plugin push <dir>` (operator interactive use):

1. CLI runs local validation: manifest schema, name regexes, SKILL.md frontmatter presence, size caps. Fail-fast if invalid; print human-readable errors.
2. CLI zips `<dir>` deterministically (sorted entries, no extra attrs, no extended attributes, fixed timestamps). Computes sha256 over zip bytes.
3. CLI determines target workspace: `--workspace <ws>` flag, else `$BRAINROT_WORKSPACE_ID`, else error.
4. CLI determines whether plugin already exists in that ws: `GET /api/v1/workspaces/{ws}/plugins?name=<plugin.json.name>`. If yes → `POST /api/v1/plugins/{id}/versions`. If no → `POST /api/v1/workspaces/{ws}/plugins`.
5. Request shape: `multipart/form-data` with two fields:
   - `plugin.zip` — the zip bytes.
   - `manifest_json` — the parsed `plugin.json` as JSON string (server re-validates).
6. Server re-validates everything, computes its own sha256, refuses if mismatch with what the client claimed, stores zip in the blob store (same one used for assets), writes `plugin_version` row.
7. Response: `{ plugin_id, version_id, version, checksum_sha256 }`.

`brainrot plugin install <plugin-id>` → `POST /api/v1/workspaces/{ws}/plugin-installs` with `{source_plugin_id: <plugin-id>, pinned_version: null}`. Default is "follow latest" — when a new version is pushed, attached agents automatically get it on next claim.

`brainrot plugin attach <agent-id> <plugin-id>`:
1. CLI looks up the plugin's install in the current workspace (`GET /workspaces/{ws}/plugin-installs?source_plugin_id=<id>`). If missing, error: "install first."
2. `POST /api/v1/agents/{agent-id}/plugins` with `{plugin_install_id: <install-id>}`. Server validates agent is in the same workspace as the install.

#### Daemon overlay (extension of existing `writeAgentPlugin`)

The current path in `backend/internal/daemon/backend/claude/claude.go:408-540` writes the agent's own skills/commands/subagents/hooks into `<isolatedHome>/.brainrot-plugin/`. This spec extends it to additionally overlay attached plugins. A new file `plugin_overlay.go` in the same package implements the overlay step; `writeAgentPlugin` calls it after its existing writes, before returning.

Wire-level addition: `pkg/protocol/Task` gains a field `Plugins []TaskPluginAttachment{PluginName, VersionID, Manifest json.RawMessage, ChecksumSHA256}` populated by the server when dispatching a task. The daemon does NOT do its own DB query — it acts on what the server sends. Plugin content is **not** inlined in the protocol; daemon fetches the zip via `/api/daemon/plugins/{ver_id}/blob`.

```
On each task claim, after writeAgentPlugin's existing writes:

1. attachments := task.Plugins   // []TaskPluginAttachment, server-provided
   if len(attachments) == 0: return (no overlay needed)

2. cacheDir := <daemonHome>/plugin-cache
   for each a in attachments:
       zipPath := cacheDir/<a.VersionID>.zip
       if !exists(zipPath) or sha256(zipPath) != a.ChecksumSHA256:
           GET /api/daemon/plugins/<a.VersionID>/blob (X-Runtime headers)
           atomic-write to zipPath
           verify sha256 matches; else fail loudly (corruption / tamper)

3. for each a in attachments:
       unzip zipPath to <tempStage>/<a.PluginName>/
       overlay into <isolatedHome>/.brainrot-plugin/:
           skills/   :  if entry name conflicts with existing (agent-owned) entry → keep agent-owned, log warning
                        else if conflicts with another plugin's entry → keep first-attached, log warning
                        else: write under skills/<a.PluginName>__<skill>/SKILL.md (+ any supporting files)
           commands/ :  same conflict resolution; files become <a.PluginName>__<command>.md
           agents/   :  same; files become <a.PluginName>__<subagent>.md
           hooks/    :  if plugin has hooks/hooks.json, merge its entries into the existing hooks/hooks.json
                        from writeAgentPlugin. Agent's own entries appear first; then plugins in attach order.
                        No de-dup in v1.

4. Do NOT touch <isolatedHome>/.brainrot-plugin/.claude-plugin/plugin.json — writeAgentPlugin
   already wrote it with the agent's identity. Plugin overlay does not change the loaded plugin name.

5. Write <workdir>/.agent_context/task_context.md (NEW, not currently written):
     # Task context
     **Task ID:** <uuid>
     **Project ID:** <uuid>
     **Workspace ID:** <uuid>
     **Agent ID:** <uuid>
     **Agent Handle:** <handle>
     **Attached plugins:** ["brainrot-coordination@0.3.0", "..."]
     **CLI:** `brainrot --help` is available on $PATH. Parse Task ID from this
     file — environment variables are not propagated reliably under --bare mode.

6. Existing flow continues: spawn claude --bare --plugin-dir <isolatedHome>/.brainrot-plugin
```

#### Five implementation invariants

1. **Agent intrinsics are unprefixed; plugin items get `<plugin-name>__` prefix.** Lets the model still call agent-owned skills by their plain configured name (preserves backwards compat with any existing prompts). Plugin items are filesystem-visible under their prefixed name, but claude picks them by description frontmatter — name prefix is a disambiguator, not a UX surface.
2. **Conflict resolution is deterministic and silent-to-user, loud-to-logs.** Agent intrinsic wins over any plugin's same-name item. Between plugins, first-attached wins. Daemon logs each conflict at WARN; v1 does not surface conflicts in UI. Follow-up: marketplace UI could pre-warn on attach.
3. **Plugin cache is daemon-scoped, content-addressed by `version_id`.** Located at `<daemonHome>/plugin-cache/<version_id>.zip`. Multiple tasks on the same machine share one decompression source. Cache eviction: v1 unlimited, LRU is a follow-up. Zips re-fetched (and re-cached) on sha256 mismatch.
4. **Hooks concatenated in agent-first, attach-order.** Agent's `hooks.json` entries come first, then each plugin's in attach order. No de-dup. If two plugins both register `UserPromptSubmit`, both run, in attach order. Document this in SKILL_AUTHORING_GUIDE so plugin authors know they share the lifecycle.
5. **`task_context.md` is the only stable source of truth for "what task am I on" in agent bash.** `--bare` mode strips env var propagation. `brainrot` CLI auto-resolves `$BRAINROT_TASK_ID` by `grep`-ing this file if env unset. Plugin SKILL.md templates demonstrate the pattern.

### Phase 3 — Official plugin: `brainrot-coordination`

End-to-end shakedown. Author and push the canonical multi-agent skill bundle.

Contents (lives under `examples/plugins/brainrot-coordination/` in the repo for source-of-truth, also pushed to marketplace):

- `skills/multi-agent-orchestrator/SKILL.md` — direct port of the multica skill in SKILL_AUTHORING_GUIDE §10, retargeted to `brainrot` CLI. Decompose task → `--mention-agent` sub-tasks → `for { sleep; brainrot run list }` → aggregate.
- `skills/handoff-reply/SKILL.md` — handle the case where the agent receives a comment from another agent (chained handoff pattern). Defaults to silent termination unless the message explicitly asks for a reply.
- `README.md` — usage examples.

Validation criteria:

- Author flow: `plugin init` → edit → `plugin validate` → `plugin push` → `plugin publish` works end-to-end.
- Consumer flow: `plugin search` → `plugin install` → `plugin attach` works end-to-end.
- Runtime flow: trigger a task card, daemon claim writes the plugin to workdir, claude picks `multi-agent-orchestrator` based on frontmatter description when the task mentions "三个独立子任务" / "split", uses `brainrot message append --mention-agent` to dispatch, polls runs, aggregates.
- Loop safety: deliberately misconfigure an agent to `--mention-agent` its own ID in a reply. Verify daemon task budget kicks in and the run terminates — not infinite billing.

## The `--mention-agent` warning

Spelled out because it's the highest-impact footgun. Both CLI `--help` text and post-invocation stderr must surface this. Plugin SKILL.md templates must reproduce the rules verbatim.

```
--mention-agent <agent-id>
    Mention an agent in this message. SIDE EFFECT: this enqueues a new
    run for that agent. Use ONLY for the initial dispatch of a sub-task.
    NEVER use for acknowledgments, thanks, or final aggregations — that
    creates agent-to-agent loops that bill you continuously. When in
    doubt, omit this flag and refer to the agent by plain name in the
    message body.
```

After each invocation, the CLI emits to stderr:

```
note: enqueued a run for agent <handle> (id <prefix>)
```

so the calling agent has the side-effect in its own conversation history and won't "forget" between turns.

`--mention-member` is notification-only and has no run side-effect; no warning required.

## File changes

### Phase 1 (CLI + PAT)

New files:

- `backend/cmd/brainrot/main.go`, `backend/cmd/brainrot/cmd/*.go` — Cobra command tree.
- `backend/internal/codec/` — shared base64/JSON codec extracted from existing handler code. Consumed by both CLI and handlers.
- `backend/internal/auth/pat.go` — `bri_…` PAT generation, sha256 hashing, validation helpers.
- `backend/internal/handler/auth_tokens.go` — `POST/GET/DELETE /api/v1/auth/tokens`.
- `migrations/NNNNNN_auth_tokens.up.sql` + `.down.sql`.
- `pkg/db/queries/auth_tokens.sql` (then `sqlc generate`).

Modified files:

- `backend/cmd/server/router.go` — mount `/api/v1/auth/tokens`.
- `backend/internal/handler/middleware/auth.go` — Bearer branch recognises `brp_` prefix, falls through to `auth_tokens` lookup.
- `backend/docs/API.md` — append §Auth Tokens section.

### Phase 2 (Plugin system + daemon overlay)

New files:

- `migrations/NNNNNN_plugin.up.sql` + `.down.sql` — `plugin` / `plugin_version` / `plugin_install` / `agent_plugin` tables (single migration).
- `pkg/db/queries/plugin.sql` (then `sqlc generate`).
- `backend/internal/service/plugin.go` — plugin / install / attach business logic + RBAC.
- `backend/internal/service/plugin_pack.go` — zip packing/unpacking, manifest validation, sha256, path-traversal defense, size caps.
- `backend/internal/handler/plugin.go` — plugin CRUD + version + publish/unpublish + daemon blob fetch.
- `backend/internal/handler/plugin_install.go` — workspace install + agent attach/detach.
- `backend/internal/daemon/backend/claude/plugin_overlay.go` — overlay attached plugins onto `.brainrot-plugin/` after `writeAgentPlugin`'s own writes; write `.agent_context/task_context.md`.
- `backend/cmd/brainrot/cmd/plugin_*.go` — `init / validate / push / publish / unpublish / list / search / install / uninstall / attach / detach` subcommands.

Modified files:

- `pkg/protocol/` — `Task` struct gains `Plugins []TaskPluginAttachment{PluginName, VersionID, Manifest, ChecksumSHA256}`. Daemon receives, server populates at dispatch time.
- `backend/internal/service/task_dispatch.go` (or wherever the server builds the task payload that goes over `/api/daemon/ws` → daemon) — query `agent_plugin JOIN plugin_install JOIN plugin_version` for attachments and populate `Task.Plugins`.
- `backend/internal/daemon/backend/claude/claude.go` — `writeAgentPlugin` calls `overlayPlugins(...)` after its existing writes; also calls `writeTaskContext(...)` regardless of whether plugins exist. Per `backend/CLAUDE.md`, keep `_unix.go` / `_windows.go` variants in sync if any new file path operations have platform-specific shape (currently they don't — pure `filepath.Join`).
- `backend/cmd/server/router.go` — mount `/api/v1/workspaces/{ws}/plugins`, `/api/v1/plugins/*`, `/api/v1/marketplace/plugins`, `/api/v1/workspaces/{ws}/plugin-installs`, `/api/v1/agents/{id}/plugins`, `/api/daemon/plugins/{ver_id}/blob`.
- `backend/docs/API.md` — append §Plugins, §Plugin Installs, §Marketplace (Plugins) sections.
- `backend/docs/superpowers/specs/2026-05-23-bare-plugin-dir-isolation-design.md` — addendum: `.brainrot-plugin/` now also overlays attached plugins (was: only agent's own).

### Phase 3

New:

- `examples/plugins/brainrot-coordination/` — `plugin.json` + `skills/multi-agent-orchestrator/SKILL.md` + `skills/handoff-reply/SKILL.md` + `README.md`.

## Verification

Per the backend's mandatory pre-commit gate (`backend/CLAUDE.md`):

1. Unit tests pass: `go test -short ./...`
2. Integration tests pass with Docker up (only if integration paths touched): `go test -tags=integration ./...`
3. code-reviewer agent run on the diff with CRITICAL/HIGH findings addressed.

Per-phase additions:

**Phase 1.**

- Unit: `go test ./backend/cmd/brainrot/... ./backend/internal/auth/...`
- Integration (manual): server up + DB up → `brainrot auth login` (browser → session → mint PAT) → new shell with `$BRAINROT_TOKEN` set → `brainrot whoami` returns the right user → `brainrot workspace list` returns the right rows → `brainrot task get <some-tid>` returns the task → `brainrot message append <tid> --content "hello from CLI"` → web UI shows the message in the task card.
- Negative: revoked token → 401; expired token → 401; mismatched workspace → 403.

**Phase 2.**

- Unit: `plugin_pack` zip round-trip + checksum determinism. Manifest validation rejects bad names, oversize content, path-traversal entries. Overlay conflict resolution: agent intrinsic wins over plugin same-name; between two plugins, first-attached wins. Hook concatenation preserves order. `task_context.md` content matches schema.
- Integration (manual): insert a `plugin` + `plugin_version` row by SQL with a hand-zipped minimal plugin (one skill); manually create `plugin_install` and `agent_plugin` rows for a test agent; trigger a task on that agent; `ls workdir/.claude_home/.brainrot-plugin/skills/` shows BOTH the agent's intrinsic skills (unprefixed) AND `<plugin-name>__<skill>/SKILL.md` (prefixed); `cat workdir/.agent_context/task_context.md` shows the task UUID and "Attached plugins" line.
- Move up: replace SQL inserts with `brainrot plugin push` / `install` / `attach`; rerun. Confirm collisions log WARN but don't fail the spawn.

**Phase 3.**

- End-to-end on staging: publish `brainrot-coordination`, attach to a test agent, open a task card with prompt asking for three independent investigations + aggregation. Expected agent behavior:
    1. Parses task ID from `task_context.md`.
    2. Issues three `brainrot message append --mention-agent <id>` calls (different sub-agents).
    3. Polls with `brainrot run list <task-id>` until non-self runs are terminal.
    4. Issues one final `brainrot message append` *without* `--mention-agent` containing the aggregate.
- Loop-safety: deliberately have a sub-agent's plugin reply with `--mention-agent <orchestrator-id>` ("thanks!"). Expected: daemon task budget triggers termination before infinite loop. Real-money usage stays bounded.

## Risks and mitigations

| Risk | Mitigation |
|---|---|
| PAT theft (e.g. operator commits `~/.brainrot/cli.json`) | Token prefix in DB lets us revoke quickly; `last_used_at` lets us detect inactive-but-leaked tokens; `auth tokens list` shows when each was last used; v2 adds per-token scope. |
| Agent-to-agent infinite loop via `--mention-agent` | Three-layer defense: CLI help warns, CLI stderr surfaces side-effect, official `brainrot-coordination` plugin's SKILL.md spells out the rule. Daemon's existing task budget is the safety net. |
| Plugin zip with path-traversal entries (`../../../etc/passwd`) | `plugin_pack` server-side rejects any entry whose normalized path escapes the plugin root. CLI also validates locally. |
| Hook from a malicious plugin shells out to anything | Per `backend/CLAUDE.md` and upstream Claude Code, hooks run as the daemon's user. v1 documents this clearly in plugin marketplace UI; v2 introduces sandboxing or signed plugins. Workspace-scope install (vs user-scope) limits blast radius. |
| Two plugins with the same skill name attached to the same agent | Namespace prefix `<plugin>__<skill>` at disk level; model picks via description; UI surfaces both. No silent shadowing. |
| `--bare` mode env var stripping causes CLI to lose `$BRAINROT_TASK_ID` | CLI auto-resolves task ID from `task_context.md` if env unset (documented "stable source of truth"). |

## Follow-ups (explicit later work)

- Per-PAT scopes (`read:tasks`, `write:messages`, …). Maps to a `scopes` jsonb column on `auth_tokens`. Defer until at least one external service consumer.
- `brainrot watch <task-id>` WS subscription command.
- Full write surface: `task create/cancel`, `approval decide`, `artifact upload`, `agent install` via CLI.
- Plugin signing + Sigstore-style provenance.
- Hook priority / deduplication algorithm if attach-order proves insufficient.
- Plugin cache LRU eviction.
- `brainrot login` device-flow OAuth (full RFC 8628).
- Shell completion (`brainrot completion bash|zsh|fish`).

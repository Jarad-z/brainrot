# Plugin system — known follow-ups

Outstanding work tracked against the brainrot CLI + plugin marketplace
landed in `feat(cli+plugins): brainrot CLI + plugin marketplace
(additive overlay)` (backend `477616f`, frontend `a72a9f7`). The full
design is in [`docs/superpowers/specs/2026-05-26-brainrot-cli-and-plugin-system-design.md`](./superpowers/specs/2026-05-26-brainrot-cli-and-plugin-system-design.md).

Each item: title · severity · what's wrong · suggested fix · where to look.

---

## Bugs

### B1. daemon shows `online=false` even while WS connected · HIGH (UX-blocking)

**Symptom.** After Electron spawns daemons, the Electron UI labels them
"offline". DB `agent_runtime.online = false`. `last_heartbeat` is being
refreshed every ~15s, and `daemon ws: connected runtime=...` appears in
server log on each (re)connect, so WS auth + dial work.

**Root cause (suspected).** `internal/handler/daemon.go:60 Heartbeat`
takes `req.Online` from the body and passes it to
`service.Runtime.Heartbeat`. If the daemon sends `{}` or `{"online":
false}` after a brief disk-check blip, the handler overrides the WS-set
online bit. The daemon ws handler flips online=true at WS connect time,
then a heartbeat 15s later may flip it back to false without the WS
ever closing.

**Suggested fix.** Two options, pick the simpler one after a short
investigation:
1. Make heartbeat only update `last_heartbeat` + `capacity` and never
   touch `online`. The WS lifecycle (`daemon_ws.Serve` + the 1.5s grace
   timer) is the authoritative source of truth.
2. Have the daemon always send `online=true` in heartbeat unless it's
   gracefully shutting down. Cleaner contract but every daemon binary
   needs the change.

**Where to look.**
- `internal/handler/daemon.go:60` Heartbeat handler.
- `internal/service/runtime.go:191` Heartbeat service (uses
  `UpdateRuntimeHeartbeat` which COALESCEs capacity but always writes
  online).
- `internal/handler/daemon_ws.go:45-73` SetOnline path (correct
  side; do not touch).
- Reproduce: launch Electron, wait 30s, `SELECT online FROM
  agent_runtime`. Should be `true` but flips to `false`.

**Discovered:** 2026-05-26 during plugin marketplace QA.

---

### B2. `Task.Get` leaks raw pgx error into 404 body · HIGH (information leak)

**Symptom.** `GET /api/v1/tasks/{id}` for a nonexistent task returns
`404 no rows in result set` (raw pgx error in body). Forbidden case
returns the same shape.

**Suggested fix.** In `internal/handler/task.go:Get`, map known errors:
- `errors.Is(err, pgx.ErrNoRows)` → 404 `"not found"`.
- `errors.Is(err, service.ErrForbidden)` → 403 `"forbidden"`.
- Anything else → 500 `"internal error"` (log the original).

**Where to look.** `internal/handler/task.go:60-77`,
`internal/service/task.go:Get`.

**Discovered:** 2026-05-26 in pre-commit code review (H1).

---

## Durability follow-ups

### D1. `Uninstall` and `RevokePAT` `Err*NotFound` semantics not exposed in handlers · MEDIUM

The service-level fix returns `ErrPluginInstallNotFound` /
`ErrPATNotFound` on zero-row writes. The handlers currently map both
to 400, not 404. Clients that distinguish "already deleted" from "bad
request" need 404.

**Where:** `internal/handler/plugin.go:Uninstall`, `auth_tokens.go:Revoke`.

---

### D2. Plugin cache has no LRU / size cap · MEDIUM

`<daemonHome>/plugin-cache/<version_id>.zip` accumulates forever. v1
spec acknowledged this; v2 fix: cap total cache size (e.g. 256 MB), LRU
evict.

**Where:** `internal/daemon/plugins.go`.

---

### D3. archived plugin still readable via `GET /plugins/{id}` and `/versions` · LOW

`internal/service/plugin.go:GetPlugin` does not filter `archived =
false`. Marketplace search does (via partial index predicate). UI
shows archived rows on direct link.

**Where:** `internal/service/plugin.go:GetPlugin`, `ListPluginVersions`.

---

## Hardening

### H1. Plugin overlay supporting-file traversal limit only at write time · LOW

Currently a plugin can have arbitrarily deep `skills/<name>/sub/dir/.../file`
under each skill. `writeEntry`'s post-Join Rel-check catches escapes
but doesn't cap directory depth, so a deeply nested skill could be
slow to walk on enumeration. v1 cap (~5 levels) would be cheap.

**Where:** `internal/service/plugin_pack.go` walker;
`internal/daemon/backend/claude/plugin_overlay.go:overlayOnePlugin`.

---

## Out of v1, ready for v2 spec

- **Plugin signing + provenance.** Today daemon trusts whatever the
  server stored. v2 should record a publisher signature on the zip and
  verify daemon-side before unpack.
- **Per-PAT scopes** (e.g. `read:tasks`, `write:messages`). Today every
  PAT is full-user-scope.
- **`brainrot watch <task-id>` WS subscription** for tighter polling.
- **Hook priority / dedup.** Currently attach-order, no override.
- **Browser-side zip upload** (`POST /workspaces/{ws}/plugins` via web
  UI). Today push is CLI-only.
- **Cross-workspace plugin install of non-public plugins.** v1
  refuses; could be lifted with explicit per-workspace share grants.

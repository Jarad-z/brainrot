# Bare-mode + plugin-dir agent skill isolation

**Status:** Design approved 2026-05-23
**Author:** brainrot daemon team
**Replaces (partially):** the auto-discovery side of the per-card workdir / agent skills mechanism in `internal/daemon/backend/claude/`.

## Problem

Daemon-spawned `claude` subprocesses see **far more skills than the agent was configured with**. Concrete leak observed on this dev host:

- The agent configured in brainrot UI exposes ~1 skill.
- The subprocess reports ~70+ available skills: 33 `gstack/*` (from `~/.claude/skills/`), 19 `lark-*` (from `~/.agents/skills/`), plus the entire `superpowers:*`, `frontend-design:*`, and `claude-session-driver:*` plugin sets enabled in the operator's `~/.claude/settings.json`.

Root cause: the current isolation does HOME re-pointing (`isolateClaudeEnv`) and writes the agent's skills to `<isolated_home>/.claude/skills/<n>/SKILL.md`, **relying on the CLI's auto-discovery** to pick them up. Auto-discovery, however, also scans:

1. `~/.claude/skills/` — even after HOME re-point, in practice the CLI resolves user skills from multiple sources (operator's real HOME leaks via `.claude.json` references and non-standard paths like `~/.agents/skills/`).
2. The plugin marketplace cache under `~/.claude/plugins/cache/` keyed by `~/.claude/settings.json`'s `enabledPlugins` map (which is copied wholesale by `seedIsolatedHome` today).
3. CLI built-in skills and slash commands.

Per-agent isolation is therefore not honored. Any agent today inherits whatever skill/plugin set the daemon operator happens to have installed.

## Goals

- A subprocess started for agent A sees **only the skills configured on agent A** in brainrot — nothing else, nothing from the operator's HOME, nothing from installed plugins.
- The change is mechanical (no UX impact on agent configuration today). UI/PluginHub work to let operators opt-in specific host plugins is **out of scope** for this spec.
- Existing agents continue to work without re-configuration. Skill name they configured stays the same on the brainrot side; namespacing happens transparently at the CLI boundary.
- No new network/IO dependencies; everything stays a file-write under the existing per-(card, agent) isolated HOME.

## Non-goals

- Letting agents opt-in to host-installed plugins (`superpowers`, `frontend-design`, …). This is the future "PluginHub" surface, deferred.
- Whitelisting `.claude.json` fields to drop `skillUsage`/`tengu_*`/`projects`/`githubRepoPaths`. Independent leak, separate work item.
- Fixing the `~/.claude/settings.json` `GITHUB_PERSONAL_ACCESS_TOKEN` exposure (currently copied by side effect). Independent security item, see "Follow-ups" below.
- CLAUDE.md auto-discovery. Brainrot injects `Instructions` into the prompt directly (`buildPrompt`); CLAUDE.md auto-discovery is a separate path we already do not rely on.

## Design

### Switch from skill auto-discovery to explicit plugin injection

Two CLI changes, both supported by upstream Claude Code as of v2.1.150:

1. Pass `--bare` to **skip auto-discovery of hooks, skills, plugins, MCP servers, auto memory, and CLAUDE.md**. Per upstream docs, this is the recommended mode for scripted/SDK calls and will become the default for `-p` in a future release.
2. Pass `--plugin-dir <path>` to **explicitly load one plugin** containing exactly the agent's skills. `--plugin-dir` is the documented complement to `--bare` for re-injecting context.

`--bare` does *not* disable model-driven invocation of skills. It disables the *discovery* step. Skills loaded via `--plugin-dir` still register normally and the model can pick them automatically based on the `description` frontmatter. No `/skill-name` slash invocation is required.

### OAuth credential bridging for --bare

**Discovered during Task 6 verification (2026-05-24):** upstream docs state plainly that *"Bare mode skips OAuth and keychain reads. Anthropic authentication must come from `ANTHROPIC_API_KEY` or an `apiKeyHelper` in the JSON passed to `--settings`."* Empirically confirmed on CLI 2.1.150: with `--bare`, copying `~/.claude/.credentials.json` into the isolated HOME is **ignored**; the subprocess errors out with `Not logged in · Please run /login`. Without `--bare`, the same isolated HOME works fine. This is a CLI design choice, not a brainrot bug.

**Empirical workaround (verified on CLI 2.1.150):** the docs name `ANTHROPIC_API_KEY` only, but in practice the CLI also honors the standard Anthropic SDK `ANTHROPIC_AUTH_TOKEN` bearer-token slot — and that is the slot OAuth tokens go in. Empirically:
- `ANTHROPIC_API_KEY=<sk-ant-oat01-…>` under `--bare` → `Invalid API key`
- `ANTHROPIC_AUTH_TOKEN=<sk-ant-oat01-…>` under `--bare` → works

So the OAuth `accessToken` inside `~/.claude/.credentials.json` (format `sk-ant-oat01-…`, `oat` = OAuth-access-token) must be injected as `ANTHROPIC_AUTH_TOKEN`, not `ANTHROPIC_API_KEY`. Real API keys (`sk-ant-api03-…`) belong in `ANTHROPIC_API_KEY`. Both env vars are recognized; operator-supplied either-one must not be overwritten.

**Mechanism in this design.** On each `Execute`, the daemon:

1. Reads the OPERATOR's `~/.claude/.credentials.json` (not the isolated HOME's copy — that one may be a stale seed from a prior run).
2. Extracts `.claudeAiOauth.accessToken`.
3. Sets `ANTHROPIC_AUTH_TOKEN=<that token>` in the subprocess `cmd.Env`.

**Why this is safe to defer refresh to the operator's HOME.** Anthropic's foreground Claude Code (the one the operator interactively uses) holds an open lease on the OAuth refresh cycle and rewrites `~/.claude/.credentials.json` when the access token expires (~8h cadence). Brainrot agent runs are minutes-to-low-hours in length and start fresh. Reading the credential file at `Execute` time captures whatever the most recent refresh produced; no run-time refresh logic is needed inside the daemon.

**Failure modes handled.**

- `.credentials.json` missing → daemon does NOT inject `ANTHROPIC_AUTH_TOKEN` and lets `--bare` fail loudly. This is correct: the operator has not logged in. Producing a friendly error is a UX concern for a follow-up; the spec is to not silently work around it.
- Token JSON shape unexpected → same: log + don't inject, let `--bare` fail loudly. Brainrot will not attempt to "fix" malformed operator credentials.
- Token expired between read and subprocess start → run fails with API auth error. Acceptable for v1; rare in practice (refresh window is ~8h).
- Operator uses `ANTHROPIC_API_KEY` or `ANTHROPIC_AUTH_TOKEN` directly (no OAuth, no `.credentials.json`) → operator-side env is preserved by `isolateClaudeEnv` (it does not strip either), and the daemon's OAuth-derived value would otherwise overwrite the operator's. **The daemon's injection must NOT overwrite a pre-existing `ANTHROPIC_API_KEY` or `ANTHROPIC_AUTH_TOKEN` in `os.Environ()`** — checking for either signals "operator has told us how to auth". Order: env from operator OS → isolated-HOME rewrites → OAuth-derived `ANTHROPIC_AUTH_TOKEN` only if neither var is already set by operator → `task.CustomEnv` overrides last.

**Out of scope.**

- Long-running runs (>8h) where the access token expires mid-run. The current daemon model is short runs; if this becomes a real problem, the answer is `apiKeyHelper` (a small script the daemon writes that reads `.credentials.json` on each request).
- Sharing OAuth tokens across multiple daemon operators on the same host. Each operator's HOME holds its own credentials; cross-user sharing is a privacy issue and not a goal.
- Anthropic-third-party providers (Bedrock, Vertex, Foundry). They use their own credentials and are unaffected.

### New on-disk layout

Per-(card, agent) isolated HOME gets one additional directory:

```
<workdir>/.claude_home/
├── .claude.json                      # unchanged (copied from operator HOME)
├── .claude/
│   └── .credentials.json             # unchanged
└── .brainrot-plugin/                 # NEW — the plugin dir passed via --plugin-dir
    ├── .claude-plugin/
    │   └── plugin.json               # {"name": "<plugin_name or agent_handle>"}
    └── skills/
        └── <skill-name>/
            └── SKILL.md
```

Path `.brainrot-plugin` is hidden (dot-prefix) so it does not show up in casual `ls` of the workdir.

The pre-existing `<workdir>/.claude_home/.claude/skills/` directory tree is **no longer created**. If it exists from a prior daemon version on the same per-(card, agent) workdir, the new code removes it on first run (defense in depth — `--bare` already prevents the CLI from scanning it, but stale files should not linger).

### Plugin name selection

```go
// pseudo
func pluginName(task backend.Task) string {
    if task.PluginName != "" {
        return task.PluginName       // explicit override from agent config
    }
    return task.AgentHandle           // default
}
```

Skill invocation namespace becomes `<plugin-name>:<skill-name>`. Operator configures `myskill` in brainrot UI; the subprocess sees it as e.g. `reviewer:myskill` (where `reviewer` is the agent handle). The model picks it up by `description`, no UI change is needed to make this work.

#### Format compatibility

`validateHandle` (`internal/service/agent_validate.go`) currently accepts:
- 1..32 chars
- Unicode letters (incl. CJK), digits, `_`, `-`

Empirically verified (`claude plugin validate`):
- kebab-case → valid, no warnings
- with `_` → **valid**, warning only ("not kebab-case … marketplace sync requires kebab-case")
- CJK like `脚本` → **valid**, same warning
- uppercase → **valid**, same warning

So **any current handle is a legal Claude plugin name for runtime purposes**. Marketplace sync (future PluginHub) is the only thing that demands strict kebab-case, and that is exactly why we add the optional `plugin_name` field now — the operator can override the auto-derived name with a marketplace-clean one later. No format conversion happens server-side today.

### Data model change

One new column:

```sql
-- migrations/000009_agent_plugin_name.up.sql
ALTER TABLE agent ADD COLUMN plugin_name TEXT;
```

Note: existing migrations go up to `000008_runtime_user_id`, so the next free number is `000009`. The table is named `agent` (singular), not `agents`.

`plugin_name` is **nullable**. NULL = "use handle as plugin name". This avoids back-filling and keeps existing agents working unchanged.

| Layer | Change |
|-------|--------|
| `pkg/db/queries/agents.sql` | Add `plugin_name` to `CreateAgent`, `UpdateAgent`, `GetAgent`, `ListAgentsByWorkspace` |
| `pkg/db/generated/` | Regenerate via sqlc |
| `internal/service/agent.go` | Add `PluginName *string` to `AgentInput`; pass through `Create`/`Update`; new `validatePluginName` (same regex as handle, optional) |
| `internal/handler/agent.go` | Read/write `plugin_name` in HTTP DTOs (omit when nil) |
| `pkg/protocol/tasks.go` | Add `PluginName string `json:"plugin_name,omitempty"`` to `AgentSnapshot` |
| `internal/service/agent.go::marshalAgentSnapshot` | Emit `plugin_name` field |
| `internal/daemon/backend/backend.go::Task` | Add `PluginName string` |
| `internal/daemon/runner.go::handleTask` | Pipe `t.AgentSnapshot.PluginName` into `bt.PluginName` |

### Daemon Backend change

`internal/daemon/backend/claude/claude.go`:

1. **CLI args** — prepend `--bare`; conditionally append `--plugin-dir <path>` when the agent has at least one skill.

   ```go
   args := []string{"-p", "--bare", "--output-format", "stream-json",
                    "--input-format", "stream-json", "--verbose"}
   // …existing model/session/perm-mode handling unchanged…
   if pluginDir, err := writeAgentPlugin(isolatedHome, task); err == nil && pluginDir != "" {
       args = append(args, "--plugin-dir", pluginDir)
   }
   ```

2. **`writeAgentPlugin` replaces `writeAgentSkills`.** Same call site (from `seedIsolatedHome`). Returns the plugin root path (or `""` if no skills). Behavior:

   - Removes any pre-existing `<homeDir>/.brainrot-plugin` (idempotent across runs on the same isolated HOME).
   - **Also removes the legacy `<homeDir>/.claude/skills/` subtree only** (not the whole `<homeDir>/.claude/`) if present, to clean up old daemon-version artifacts. `<homeDir>/.claude/.credentials.json` must be preserved.
   - If `task.Skills` is empty: returns `""` and does not create the plugin directory.
   - Otherwise: writes `<homeDir>/.brainrot-plugin/.claude-plugin/plugin.json` with `{"name": "<derived>"}` and one `<homeDir>/.brainrot-plugin/skills/<n>/SKILL.md` per skill.
   - Same `skillNameRE` defense-in-depth check is preserved.
   - **Plugin name itself goes through a defense-in-depth re-validation** (`pluginNameRE` mirroring service-layer rules) so a tampered snapshot cannot inject `../etc` as plugin name and escape via the JSON write.

3. **`isolateClaudeEnv` unchanged.** Auth still requires the credential files seeded under the isolated HOME.

4. **`seedIsolatedHome` signature unchanged.** It already takes `task backend.Task`; `task.PluginName` flows through naturally.

### Default permission flag interaction

The existing `--permission-mode bypassPermissions` default (and the `hasPermissionModeFlag` skip) is unaffected. `--bare` is orthogonal to permission mode.

### MCP config interaction

`WriteMCPConfig` and the `--mcp-config` flag are also unaffected. `--bare` skips *auto-discovery* of MCP servers, but `--mcp-config` is an explicit injection path (same role as `--plugin-dir` for plugins) and continues to work.

## Test plan

| Layer | Existing | New / changed |
|-------|----------|---------------|
| `internal/service/agent_validate_test.go` | extend with `validatePluginName` cases (nil/empty/valid/invalid/too-long) |
| `internal/service/agent_snapshot_test.go` | assert `plugin_name` round-trips through snapshot JSON |
| `internal/handler/agent_*_test.go` | one round-trip test through HTTP boundary with plugin_name set and unset |
| `internal/daemon/backend/claude/skills_test.go` | renamed mentally; covers the new `writeAgentPlugin` — manifest contents, file paths, name fallback to handle, empty-skills no-op, stale `.brainrot-plugin` removal, stale legacy `.claude/skills/` removal, path-traversal in skill name AND in plugin name |
| `internal/daemon/backend/claude/skills_cli_test.go` (`claude_cli` tag) | adapt path assertions to new layout; verify Claude still invokes the skill when only `--bare` + `--plugin-dir` are in play; **add a negative test** that asserts an operator-side global skill (e.g. one written to `<isolated_home>/.claude/skills/leak/SKILL.md` by hand before `Execute`) is NOT visible to the subprocess |
| `test/e2e/agent_skills_test.go` | adapt to the new snapshot shape |

The leak-prevention test is the load-bearing one — it directly verifies the change does what it claims.

## Migration / rollout

- **Database:** one additive nullable column. Down migration drops it. No data migration needed.
- **Per-(card, agent) workdir state:** First run after deploy will (a) blow away any stale `<home>/.claude/skills/` and (b) create `<home>/.brainrot-plugin/`. Resume sessions are unaffected — `.claude/projects/*.jsonl` is in a different subtree.
- **Snapshot wire compat:** `plugin_name` is `omitempty` and the daemon falls back to handle when missing, so an older daemon hitting a newer server, or vice versa, still works.
- **Operator-visible behavior change:** subprocesses lose access to host-installed plugins (`superpowers/*`, etc.) and to anything in operator `~/.claude/skills/` or `~/.agents/skills/`. This is the goal, not a regression. Workspace owners who relied on these leaking through must now configure them as per-agent skills in brainrot (and the future PluginHub will reintroduce opt-in host plugin access).

## Follow-ups (not in this change)

1. **GITHUB_PERSONAL_ACCESS_TOKEN exposure.** `seedIsolatedHome` does not directly copy `~/.claude/settings.json`, but it copies `~/.claude.json`, which carries plenty of operator state. The PAT today lives in `~/.claude/settings.json` and is not in the daemon's copy path — so this spec does not regress it — but the PAT is at risk because any future "copy settings.json" change would expose it. Recommend rotating it out to env.
2. **`.claude.json` whitelist copy.** Drop `skillUsage`, `tengu_*`, `projects`, `githubRepoPaths`, keep only `oauthAccount`/`userID`/`hasCompletedOnboarding`. Separate spec.
3. **PluginHub.** UI + DB for opt-in host plugin enablement, multiple `--plugin-dir` flags per run pointing at host plugin install paths. Separate spec.
4. **Real-CLI test harness gap.** `skills_cli_test.go` runs under `claude_cli` build tag and a real `claude` binary on PATH. Today it doesn't assert isolation strength (only presence). The new negative leak test is the first such assertion; future expansions should test multiple agents in the same daemon don't cross-contaminate.

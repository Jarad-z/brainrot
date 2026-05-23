# Bare-mode + plugin-dir agent skill isolation — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Switch brainrot daemon to launch `claude` subprocesses with `--bare --plugin-dir <path>`, where `<path>` points to a per-(card, agent) plugin we materialize on disk. This eliminates auto-discovery of the operator's host skills/plugins.

**Architecture:** Replace `writeAgentSkills` (writes loose `~/.claude/skills/<n>/SKILL.md`, relies on CLI auto-discovery) with `writeAgentPlugin` (writes a proper plugin tree at `<isolated_home>/.brainrot-plugin/`, passed explicitly via `--plugin-dir`). Add an optional `plugin_name` field to the agent so operators (now via DB, later via PluginHub UI) can override the auto-derived name. Add a `--bare` arg to suppress all other auto-discovery.

**Tech Stack:** Go 1.25.3, Postgres 17 (sqlc), `claude` CLI ≥ 2.1.150. Test framework: stdlib + `stretchr/testify`. Real-CLI tests live behind the `claude_cli` build tag.

**Spec:** `docs/superpowers/specs/2026-05-23-bare-plugin-dir-isolation-design.md`

---

## File map

| File | Action | Responsibility |
|------|--------|----------------|
| `migrations/000009_agent_plugin_name.up.sql` | Create | Add nullable `plugin_name` column to `agent` |
| `migrations/000009_agent_plugin_name.down.sql` | Create | Drop the column |
| `pkg/db/queries/agents.sql` | Modify | Add `plugin_name` to INSERT, UPDATE, RETURNING |
| `pkg/db/generated/*` | Regenerate | sqlc output — never hand-edit |
| `pkg/protocol/tasks.go` | Modify | Add `PluginName string` to `AgentSnapshot` (omitempty) |
| `internal/service/agent.go` | Modify | `AgentInput.PluginName`; pipe through Create/Update; emit in `marshalAgentSnapshot` |
| `internal/service/agent_validate.go` | Modify | New `validatePluginName` (optional; same alphabet as handle) |
| `internal/service/agent_validate_test.go` | Modify | Cover the new validator |
| `internal/service/agent_snapshot_test.go` | Modify | Assert `plugin_name` round-trips through snapshot JSON |
| `internal/handler/agent.go` | Modify | `createAgentReq` / `patchAgentReq` carry `plugin_name`; thread into `service.AgentInput` |
| `internal/handler/jsonb.go` | Modify | `AgentView` gets `PluginName`; `toAgentView` populates it |
| `internal/daemon/backend/backend.go` | Modify | `Task.PluginName string` |
| `internal/daemon/runner.go` | Modify | `handleTask` copies `t.AgentSnapshot.PluginName` into `bt.PluginName` |
| `internal/daemon/backend/claude/claude.go` | Modify | Prepend `--bare`; call new `writeAgentPlugin`; append `--plugin-dir` when it returns a path |
| `internal/daemon/backend/claude/skills_test.go` | Modify | Renamed conceptually to plugin tests; cover the new layout, fallback, stale removal |
| `internal/daemon/backend/claude/skills_cli_test.go` | Modify | Update path assertions; add **negative leak test** |

The work is split into 7 sequential tasks. Tasks 1-3 are pure infra (DB + types + wire); tasks 4-6 are the daemon switch; task 7 is the live-CLI verification.

---

## Pre-flight

- [ ] **Step 0.1: Confirm worktree and clean baseline**

Run:
```bash
pwd
git status --short
go test -short ./internal/daemon/backend/claude/... ./internal/service/...
```

Expected:
- `pwd` ends in `.claude/worktrees/bare-plugin-dir-isolation`
- `git status --short` shows nothing (or only your in-progress task changes)
- All tests PASS

If any of the above is wrong, stop and surface to the user. Do NOT proceed.

- [ ] **Step 0.2: Confirm Postgres is up and migrated**

Run:
```bash
docker exec backend-postgres-1 psql -U brainrot -d brainrot -c "SELECT version, dirty FROM schema_migrations;"
ls migrations/ | tail -3
```

Expected: `version=8`, `dirty=f`, last migration file is `000008_runtime_user_id.up.sql`.

If `version` is lower, run `./scripts/migrate.sh up` first.

---

## Task 1: Add `plugin_name` column to `agent` table

**Files:**
- Create: `migrations/000009_agent_plugin_name.up.sql`
- Create: `migrations/000009_agent_plugin_name.down.sql`

- [ ] **Step 1.1: Write the up migration**

Create `migrations/000009_agent_plugin_name.up.sql`:

```sql
-- agent.plugin_name overrides the Claude plugin name used when the daemon
-- materializes the per-(card, agent) plugin tree. NULL means "derive from
-- agent.handle". Format constraints (length, charset) are enforced in Go.
ALTER TABLE agent ADD COLUMN plugin_name TEXT;
```

- [ ] **Step 1.2: Write the down migration**

Create `migrations/000009_agent_plugin_name.down.sql`:

```sql
ALTER TABLE agent DROP COLUMN plugin_name;
```

- [ ] **Step 1.3: Apply migration**

Run:
```bash
./scripts/migrate.sh up
```

Expected: prints `1/u agent_plugin_name (… ms)` or similar success line.

- [ ] **Step 1.4: Verify column exists**

Run:
```bash
docker exec backend-postgres-1 psql -U brainrot -d brainrot -c "\\d agent" | grep plugin_name
```

Expected: one line showing `plugin_name | text |` (nullable, no default).

- [ ] **Step 1.5: Commit**

```bash
git add migrations/000009_agent_plugin_name.up.sql migrations/000009_agent_plugin_name.down.sql
git commit -m "feat(migrations): add agent.plugin_name (nullable)"
```

---

## Task 2: Wire `plugin_name` through sqlc queries

**Files:**
- Modify: `pkg/db/queries/agents.sql`
- Regenerate: `pkg/db/generated/agents.sql.go`, `pkg/db/generated/models.go`

- [ ] **Step 2.1: Update agents.sql**

Replace the content of `pkg/db/queries/agents.sql` with:

```sql
-- name: CreateAgent :one
INSERT INTO agent (
  workspace_id, runtime_id, handle, name, avatar_url,
  description, instructions, model, custom_env, custom_args, mcp_config, skills,
  plugin_name
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
RETURNING *;

-- name: GetAgent :one
SELECT * FROM agent WHERE id = $1 AND archived = false;

-- name: GetAgentByHandle :one
SELECT * FROM agent
WHERE workspace_id = $1 AND lower(handle) = lower($2) AND archived = false;

-- name: ListAgentsByWorkspace :many
SELECT * FROM agent WHERE workspace_id = $1 AND archived = false ORDER BY handle;

-- name: ArchiveAgent :exec
UPDATE agent
SET archived = true,
    handle = '_archived_' || id::text,
    updated_at = now()
WHERE id = $1;

-- name: UpdateAgent :one
UPDATE agent
   SET name = $2, avatar_url = $3, description = $4, instructions = $5,
       model = $6, custom_env = $7, custom_args = $8, mcp_config = $9,
       skills = $10, plugin_name = $11,
       updated_at = now()
 WHERE id = $1
RETURNING *;
```

- [ ] **Step 2.2: Regenerate sqlc**

Run:
```bash
sqlc generate
```

Expected: exit 0, no output. (`sqlc.yaml` is at repo root; it writes to `pkg/db/generated/`.)

If `sqlc` is not on PATH, install: `go install github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1`.

- [ ] **Step 2.3: Verify generation**

Run:
```bash
grep -n 'PluginName' pkg/db/generated/models.go pkg/db/generated/agents.sql.go | head -10
```

Expected: hits in both files — `PluginName pgtype.Text` on the `Agent` model, plus `PluginName` fields on `CreateAgentParams` and `UpdateAgentParams`.

- [ ] **Step 2.4: Build check**

Run:
```bash
go build ./...
```

Expected: exit 0. (Services and handlers don't reference `PluginName` yet — they pass the zero value, which is `pgtype.Text{Valid: false}`, equivalent to NULL.)

If build fails, sqlc may have changed a struct signature in a way that broke existing call sites. Fix the call site (just add a zero-value `PluginName` field where needed) — do NOT undo the regeneration.

- [ ] **Step 2.5: Commit**

```bash
git add pkg/db/queries/agents.sql pkg/db/generated/
git commit -m "feat(db): plug agent.plugin_name into sqlc queries"
```

---

## Task 3: Plumb `plugin_name` through protocol, service, handler, and runner

**Files:**
- Modify: `pkg/protocol/tasks.go`
- Modify: `internal/service/agent_validate.go`
- Modify: `internal/service/agent.go`
- Modify: `internal/handler/agent.go`
- Modify: `internal/handler/jsonb.go`
- Modify: `internal/daemon/backend/backend.go`
- Modify: `internal/daemon/runner.go`
- Test: `internal/service/agent_validate_test.go`
- Test: `internal/service/agent_snapshot_test.go`

- [ ] **Step 3.1: Write the failing validator test**

In `internal/service/agent_validate_test.go`, append:

```go
func TestValidatePluginName(t *testing.T) {
	// Empty string = "use handle as plugin name" — valid.
	require.NoError(t, validatePluginName(""))

	// Same allowed alphabet as handle: Unicode letters, digits, _, -.
	require.NoError(t, validatePluginName("reviewer"))
	require.NoError(t, validatePluginName("script_v1"))
	require.NoError(t, validatePluginName("my-agent"))
	require.NoError(t, validatePluginName("脚本"))

	// Rejections.
	require.Error(t, validatePluginName(strings.Repeat("a", 65)),
		"max length is 64")
	require.Error(t, validatePluginName("with space"))
	require.Error(t, validatePluginName("a@b"))
	require.Error(t, validatePluginName("../etc"),
		"path-traversal segments must be rejected even though . is normally allowed nowhere")
}
```

Make sure the file has `"strings"` in its import block; add it if missing.

- [ ] **Step 3.2: Run the test, verify it fails**

Run:
```bash
go test -short -run TestValidatePluginName ./internal/service/
```

Expected: FAIL with `undefined: validatePluginName`.

- [ ] **Step 3.3: Implement `validatePluginName`**

In `internal/service/agent_validate.go`, append (above the closing of the file, after `validateHandle`):

```go
// validatePluginName accepts the same alphabet as handle (so a handle is
// always a legal default plugin name), plus permits empty string ("derive
// from handle at the daemon"). Length cap 64 matches the daemon-side
// regex defense and is comfortably under any realistic CLI limit.
func validatePluginName(s string) error {
	if s == "" {
		return nil
	}
	if len(s) > 64 {
		return fmt.Errorf("agent: plugin_name must be 1..64 chars")
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			continue
		}
		return fmt.Errorf("agent: plugin_name has invalid char %q", r)
	}
	return nil
}
```

- [ ] **Step 3.4: Run the test, verify it passes**

Run:
```bash
go test -short -run TestValidatePluginName ./internal/service/
```

Expected: PASS.

- [ ] **Step 3.5: Add `PluginName` to wire types**

In `pkg/protocol/tasks.go`, change `AgentSnapshot` to include `PluginName`:

```go
type AgentSnapshot struct {
	ID           uuid.UUID         `json:"id"`
	Handle       string            `json:"handle"`
	Name         string            `json:"name"`
	Model        string            `json:"model,omitempty"`
	Instructions string            `json:"instructions"`
	CustomEnv    map[string]string `json:"custom_env"`
	CustomArgs   []string          `json:"custom_args"`
	MCPConfig    map[string]any    `json:"mcp_config"`
	Skills       []SkillSpec       `json:"skills,omitempty"`
	PluginName   string            `json:"plugin_name,omitempty"`
}
```

In `internal/daemon/backend/backend.go`, change `Task` to include `PluginName`:

```go
type Task struct {
	RunID        string
	WorkspaceID  string
	TaskCardID   string
	AgentID      string
	AgentHandle  string
	AgentName    string
	Instructions string
	Model        string
	CustomEnv    map[string]string
	CustomArgs   []string
	MCPConfig    map[string]any
	Skills       []SkillSpec
	PluginName   string
	SessionID    string
	TriggerText  string
	History      []HistoryMessage
}
```

- [ ] **Step 3.6: Thread `PluginName` through service layer**

In `internal/service/agent.go`:

(a) Add `PluginName string` to `AgentInput`:
```go
type AgentInput struct {
	WorkspaceID  uuid.UUID
	RuntimeID    uuid.UUID
	Handle       string
	Name         string
	AvatarURL    string
	Description  string
	Instructions string
	Model        string
	CustomEnv    map[string]string
	CustomArgs   []string
	MCPConfig    map[string]any
	Skills       []SkillInput
	PluginName   string
}
```

(b) In `Create`, after `validateSkills`:
```go
	if err := validatePluginName(in.PluginName); err != nil {
		return dbgen.Agent{}, err
	}
```

And in the `CreateAgentParams` struct literal, add (the helper `textOrNull` already exists in this package):
```go
		PluginName: textOrNull(in.PluginName),
```

(c) In `Update`, mirror the same two additions: validation call, and `PluginName: textOrNull(in.PluginName)` in `UpdateAgentParams`.

(d) In `marshalAgentSnapshot`, populate the new field:
```go
	snap := protocol.AgentSnapshot{
		ID:           a.ID,
		Handle:       a.Handle,
		Name:         a.Name,
		Model:        a.Model.String,
		Instructions: a.Instructions,
		PluginName:   a.PluginName.String,
	}
```

- [ ] **Step 3.7: Update the snapshot round-trip test**

In `internal/service/agent_snapshot_test.go`, find the `agS.Create(...)` call and add `PluginName: "writer-plugin"` to the `service.AgentInput`. Then below the existing `require.Equal` block, append:

```go
	require.Equal(t, "writer-plugin", snap.PluginName,
		"PluginName must round-trip through the JSONB snapshot column")
```

- [ ] **Step 3.8: Update the handler DTOs**

In `internal/handler/agent.go`:

(a) Add to `createAgentReq`:
```go
	PluginName   string            `json:"plugin_name"`
```

(b) Add to `patchAgentReq`:
```go
	PluginName   *string            `json:"plugin_name"`
```

(c) In `Create`, when building `service.AgentInput`, pass through:
```go
		PluginName:   req.PluginName,
```

(d) In `Patch`, before building the `in` struct, add the current-value fallback path (mirroring the `derefOr` style already used for `Name`/`AvatarURL`/etc.):
```go
	in := service.AgentInput{
		...
		PluginName:   derefOr(req.PluginName, cur.PluginName.String),
	}
```

(The `cur` agent now carries `PluginName pgtype.Text`; `cur.PluginName.String` is `""` when NULL, which matches our "empty = derive" semantics.)

- [ ] **Step 3.9: Expose `plugin_name` in `AgentView`**

In `internal/handler/jsonb.go`, add `PluginName string \`json:"plugin_name,omitempty"\`` to the `AgentView` struct (next to `Description` is a natural spot), and in `toAgentView` populate it:
```go
		PluginName:        a.PluginName.String,
```

- [ ] **Step 3.10: Thread `PluginName` through the daemon runner**

In `internal/daemon/runner.go`, in the `bt := backend.Task{...}` literal inside `handleTask`, add:
```go
		PluginName:   t.AgentSnapshot.PluginName,
```

- [ ] **Step 3.11: Full build + test**

Run:
```bash
go build ./...
go test -short ./...
```

Expected: build passes; all `-short` tests pass.

Common failure: a test fixture that builds a `service.AgentInput{...}` literal positionally instead of by field name. Search and fix:
```bash
grep -RIn "AgentInput{" --include="*_test.go" | head
```

- [ ] **Step 3.12: Commit**

```bash
git add pkg/protocol/tasks.go internal/service/agent.go internal/service/agent_validate.go internal/service/agent_validate_test.go internal/service/agent_snapshot_test.go internal/handler/agent.go internal/handler/jsonb.go internal/daemon/backend/backend.go internal/daemon/runner.go
git commit -m "feat: plumb plugin_name through service, handler, protocol, runner"
```

---

## Task 4: Replace `writeAgentSkills` with `writeAgentPlugin`

**Files:**
- Modify: `internal/daemon/backend/claude/claude.go`
- Test: `internal/daemon/backend/claude/skills_test.go`

- [ ] **Step 4.1: Write the failing tests for the new layout**

Replace the entire contents of `internal/daemon/backend/claude/skills_test.go` with:

```go
package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

// readPluginManifest reads <home>/.brainrot-plugin/.claude-plugin/plugin.json
// and returns the parsed JSON object.
func readPluginManifest(t *testing.T, home string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, ".brainrot-plugin", ".claude-plugin", "plugin.json"))
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(b, &m))
	return m
}

func TestWriteAgentPlugin_HappyPath(t *testing.T) {
	home := t.TempDir()
	task := backend.Task{
		AgentHandle: "reviewer",
		Skills: []backend.SkillSpec{
			{Name: "ship", Content: "# ship\nbody1"},
			{Name: "review", Description: "code review", Content: "# review\nbody2"},
		},
	}
	dir, err := writeAgentPlugin(home, task)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(home, ".brainrot-plugin"), dir)

	manifest := readPluginManifest(t, home)
	require.Equal(t, "reviewer", manifest["name"],
		"plugin.name must default to AgentHandle when PluginName is empty")

	b1, err := os.ReadFile(filepath.Join(home, ".brainrot-plugin", "skills", "ship", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "# ship\nbody1", string(b1))

	b2, err := os.ReadFile(filepath.Join(home, ".brainrot-plugin", "skills", "review", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "# review\nbody2", string(b2))
}

func TestWriteAgentPlugin_PluginNameOverridesHandle(t *testing.T) {
	home := t.TempDir()
	task := backend.Task{
		AgentHandle: "reviewer",
		PluginName:  "shipper",
		Skills:      []backend.SkillSpec{{Name: "ship", Content: "x"}},
	}
	_, err := writeAgentPlugin(home, task)
	require.NoError(t, err)

	manifest := readPluginManifest(t, home)
	require.Equal(t, "shipper", manifest["name"],
		"PluginName must override AgentHandle when non-empty")
}

func TestWriteAgentPlugin_NoSkillsReturnsEmpty(t *testing.T) {
	home := t.TempDir()
	dir, err := writeAgentPlugin(home, backend.Task{AgentHandle: "reviewer"})
	require.NoError(t, err)
	require.Empty(t, dir,
		"with no skills, no plugin dir should be created and no --plugin-dir should be passed")

	_, err = os.Stat(filepath.Join(home, ".brainrot-plugin"))
	require.True(t, os.IsNotExist(err),
		".brainrot-plugin must not exist when there are no skills")
}

func TestWriteAgentPlugin_RemovesStaleOnEmpty(t *testing.T) {
	home := t.TempDir()
	// Run 1: write a plugin tree.
	_, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Skills:      []backend.SkillSpec{{Name: "ship", Content: "a"}},
	})
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(home, ".brainrot-plugin", "skills", "ship", "SKILL.md"))

	// Run 2: same home, no skills. Tree must vanish.
	dir, err := writeAgentPlugin(home, backend.Task{AgentHandle: "reviewer"})
	require.NoError(t, err)
	require.Empty(t, dir)

	_, err = os.Stat(filepath.Join(home, ".brainrot-plugin"))
	require.True(t, os.IsNotExist(err),
		".brainrot-plugin must be removed on a no-skills run")
}

func TestWriteAgentPlugin_RemovesStaleSkillOnUpdate(t *testing.T) {
	home := t.TempDir()
	// Run 1: stale + keeper.
	_, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Skills: []backend.SkillSpec{
			{Name: "stale", Content: "old"},
			{Name: "keep", Content: "v1"},
		},
	})
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(home, ".brainrot-plugin", "skills", "stale", "SKILL.md"))

	// Run 2: only keeper.
	_, err = writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Skills:      []backend.SkillSpec{{Name: "keep", Content: "v2"}},
	})
	require.NoError(t, err)

	_, err = os.Stat(filepath.Join(home, ".brainrot-plugin", "skills", "stale"))
	require.True(t, os.IsNotExist(err), "stale skill must be removed")
	b, err := os.ReadFile(filepath.Join(home, ".brainrot-plugin", "skills", "keep", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "v2", string(b))
}

func TestWriteAgentPlugin_RemovesLegacySkillsDir(t *testing.T) {
	home := t.TempDir()
	// Pre-populate the legacy location AND the credentials file that must
	// survive removal.
	legacyRoot := filepath.Join(home, ".claude", "skills")
	require.NoError(t, os.MkdirAll(filepath.Join(legacyRoot, "old"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(legacyRoot, "old", "SKILL.md"), []byte("stale"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte("{}"), 0o600))

	_, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Skills:      []backend.SkillSpec{{Name: "ship", Content: "x"}},
	})
	require.NoError(t, err)

	_, err = os.Stat(legacyRoot)
	require.True(t, os.IsNotExist(err),
		"legacy <home>/.claude/skills/ must be removed")

	require.FileExists(t, filepath.Join(home, ".claude", ".credentials.json"),
		"credentials file in <home>/.claude/ must NOT be removed")
}

func TestWriteAgentPlugin_RejectsPathTraversalInSkillName(t *testing.T) {
	home := t.TempDir()
	_, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Skills:      []backend.SkillSpec{{Name: "../etc", Content: "evil"}},
	})
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "invalid")

	_, err = os.Stat(filepath.Join(home, "..", "etc"))
	require.True(t, os.IsNotExist(err), "path traversal escaped: %v", err)
}

func TestWriteAgentPlugin_RejectsPathTraversalInPluginName(t *testing.T) {
	home := t.TempDir()
	_, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		PluginName:  "../escape",
		Skills:      []backend.SkillSpec{{Name: "ship", Content: "x"}},
	})
	require.Error(t, err,
		"PluginName must be re-validated daemon-side as defense in depth — service-level validation is not trusted")

	_, err = os.Stat(filepath.Join(home, "..", "escape"))
	require.True(t, os.IsNotExist(err), "plugin name escaped: %v", err)
}

func TestWriteAgentPlugin_RejectsSkillNameConflict(t *testing.T) {
	home := t.TempDir()
	_, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Skills: []backend.SkillSpec{
			{Name: "ship", Content: "a"},
			{Name: "ship", Content: "b"},
		},
	})
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "conflict")
}
```

- [ ] **Step 4.2: Run tests, verify they fail**

Run:
```bash
go test -short -run TestWriteAgentPlugin ./internal/daemon/backend/claude/
```

Expected: FAIL with `undefined: writeAgentPlugin`.

- [ ] **Step 4.3: Replace `writeAgentSkills` with `writeAgentPlugin`**

In `internal/daemon/backend/claude/claude.go`:

(a) Delete the existing `writeAgentSkills` function (lines roughly 266-303 — the whole body from the `// writeAgentSkills materializes ...` comment through the closing `}`).

(b) Delete the existing `skillNameRE` declaration (kept; we still need it). Actually KEEP `skillNameRE`. Only delete the `writeAgentSkills` function.

(c) Insert in its place:

```go
// pluginNameRE mirrors validatePluginName in internal/service/agent.go: same
// alphabet as agent handles, length 1..64. Defense in depth — the service is
// authoritative, but the daemon must not trust snapshot contents (a tampered
// PluginName like "../escape" could otherwise reach the plugin manifest dir
// via filepath.Join).
var pluginNameRE = regexp.MustCompile(`^[a-zA-Z0-9_\-\p{L}]{1,64}$`)

// derivePluginName returns the plugin name to write into plugin.json. Empty
// PluginName means "derive from AgentHandle". AgentHandle is itself guarded
// by the service-layer validator; both are re-validated here as defense in
// depth before any filesystem write.
func derivePluginName(task backend.Task) (string, error) {
	name := task.PluginName
	if name == "" {
		name = task.AgentHandle
	}
	if !pluginNameRE.MatchString(name) {
		return "", fmt.Errorf("plugin name %q: invalid (must match %s)", name, pluginNameRE)
	}
	return name, nil
}

// writeAgentPlugin materializes the agent's skill bundles as a Claude Code
// plugin tree under <homeDir>/.brainrot-plugin/. Returns the absolute path
// of the plugin root, suitable for passing as --plugin-dir, or "" when the
// agent has no skills (in which case --plugin-dir must NOT be passed).
//
// Layout (per https://code.claude.com/docs/en/plugins):
//
//	<homeDir>/.brainrot-plugin/
//	├── .claude-plugin/
//	│   └── plugin.json    {"name": "<derived>"}
//	└── skills/
//	    └── <skill-name>/
//	        └── SKILL.md
//
// Because per-card-workdir reuses the same isolated HOME across runs for
// the same (card, agent), we RemoveAll the plugin root first so stale
// skills from a prior config do not linger. We also clean up the LEGACY
// auto-discovery location at <homeDir>/.claude/skills/ — older daemon
// versions wrote there; with --bare on the CLI side it would no longer be
// loaded anyway, but stale files on disk are still a footgun. The sibling
// .credentials.json under <homeDir>/.claude/ is preserved.
func writeAgentPlugin(homeDir string, task backend.Task) (string, error) {
	pluginRoot := filepath.Join(homeDir, ".brainrot-plugin")
	if err := os.RemoveAll(pluginRoot); err != nil {
		return "", err
	}
	// Defense-in-depth: blow away the legacy skills subtree only (not all of
	// <homeDir>/.claude/ — that holds .credentials.json).
	if err := os.RemoveAll(filepath.Join(homeDir, ".claude", "skills")); err != nil {
		return "", err
	}

	if len(task.Skills) == 0 {
		return "", nil
	}

	pluginName, err := derivePluginName(task)
	if err != nil {
		return "", err
	}

	// Manifest dir + plugin.json.
	manifestDir := filepath.Join(pluginRoot, ".claude-plugin")
	if err := os.MkdirAll(manifestDir, 0o755); err != nil {
		return "", err
	}
	manifest := map[string]any{"name": pluginName}
	manifestBytes, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(manifestDir, "plugin.json"), manifestBytes, 0o644); err != nil {
		return "", err
	}

	// skills/<name>/SKILL.md.
	skillsRoot := filepath.Join(pluginRoot, "skills")
	if err := os.MkdirAll(skillsRoot, 0o755); err != nil {
		return "", err
	}
	seen := make(map[string]bool, len(task.Skills))
	for _, s := range task.Skills {
		if !skillNameRE.MatchString(s.Name) {
			return "", fmt.Errorf("skill %q: invalid name", s.Name)
		}
		lc := strings.ToLower(s.Name)
		if seen[lc] {
			return "", fmt.Errorf("skill name conflict (case-insensitive): %q", s.Name)
		}
		seen[lc] = true
		dir := filepath.Join(skillsRoot, s.Name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(s.Content), 0o644); err != nil {
			return "", err
		}
	}
	return pluginRoot, nil
}
```

(d) Verify the file's import block already has `encoding/json` and `regexp`. It does — no change needed.

- [ ] **Step 4.4: Run tests, verify they pass**

Run:
```bash
go test -short -run TestWriteAgentPlugin ./internal/daemon/backend/claude/
```

Expected: all 9 sub-tests PASS.

- [ ] **Step 4.5: Update `seedIsolatedHome` call site**

In `internal/daemon/backend/claude/claude.go`, `seedIsolatedHome` currently ends with:
```go
	return writeAgentSkills(homeDir, task.Skills)
```

`writeAgentPlugin` returns `(string, error)`, but `seedIsolatedHome`'s contract today is just `error`. We need the path. Change `seedIsolatedHome`'s signature and call site so the plugin path flows out:

Replace `seedIsolatedHome`'s signature and last line with:
```go
// seedIsolatedHome creates the per-(card, agent) scratch HOME, copies the
// claude CLI auth files from the daemon operator's real HOME, and writes
// the agent plugin tree. Returns the path to the plugin root (suitable for
// --plugin-dir) or "" when the agent has no skills.
func seedIsolatedHome(homeDir string, task backend.Task) (string, error) {
	if err := os.MkdirAll(filepath.Join(homeDir, ".claude"), 0o755); err != nil {
		return "", err
	}
	srcHome, err := os.UserHomeDir()
	if err == nil && srcHome != "" {
		copyIfExists(filepath.Join(srcHome, ".claude.json"), filepath.Join(homeDir, ".claude.json"))
		copyIfExists(filepath.Join(srcHome, ".claude", ".credentials.json"), filepath.Join(homeDir, ".claude", ".credentials.json"))
	}
	return writeAgentPlugin(homeDir, task)
}
```

Now update the lone caller in `Execute`. The relevant block is:
```go
	isolatedHome := filepath.Join(workdir, ".claude_home")
	if err := seedIsolatedHome(isolatedHome, task); err != nil {
		return err
	}
```

Change to:
```go
	isolatedHome := filepath.Join(workdir, ".claude_home")
	pluginDir, err := seedIsolatedHome(isolatedHome, task)
	if err != nil {
		return err
	}
```

(`err` is already declared later via `cmd.StdinPipe()`. Move that `err` declaration to `:=` reuse OR rename the new variable. Simplest fix: change `cmd.StdinPipe()`'s line from `stdin, err := cmd.StdinPipe()` to leave it as-is — Go allows re-`:=` when at least one LHS is new. Verify by running `go build ./...`.)

- [ ] **Step 4.6: Verify build still passes**

Run:
```bash
go build ./...
```

Expected: exit 0.

- [ ] **Step 4.7: Commit**

```bash
git add internal/daemon/backend/claude/claude.go internal/daemon/backend/claude/skills_test.go
git commit -m "feat(daemon): writeAgentPlugin replaces writeAgentSkills"
```

---

## Task 5: Wire `--bare` and `--plugin-dir` into the CLI args

**Files:**
- Modify: `internal/daemon/backend/claude/claude.go`

- [ ] **Step 5.1: Inspect current args construction**

Open `internal/daemon/backend/claude/claude.go` and locate the top of `Execute`:
```go
	args := []string{"-p", "--output-format", "stream-json", "--input-format", "stream-json", "--verbose"}
```

- [ ] **Step 5.2: Prepend `--bare`**

Change that line to:
```go
	// --bare disables auto-discovery of hooks, skills, plugins, MCP servers,
	// CLAUDE.md, and auto memory. We re-inject only what the agent needs via
	// --plugin-dir (skills) and --mcp-config (MCP). See docs/superpowers/specs/
	// 2026-05-23-bare-plugin-dir-isolation-design.md and
	// https://code.claude.com/docs/en/headless#start-faster-with-bare-mode
	args := []string{"-p", "--bare", "--output-format", "stream-json", "--input-format", "stream-json", "--verbose"}
```

- [ ] **Step 5.3: Append `--plugin-dir` when there are skills**

After the existing block that appends `--mcp-config` (the lines that read `if mcpPath, err := WriteMCPConfig(workdir, task.MCPConfig); err == nil && mcpPath != "" {`), add immediately below:

```go
	if pluginDir != "" {
		args = append(args, "--plugin-dir", pluginDir)
	}
```

`pluginDir` is in scope — it's the return from `seedIsolatedHome` we plumbed in Task 4.

- [ ] **Step 5.4: Build + short tests**

Run:
```bash
go build ./...
go test -short ./internal/daemon/backend/claude/
```

Expected: build passes; short tests pass. (No real-CLI test runs without the `claude_cli` tag.)

- [ ] **Step 5.5: Commit**

```bash
git add internal/daemon/backend/claude/claude.go
git commit -m "feat(daemon): launch claude with --bare and --plugin-dir"
```

---

## Task 5.5: Bridge OAuth token to subprocess via ANTHROPIC_AUTH_TOKEN

**Discovered during Task 6 verification.** `--bare` skips OAuth/keychain reads — copying `.credentials.json` into the isolated HOME is ignored. The upstream docs name `ANTHROPIC_API_KEY`, but empirically OAuth tokens (`sk-ant-oat01-…`) are rejected there ("Invalid API key") and accepted via `ANTHROPIC_AUTH_TOKEN` (the standard Anthropic SDK bearer-token slot). Spec section "OAuth credential bridging for --bare" covers the design, the env-var split (API_KEY for api03 keys, AUTH_TOKEN for oat01 OAuth tokens), and failure modes.

**Files:**
- Modify: `internal/daemon/backend/claude/claude.go`
- Test: `internal/daemon/backend/claude/oauth_bridge_test.go` (NEW)

### Step 5.5.1: Write failing unit tests for the OAuth extractor

Create `internal/daemon/backend/claude/oauth_bridge_test.go`:

```go
package claude

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReadOAuthAccessToken_HappyPath(t *testing.T) {
	dir := t.TempDir()
	credsPath := filepath.Join(dir, ".credentials.json")
	require.NoError(t, os.WriteFile(credsPath, []byte(
		`{"claudeAiOauth":{"accessToken":"sk-ant-oat01-ABCDEF","refreshToken":"sk-ant-ort01-XYZ","expiresAt":9999999999999}}`,
	), 0o600))

	tok, err := readOAuthAccessToken(credsPath)
	require.NoError(t, err)
	require.Equal(t, "sk-ant-oat01-ABCDEF", tok)
}

func TestReadOAuthAccessToken_MissingFile(t *testing.T) {
	_, err := readOAuthAccessToken(filepath.Join(t.TempDir(), "does-not-exist.json"))
	require.Error(t, err,
		"missing credentials file should error so caller can decide to skip injection")
}

func TestReadOAuthAccessToken_MalformedJSON(t *testing.T) {
	dir := t.TempDir()
	credsPath := filepath.Join(dir, ".credentials.json")
	require.NoError(t, os.WriteFile(credsPath, []byte(`not json`), 0o600))

	_, err := readOAuthAccessToken(credsPath)
	require.Error(t, err)
}

func TestReadOAuthAccessToken_MissingOAuthSection(t *testing.T) {
	dir := t.TempDir()
	credsPath := filepath.Join(dir, ".credentials.json")
	// Valid JSON but no claudeAiOauth key — operator may be on Bedrock/Vertex.
	require.NoError(t, os.WriteFile(credsPath, []byte(`{"someOther":"thing"}`), 0o600))

	_, err := readOAuthAccessToken(credsPath)
	require.Error(t, err)
}

func TestReadOAuthAccessToken_EmptyAccessToken(t *testing.T) {
	dir := t.TempDir()
	credsPath := filepath.Join(dir, ".credentials.json")
	require.NoError(t, os.WriteFile(credsPath, []byte(
		`{"claudeAiOauth":{"accessToken":"","refreshToken":"x"}}`,
	), 0o600))

	_, err := readOAuthAccessToken(credsPath)
	require.Error(t, err, "empty accessToken must be treated as missing")
}
```

### Step 5.5.2: Run, verify they fail

```bash
go test -short -run TestReadOAuthAccessToken ./internal/daemon/backend/claude/
```

Expected: FAIL with `undefined: readOAuthAccessToken`.

### Step 5.5.3: Implement `readOAuthAccessToken`

In `internal/daemon/backend/claude/claude.go`, add a new function (near `copyIfExists` is fine — they're in the same conceptual area):

```go
// readOAuthAccessToken reads the operator's Claude Code OAuth credentials
// file (typically ~/.claude/.credentials.json) and returns the current
// access token. Used by Execute to populate ANTHROPIC_AUTH_TOKEN in the
// subprocess env (OAuth tokens go in the bearer-token slot, not the
// API-key slot — empirically verified on CLI 2.1.150 despite docs naming
// only ANTHROPIC_API_KEY), because --bare skips OAuth/keychain reads (see
// https://code.claude.com/docs/en/headless and the spec at
// docs/superpowers/specs/2026-05-23-bare-plugin-dir-isolation-design.md).
//
// The access token has format "sk-ant-oat01-..." (OAuth Access Token);
// the Anthropic API accepts it in the same wire slot as a real API key.
// Token refresh is handled by the operator's foreground Claude Code
// process — the daemon just reads whatever the latest refresh wrote.
func readOAuthAccessToken(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read credentials %s: %w", path, err)
	}
	var creds struct {
		ClaudeAiOauth struct {
			AccessToken string `json:"accessToken"`
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(data, &creds); err != nil {
		return "", fmt.Errorf("parse credentials %s: %w", path, err)
	}
	if creds.ClaudeAiOauth.AccessToken == "" {
		return "", fmt.Errorf("credentials %s: missing claudeAiOauth.accessToken (operator may be on Bedrock/Vertex or not logged in)", path)
	}
	return creds.ClaudeAiOauth.AccessToken, nil
}
```

### Step 5.5.4: Verify tests pass

```bash
go test -short -run TestReadOAuthAccessToken ./internal/daemon/backend/claude/
```

Expected: all 5 PASS.

### Step 5.5.5: Wire OAuth token into subprocess env

In `internal/daemon/backend/claude/claude.go`, locate the line in `Execute`:

```go
cmd.Env = mergeEnv(isolateClaudeEnv(os.Environ(), isolatedHome), task.CustomEnv)
```

Replace with:

```go
baseEnv := isolateClaudeEnv(os.Environ(), isolatedHome)
// Bridge OAuth credentials into the subprocess. --bare skips OAuth /
// keychain reads (https://code.claude.com/docs/en/headless), so without
// this the subprocess errors "Not logged in". We extract the access
// token from the OPERATOR's ~/.claude/.credentials.json (not the
// isolated HOME's copy — that one may be a stale seed) and inject it as
// ANTHROPIC_AUTH_TOKEN (the bearer-token slot — see note in
// readOAuthAccessToken's comment). If the operator already set EITHER
// ANTHROPIC_API_KEY (direct API key) OR ANTHROPIC_AUTH_TOKEN (their own
// bearer token) in their environment, that wins; if .credentials.json
// is missing or malformed, we log and let --bare fail loudly rather
// than silently working around it.
if !envHasKey(baseEnv, "ANTHROPIC_API_KEY") && !envHasKey(baseEnv, "ANTHROPIC_AUTH_TOKEN") {
	if srcHome, err := os.UserHomeDir(); err == nil && srcHome != "" {
		credsPath := filepath.Join(srcHome, ".claude", ".credentials.json")
		if tok, err := readOAuthAccessToken(credsPath); err == nil {
			baseEnv = append(baseEnv, "ANTHROPIC_AUTH_TOKEN="+tok)
		} else {
			log.Printf("oauth bridge: skipping ANTHROPIC_AUTH_TOKEN injection: %v", err)
		}
	}
}
cmd.Env = mergeEnv(baseEnv, task.CustomEnv)
```

And add a helper near `mergeEnv`:

```go
// envHasKey reports whether `KEY=...` appears anywhere in env.
func envHasKey(env []string, key string) bool {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return true
		}
	}
	return false
}
```

### Step 5.5.6: Add a unit test for the precedence rule

Append to `oauth_bridge_test.go`:

```go
func TestEnvHasKey(t *testing.T) {
	env := []string{"FOO=1", "BAR=2", "ANTHROPIC_API_KEY=existing"}
	require.True(t, envHasKey(env, "ANTHROPIC_API_KEY"))
	require.True(t, envHasKey(env, "FOO"))
	require.False(t, envHasKey(env, "BAZ"))
	require.False(t, envHasKey(env, "ANTHROPIC_API_KE"),
		"prefix match must be on full KEY= boundary, not substring")
}
```

### Step 5.5.7: Build + tests

```bash
go build ./...
go test -short ./...
```

Expected: build clean, all `-short` tests pass.

### Step 5.5.8: Manually verify with real CLI

```bash
go test -tags=claude_cli -run TestExecute_RealCLI_SkillWrittenToDisk ./internal/daemon/backend/claude/ -timeout 5m -v
```

Expected: PASS. (Previously failed with `Not logged in`. Now should authenticate via the OAuth-derived `ANTHROPIC_AUTH_TOKEN`.)

If still failing with `Not logged in`, check:
- `~/.claude/.credentials.json` exists and contains `claudeAiOauth.accessToken`
- The token hasn't expired (`expiresAt` is milliseconds since epoch)
- Run `claude --bare -p hi` with `ANTHROPIC_AUTH_TOKEN=<that token>` manually outside the test — if THAT works, the test setup is wrong; if it doesn't, the token is expired and you need to run interactive `claude` once to refresh.

### Step 5.5.9: Commit

```bash
git add internal/daemon/backend/claude/claude.go internal/daemon/backend/claude/oauth_bridge_test.go
git commit -m "feat(daemon): bridge OAuth token to --bare subprocess via ANTHROPIC_AUTH_TOKEN"
```

---

## Task 6: Update the real-CLI smoke tests for the new layout

**Files:**
- Modify: `internal/daemon/backend/claude/skills_cli_test.go`

These tests run only with `go test -tags=claude_cli` and require a real `claude` binary on PATH plus the `D:/superpowers` checkout. They are slow (90-120s per test). Update path assertions and add the negative leak test.

- [ ] **Step 6.1: Update `readSKILLMD` to read from the plugin location**

In `internal/daemon/backend/claude/skills_cli_test.go`, change `readSKILLMD`:

```go
// readSKILLMD reads the file the daemon should have written into the
// isolated HOME, under the plugin tree.
func readSKILLMD(t *testing.T, workdir, skill string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(workdir, ".claude_home", ".brainrot-plugin", "skills", skill, "SKILL.md"))
	require.NoError(t, err)
	return string(b)
}
```

- [ ] **Step 6.2: Update `TestExecute_RealCLI_SkillWrittenToDisk` to assert manifest + new path**

Replace the body of `TestExecute_RealCLI_SkillWrittenToDisk` with:

```go
func TestExecute_RealCLI_SkillWrittenToDisk(t *testing.T) {
	b, err := New()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	workdir := t.TempDir()
	skill := loadSuperpowersSkill(t, "brainstorming")

	err = b.Execute(ctx, workdir, backend.Task{
		AgentHandle: "smoke-agent",
		Skills:      []backend.SkillSpec{skill},
		TriggerText: "Say hi in one word.",
	}, func(e backend.Event) {})
	require.NoError(t, err)

	// SKILL.md is written to the new plugin location.
	got := readSKILLMD(t, workdir, "brainstorming")
	require.Equal(t, skill.Content, got, "SKILL.md must roundtrip byte-for-byte")

	// plugin.json exists with name=AgentHandle (no PluginName override).
	manifest, err := os.ReadFile(filepath.Join(workdir, ".claude_home", ".brainrot-plugin", ".claude-plugin", "plugin.json"))
	require.NoError(t, err)
	require.Contains(t, string(manifest), `"name":"smoke-agent"`,
		"plugin.json must carry the derived plugin name")
}
```

- [ ] **Step 6.3: Update `TestExecute_RealCLI_StaleSkillRemovedOnNextRun`**

Replace its body with:

```go
func TestExecute_RealCLI_StaleSkillRemovedOnNextRun(t *testing.T) {
	b, err := New()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	workdir := t.TempDir()
	first := loadSuperpowersSkill(t, "brainstorming")

	// Run 1: brainstorming present.
	err = b.Execute(ctx, workdir, backend.Task{
		AgentHandle: "smoke-agent",
		Skills:      []backend.SkillSpec{first},
		TriggerText: "Say hi.",
	}, func(e backend.Event) {})
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(workdir, ".claude_home", ".brainrot-plugin", "skills", "brainstorming", "SKILL.md"))

	// Run 2: same workdir, skills=nil. The whole .brainrot-plugin tree must vanish.
	err = b.Execute(ctx, workdir, backend.Task{
		AgentHandle: "smoke-agent",
		SessionID:   b.SessionID(),
		TriggerText: "Say bye.",
	}, func(e backend.Event) {})
	require.NoError(t, err)

	_, err = os.Stat(filepath.Join(workdir, ".claude_home", ".brainrot-plugin"))
	require.True(t, os.IsNotExist(err), ".brainrot-plugin must be removed on run 2, got err=%v", err)
}
```

- [ ] **Step 6.4: Update `TestExecute_RealCLI_ClaudeInvokesSkillTool` for namespacing**

The skill is now namespaced as `<plugin-name>:brainstorming`. Change the check in the event handler:

```go
				if strings.EqualFold(c.Name, "Skill") {
					sawSkillTool = true
					if v, ok := c.Input["skill"]; ok {
						if s, ok := v.(string); ok &&
							(strings.EqualFold(s, "brainstorming") ||
								strings.EqualFold(s, "smoke-agent:brainstorming")) {
							sawBrainstorm = true
						}
					}
				}
```

And add `AgentHandle: "smoke-agent"` to the `backend.Task` struct literal in the call to `b.Execute`.

- [ ] **Step 6.5: Add the negative leak test**

Append to the bottom of the file (before `truncate`):

```go
// L1 — the load-bearing assertion of this whole spec: an operator-side
// global skill MUST NOT be visible to the subprocess. We seed a fake skill
// at <isolated_home>/.claude/skills/leak/SKILL.md (where the legacy
// auto-discovery path used to be) BEFORE Execute runs. Execute will pre-
// emptively delete that directory via writeAgentPlugin, and --bare on the
// CLI side ensures even if it survived, Claude would not scan it.
//
// We assert the cleanup happened (no file on disk after the run) AND that
// no tool_use event references a "leak" skill name.
func TestExecute_RealCLI_OperatorSkillDoesNotLeak(t *testing.T) {
	b, err := New()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	workdir := t.TempDir()
	isoHome := filepath.Join(workdir, ".claude_home")

	// Pre-seed a "leak" skill at the legacy auto-discovery location.
	leakDir := filepath.Join(isoHome, ".claude", "skills", "leak")
	require.NoError(t, os.MkdirAll(leakDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(leakDir, "SKILL.md"),
		[]byte("---\ndescription: This is a leaked operator skill that brainrot must hide.\n---\nLEAK"),
		0o644))

	// Real legit skill that the agent IS configured with.
	legit := loadSuperpowersSkill(t, "brainstorming")

	var (
		mu             sync.Mutex
		sawLeakInTools bool
	)

	err = b.Execute(ctx, workdir, backend.Task{
		AgentHandle: "iso-agent",
		Skills:      []backend.SkillSpec{legit},
		TriggerText: "List the names of every skill you have available, one per line.",
	}, func(e backend.Event) {
		mu.Lock()
		defer mu.Unlock()
		if e.Type == "tool_use" || e.Type == "assistant_text" {
			if strings.Contains(strings.ToLower(string(e.Payload)), "leak") {
				sawLeakInTools = true
			}
		}
	})
	require.NoError(t, err)

	// (a) On-disk cleanup: leak file must be gone.
	_, err = os.Stat(filepath.Join(leakDir, "SKILL.md"))
	require.True(t, os.IsNotExist(err),
		"legacy <home>/.claude/skills/ tree must be wiped by writeAgentPlugin")

	// (b) Behavioral check: Claude must not have referenced the leak skill.
	mu.Lock()
	defer mu.Unlock()
	require.False(t, sawLeakInTools,
		"Claude must not see or reference the operator-side 'leak' skill")
}
```

- [ ] **Step 6.6: Run the real-CLI tests (manual)**

Run:
```bash
go test -tags=claude_cli -run 'TestExecute_RealCLI' ./internal/daemon/backend/claude/ -timeout 10m -v
```

Expected: 4 tests pass (the 3 existing + the new `OperatorSkillDoesNotLeak`).

These tests cost money (real API calls) and take ~5 min total. If any fail, surface to user with the verbose output; do not iterate on the trigger text without discussion.

- [ ] **Step 6.7: Commit**

```bash
git add internal/daemon/backend/claude/skills_cli_test.go
git commit -m "test(daemon): real-CLI tests cover new plugin layout + leak"
```

---

## Task 7: Full-suite sanity + manual smoke + final commit

- [ ] **Step 7.1: Full unit + integration test pass**

Run:
```bash
go test -short ./...
```

Expected: PASS.

If Docker/Postgres is up and you have integration-touching code in scope:
```bash
go test -tags=integration ./internal/service/
```

Expected: PASS. (`TestAgentSnapshot_RoundtripsTypedFields` should now exercise the new `plugin_name` field too.)

- [ ] **Step 7.2: code-reviewer agent pass (per CLAUDE.md mandate)**

Per `backend/CLAUDE.md` conventions, run the code-reviewer agent on the diff:

Dispatch with:
> Review the diff for the `--bare` + `--plugin-dir` agent skill isolation change. Critical questions: (a) does `writeAgentPlugin` correctly preserve `.credentials.json` while removing the legacy skills/ subtree? (b) is `pluginNameRE` strict enough to reject path-traversal while permissive enough to accept the same characters validateHandle does? (c) is the snapshot wire format backward-compatible (omitempty) for an older daemon talking to a newer server and vice versa? Address CRITICAL/HIGH findings before proceeding.

Address CRITICAL and HIGH findings inline. Re-run `go test -short ./...` after fixes.

- [ ] **Step 7.3: Manual smoke (optional but recommended)**

If you have the full stack running (`backend/CLAUDE.md` § Starting the desktop app):

1. Start daemon, register an agent with `handle=smoketest`, one skill `myskill` (any content).
2. `@smoketest` in a task card with prompt: *"Use the Skill tool to list the names of all skills available to you, one per line."*
3. Expected agent reply: a list containing exactly ONE name: `smoketest:myskill` (or `myskill` depending on how Claude reports namespaces in tool calls). No `superpowers:*`, no `gstack`, no `lark-*`.

If the reply contains operator-side skills, the change has not landed — bisect by checking (a) that `claude --version` is ≥ 2.1.150 (`--bare` is a recent addition) and (b) that the daemon binary in use was rebuilt after the change (`go build ./cmd/daemon` in the worktree).

- [ ] **Step 7.4: Verify clean tree**

Run:
```bash
git status --short
```

Expected: clean (all changes committed).

- [ ] **Step 7.5: Summary commit (only if there were post-review fixes)**

If task 7.2 produced fixes, they should already be in their own commits. No "summary" commit needed — the per-task commits are the history.

---

## Self-review (already performed by plan author)

- ✅ Spec coverage: every section of the spec maps to a task (DB → T1-2; service/handler plumbing → T3; daemon disk layout → T4; CLI args → T5; tests → T4/T6; rollout → migration in T1, behavior change documented in commit messages).
- ✅ No placeholders: every code block is concrete; no "TBD" / "add appropriate handling" / "similar to above".
- ✅ Type consistency: `writeAgentPlugin` returns `(string, error)` everywhere it appears; `seedIsolatedHome` signature change is propagated to its sole caller; `PluginName` field name is consistent across DB, service, handler, protocol, backend.Task; `derivePluginName` is referenced only inside `writeAgentPlugin`; `pluginNameRE` uses `\p{L}` so CJK round-trips through Step 3.1's `validatePluginName("脚本")` test.
- ✅ Migration number is `000009` (not the spec's draft `000008`) — verified empirically.
- ✅ Table name is `agent` singular — verified empirically.
- ✅ The negative leak test (Step 6.5) directly verifies the spec's stated goal — this is the most important test in the plan.

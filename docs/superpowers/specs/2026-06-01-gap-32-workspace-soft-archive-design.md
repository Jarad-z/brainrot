# 工作区软归档（BACKEND_GAPS #32）

> 日期：2026-06-01
> 范围：后端 `migrations/000018_workspace_archive.*.sql`、`pkg/db/queries/workspaces.sql`、`internal/service/workspace.go`、`internal/handler/workspace.go`、`cmd/server/router.go`，以及 projects / runtimes / messages 三条下游路径的归档守卫
> 关联：`frontend/docs/BACKEND_GAPS.md` #32

## 问题

当前后端**完全没有**工作区软归档能力，无法把一个不再活跃的工作区从默认列表里隐藏又保留其历史数据：

- `migrations/000002_auth_workspace.up.sql:11-18` — `workspace` 表只有 `id/name/slug/owner_id/created_at/updated_at`，没有 `archived` 或 `archived_at` 列；17 个迁移里没有任何一个 `ALTER TABLE workspace` 加归档列。
- `pkg/db/generated/models.go:304-311` — 生成的 `dbgen.Workspace` 没有归档字段。
- `cmd/server/router.go:95-102,130-139` — 工作区路由只有 List/Create/Get/Patch/members/install-tokens/runtimes/agents/projects/approvals；**没有** `POST /workspaces/{ws_id}/archive`。router 里唯一的 `/archive` 是 `r.Delete('/agents/{agent_id}', agh.Archive)`（归档的是 agent，不是工作区）。
- `pkg/db/queries/workspaces.sql:7-11` — `ListWorkspacesForUser` 无归档过滤、无 `include_archived` 变体；文件里根本没有归档查询。
- `internal/service/workspace.go`（全文）— 无 `Archive/Unarchive` 方法；`ListForUser`（:140）直接转发 `ListWorkspacesForUser` 不做任何过滤。
- `internal/handler/workspace.go` — `List`/`Get` 把行原样返回，没有 `archived` 投影；无归档 handler。
- 任何下游 handler（projects/runtimes/messages）都没有"归档工作区 → 410"的守卫。`internal/handler/daemon.go:44-45` 那个 `http.StatusGone` 是给无效 install token 用的，跟归档无关。

**根因**：归档模式在本仓库只为"可复用模板类"实体实现过——agent（`migrations/000003:42,48` 的 `archived BOOLEAN` + 部分索引）、project（`000004_project_core` 的 `ArchiveProject`）、plugin、project_template。工作区是顶层容器，归档它需要决定**所有下游写/读路径**在容器归档后如何降级，#20 当时正是因为这套下游过滤复杂度才显式把工作区归档推迟。本 spec 解决的就是这套下游约定。

## 设计

整体形状沿用仓库既有的归档套路（owner-only、幂等、部分索引），但有两个工作区特有的决策点：

- **数据形状用 `archived_at TIMESTAMPTZ NULL` 而非 `archived BOOLEAN`。**（决策点 D1）agent/project 用的是布尔，但工作区归档要给前端展示"何时归档"，且 `archived_at IS NULL` 与布尔 `archived=false` 在部分索引里等价、迁移成本一致。用可空时间戳一举两得。**人类可覆盖**：若想严格对齐既有布尔风格，改回 `archived BOOLEAN NOT NULL DEFAULT false` 即可，下文 SQL 守卫条件相应改为 `archived = false`。
- **下游归档工作区返回 410 Gone，而非静默返回空集。**（决策点 D2，下详 ## 鉴权）

### 数据形状（migration `000018_workspace_archive`）

`migrations/000018_workspace_archive.up.sql`：

```sql
ALTER TABLE workspace ADD COLUMN archived_at TIMESTAMPTZ NULL;

-- 默认列表只查未归档行，给 (member.user_id) join 路径一个部分索引。
-- workspace 主键已索引 id，这里只为 ListWorkspacesForUser 的 WHERE archived_at IS NULL 服务。
CREATE INDEX idx_workspace_active ON workspace(id) WHERE archived_at IS NULL;
```

`migrations/000018_workspace_archive.down.sql`：

```sql
DROP INDEX IF EXISTS idx_workspace_active;
ALTER TABLE workspace DROP COLUMN IF EXISTS archived_at;
```

改 schema 后 `dbgen.Workspace` 会多出 `ArchivedAt *time.Time`（sqlc 把可空 timestamptz 映射成指针）。**`dbgen` 不可手改**——编辑 `*.sql` 后跑 `sqlc generate`。提交信息要点名这是新迁移，拉分支的人先 `./scripts/migrate.sh up` 再起 server，否则首个 DB 调用会 `column "archived_at" does not exist (SQLSTATE 42703)`。

### 接口契约

#### 归档

```
POST /api/v1/workspaces/{ws_id}/archive
权限：owner-only
请求体：无
204 No Content   归档成功（幂等：已归档再调仍 204）
403 Forbidden    调用者不是 owner（editor/viewer/会员均不可）
404 Not Found    调用者非该工作区成员（不泄露存在性，复用 ErrForbidden→404，下详鉴权）
```

#### 取消归档（决策点 D3：实现）

```
POST /api/v1/workspaces/{ws_id}/unarchive
权限：owner-only
请求体：无
204 No Content   取消归档成功（幂等：未归档再调仍 204）
403 / 404        同上
```

gap doc 把 unarchive 标为"optional"。**实现它**：成本只是一条把 `archived_at` 置 `NULL` 的 SQL + 一个 handler，且没有它就没法演示"软"归档（软归档的全部意义就是可逆）。**人类可覆盖**：若 S 阶段想砍掉，删掉 unarchive 路由 + handler + `UnarchiveWorkspace` 查询即可，其余不动。

#### 列表过滤

```
GET /api/v1/workspaces                  → 默认排除 archived_at IS NOT NULL 的行
GET /api/v1/workspaces?include_archived=1 → 返回全部（含已归档），每行带 archived:bool
```

`include_archived` 只认 `=1`（其余值/缺省视为 false），与仓库现有布尔 query 约定一致。

#### 单个工作区

```
GET /api/v1/workspaces/{ws_id}
已归档工作区仍返回 200 + 完整 body，但 body 多两个字段：
  "archived": true,
  "archived_at": "2026-06-01T..."
未归档：archived:false, archived_at:null
```

Get 故意**不** 410——前端归档管理页、跳转回链都需要读到归档工作区的元数据。只有"在归档工作区里继续工作"的下游写/读路径才 410。

### 改动点

#### `pkg/db/queries/workspaces.sql` — 新增 / 改写查询

```sql
-- name: ListWorkspacesForUser :many
SELECT w.* FROM workspace w
JOIN workspace_member m ON m.workspace_id = w.id
WHERE m.user_id = $1
  AND (sqlc.arg(include_archived)::bool OR w.archived_at IS NULL)
ORDER BY w.created_at DESC;

-- name: SetWorkspaceArchived :exec
-- ts 为 NULL 即取消归档；为 now() 即归档。幂等：重复写同一状态无副作用。
UPDATE workspace SET archived_at = sqlc.narg(archived_at)::timestamptz, updated_at = now()
WHERE id = $1;

-- name: GetWorkspaceArchivedAt :one
-- 下游守卫用：只取 archived_at，避免 join member（守卫前已确认 membership）。
SELECT archived_at FROM workspace WHERE id = $1;
```

`GetWorkspaceWithRole`（:13-17）的 `SELECT w.*` 已经会带上新列 `archived_at`，无需改 SQL；只需重生成后在 service 投影里透出（下）。跑 `sqlc generate` 产出 `SetWorkspaceArchivedParams`、`GetWorkspaceArchivedAt`，并给 `ListWorkspacesForUserParams` 加 `IncludeArchived bool`。

#### `internal/service/workspace.go` — `Archive` / `Unarchive` / 改 `ListForUser`、`Get`

直接照搬 `internal/service/agent.go:484-493` 的 owner-gated 幂等套路，鉴权用本文件已有的 `requireRole(...RoleOwner)`（:84-95）：

```go
// Archive soft-archives wsID. Owner-only, idempotent.
func (s *Workspace) Archive(ctx context.Context, wsID, caller uuid.UUID) error {
    if err := s.requireRole(ctx, wsID, caller, RoleOwner); err != nil {
        return err
    }
    return s.q.SetWorkspaceArchived(ctx, dbgen.SetWorkspaceArchivedParams{
        ID:         wsID,
        ArchivedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
    })
}

// Unarchive clears the archive flag. Owner-only, idempotent.
func (s *Workspace) Unarchive(ctx context.Context, wsID, caller uuid.UUID) error {
    if err := s.requireRole(ctx, wsID, caller, RoleOwner); err != nil {
        return err
    }
    return s.q.SetWorkspaceArchived(ctx, dbgen.SetWorkspaceArchivedParams{
        ID:         wsID,
        ArchivedAt: pgtype.Timestamptz{Valid: false}, // NULL
    })
}
```

`ListForUser` 加 `includeArchived bool` 形参，透传给查询：

```go
func (s *Workspace) ListForUser(ctx context.Context, userID uuid.UUID, includeArchived bool) ([]dbgen.Workspace, error) {
    return s.q.ListWorkspacesForUser(ctx, dbgen.ListWorkspacesForUserParams{
        UserID: userID, IncludeArchived: includeArchived,
    })
}
```

`Get`（:145-159）的投影本就手动 copy 字段，把 `ArchivedAt` 也带上（`GetWorkspaceWithRoleRow` 重生成后会有该字段）：

```go
return dbgen.Workspace{
    ID: row.ID, Name: row.Name, Slug: row.Slug, OwnerID: row.OwnerID,
    CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
    ArchivedAt: row.ArchivedAt,
}, nil
```

新增一个供下游守卫复用的轻量断言（放 workspace.go，因为它已是 RBAC 的家）：

```go
var ErrWorkspaceArchived = errors.New("workspace is archived")

// assertActive returns ErrWorkspaceArchived if wsID is soft-archived.
// 调用方应已先做 membership / role 校验。
func (s *Workspace) assertActive(ctx context.Context, wsID uuid.UUID) error {
    at, err := s.q.GetWorkspaceArchivedAt(ctx, wsID)
    if err != nil {
        return err
    }
    if at.Valid {
        return ErrWorkspaceArchived
    }
    return nil
}
```

`assertActive` 导出与否取决于跨包调用——project/message service 在同一 `service` 包内，所以小写即可。

#### `internal/handler/workspace.go` — `Archive` / `Unarchive` handler + `List`/`Get` 投影

照搬 `internal/handler/agent.go:112-128` 的 `Archive` handler：

```go
func (h *WorkspaceHandler) Archive(w http.ResponseWriter, r *http.Request) {
    wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
    if err != nil {
        http.Error(w, "bad ws_id", http.StatusBadRequest)
        return
    }
    caller := middleware.MustUserID(r.Context())
    if err := h.Svc.Archive(r.Context(), wsID, caller); err != nil {
        http.Error(w, err.Error(), forbiddenOrServer(err))
        return
    }
    w.WriteHeader(http.StatusNoContent)
}
// Unarchive 同构，调 h.Svc.Unarchive。
```

`forbiddenOrServer` 是把 `service.ErrForbidden→403`、其余 `→500` 的现有惯例（agent.go 里内联了同样判断，可抽一个小 helper 或内联）。

`List` handler 读 query：

```go
includeArchived := r.URL.Query().Get("include_archived") == "1"
wss, err := h.Svc.ListForUser(r.Context(), uid, includeArchived)
```

投影层（List 和 Get 共用）：`dbgen.Workspace` JSON 里已有 `archived_at`（sqlc tag），但前端 #32 要的是布尔 `archived:true`。引入一个 view，避免前端自己判空：

```go
type workspaceView struct {
    dbgen.Workspace
    Archived bool `json:"archived"`
}
func newWorkspaceView(w dbgen.Workspace) workspaceView {
    return workspaceView{Workspace: w, Archived: w.ArchivedAt != nil}
}
```

`List` 返回 `[]workspaceView`，`Get` 返回 `workspaceView`。`archived_at` 透传（null 或时间戳）。

#### `cmd/server/router.go` — 两条新路由

在 `:130` 工作区路由区块加（紧跟 `Patch` 之后）：

```go
r.Post("/workspaces/{ws_id}/archive", wh.Archive)
r.Post("/workspaces/{ws_id}/unarchive", wh.Unarchive)
```

#### 下游归档守卫（决策点 D2：返回 410）

归档守卫加在**写路径 + 容器级读路径**的 service 入口，紧跟现有 `requireRole` 之后。枚举所有必须加守卫的点：

| 路径 | service 方法 (file) | 现状 | 加守卫后 |
|---|---|---|---|
| 发消息（含派工） | `Message.AppendUser` (`message.go:67`) | 仅 requireRole | requireRole 通过后 `assertActive(proj.WorkspaceID)`，归档则 `ErrWorkspaceArchived`→410 |
| 建 project | `Project.Create` (`project.go:21`) | 仅 requireRole | + `assertActive(wsID)`→410 |
| 列 projects | `Project.List` (`project.go:41`) | 仅 requireRole | + `assertActive(wsID)`→410 |
| 列 runtimes | `Workspace.ListRuntimes` (`workspace.go:214`) | 仅 requireRole | + `assertActive(wsID)`→410 |
| 列 agents / 建 agent | `Agent.List` / `Agent.Create` | 仅 ws-member 校验 | + `assertActive(wsID)`→410 |
| 上传/列 asset、建 task | 各自 service 入口 | 仅 requireRole | + `assertActive`→410 |
| 签发 install-token、加成员、邀请 | 同上 | 仅 requireRole | + `assertActive`→410 |

**实现方式**：不逐个 handler 改，而是在 service 层加守卫——因为 `assertActive` 需要 DB 访问，且 `proj.WorkspaceID` 等只有 service 才解析得到（如 message 要先 `GetTaskCard→GetProject` 才知 wsID）。每个 handler 的错误映射加一行：

```go
case errors.Is(err, service.ErrWorkspaceArchived):
    code = http.StatusGone
```

**410 的标准文案**（text/plain，仓库错误体不是 JSON envelope）：handler 直接 `http.Error(w, err.Error(), http.StatusGone)`，body 即 `workspace is archived`。

**例外（不加守卫，仍可访问）**：
- `GET /workspaces/{ws_id}`（Get）— 见接口契约，归档后仍 200。
- `GET /workspaces`（List）— 用于发现归档工作区。
- `POST /unarchive` — 否则无法解冻（解冻前工作区当然是归档态）。
- 只读历史明细中**已落库**的内容：决策点 D4，见下。

**决策点 D4：归档工作区内"读历史明细"是否一律 410？** 推荐**写路径与容器级读路径 410，单条历史读保持可达**。即 `GET /tasks/{id}/messages`、`GET /tasks/{id}/artifacts`、`GET /artifacts/{id}/blob`（#31）这类"已存在记录的回看"不加守卫——软归档的目的就是保留历史可读；只有"在归档容器里产生新副作用 / 列容器内活跃资源"才 410。这条线把 `Message.AppendUser`（写）和 `Project.List`（列活跃容器）划入 410，把 `ListTaskMessagesPaged`（回看）划出。**人类可覆盖**：若产品要"归档即彻底只读冻结"，把 task/message 的 GET 也接 `assertActive`。

## 鉴权

| 操作 | owner | editor | viewer | 非成员 |
|---|---|---|---|---|
| `POST /archive` `/unarchive` | 204 | 403 | 403 | 404 |
| `GET /workspaces`（默认/`?include_archived=1`）| 列出自己的（含归档）| 同 | 同 | 只列自己的，看不到他人 |
| `GET /workspaces/{id}`（归档态）| 200 archived:true | 200 | 200 | 404 |
| 下游写/列活跃资源（归档态）| 410 | 410 | 410（本就少有写权）| 404 |

状态码语义对齐仓库现状：

- **403 vs 404**：service 对"非成员"返回 `ErrNotMember`/`ErrForbidden`，handler 现状把 `ErrForbidden→403`。为不向非成员泄露工作区存在性，归档/取消归档 handler 把 `ErrForbidden`（即 requireRole 失败，涵盖"非成员"与"成员但非 owner"两种）统一映射 **403**——与现有 `Patch`/`AddMember` handler 一致（它们也用 403，不区分 404）。**保持既有约定，不为 #32 单独引入 404 分流**。表中"非成员 404"是理想态，实际复用 403；若 future 要严格区分再统一改。
- **410 vs 403**：归档守卫在 `requireRole` **之后**，所以 viewer 在归档工作区调写接口，先撞 403（无写权）还是 410（已归档）取决于该接口本身的 role 要求——owner/editor 调写接口才会走到 410。这是预期：410 表达"工作区冻结"，403 表达"你没这个角色"，二者正交。
- **401**：未登录由 `middleware.RequireSession` 在路由层拦截，handler 不处理。

## 行为示例

**场景 1 — 归档后默认列表隐藏，带 flag 可见**

```
POST /workspaces/{A}/archive            (owner)        → 204
GET  /workspaces                                        → [B, C]      // A 不在
GET  /workspaces?include_archived=1                     → [A(archived:true), B, C]
GET  /workspaces/{A}                                    → 200 {archived:true, archived_at:"..."}
```

**场景 2 — 归档工作区内禁止新副作用**

```
POST /tasks/{t∈A}/messages  {@editor 改一下}            → 410 "workspace is archived"
POST /workspaces/{A}/projects                           → 410
GET  /workspaces/{A}/runtimes                           → 410
GET  /workspaces/{A}/projects                           → 410
GET  /tasks/{t∈A}/messages                              → 200  // 历史可回看（D4）
```

**场景 3 — 幂等**

```
POST /workspaces/{A}/archive  (已归档)                   → 204   // 无第二次副作用
POST /workspaces/{A}/unarchive                          → 204
POST /workspaces/{A}/unarchive  (已是活跃)               → 204
GET  /workspaces                                        → [A, B, C]  // A 回来了
```

**场景 4 — 非 owner**

```
POST /workspaces/{A}/archive  (editor)                  → 403
POST /workspaces/{A}/archive  (非成员)                   → 403  // 复用 ErrForbidden 映射
```

## 错误处理

- **幂等**：`SetWorkspaceArchived` 是无条件 `UPDATE ... SET archived_at=$`，重复写同值不报错、无额外副作用。归档/取消归档天然幂等，无需 `WHERE archived_at IS [NOT] NULL` 守卫。
- **归档时存在 in-flight run**：本 spec **不**中断已派出的 run（out of scope，见下）。守卫只拦"新副作用"。已 `pending`/`running` 的 run 在 daemon 侧跑完，`Complete` 回调写结果——`Complete` 走 daemon 鉴权链不经 `assertActive`，所以历史照常落库。
- **`GetWorkspaceArchivedAt` ErrNoRows**：工作区被硬删（当前无此路径，但防御性）→ service 返回原始 err→handler 500；或在守卫里把 `pgx.ErrNoRows` 当作 404。推荐前者（保守，不假设语义）。
- **错误体格式**：全部 `http.Error`（text/plain），不包 JSON envelope，对齐仓库现状（`internal/handler/daemon.go:44` 的 410 也是裸文本）。

## 测试覆盖（`internal/service/workspace_archive_test.go` + handler 级 e2e）

| Case | 场景 | 期望 |
|---|---|---|
| A | owner 归档活跃工作区 | 204，`archived_at` 非空 |
| B | editor / viewer 归档 | 403 |
| C | 非成员归档 | 403（ErrForbidden 映射） |
| D | 重复归档（幂等） | 第二次仍 204，无副作用 |
| E | `GET /workspaces` 默认 | 不含已归档行 |
| F | `GET /workspaces?include_archived=1` | 含已归档，行带 `archived:true` |
| G | `GET /workspaces/{id}` 归档态 | 200，`archived:true` + `archived_at` |
| H | 归档工作区 `POST /tasks/{t}/messages` | 410，body `workspace is archived` |
| I | 归档工作区 `POST /projects` / `GET /projects` / `GET /runtimes` | 均 410 |
| J | 归档工作区 `GET /tasks/{t}/messages`（历史回看，D4） | 200 |
| K | owner 取消归档 | 204；随后 `GET /workspaces` 又含该行 |
| L | 取消归档幂等（对活跃工作区调 unarchive） | 204 |
| M | 归档前已 pending 的 run，daemon `Complete` 回调 | 正常落库（不被 410 拦） |

用真 postgres（沿用 `test/e2e` 风格 + sqlc generated），不 mock。本机注意：不传 `-race`（无 gcc），migrate file URL 用 `file:D:/.../migrations` 不透明形式。

## 范围边界

不在本次：

- **级联归档子资源**：归档工作区不把其下 project/task/agent 的 `archived` 也置 true。软归档是容器级一个布尔状态，下游靠 `assertActive` 守卫而非物理标记。取消归档后下游原样恢复。
- **中断 in-flight run / 撤回 pending 审批**：归档不取消已派工的 run，不批量 expire approval。若要"归档即停"，另立子问题接 `OnCancelRun`。
- **归档工作区的成员可见性**：归档不改 membership，成员仍能在 `?include_archived=1` 看到并 `GET`。
- **保留期 / 硬删 / 自动清理**：软归档不带 TTL，不触发数据删除。
- **WS 事件**：不为归档/取消归档广播实时事件（前端归档操作后自行 refetch 列表）。若 future 多端同步要事件，接 `internal/events` 总线另议。
- **前端契约之外的 DTO 改名**：`dbgen.Workspace` 仅**新增** `archived_at`，不改既有字段名/大小写。

## 验收

- 新迁移 `000018_workspace_archive.{up,down}.sql` 成对存在，`./scripts/migrate.sh up` 后 `dbgen.Workspace` 含 `ArchivedAt`，`sqlc generate` 无手改 `generated/`。
- `POST /workspaces/{ws_id}/archive`、`POST /workspaces/{ws_id}/unarchive` 路由存在，owner-only、幂等，返回 204；非 owner 403。
- `GET /workspaces` 默认排除归档行；`?include_archived=1` 含归档且每行带 `archived` 布尔。
- `GET /workspaces/{id}` 对归档工作区返回 200 + `archived:true` + `archived_at`。
- projects(Create/List)、runtimes(List)、messages(AppendUser)、agents、assets、tasks、install-token、members、invitations 在归档工作区均返回 **410** `workspace is archived`；历史回看路径（task messages/artifacts GET）仍 200。
- 测试表 A–M 全部通过；`go test -short ./...` 不退化。
- 提交信息点名新迁移，提醒拉分支者先 `./scripts/migrate.sh up`。

# 全局工作区搜索接口（BACKEND_GAPS #34）

> 日期：2026-06-01
> 范围：后端 `migrations/000020_search_trgm.*.sql`、`pkg/db/queries/search.sql`、`internal/service/search.go`、`internal/handler/search.go`、`cmd/server/router.go`（`Deps` 加 `Search *service.Search`）
> 关联：`frontend/docs/BACKEND_GAPS.md` #34

## 问题

前端 Cmd+K 全局搜索面板没有任何后端可调的端点：

- `cmd/server/router.go:95-199` — 工作区路由区块只有 List/Create/Get/Patch/members/install-tokens/runtimes/agents/projects/approvals/invitations/templates/installs；**没有** `GET /workspaces/{ws_id}/search`。
- router 里唯一带 `search` 的路由是 `r.Post("/users/search", fh.Search)`（:106，按 email 找好友）和三条 `/marketplace/{agents,plugins,projects}` 的 Search（:164/183/197，市场浏览）——全部是单域、单表的专用搜索，没有一个是跨实体的工作区级搜索。
- 全仓库无 `SearchService` / `GlobalSearch` / `SearchHandler` 代码（仅 `docs/database_schema_design-reference.md:452` 一处文档命中）。`internal/handler/frontend_gaps.go` 内 grep `search` 无匹配——gap 修复 handler 也没有搜索。
- 17 个迁移里没有任何一个声明 `pg_trgm` / `tsvector` / GIN / `to_tsvector`；`*.up.sql` 全文零命中，唯一文档命中在 `docs/database_schema_design-reference.md:452`（不相关）。

**根因**：仓库现有的"搜索"全部是**单表 ILIKE 子串匹配**：`marketplace.sql:28-32`、`plugins.sql:86`、`project_template.sql:50-51` 都是 `ILIKE '%' || sqlc.narg('q')::text || '%'` 套路，每个只查自己那张表。没人做过"一个 q 同时扫多张表、跨实体类型合并排序、按工作区收口"的搜索；Cmd+K 要的正是这套多表合并 + 工作区收口 + 相似度排序的能力，所以它一直缺失。本 spec 把现有 ILIKE 模式升级成 `pg_trgm` 相似度搜索，并在 service 层做多类型合并。

## 设计

整体沿用仓库既有的单表 Search 套路（handler 读 `q`+`limit`、service 调查询、`writeJSON 200`），把它从单表扩成"每类型一条查询、service 合并"。三个工作区特有的决策点：

- **用 `pg_trgm`（trigram）而非 `tsvector`（全文）。**（决策点 D1）
- **空 / 纯空白 `q` 直接返回 `[]`，不落库查询。**（决策点 D2，下详 ## 行为示例）
- **message 全文搜索推迟到 S8。**（决策点 D3，下详 ## 范围边界）

### 决策点 D1：trigram vs tsvector → 选 trigram

**推荐 `pg_trgm`**。理由两条，针对本产品场景：

1. **中文友好**。`tsvector` 默认按词切分（`to_tsvector('simple'/'english', ...)`），对无空格的中文标题（如「重构登录态」）退化成整串一个 token，子串「登录」搜不到，需要额外装 `zhparser`/`pg_jieba` 等分词扩展才能用。trigram 按 3-gram 切，对 CJK 同样按字符滑窗，`title ILIKE '%登录%'` 与 `similarity()` 都能命中，**零语言配置**。
2. **简单**。`pg_trgm` 只要 `CREATE EXTENSION` + 每列一条 GIN trgm 索引，查询直接复用现有 `ILIKE '%q%'` 文本（GIN trgm 索引能加速 `ILIKE`），与仓库现状的迁移成本一致；`similarity(col, q)` 顺带给出排序权重，不必维护 `tsvector` 物化列 + 触发器。

**人类可覆盖**：若 future 要对 message 正文做语言感知的相关性排序（S8），再为 message 单独引入 `tsvector` + 分词扩展；本 spec 的 S7 五类实体（标题/名称/handle/文件名）都是**短文本字段**，trigram 子串匹配足够，不需要 tsvector。

### 数据形状（migration `000020_search_trgm`）

> 编号说明：`000018`（#32 工作区软归档）、`000019`（#36）已占用，本 spec 用 `000020`。

`migrations/000020_search_trgm.up.sql`：

```sql
-- pg_trgm 提供 trigram 相似度 + GIN trgm 索引，加速 ILIKE '%q%' 与 similarity()。
CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- S7 搜索的五类列各建一条 GIN trgm 索引。列名取自真实 schema（见上）。
CREATE INDEX idx_trgm_task_title    ON task_card USING gin (title    gin_trgm_ops);
CREATE INDEX idx_trgm_project_name  ON project   USING gin (name     gin_trgm_ops);
CREATE INDEX idx_trgm_agent_name    ON agent     USING gin (name     gin_trgm_ops);
CREATE INDEX idx_trgm_agent_handle  ON agent     USING gin (handle   gin_trgm_ops);
CREATE INDEX idx_trgm_asset_fname   ON asset     USING gin (filename gin_trgm_ops);
CREATE INDEX idx_trgm_artifact_fname ON artifact USING gin (filename gin_trgm_ops);
```

`migrations/000020_search_trgm.down.sql`：

```sql
DROP INDEX IF EXISTS idx_trgm_artifact_fname;
DROP INDEX IF EXISTS idx_trgm_asset_fname;
DROP INDEX IF EXISTS idx_trgm_agent_handle;
DROP INDEX IF EXISTS idx_trgm_agent_name;
DROP INDEX IF EXISTS idx_trgm_project_name;
DROP INDEX IF EXISTS idx_trgm_task_title;
-- 扩展不在 down 里 DROP：可能有其它对象依赖，且 CREATE EXTENSION IF NOT EXISTS 幂等。
-- 若确需回滚扩展，手动 DROP EXTENSION pg_trgm（仅当无其它索引引用 gin_trgm_ops 时）。
```

本迁移**不改任何表结构**（不加列、不改 `dbgen` model），只加扩展 + 索引，所以 `sqlc generate` 对现有 model 无影响；新增的是 `search.sql` 里的查询（下）。**`dbgen` 不可手改**——编辑 `pkg/db/queries/search.sql` 后跑 `sqlc generate` 产出新的查询函数。提交信息要点名这是新迁移：拉分支的人先 `./scripts/migrate.sh up`，否则首个搜索调用会 `function similarity(text, text) does not exist`（扩展未装）。

> 索引成本提示：GIN trgm 索引会增加这五张表的写放大（每次 insert/update 标题/名称/文件名都要维护索引）。这些列写入频率低（建项目、建任务、传文件），可接受；不给高频写的 `message.content` 建 trgm 索引正是 S8 推迟的另一个理由。

### 接口契约

```
GET /api/v1/workspaces/{ws_id}/search?q=<str>&types=task,project,agent&limit=20
权限：工作区成员（owner / editor / viewer 均可）
query：
  q       必填。搜索词。空 / 纯空白 → 200 []（不查库）。
  types   可选。逗号分隔的类型白名单，取值 task|project|agent|asset|artifact。
          缺省 / 空 → 全部五类。含非法值 → 忽略该值（不报错）；全非法 → 视为缺省（全部）。
  limit   可选。默认 20，service 夹到 [1, 50]；>50 当 50，<1 当 1，非数字当默认 20。

200 OK    application/json，结果数组（按 similarity 降序，截到 limit）：
  [
    { "type": "task",     "id": "...", "title": "重构登录态",
      "workspace_id": "...", "project_id": "...", "task_id": "..." },
    { "type": "project",  "id": "...", "title": "Brainrot 后端",
      "workspace_id": "...", "project_id": "..." },
    { "type": "agent",    "id": "...", "title": "writer",        "snippet": "@writer",
      "workspace_id": "..." },
    { "type": "asset",    "id": "...", "title": "spec.pdf",
      "workspace_id": "...", "project_id": "..." },
    { "type": "artifact", "id": "...", "title": "out.csv",
      "workspace_id": "...", "project_id": "...", "task_id": "..." }
  ]
400 Bad Request  ws_id 不是合法 uuid
401 Unauthorized 未登录（middleware.RequireSession 在路由层拦截，handler 不处理）
403 Forbidden    调用者不是该工作区成员（ErrNotMember / ErrForbidden 映射）
```

**结果字段语义**（每条结果统一形状，可选字段按类型省略）：

| type | id | title 取自 | snippet | project_id | task_id |
|---|---|---|---|---|---|
| task | task_card.id | task_card.title | 省略 | 所属 project | = id |
| project | project.id | project.name | 省略 | = id | 省略 |
| agent | agent.id | agent.name | `@`+handle | 省略 | 省略 |
| asset | asset.id | asset.filename | 省略 | 所属 project | 省略 |
| artifact | artifact.id | artifact.filename | 省略 | 所属 project | task_card_id（可空）|

- `workspace_id` 恒为路径里的 `{ws_id}`（结果都已按该工作区收口，直接回填，省一次列查询）。
- `snippet` 只有 agent 有意义（带出 `@handle` 让前端区分同名 agent）；其余类型 S7 不产出 snippet（task summary / message 正文片段留给 S8，见范围边界）。空 `snippet` **省略字段**（`omitempty`），不输出 `"snippet": ""`。

### 工作区收口（join 路径）

`project.workspace_id`、`agent.workspace_id` 是直接 FK（`000004:3`、`000003:30`），直接 `WHERE workspace_id = $1`。`task_card` / `asset` / `artifact` **没有**直接 ws 列，只能经 `project_id -> project.workspace_id` 收口，每条查询必须 `JOIN project`：

```sql
-- task：task_card.project_id -> project.workspace_id
-- asset：asset.project_id -> project.workspace_id
-- artifact：artifact.project_id -> project.workspace_id（且排除 excluded）
```

### 改动点

#### `pkg/db/queries/search.sql` — 五条 trigram 查询（新文件）

每条沿用 `marketplace.sql:28-32` 的 `ILIKE '%'||q||'%'` 文本（GIN trgm 索引加速），多带一个 `similarity()` 列用于跨类型合并排序。`q` 用 `sqlc.arg('q')`（必填，service 已保证非空）；`lim` 用 `sqlc.arg('lim')`。

```sql
-- name: SearchTasks :many
SELECT t.id, t.title, t.project_id, similarity(t.title, sqlc.arg('q')::text) AS score
FROM task_card t
JOIN project p ON p.id = t.project_id
WHERE p.workspace_id = sqlc.arg('ws_id')
  AND p.archived = false
  AND t.title ILIKE '%' || sqlc.arg('q')::text || '%'
ORDER BY score DESC, t.created_at DESC
LIMIT sqlc.arg('lim');

-- name: SearchProjects :many
SELECT p.id, p.name AS title, similarity(p.name, sqlc.arg('q')::text) AS score
FROM project p
WHERE p.workspace_id = sqlc.arg('ws_id')
  AND p.archived = false
  AND p.name ILIKE '%' || sqlc.arg('q')::text || '%'
ORDER BY score DESC, p.created_at DESC
LIMIT sqlc.arg('lim');

-- name: SearchAgents :many
-- handle 与 name 任一命中即出；score 取两者较大者，让"按 handle 搜"也能高排。
SELECT a.id, a.name AS title, a.handle,
       GREATEST(similarity(a.name, sqlc.arg('q')::text),
                similarity(a.handle, sqlc.arg('q')::text)) AS score
FROM agent a
WHERE a.workspace_id = sqlc.arg('ws_id')
  AND a.archived = false
  AND (a.name ILIKE '%' || sqlc.arg('q')::text || '%'
       OR a.handle ILIKE '%' || sqlc.arg('q')::text || '%')
ORDER BY score DESC, a.created_at DESC
LIMIT sqlc.arg('lim');

-- name: SearchAssets :many
SELECT s.id, s.filename AS title, s.project_id,
       similarity(s.filename, sqlc.arg('q')::text) AS score
FROM asset s
JOIN project p ON p.id = s.project_id
WHERE p.workspace_id = sqlc.arg('ws_id')
  AND p.archived = false
  AND s.filename ILIKE '%' || sqlc.arg('q')::text || '%'
ORDER BY score DESC, s.created_at DESC
LIMIT sqlc.arg('lim');

-- name: SearchArtifacts :many
-- 排除 excluded（与 idx_artifact_project 的 WHERE excluded=false 一致）。
SELECT ar.id, ar.filename AS title, ar.project_id, ar.task_card_id,
       similarity(ar.filename, sqlc.arg('q')::text) AS score
FROM artifact ar
JOIN project p ON p.id = ar.project_id
WHERE p.workspace_id = sqlc.arg('ws_id')
  AND p.archived = false
  AND ar.excluded = false
  AND ar.filename ILIKE '%' || sqlc.arg('q')::text || '%'
ORDER BY score DESC, ar.created_at DESC
LIMIT sqlc.arg('lim');
```

跑 `sqlc generate` 产出 `SearchTasks/SearchProjects/SearchAgents/SearchAssets/SearchArtifacts` 及各自 `*Params`、`*Row`（`score` 列 sqlc 映射为 `float64`，`task_card_id` 可空映射为 `*uuid.UUID`）。

> 为什么不用单条 `UNION ALL`？五张表列形状不同（agent 多 handle、artifact 多 task_card_id），UNION 要把它们硬塞进同一列宽并补 NULL，sqlc 生成的 Row 会很丑且类型含混。**分五条查询 + service 合并**更清晰，且每条能各自走自己的 GIN 索引；合并代价只是内存里排一次序（最多 5×limit ≤ 250 条），可忽略。

#### `internal/service/search.go` — 合并 + 排序（新文件）

结构沿用 `service.Workspace`（`pool` + `q *dbgen.Queries`），鉴权复用 `Workspace.RoleFor`（`workspace.go:69-81`，返回 role 或 `ErrNotMember`）。搜索对所有成员开放（不分角色），所以只校验"是成员"，不校验具体 role。

```go
package service

type Search struct {
    q  *dbgen.Queries
    ws *Workspace // 复用 RoleFor 做成员校验
}

func NewSearch(q *dbgen.Queries, ws *Workspace) *Search {
    return &Search{q: q, ws: ws}
}

// SearchResult 是统一结果形状；可选字段 omitempty。
type SearchResult struct {
    Type        string     `json:"type"`
    ID          uuid.UUID  `json:"id"`
    Title       string     `json:"title"`
    Snippet     string     `json:"snippet,omitempty"`
    WorkspaceID uuid.UUID  `json:"workspace_id"`
    ProjectID   *uuid.UUID `json:"project_id,omitempty"`
    TaskID      *uuid.UUID `json:"task_id,omitempty"`

    score float64 // 仅用于合并排序，不序列化
}

var validTypes = map[string]bool{
    "task": true, "project": true, "agent": true, "asset": true, "artifact": true,
}

// Search 跨 types 合并搜索；caller 必须是 wsID 成员。
// q 由 handler 保证已 trim 且非空（空 q 在 handler 层短路成 []，不入此函数）。
func (s *Search) Search(ctx context.Context, wsID, caller uuid.UUID, q string, types []string, limit int) ([]SearchResult, error) {
    // 成员校验：非成员 → ErrNotMember（handler 映射 403）。
    if _, err := s.ws.RoleFor(ctx, wsID, caller); err != nil {
        return nil, err
    }

    want := normalizeTypes(types) // 解析白名单：空/全非法 → 全部五类
    lim := clampLimit(limit)      // [1,50]

    var out []SearchResult
    if want["task"] {
        rows, err := s.q.SearchTasks(ctx, dbgen.SearchTasksParams{WsID: wsID, Q: q, Lim: int32(lim)})
        if err != nil { return nil, err }
        for _, r := range rows {
            pid := r.ProjectID
            out = append(out, SearchResult{
                Type: "task", ID: r.ID, Title: r.Title, WorkspaceID: wsID,
                ProjectID: &pid, TaskID: &r.ID, score: r.Score,
            })
        }
    }
    if want["project"] {
        rows, err := s.q.SearchProjects(ctx, dbgen.SearchProjectsParams{WsID: wsID, Q: q, Lim: int32(lim)})
        if err != nil { return nil, err }
        for _, r := range rows {
            out = append(out, SearchResult{
                Type: "project", ID: r.ID, Title: r.Title, WorkspaceID: wsID,
                ProjectID: &r.ID, score: r.Score,
            })
        }
    }
    if want["agent"] {
        rows, err := s.q.SearchAgents(ctx, dbgen.SearchAgentsParams{WsID: wsID, Q: q, Lim: int32(lim)})
        if err != nil { return nil, err }
        for _, r := range rows {
            out = append(out, SearchResult{
                Type: "agent", ID: r.ID, Title: r.Title, Snippet: "@" + r.Handle,
                WorkspaceID: wsID, score: r.Score,
            })
        }
    }
    if want["asset"] {
        rows, err := s.q.SearchAssets(ctx, dbgen.SearchAssetsParams{WsID: wsID, Q: q, Lim: int32(lim)})
        if err != nil { return nil, err }
        for _, r := range rows {
            pid := r.ProjectID
            out = append(out, SearchResult{
                Type: "asset", ID: r.ID, Title: r.Title, WorkspaceID: wsID,
                ProjectID: &pid, score: r.Score,
            })
        }
    }
    if want["artifact"] {
        rows, err := s.q.SearchArtifacts(ctx, dbgen.SearchArtifactsParams{WsID: wsID, Q: q, Lim: int32(lim)})
        if err != nil { return nil, err }
        for _, r := range rows {
            pid := r.ProjectID
            out = append(out, SearchResult{
                Type: "artifact", ID: r.ID, Title: r.Title, WorkspaceID: wsID,
                ProjectID: &pid, TaskID: r.TaskCardID /* 已是 *uuid.UUID，可空 */, score: r.Score,
            })
        }
    }

    // 跨类型按 score 降序合并，再截到 limit。score 相等时按 type 名稳定排序，避免抖动。
    sort.SliceStable(out, func(i, j int) bool {
        if out[i].score != out[j].score { return out[i].score > out[j].score }
        return out[i].Type < out[j].Type
    })
    if len(out) > lim {
        out = out[:lim]
    }
    return out, nil
}
```

辅助函数（同文件）：

```go
func normalizeTypes(types []string) map[string]bool {
    want := map[string]bool{}
    for _, t := range types {
        if validTypes[strings.TrimSpace(t)] {
            want[strings.TrimSpace(t)] = true
        }
    }
    if len(want) == 0 { // 空 / 全非法 → 全部
        return validTypes
    }
    return want
}

func clampLimit(n int) int {
    if n < 1 { return 1 }
    if n > 50 { return 50 }
    return n
}
```

> 注：每条子查询自己 `LIMIT lim`，合并后再 `out[:lim]` 是二次收口——单类型最多贡献 lim 条，五类型最多 5×lim，排序后截到 lim 即得"全局 top-lim"。这是该形状下"分查询合并"的标准做法，不需要在 SQL 里做全局 LIMIT。

#### `internal/handler/search.go` — 薄适配器（新文件）

照搬 `project_marketplace.go:154-164` 的 Search handler 形状（读 `q`+`limit`、调 service、`writeJSON 200`），加上 ws_id 解析、空 q 短路、`types` 解析、错误映射：

```go
package handler

type SearchHandler struct {
    Svc *service.Search
}

func (h *SearchHandler) Search(w http.ResponseWriter, r *http.Request) {
    wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
    if err != nil {
        http.Error(w, "bad ws_id", http.StatusBadRequest)
        return
    }
    // 决策点 D2：空 / 纯空白 q → 200 []，不触达 service / DB。
    q := strings.TrimSpace(r.URL.Query().Get("q"))
    if q == "" {
        writeJSON(w, http.StatusOK, []service.SearchResult{})
        return
    }
    var types []string
    if t := r.URL.Query().Get("types"); t != "" {
        types = strings.Split(t, ",") // service.normalizeTypes 再过滤白名单
    }
    limit := queryIntDefault(r, "limit", 20) // service.clampLimit 夹到 [1,50]

    caller := middleware.MustUserID(r.Context())
    switch results, err := h.Svc.Search(r.Context(), wsID, caller, q, types, limit); {
    case err == nil:
        writeJSON(w, http.StatusOK, results)
    case errors.Is(err, service.ErrNotMember), errors.Is(err, service.ErrForbidden):
        http.Error(w, "forbidden", http.StatusForbidden)
    default:
        http.Error(w, err.Error(), http.StatusInternalServerError)
    }
}
```

`queryIntDefault`（`project_marketplace.go:245`）、`writeJSON`（`auth.go:89`）、`middleware.MustUserID` 均已存在，直接复用。

#### `cmd/server/router.go` — 注册 service + 路由

`Deps` 加字段并在 server 装配处构造（`NewSearch(d.Pool 对应的 q, d.Workspace)`，与其它 service 同处 wire）：

```go
type Deps struct {
    // ...existing...
    Search *service.Search
}
```

`newRouter` 顶部 handler 区构造：

```go
srh := &handler.SearchHandler{Svc: d.Search}
```

在工作区路由区块（紧跟 `:138` 的 `ph.List` 之后）加一行：

```go
r.Get("/workspaces/{ws_id}/search", srh.Search)
```

该路由落在 `RequireSession` group（`:84-85`）内、`/api/v1` 之下，自动获得登录拦截（401）。

## 鉴权

| 操作 | owner | editor | viewer | 非成员 | 未登录 |
|---|---|---|---|---|---|
| `GET /workspaces/{ws_id}/search` | 200 | 200 | 200 | 403 | 401 |

- **成员即可搜，不分角色**：搜索是只读发现能力，viewer 也要能 Cmd+K 跳转。service 只调 `RoleFor`（确认是成员），不调 `requireRole(...特定角色)`。
- **403 vs 404**：非成员 `RoleFor` 返回 `ErrNotMember`，handler 映射 **403**——与仓库现有 ws 级 handler 一致（`project_marketplace.go:145-146` 把 `ErrForbidden→403`，不为搜索单独引入 404 分流）。本接口不向非成员泄露工作区内任何标题/名称（service 在 join 前先 `RoleFor` 短路）。
- **结果不二次按角色过滤**：搜索结果是工作区内所有成员都可见的实体元数据（标题/名称/文件名），不含正文，无需按 viewer/editor 再裁剪。下游打开具体资源时各自的 handler 仍做自己的鉴权。
- **401**：未登录由 `middleware.RequireSession` 在路由层拦截，handler 不处理。
- **本接口无 410**：搜索是纯读发现路径。即便 #32 把工作区软归档，归档工作区的搜索按 #32 的 D4（"单条历史读保持可达、容器级活跃列表才 410"）应归入**可读**——但本 spec 不主动接 `assertActive`；是否给搜索加归档守卫留给 #32 落地后统一决定（见范围边界）。

## 行为示例

**场景 1 — 跨类型合并按 similarity 排序**

```
GET /workspaces/{W}/search?q=login
  → [
      {type:"task",    title:"login 重构",   project_id, task_id, score 高},
      {type:"agent",   title:"login-helper", snippet:"@login-helper"},
      {type:"asset",   title:"login.png",    project_id}
    ]   // 三类混排，task_card.title 命中度最高排首位
```

**场景 2 — types 白名单收口**

```
GET /workspaces/{W}/search?q=spec&types=asset,artifact
  → 只返回 asset / artifact 两类的文件名命中；task/project/agent 不查、不返回
GET /workspaces/{W}/search?q=spec&types=task,bogus
  → bogus 被忽略，等价 types=task；只返回 task
GET /workspaces/{W}/search?q=spec&types=bogus
  → 全非法 → 视为缺省 → 五类全搜
```

**场景 3 — 空 q 短路（D2）**

```
GET /workspaces/{W}/search?q=            → 200 []   // handler 短路，不触达 DB
GET /workspaces/{W}/search?q=%20%20      → 200 []   // 纯空白 trim 后为空
GET /workspaces/{W}/search               → 200 []   // q 缺省
```

**场景 4 — limit 夹取**

```
GET /workspaces/{W}/search?q=a&limit=100 → 最多 50 条（clampLimit）
GET /workspaces/{W}/search?q=a&limit=0   → 至少返回 1 条形状（clampLimit→1）
GET /workspaces/{W}/search?q=a&limit=xyz → 默认 20（queryIntDefault 回退）
```

**场景 5 — 非成员**

```
GET /workspaces/{W}/search?q=login  (非 W 成员)  → 403 forbidden
```

**场景 6 — 归档实体不出现**

```
project P 已 archived → P 自身、P 下的 task/asset/artifact 都因 p.archived=false 被滤掉
artifact 标记 excluded → 因 ar.excluded=false 被滤掉
agent 已 archived → 因 a.archived=false 被滤掉
```

## 错误处理

- **空 / 纯空白 q**：handler 层短路 `200 []`，不调 service、不查 DB（D2）。避免空 `ILIKE '%%'` 退化成全表扫。
- **`q` 含 `%` / `_` 等 LIKE 通配符**：当前直接拼进 `ILIKE '%'||q||'%'`，`%` 会被当通配符（与仓库现有 `marketplace.sql` 等同款行为，不在本 spec 收紧）。若 future 要字面匹配，可在 service 对 q 做 `ESCAPE` 转义；S7 不做（决策点：与现状一致，避免引入不一致的转义语义）。
- **`similarity()` 不存在**：扩展未装（迁移没跑）→ Postgres 报 `function similarity(text, text) does not exist` → service 把原始 err 冒泡 → handler `500`。提交信息已要求先 `./scripts/migrate.sh up`。
- **单条子查询失败**：任一 `Search*` 返回 err（非 ErrNoRows——`:many` 空结果不报错），整个请求 `500`，不返回部分结果（避免前端误以为某类型无命中）。
- **错误体格式**：全部 `http.Error`（text/plain），不包 JSON envelope，对齐仓库现状。成功体是 JSON 数组（`writeJSON`）。
- **空结果**：所有类型都无命中 → `200 []`（非 404）。Cmd+K 期望空数组而非错误。

## 测试覆盖（`internal/service/search_test.go` + handler 级 e2e）

| Case | 场景 | 期望 |
|---|---|---|
| A | 单类型命中（task title 含 q）| 返回该 task，含 project_id + task_id（=id）|
| B | 跨类型混排 | task/project/agent/asset/artifact 各命中一条，按 score 降序合并 |
| C | `types=asset,artifact` 收口 | 只返回这两类 |
| D | `types` 含非法值 | 非法值忽略，合法值生效 |
| E | `types` 全非法 / 缺省 | 五类全搜 |
| F | 空 q / 纯空白 q / q 缺省 | 200 `[]`，不触达 service（handler 单测断言未调 service）|
| G | `limit=100` | 结果 ≤ 50 |
| H | `limit=0` / `limit=xyz` | 1 / 默认 20 |
| I | 非成员搜索 | 403 |
| J | 归档 project 下的 task/asset/artifact | 不出现在结果 |
| K | excluded artifact | 不出现 |
| L | archived agent | 不出现 |
| M | agent 按 handle 命中（q 匹配 handle 不匹配 name）| 命中，snippet=`@handle` |
| N | 工作区隔离（另一 ws 的同名 task）| 不出现（workspace_id join 收口）|
| O | CJK 子串（q=「登录」，title=「重构登录态」）| 命中（trigram CJK 友好，验证 D1）|
| P | agent snippet 省略检查（非 agent 结果无 snippet 字段）| JSON 不含 `"snippet"` 键 |

用真 postgres（沿用 `test/e2e` 风格 + sqlc generated），不 mock；migration 先跑（含 `pg_trgm`）。本机注意：不传 `-race`（无 gcc），migrate file URL 用 `file:D:/.../migrations` 不透明形式（Docker Postgres 在 host 5433）。

## 范围边界

不在本次（S7）：

- **message 全文搜索（决策点 D3，S8 推迟）**：`message.content` 是 **JSONB**（`000004:59`，形如 `{"text":...,"mentions":[...]}`），不是平铺文本；要全文搜需先做 jsonb 抽取（`content->>'text'`）再决定 trgm 还是 tsvector，且 message 写频高、加 trgm 索引写放大大。S8 单独立项：抽取列 / 物化 tsvector + 分词扩展 + 给结果加正文 snippet。本 spec 的 trigram 形状对短文本字段完备，不预埋 message 列。
- **结果 snippet 高亮 / 上下文片段**：S7 只给 agent 带 `@handle` 作 snippet；task summary、文件路径上下文、正文片段都留给 S8。
- **分页 / offset / 游标**：Cmd+K 只要 top-N（limit≤50），不分页。`offset` 不实现（与现有 marketplace Search 不同，搜索面板不翻页）。
- **跨工作区 / 全局搜索**：本接口严格按单 `{ws_id}` 收口，不做"我所有工作区一起搜"。
- **模糊纠错 / 拼写建议 / 同义词**：trigram 的 `similarity` 已带一定容错（`%q%` 子串 + score 排序），不额外做 `set_limit()` 阈值调优或 did-you-mean。
- **归档工作区守卫（接 #32）**：本 spec 不接 `assertActive`；待 #32 落地后，按其 D4 决定搜索是否对归档工作区可读（倾向可读，因搜索是历史发现路径）。届时只需在 handler 错误映射加一行 `ErrWorkspaceArchived→410`（若决定守卫），不动 service 主体。
- **WS 实时**：搜索是请求/响应 REST，不走事件总线，不广播。
- **DTO 改名**：不改任何既有 `dbgen` model 字段；`SearchResult` 是 service 新增的独立投影类型。

## 验收

- 新迁移 `000020_search_trgm.{up,down}.sql` 成对存在，`./scripts/migrate.sh up` 后 `pg_trgm` 扩展与六条 GIN trgm 索引就位；`sqlc generate` 后 `dbgen` 含 `SearchTasks/SearchProjects/SearchAgents/SearchAssets/SearchArtifacts`，无手改 `generated/`。
- `GET /api/v1/workspaces/{ws_id}/search` 路由存在，落在 `RequireSession` group 内；成员可搜（owner/editor/viewer 均 200），非成员 403，未登录 401。
- 空 / 纯空白 / 缺省 q 返回 `200 []` 且不触达 DB。
- `types` 白名单收口正确（合法生效、非法忽略、全非法/缺省→五类全搜）；`limit` 夹到 `[1,50]`。
- 结果按 `similarity` 降序合并截到 limit；每条形状 `{type,id,title,snippet?,workspace_id,project_id?,task_id?}`，可选字段按类型 `omitempty`。
- 工作区隔离、归档/excluded 过滤、CJK 子串命中均符合测试表；A–P 全部通过。
- `go test -short ./...` 不退化。
- 提交信息点名新迁移（含 `CREATE EXTENSION pg_trgm`），提醒拉分支者先 `./scripts/migrate.sh up`。

# 列出被排除的 artifact：`?include_excluded=1`（BACKEND_GAPS #33）

> 日期：2026-06-01
> 范围：后端 `internal/handler/frontend_gaps.go`（仅 `ListTaskArtifacts`）
> 关联：`frontend/docs/BACKEND_GAPS.md` #33

## 问题

`GET /api/v1/tasks/{task_id}/artifacts` 在服务端硬过滤 `excluded = false`，导致用户用 `PATCH /artifacts/{id} {excluded:true}` 把一个 artifact 排除之后，**再也无法把它捞回来**：那一行根本不会出现在列表里，前端没有任何入口去发 `{excluded:false}` 的反悔请求。#33 要求：接受 `?include_excluded=1` 返回全部 artifact（含 `excluded=true`）；不带参数时维持现有行为（只返回未排除）。写路径（`PATCH …{excluded:false}`，即 #28）已经存在且有测试。

根因：`internal/handler/frontend_gaps.go:42-47` 的 `ListTaskArtifacts` 用裸 `h.Pool.Query` 跑了一段 inline SQL，WHERE 子句写死了 `task_card_id = $1 AND excluded = false`，并且整个函数体（31-65 行）**一次都没有读 `r.URL.Query()`**。所以 `?include_excluded=1` 今天是个完全被忽略的参数，excluded 行永远不可见，正好对上 gap 的抱怨。

注意：这个 gap 实际上**接近完成、并非未实现**。最难的一块——「按 include_excluded 参数化的 SQL」——早已写好且未被使用：

- `pkg/db/queries/artifacts.sql:13-17` 的 `ListArtifactsByCard :many` 里就有 `AND (sqlc.arg(include_excluded)::boolean OR excluded = false)`，正是 gap 想要的服务端开关。
- sqlc 已生成到 `pkg/db/generated/artifacts.sql.go:85-98`（`ListArtifactsByCardParams.IncludeExcluded bool`）。
- `pkg/db/generated/querier.go:130` 把 `ListArtifactsByCard(ctx, arg ListArtifactsByCardParams) ([]Artifact, error)` 暴露在 `Querier` 接口上，**无需 sqlc 重新生成**即可调用。

所以本次只需要在 handler 里解析查询参数，并把那段 inline 裸查询替换成已有的参数化查询（或给 inline SQL 补一个 `excluded` 谓词）。没有写路径改动、没有 migration、没有 schema 变化、没有契约破坏。

## 设计

### 数据形状

无变化。不新增列、不新增表、不新增 migration、不动 `artifact` schema。返回的依旧是 `[]dbgen.Artifact`，每行多出来的 `excluded` 字段本就在 `dbgen.Artifact` 上（`internal/handler/frontend_gaps.go:53/58` 已经 Scan 了 `a.Excluded`，序列化时前端能拿到 `excluded` 布尔，用以渲染「已排除」标记 + 反悔按钮）。

### 接口契约

```
GET /api/v1/tasks/{task_id}/artifacts[?include_excluded=1]
```

- **请求**：路径参数 `task_id`（uuid）；可选查询参数 `include_excluded`。
- **`include_excluded` 解析规则**：值恰为字符串 `"1"` 时视为 true，其余一切（缺省、空、`0`、`true`、`false`、`yes`…）一律视为 false。
  - **决策点（可被人否决）**：只认 `"1"`，与同文件 `count_only == "1"`（`frontend_gaps.go:189`）保持完全一致的项目内 idiom，避免在本仓库引入第二套布尔解析风格。如果产品后续想支持 `?include_excluded=true`，再统一升级所有 gap handler 的布尔解析，不在本次单点引入歧义。
- **响应**：`200`，JSON 数组 `[]Artifact`，按 `created_at DESC`。
  - 不带参数 / `include_excluded` 非 `"1"`：只含 `excluded=false` 的行（与今天一致）。
  - `include_excluded=1`：含全部行（`excluded=true` 与 `false` 都返回）。
- **空结果**：返回 `[]`（`out` 初始化为 `[]dbgen.Artifact{}`，非 nil，序列化为 `[]` 而非 `null`，行为不变）。
- **状态码**：见下「鉴权」。错误体是 `text/plain`（沿用 `http.Error`），不是 JSON 信封。

### 改动点

#### `internal/handler/frontend_gaps.go` — `ListTaskArtifacts`（31-65 行）

唯一改动文件。把裸 inline 查询换成已生成的 `ListArtifactsByCard`，并解析查询参数。改完后函数大致如下：

```go
func (h *GapHandler) ListTaskArtifacts(w http.ResponseWriter, r *http.Request) {
	taskID, err := uuid.Parse(chi.URLParam(r, "task_id"))
	if err != nil {
		http.Error(w, "bad task_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.AssertTaskMember(r, taskID, caller); err != nil {
		writeAuthErr(w, err)
		return
	}

	includeExcluded := r.URL.Query().Get("include_excluded") == "1"

	q := dbgen.New(h.Pool)
	out, err := q.ListArtifactsByCard(r.Context(), dbgen.ListArtifactsByCardParams{
		TaskCardID:      &taskID,
		IncludeExcluded: includeExcluded,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
```

要点：

- `ListArtifactsByCardParams.TaskCardID` 是 `*uuid.UUID`（见 `artifacts.sql.go:93`），所以传 `&taskID`。
- `IncludeExcluded` 直接喂 `r.URL.Query().Get("include_excluded") == "1"`。生成的 SQL（`artifacts.sql.go:88`）是 `($2::boolean OR excluded = false)`：传 `true` 全返回，传 `false` 等价于 `excluded = false`，与旧 inline SQL 语义逐字相等，因此**不带参数的旧路径行为零变化**。
- `ORDER BY created_at DESC` 由查询本身保证（`artifacts.sql:17`），与旧 inline 一致。
- 返回类型 `[]dbgen.Artifact`，与旧 `out` 完全相同，序列化字段不变；前端无需任何解码改动。

**决策点（实现者二选一，可被人否决）：**

- **方案 A（推荐，本节示例）**：复用已生成的 `ListArtifactsByCard`，删掉那段 inline 裸 SQL。好处是消灭一处重复 SQL、把这条路收敛到 sqlc 生成层、与 `ListArtifactsByProject` 风格统一；代价仅是引入一个 `dbgen.New(h.Pool)`（`GapHandler` 当前持有 `*pgxpool.Pool`，可直接构造 `*dbgen.Queries`）。
- **方案 B（最小 diff）**：保留 inline 裸 `h.Pool.Query`，把 WHERE 改成 `task_card_id = $1 AND ($2::boolean OR excluded = false)`，并把 `includeExcluded` 作为第二个参数传入。好处是不引入 `dbgen.New`、改动行数最少；代价是把 #33 想要的开关又复制了一份 SQL，与 `artifacts.sql` 里早已存在的同义查询重复。

推荐 A：本仓库约定「新查询走 `pkg/db/queries` + sqlc 生成，不手写裸 SQL」，而这条查询恰好已经生成好、零 codegen 成本，正是把这处历史裸 SQL 收口的顺势机会。若评审认为 `GapHandler` 刻意走裸 pool（见文件头注释「decoupled from sqlc codegen」）是有意为之、不想破坏这一惯例，则选 B，二者对外契约完全相同。

- 无需改 `cmd/server/router.go`：路由 `r.Get("/tasks/{task_id}/artifacts", gh.ListTaskArtifacts)`（`router.go:150`）维持不变，开关靠查询参数而非新路由。
- 无需改 SQL / 跑 sqlc：方案 A 用的是已生成的查询；方案 B 是 inline 裸 SQL，也不经 sqlc。
- 无 migration。

## 鉴权

鉴权逻辑**零变化**，沿用 `AssertTaskMember`（`frontend_gaps.go:372-388`）：解析 `task_card → project → workspace`，再 `WS.RoleFor` 确认 caller 至少是 viewer。`include_excluded` 不影响鉴权——能看未排除 artifact 的人，就能看被排除的 artifact（排除只是「软隐藏」，不是权限边界）。

| 角色 / 情形 | 结果 |
|---|---|
| owner / editor / viewer（工作区成员）| `200` + 列表（含/不含 excluded 取决于参数）|
| 非成员 | `403`（`AssertTaskMember` → `ErrForbidden` → `writeAuthErr`）|
| `task_id` 存在但 caller 无角色 | `403` |
| `task_id` 不存在 | `403`（`AssertTaskMember` 把 `pgx.ErrNoRows` 映射成 `ErrForbidden`，刻意不区分「不存在」与「无权」以免枚举）|
| `task_id` 非合法 uuid | `400` `bad task_id` |
| 未登录 / 无 session cookie | `401`（由路由上游的 auth 中间件处理，HttpOnly cookie，不在本 handler 内）|

说明：本端点不区分 `404`/`410`——`AssertTaskMember` 一律以 `403` 收口未授权/不存在，本次保持现状，不引入 `404`/`410` 语义。viewer 也能 `include_excluded`（只读列表，无副作用）；排除/反悔的**写**权限边界由 #28 的 `PatchExcluded` → `service.Artifact.SetExcluded` 负责（viewer 写 `403`），与本读端点正交。

## 行为示例

**场景 1 — 默认行为不变**
```
PATCH /artifacts/A {excluded:true}            → 204，A 被排除
GET   /tasks/T/artifacts                      → 200，[]中不含 A（与今天一致）
```

**场景 2 — 反悔前置：先看见再捞回**
```
GET /tasks/T/artifacts?include_excluded=1     → 200，[A(excluded=true), B(excluded=false), ...]
                                                前端据 excluded=true 渲染「已排除」标记 + 反悔按钮
PATCH /artifacts/A {excluded:false}           → 204（#28 已存在写路径）
GET /tasks/T/artifacts                         → 200，[]中重新含 A
```

**场景 3 — 参数取值边界**
```
GET /tasks/T/artifacts?include_excluded=0      → 只含未排除（"0" != "1"）
GET /tasks/T/artifacts?include_excluded=true   → 只含未排除（"true" != "1"，见决策点）
GET /tasks/T/artifacts?include_excluded=1&x=y  → 含全部
GET /tasks/T/artifacts?include_excluded        → 只含未排除（空值 != "1"）
```

**场景 4 — 空卡片**
```
GET /tasks/T/artifacts?include_excluded=1      → 200，[]（非 null）
```

## 错误处理

- `task_id` 非 uuid → `400` `bad task_id`。
- 非成员 / task 不存在 → `403`（`writeAuthErr`，text/plain）。
- DB 查询失败 → `500` + `err.Error()`（沿用现有 inline 路径的错误处理；方案 A 下来自 `ListArtifactsByCard` 的 error，方案 B 下来自 `h.Pool.Query`）。
- `include_excluded` 解析**永不报错**：非 `"1"` 一律 false，不返回 `400`，对未知值宽容（与 `count_only` 行为一致）。

## 测试覆盖

新增 / 扩展 `internal/handler/frontend_gaps_test.go`（或就近的 artifact handler 测试），用真 Postgres（沿用项目 e2e/integration 风格，不 mock）。前置：在一张 task card 上插入 ≥1 个 `excluded=true` + ≥1 个 `excluded=false` 的 artifact。

| Case | 请求 | 期望 |
|---|---|---|
| A | `GET …/artifacts`（无参，成员）| `200`，仅返回 `excluded=false` 行；断言 excluded 行不在结果中（回归保护：默认行为不变）|
| B | `GET …/artifacts?include_excluded=1`（成员）| `200`，返回全部行，且 excluded 行的 `excluded` 字段为 `true` |
| C | `GET …/artifacts?include_excluded=0` | `200`，等价于无参（只含未排除）|
| D | `GET …/artifacts?include_excluded=true` | `200`，只含未排除（验证只认 `"1"` 的决策）|
| E | 排序 | 两种参数下结果均按 `created_at DESC` |
| F | 空卡片 + `include_excluded=1` | `200`，body 为 `[]`（非 `null`）|
| G | 非成员 + `include_excluded=1` | `403`（开关不绕过鉴权）|
| H | `task_id` 非法 uuid | `400` `bad task_id` |
| I | 反悔往返（集成）| PATCH `{excluded:true}` → 默认列表不含 → `?include_excluded=1` 含且 `excluded=true` → PATCH `{excluded:false}` → 默认列表重新含。打通 #33 + #28 的端到端反悔流 |

## 范围边界

不在本次：

- 不动写路径（`PatchExcluded` / `service.Artifact.SetExcluded`，即 #28）——已存在且有测试。
- 不动 `ListArtifactsByProject`（项目维度列表）；如需 project 级 `include_excluded` 另立子项（其 SQL 同样已就绪，`artifacts.sql:8-11`）。
- 不新增路由、不新增 migration、不动 schema、不跑 sqlc（方案 A 复用已生成查询，方案 B 用 inline）。
- 不引入 `?include_excluded=true` 等额外真值字面量（见决策点；仅认 `"1"`）。
- 不改前端契约：返回类型仍是 `[]Artifact`，`excluded` 字段本就在 DTO 上；前端只需在带 `?include_excluded=1` 时渲染反悔入口，属前端工作，不在本后端 spec。
- 不引入 `404`/`410` 语义；未授权/不存在仍统一 `403`。

## 验收

- `GET /tasks/{id}/artifacts`（无参）行为与改动前**逐字相等**——只返回 `excluded=false`（Case A 通过，回归不退化）。
- `GET /tasks/{id}/artifacts?include_excluded=1` 返回含 `excluded=true` 的全部 artifact，且 `excluded` 字段如实回传（Case B）。
- `include_excluded` 非 `"1"` 值一律退回默认行为，永不报错（Case C/D）。
- 鉴权不被开关绕过：非成员 `403`（Case G）。
- #33 + #28 端到端反悔流跑通（Case I）。
- `go test -short ./...` 不退化；若 Case I 走 integration，`go test -tags=integration ./...` 通过。
- 提交前按 `backend/CLAUDE.md` 跑 code-reviewer agent 处理 CRITICAL/HIGH。

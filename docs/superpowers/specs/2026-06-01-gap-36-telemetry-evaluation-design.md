# 前端错误上报 / telemetry 基础设施（BACKEND_GAPS #36）

> 日期：2026-06-01
> 范围：`migrations/000019_frontend_logs.{up,down}.sql`、`internal/handler/frontend_gaps.go`、`cmd/server/router.go`、`cmd/server/main.go`（启动清理 goroutine）、`docs/API.md`
> 关联：`frontend/docs/BACKEND_GAPS.md` #36

## 问题

前端目前没有任何把运行期错误送回后端的通道。浏览器侧抛 `Error`、WS 断流、page boot 失败时，唯一的痕迹是用户本地 DevTools 控制台——开发者拿不到任何聚合信号。后端这边同样没有 telemetry / eval 任何一环：

- `cmd/server/router.go:79-200` 是整个 `/api/v1` 路由组，**没有** `POST /log`，也**没有** `GET /admin/logs` 或 `/workspaces/{ws}/logs`；`/ws`（204-207）与 `/api/daemon`（210-225）同样没有任何 telemetry 路由。
- `migrations/` 下 17 个迁移（000001–000017）里**没有** `frontend_logs` 表。
- `go.mod:67-71` 里 `go.opentelemetry.io/*` 全是 `// indirect`（被 chi / pgx 仪表传递引入），`internal/` 下 grep `otel|opentelemetry|prometheus|sentry` **零命中**——OTel/Prometheus/Sentry 一行都没接。
- 服务端日志只有 stdlib `log`（`cmd/server/main.go:6` 引入，33/44/104/106 行是 `log.Fatalf`/`log.Printf`）加 chi 的 `chimw.Logger`（`router.go:58`）请求日志，没有结构化 logger、没有 metrics、没有 web-vitals、没有 agent 质量 eval。
- `internal/handler/middleware` 只有 `auth.go`（`RequireSession`）和 `runtime_auth.go`（`RequireRuntime`），grep `RequireRole|RequireOwner|IsOwner` **零命中**——gap 要的 owner-only 闸门没有现成中间件。

根因：#36 在 S0 设计里被标 **优先级 LOW**（没有真实用户 / 生产 / SLA），一直没排期。但前端已经在 boot 路径上遇到过静默失败（见根目录 CLAUDE.md 描述的 `:3001` 代理缺失导致 `ERR_CONNECTION_REFUSED`），缺一个最小回收通道会让这类问题继续只能靠口口相传复现。

**本 spec 只把"最小层（minimal tier）"定义为现在可建、可验收的工程**；"完整层（full tier：Sentry/Datadog/OTel + web-vitals + prometheus + agent eval）"放到 §完整层（延后）里只做骨架，不在本次实现。

## 设计

最小层 = 三件事：

1. 一张 `frontend_logs` 表（带 7 天保留）。
2. 一个**任意已登录用户**可写的 `POST /api/v1/log` 接收端。
3. 一个 **owner-only** 的读端 `GET /api/v1/workspaces/{ws_id}/logs`（外加跨工作区的 `GET /api/v1/admin/logs`，见决策点 B）。

复用既有 `GapHandler` 模式（`internal/handler/frontend_gaps.go:22-27` 的 `GapHandler{Pool, WS}`，已在 `router.go:70` 构造为 `gh`），走裸 `pgxpool` 读写，不引入 sqlc 代码生成——与该文件里其它 gap 端点一致。

### 数据形状

新迁移 `migrations/000019_frontend_logs.up.sql`：

```sql
-- 前端运行期日志 / 错误上报（BACKEND_GAPS #36，最小层）。
-- 任意已登录用户可写；owner-only 可读；7 天保留，由服务端启动时的
-- 后台 goroutine 定期 DELETE 旧行（见 cmd/server/main.go startLogReaper）。
CREATE TABLE frontend_logs (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    level       TEXT NOT NULL,              -- 'error' | 'warn' | 'info'（服务端校验枚举）
    message     TEXT NOT NULL,              -- 上报正文（服务端截断到 8 KB）
    stack       TEXT,                       -- 可选调用栈，截断到 16 KB
    url         TEXT,                       -- 触发页面 URL（截断到 2 KB）
    user_agent  TEXT,                       -- 取请求头，前端无需自填
    ws_id       UUID REFERENCES workspace(id) ON DELETE SET NULL,  -- 可选关联工作区
    user_id     UUID REFERENCES app_user(id) ON DELETE SET NULL,   -- 服务端从 session 注入，前端无法伪造
    client_ts   TIMESTAMPTZ,               -- 前端自报时间戳（不可信，仅排查参考）
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()  -- 服务端权威时间，保留/排序以此为准
);

-- 保留清理与时间排序都吃这个索引。
CREATE INDEX idx_frontend_logs_created_at ON frontend_logs (created_at);
-- owner 看本工作区日志时的过滤路径。
CREATE INDEX idx_frontend_logs_ws ON frontend_logs (ws_id, created_at DESC);
```

`migrations/000019_frontend_logs.down.sql`：

```sql
DROP TABLE IF EXISTS frontend_logs;
```

关键决定：

- `user_id` / `user_agent` **由服务端注入**，请求体里给了也忽略——防止前端伪造身份、且省掉前端样板。`ws_id` 与 `client_ts` 取自请求体（前端比服务端更知道当前工作区上下文）。
- 时间有两列：`client_ts`（前端自报、不可信）与 `created_at`（服务端权威）。保留、分页、排序一律用 `created_at`，杜绝时钟漂移导致行被错误清理或乱序。
- `ws_id` / `user_id` 都是 `ON DELETE SET NULL` 而非 `CASCADE`：日志是诊断证据，工作区或用户被删后日志本身仍应可读（owner 通过 `/admin/logs` 看孤儿日志），不应连带消失。
- 不建 sqlc 查询：与 `frontend_gaps.go` 既定风格一致，全部走裸 pool。**新增 sqlc 查询不是必须**，因此 `sqlc generate` 本次无需运行。

> 迁移提交注意：按 backend/CLAUDE.md，新增迁移必须在 commit message 里点名，拉到该分支的人要先 `./scripts/migrate.sh up` 再起 server，否则首个 DB 调用报 `relation "frontend_logs" does not exist`。

### 接口契约

#### 1. `POST /api/v1/log` —— 写端（任意已登录用户）

挂在 `router.go` 已有的 `RequireSession` 组内（`router.go:84-200`）。

请求体（`application/json`）：

```json
{
  "level": "error",
  "message": "WS reconnect failed: 1006",
  "stack": "Error: ...\n  at ...",
  "url": "http://localhost:3001/w/abc/p/def/t/ghi",
  "ws_id": "0b6f...-uuid",
  "ts": "2026-06-01T09:30:00.123Z"
}
```

- `level`：必填，枚举 `error|warn|info`，其它值 → `400`。
- `message`：必填，非空，服务端截断 8 KB。
- `stack` / `url` / `ws_id` / `ts`：可选。`ts` 是 RFC3339Nano，解析失败则置空（不报错——日志上报要尽量宽容，绝不因为一个坏字段把错误信号丢掉）。
- `user_agent` 不在请求体，服务端取 `r.UserAgent()`。
- `user_id` 不在请求体，服务端取 `middleware.MustUserID(r.Context())`。
- `ws_id` 给了的话**不强校验成员关系**（见 §鉴权 决策点 A）：写日志是尽力而为，不应因为 RBAC 把诊断信号挡在门外；越权读才是要管控的。

响应：`204 No Content`，无响应体。日志上报是 fire-and-forget，前端不需要回包。

状态码：

| 码 | 场景 |
|---|---|
| 204 | 写入成功 |
| 400 | JSON 解析失败 / `level` 非枚举 / `message` 为空 |
| 401 | 无 session（`RequireSession` 拦截） |
| 500 | DB 写入失败 |

#### 2. `GET /api/v1/workspaces/{ws_id}/logs` —— 读端（owner-only）

查询参数：

- `level`：可选，按 `level` 过滤（`error|warn|info`）。
- `limit`：可选，默认 100，上限 500（复用 `parsePositiveInt`，>500 夹到 500）。
- `before`：可选，RFC3339Nano 游标，返回 `created_at < before` 的行（与 `ListTaskMessagesPaged` 同款游标分页，`frontend_gaps.go:300-337`）。

响应 `200`：

```json
{
  "logs": [
    {
      "id": "uuid", "level": "error", "message": "...", "stack": "...",
      "url": "...", "user_agent": "...", "ws_id": "uuid", "user_id": "uuid",
      "client_ts": "2026-06-01T09:30:00.123Z", "created_at": "2026-06-01T09:30:01.4Z"
    }
  ],
  "next_cursor": "2026-06-01T09:29:00Z"
}
```

`next_cursor` 为最旧一行的 `created_at`（空串表示没有更多）——与 `MessagesPage` 形状一致，前端复用现成游标逻辑。

状态码：`200` / `401`（无 session）/ `403`（非该 ws 的 owner）/ `400`（`before` 格式错）。

#### 3. `GET /api/v1/admin/logs` —— 跨工作区读端（决策点 B）

形状同上但不带 `{ws_id}`，返回**当前用户拥有 owner 角色的所有工作区**的日志并联，外加 `ws_id IS NULL` 的孤儿日志（仅当该用户至少 owner 一个工作区时才连带返回孤儿，避免普通用户从孤儿日志里翻别人的栈）。用于 desktop 端"我的所有工作区诊断"总览。详见决策点 B。

### 改动点

#### `migrations/000019_frontend_logs.{up,down}.sql` —— 新建（见上方 §数据形状）

#### `internal/handler/frontend_gaps.go` —— 新增三个 handler 方法 + 一个 owner 断言

在文件末尾新增一段 `// ---------- Gap #36: telemetry / frontend logs ----------`：

```go
type logIn struct {
	Level   string `json:"level"`
	Message string `json:"message"`
	Stack   string `json:"stack"`
	URL     string `json:"url"`
	WsID    string `json:"ws_id"`
	TS      string `json:"ts"`
}

func validLevel(l string) bool {
	return l == "error" || l == "warn" || l == "info"
}

func truncate(s string, max int) string {
	if len(s) > max {
		return s[:max]
	}
	return s
}

// PostLog ingests a single frontend log line. Any logged-in user may write;
// user_id and user_agent are server-injected so they can't be forged. ws_id is
// taken from the body but NOT membership-checked (write is best-effort; read is
// the gated path). Returns 204.
func (h *GapHandler) PostLog(w http.ResponseWriter, r *http.Request) {
	var in logIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if !validLevel(in.Level) {
		http.Error(w, "bad level", http.StatusBadRequest)
		return
	}
	if in.Message == "" {
		http.Error(w, "empty message", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())

	var wsID *uuid.UUID
	if in.WsID != "" {
		if id, err := uuid.Parse(in.WsID); err == nil {
			wsID = &id
		}
	}
	var clientTS *time.Time
	if in.TS != "" {
		if t, err := time.Parse(time.RFC3339Nano, in.TS); err == nil {
			clientTS = &t
		}
	}

	_, err := h.Pool.Exec(r.Context(), `
		INSERT INTO frontend_logs
		  (level, message, stack, url, user_agent, ws_id, user_id, client_ts)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		in.Level,
		truncate(in.Message, 8<<10),
		truncate(in.Stack, 16<<10),
		truncate(in.URL, 2<<10),
		truncate(r.UserAgent(), 1<<10),
		wsID, caller, clientTS)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
```

读端（owner-only）。复用 `h.WS.RoleFor`（`service/workspace.go:70`，返回 `(string, error)`）；没有 `RequireOwner` 中间件，所以在 handler 内显式比对 `service.RoleOwner`：

```go
type FrontendLog struct {
	ID        uuid.UUID  `json:"id"`
	Level     string     `json:"level"`
	Message   string     `json:"message"`
	Stack     *string    `json:"stack"`
	URL       *string    `json:"url"`
	UserAgent *string    `json:"user_agent"`
	WsID      *uuid.UUID `json:"ws_id"`
	UserID    *uuid.UUID `json:"user_id"`
	ClientTS  *time.Time `json:"client_ts"`
	CreatedAt time.Time  `json:"created_at"`
}

type LogsPage struct {
	Logs       []FrontendLog `json:"logs"`
	NextCursor string        `json:"next_cursor"`
}

// assertOwner returns service.ErrForbidden unless caller is owner of wsID.
func (h *GapHandler) assertOwner(r *http.Request, wsID, caller uuid.UUID) error {
	role, err := h.WS.RoleFor(r.Context(), wsID, caller)
	if err != nil || role != service.RoleOwner {
		return service.ErrForbidden
	}
	return nil
}

func (h *GapHandler) ListWorkspaceLogs(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.assertOwner(r, wsID, caller); err != nil {
		writeAuthErr(w, err) // → 403
		return
	}
	// level / limit / before 解析同 ListTaskMessagesPaged；查询：
	//   WHERE ws_id = $1
	//     AND ($2::text = '' OR level = $2::text)
	//     AND ($3::timestamptz IS NULL OR created_at < $3::timestamptz)
	//   ORDER BY created_at DESC LIMIT $4
	// 多取一行判 next_cursor，逻辑同 frontend_gaps.go:328-332。
	// ... scan 进 []FrontendLog，writeJSON(w, 200, LogsPage{...})
}
```

`GET /admin/logs`（决策点 B）的查询用 `ws_id IN (SELECT workspace_id FROM workspace_member WHERE user_id=$1 AND role='owner') OR ws_id IS NULL`，其余分页/截断与上面一致。`RoleOwner` 常量来自 `internal/service/workspace.go:27`，handler 已 import `service`。

#### `cmd/server/router.go` —— 注册 3 条路由

```go
// 写端：任意已登录用户（放在 RequireSession 组内，router.go:84 那个 Group）
r.Post("/log", gh.PostLog)
// 读端：owner-only（gate 在 handler 内，不需要新中间件）
r.Get("/workspaces/{ws_id}/logs", gh.ListWorkspaceLogs)
r.Get("/admin/logs", gh.ListAllOwnedLogs)
```

无需新建 handler 结构体——三者都挂在已有的 `gh`（`router.go:70`）。

#### `cmd/server/main.go` —— 启动 7 天保留清理 goroutine（决策点 C：定时 reaper）

```go
// startLogReaper 每 6 小时删一次超过 7 天的 frontend_logs。
// 进程内 ticker，不引入外部 cron 依赖；多实例时多删几次是幂等的。
func startLogReaper(ctx context.Context, pool *pgxpool.Pool) {
	go func() {
		t := time.NewTicker(6 * time.Hour)
		defer t.Stop()
		reap := func() {
			_, err := pool.Exec(ctx,
				`DELETE FROM frontend_logs WHERE created_at < now() - interval '7 days'`)
			if err != nil {
				log.Printf("frontend_logs reaper: %v", err)
			}
		}
		reap() // 启动时先扫一次
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				reap()
			}
		}
	}()
}
```

在 `main()` 里 server 起来之后调用 `startLogReaper(rootCtx, pool)`（`rootCtx` 用 server 生命周期的根 context，**不要**用某个请求的 `r.Context()`——同 backend/CLAUDE.md WS goroutine 那条注意）。

## 鉴权

| 端点 | owner | editor | viewer | 非成员 | 无 session |
|---|---|---|---|---|---|
| `POST /log` | 204 | 204 | 204 | 204（不校验成员） | 401 |
| `GET /workspaces/{ws}/logs` | 200 | 403 | 403 | 403 | 401 |
| `GET /admin/logs` | 200（仅自己 owner 的 ws） | 200（空集，非 owner 任何 ws 则只剩孤儿） | — | — | 401 |

错误码语义：

- **401**：`RequireSession` 缺/坏 session cookie，组级中间件拦截，handler 不会进。
- **403**：读端非 owner（`assertOwner` → `service.ErrForbidden` → `writeAuthErr` 出 403，`frontend_gaps.go:390-396`）。
- **404 不用**：日志读端是按 `ws_id` 聚合的列表，不存在/无权限统一收敛到 403（不泄露"这个 ws 是否存在"）；坏 `ws_id` 格式才是 400。
- **410 不涉及**：本 gap 没有归档/软删语义。
- 错误体一律 `text/plain`（`http.Error`），不是 JSON 信封——同 repo 约定。

**决策点 A（写端是否校验 ws 成员关系）**：推荐**不校验**。理由：(1) 上报往往发生在 boot 失败 / WS 断流时，此刻成员关系查询本身可能也在失败路径上，再加一次 DB RBAC 往返只会丢更多信号；(2) 写端不返回任何数据，伪造一个 `ws_id` 最多污染该 ws owner 的日志视图，攻击面极小；(3) `user_id` 服务端注入不可伪造，真要追责能定位到人。若 human 要收紧，可改成"`ws_id` 给了就 best-effort 查 `RoleFor`，非成员则把 `ws_id` 置 NULL 后照常写入"——仍不拒绝写入，只是不让它挂到该 ws。

**决策点 B（要不要 `/admin/logs`）**：推荐**保留**，但语义 = "我 owner 的所有工作区日志并联 + 孤儿日志"，**不是**真正的全局超管视图（本系统没有平台级 superadmin 概念）。理由：desktop 端一个用户常 owner 多个工作区（per-workspace daemon 拓扑），逐个 ws 翻日志体验差；用现成的 `workspace_member where role='owner'` 子查询就能安全地限定可见范围。若 human 认为最小层只要 per-ws 足够，可删此端点，零风险。

## 行为示例

**场景 1 — 前端 WS 重连失败上报**

```
前端 ws/client 捕获 onclose(1006)
  → POST /api/v1/log {level:"error", message:"WS reconnect failed: 1006",
                       url: location.href, ws_id: currentWs, ts: now()}
  → 服务端注入 user_id(=session) + user_agent(=header)，截断后 INSERT
  → 204
（前端不 await、不 retry —— fire-and-forget）
```

**场景 2 — owner 翻本工作区错误**

```
GET /api/v1/workspaces/{ws}/logs?level=error&limit=50
  assertOwner → role=owner ✓
  → 200 {logs:[...50 条...], next_cursor:"2026-06-01T08:00:00Z"}
再 GET ...&before=2026-06-01T08:00:00Z 翻下一页
```

**场景 3 — editor 试图读**

```
GET /api/v1/workspaces/{ws}/logs（caller 是 editor）
  assertOwner → role=editor ≠ owner → ErrForbidden
  → 403 "forbidden"
```

**场景 4 — 保留清理**

```
server 启动 → startLogReaper 立即 reap 一次（删 >7d）
每 6h ticker 再 reap
1 行 8 天前的 error 日志 → 被 DELETE
（created_at 是服务端权威时间，client_ts 漂移不影响清理）
```

**场景 5 — 工作区被删后日志仍可读**

```
owner 删了某 project 所属 workspace
  → frontend_logs.ws_id ON DELETE SET NULL
  → 该工作区历史日志变孤儿（ws_id=NULL），仍由 GET /admin/logs 返回给 owner
```

## 错误处理

- **宽容写入**：`ts` 解析失败 → 置 NULL 照写；`ws_id` 解析失败 → 置 NULL 照写；只有 `level` 非枚举或 `message` 空才 400。设计意图是"宁可少一个字段，不丢整条错误信号"。
- **截断而非拒绝**：超长 `message`/`stack`/`url` 截断到上限（8K/16K/2K），不返回 413，避免恶性大栈把上报打回。
- **DB 写失败 → 500**：前端会吞掉（fire-and-forget），不影响用户主流程。
- **reaper 失败只记日志不退出**：`log.Printf` 后等下一个 tick，绝不 `log.Fatal`——清理失败不该拖垮 server。
- **幂等性**：`POST /log` 没有去重；同一前端错误重发会插入多行。可接受——重复本身是信号（错误反复触发）。

## 测试覆盖

集成测试（真 Postgres，沿用项目 `-tags=integration` 风格），文件 `internal/handler/frontend_gaps_logs_test.go`：

| Case | 场景 | 期望 |
|---|---|---|
| A | `POST /log` 合法 error | 204，库里一行，`user_id`=session、`user_agent`=请求头、`created_at` 服务端时间 |
| B | `POST /log` 缺 `message` | 400，无写入 |
| C | `POST /log` `level="trace"` | 400（枚举外） |
| D | `POST /log` `ts` 是垃圾串 | 204，`client_ts` 为 NULL，其它字段照写 |
| E | `POST /log` 超长 message（>8K） | 204，库里 `length(message)=8192` |
| F | `POST /log` 无 session | 401 |
| G | owner `GET /workspaces/{ws}/logs` | 200，按 `created_at DESC` |
| H | editor / viewer 读 | 403 |
| I | 非成员读 | 403（不泄露存在性） |
| J | 分页：写 3 条，`limit=2` 再 `before=next_cursor` | 第一页 2 条 + cursor，第二页 1 条 + 空 cursor |
| K | `level=error` 过滤 | 只回 error，warn/info 不在 |
| L | reaper：插一条 `created_at = now()-8d`，跑一次 reap | 该行被删，<7d 的留存 |
| M | `/admin/logs`：owner 两个 ws + 一条孤儿 | 三者都回；非 owner 任何 ws 的用户只回孤儿（或空） |

reaper（L）可把 `startLogReaper` 的 `reap` 闭包抽成可单测的 `reapFrontendLogs(ctx, pool)` 函数直接调，不用等 ticker。

## 范围边界

明确**不在**本次（最小层）：

- 服务端结构化日志（slog/zap）替换 stdlib `log` —— 另立，见 §完整层。
- 任何 OTel / Prometheus / Datadog / Sentry 接入。
- web-vitals（LCP/CLS/INP）采集端点与聚合。
- agent 输出质量 eval（thumbs up/down 表 + 端点）。
- 日志检索 / 全文搜索 / 告警 / 邮件通知。
- 速率限制（`POST /log` 暂不限流；若被刷，先靠 reaper 7 天兜底，限流进完整层）。
- sqlc 查询生成（本次全裸 pool，无 codegen 改动）。
- 前端改动（前端要新增的 `lib/telemetry` 上报封装与 owner 日志页在 frontend 侧另立任务；本 spec 只定后端契约）。

## 完整层（延后，仅骨架不实现）

记录方向，**不在本次实现**，留给有真实生产/SLA 之后：

1. **服务端结构化日志**：用 `log/slog` 替换 stdlib `log`，替换 `chimw.Logger` 为带 request-id / 用户 / 时延字段的结构化中间件。落点：`cmd/server/main.go`、新 `internal/handler/middleware/logging.go`。
2. **OTel traces/metrics**：把 `go.mod` 里现有 `// indirect` 的 `otelhttp` 提为直接依赖，在 router 包一层 `otelhttp.NewHandler`，pgx 接 `otelpgx`。导出到 OTLP collector（地址走 env）。
3. **Prometheus `/metrics`**：进程级 + 业务级（活跃 run 数、approval 等待时长、daemon 在线数）counter/gauge/histogram。owner-only 或内网 only。
4. **web-vitals 采集**：`POST /api/v1/web-vitals {name, value, id, url}` → `web_vitals` 表，同 7 天保留，owner 聚合视图。
5. **agent 质量 eval**：`message`/`task_run` 上挂 thumbs up/down，新表 `run_feedback {run_id, user_id, rating, note}`，`POST /runs/{id}/feedback`，喂离线 eval。

这五项各自是独立 PR，互不阻塞最小层。

## 验收

- 迁移 `000019_frontend_logs.{up,down}.sql` 成对，`./scripts/migrate.sh up` / `down 1` 干净往返；commit message 点名新迁移。
- `POST /api/v1/log` 任意已登录用户可写、返回 204，`user_id`/`user_agent` 服务端注入不可伪造。
- `GET /api/v1/workspaces/{ws}/logs` owner 返回 200 分页列表，editor/viewer/非成员一律 403。
- 启动后 7 天前的行被 reaper 清掉，server 重启不丢未到期数据。
- 测试表 A–M 全绿（`go test -tags=integration ./internal/handler/...`）。
- 全量 `go test -short ./...` 不退化；提交前跑 code-reviewer agent（backend/CLAUDE.md 强制）。
- 优先级 **LOW**：本 spec 仅覆盖最小层；完整层延后，不阻塞任何其它 milestone。

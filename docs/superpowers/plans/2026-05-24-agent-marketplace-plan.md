# Agent Marketplace — 设计提案

## Context

Brainrot 当前的 agent 模型是 **workspace-bound + runtime-bound**:
- `agent.workspace_id` 是 NOT NULL 硬约束 — agent 只属于一个 workspace
- `agent.runtime_id` 指向 publisher 的 daemon
- mention 校验(`internal/service/message.go:97`)硬性要求 `agent.workspace_id == project.workspace_id`,跨 ws @ 直接被丢弃

这导致一个朴素问题:**别的 user 想用我发的 agent,只能拉他进我的 workspace 让他装一遍 daemon**。这不是协作模型,而是工友拼桌。

产品想要的是 **marketplace 模型**:
- B 把 agent 标为 public 后发布到全平台广场
- 任何其他 workspace 的 owner/editor 可以浏览、搜索、**install** 到自己 ws
- install 后该 ws 里能 `@<handle>` 调用,task **跑在 B 的机器上**(B 付 Claude OAuth 费、提供算力)
- B 改了 agent prompt,所有 install 方下次 @ 自动拿到新版本(**symlink 而非 copy**)
- 安装方可起 alias_handle 避免本 ws 重名

调度模型决定可行性: daemon 的 `Claim(runtime_id=$1)` 查询天然 by-runtime-id 不看 workspace,artifact/message 上传走 run_id 也跟 workspace 解耦,**底层完全支持跨 ws 调用**。主要工作是:
1. 数据模型加 `agent.visibility` + 新表 `agent_install`
2. 改所有"列出 ws 里的 agent"查询为 union (own + installed)
3. mention 校验从"一行匹配"改为"两条路径都试"
4. workdir 路径加 ws 前缀防 8 字符碰撞
5. 一组 marketplace API + UI

---

## 数据模型

### Migration `000011_agent_marketplace.up.sql`

```sql
-- 1) Agent 加 visibility(默认 private 不打破现有行为)
ALTER TABLE agent
  ADD COLUMN visibility TEXT NOT NULL DEFAULT 'private'
    CHECK (visibility IN ('private', 'public')),
  ADD COLUMN description TEXT,           -- marketplace 卡片用
  ADD COLUMN published_at TIMESTAMPTZ;   -- 用于 "newest" 排序

CREATE INDEX idx_agent_public ON agent(published_at DESC) WHERE visibility = 'public' AND archived = false;

-- 2) Install 记录 — 安装方 ws 对 publisher agent 的引用
CREATE TABLE agent_install (
  id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
  source_agent_id UUID NOT NULL REFERENCES agent(id) ON DELETE CASCADE,
  alias_handle    TEXT,  -- nullable: null 表示用 source agent 原 handle
  installed_by    UUID NOT NULL REFERENCES app_user(id) ON DELETE SET NULL,
  installed_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, source_agent_id),  -- 同一 ws 装同个 agent 只一次
  -- alias_handle 在 ws 内必须不撞别名 / 不撞自有 agent.handle
  -- (用部分唯一索引强制,见下)
  CHECK (alias_handle IS NULL OR alias_handle ~ '^[a-z0-9][a-z0-9_-]{0,31}$')
);
CREATE INDEX idx_agent_install_ws ON agent_install(workspace_id);

-- handle 命名空间唯一性约束:一个 ws 内 (own handle ∪ install alias) 不能重
-- 用一个 SQL view + unique index 表达,或者放在 service 层校验。这里走 service 层。
```

### 等效 handle 解析(关键不变量)

ws 内 `@<handle>` 解析顺序:
1. 先查 `agent WHERE workspace_id = ws AND handle = h AND visibility != 'archived'`
2. 没命中则查 `agent_install i JOIN agent a ON i.source_agent_id = a.id WHERE i.workspace_id = ws AND COALESCE(i.alias_handle, a.handle) = h`
3. 都没命中 → mention 失败

install 时校验 `(target_handle ∉ own_handles_in_ws ∪ other_aliases_in_ws)`,否则要求用户提供 alias_handle。

---

## Service 层

### `internal/service/marketplace.go` (新)

```go
type Marketplace struct { pool, q, ws }

// 发布者:把自己拥有的 agent 标 public
PublishAgent(ctx, agentID, callerID) error
  // require runtime.user_id == caller(agent owner)
  // UPDATE agent SET visibility='public', published_at=now(), description=$3 WHERE id=$1

UnpublishAgent(ctx, agentID, callerID) error
  // UPDATE agent SET visibility='private'
  // 已 install 的 agent_install 行保留(他们继续用),但搜索不再出现

// 浏览
SearchPublicAgents(ctx, query, limit, offset) ([]PublicAgentView, error)
  // SELECT a.*, u.name as publisher_name, count(installs) as install_count
  // WHERE visibility='public' AND (handle ILIKE %q% OR description ILIKE %q%)
  // ORDER BY install_count DESC, published_at DESC

GetPublicAgent(ctx, agentID) (PublicAgentView, error)

// 安装方:把 marketplace agent 装进自己的 ws
InstallAgent(ctx, sourceAgentID, targetWsID, aliasHandle *string, callerID) error
  // require role: owner|editor on target ws
  // require source.visibility == 'public'
  // 校验 handle 不冲突(own + 其他 install aliases)
  // INSERT INTO agent_install
  // Publish event: agent.installed → ScopeWorkspace(target)

UninstallAgent(ctx, installID, callerID) error
  // require role: owner|editor on install.workspace_id
  // DELETE FROM agent_install WHERE id=$1
  // Publish event: agent.uninstalled

ListInstalls(ctx, wsID, callerID) ([]InstallView, error)
  // 列出某 ws 装了哪些 marketplace agent
```

### 改造 `internal/service/agent.go`

新增辅助函数,所有"列 ws 里 agent"的地方都走它:

```go
// ListAvailableAgents 返回 ws 内可 @ 的所有 agent(自有 + 已 install)
// Returns a flat slice where each entry knows its effective handle and source.
ListAvailableAgents(ctx, wsID, callerID) ([]AgentRef, error)

type AgentRef struct {
  Agent           dbgen.Agent  // 总是 publisher 的真 agent
  EffectiveHandle string       // 自有 = agent.handle; install = COALESCE(alias_handle, agent.handle)
  IsInstalled     bool         // false = 自有, true = 来自 marketplace
  InstallID       *uuid.UUID   // 只在 install 时填
}
```

调用点:
- `internal/handler/agent.go::List` → 调 `ListAvailableAgents` 而非 `ListAgentsByWorkspace`
- `internal/service/message.go` mention validation 用 `ListAvailableAgents` 然后按 EffectiveHandle 匹配

### 改造 mention validation `internal/service/message.go:97`

把硬校验 `ag.WorkspaceID != proj.WorkspaceID continue` 替换为:

```go
// 先按 ws 拉所有可用 agent(含 install),按 EffectiveHandle 建 map
available, _ := agentSvc.ListAvailableAgents(ctx, proj.WorkspaceID, callerID)
byHandle := make(map[string]AgentRef)
for _, r := range available {
  byHandle[r.EffectiveHandle] = r
}
// mention 解析对每个 @handle 查这个 map
ref, ok := byHandle[mentionedHandle]
if !ok { continue }
// 入队用的还是 ref.Agent.RuntimeID(指向 publisher 的 daemon),自动跨 ws
EnqueueTask{
  WorkspaceID: proj.WorkspaceID,           // 来源 ws(任务归属)
  RuntimeID:   ref.Agent.RuntimeID,        // 执行 daemon(publisher 的)
  AgentID:     ref.Agent.ID,               // 真 agent id
  ...
}
```

---

## Daemon: workdir 路径隔离

`internal/daemon/workdir.go` 现在路径模板:

```
<WorkdirRoot>/<cardShort>/<agentShort>/workdir
```

`cardShort = taskCardID.String()[:8]`。当 daemon 同时接到自己 ws 的 task 和别人 ws 的 task,8 字符前缀 + 不带 ws 区分 → 理论碰撞。改为:

```
<WorkdirRoot>/<wsShort>_<cardShort>/<agentShort>/workdir
```

`wsShort = workspaceID.String()[:8]`。task claim 时已经返回 `WorkspaceID`(`pkg/protocol/tasks.go`),daemon 直接用。

**注意 WorkdirRoot 仍按 daemon 启动时绑死的 per-workspace 路径用**(B 的 ws-X daemon 装 task 也写到 ws-X 的 workdir 根下,只是子目录加了 ws 前缀)。这避免改 desktop 端 daemon-manager。

后续如果要把"每 ws 一 daemon"重构成"每用户一 daemon",再考虑全局 root。本阶段不动 desktop。

---

## REST API

```
# 发布者侧
PATCH  /api/v1/agents/{agent_id}/publish     body: {description?}    → 200 (public + published_at=now)
PATCH  /api/v1/agents/{agent_id}/unpublish                            → 204

# 浏览 marketplace(全平台,任何登录用户)
GET    /api/v1/marketplace/agents?q=&limit=&offset=                  → [PublicAgentView]
GET    /api/v1/marketplace/agents/{agent_id}                         → PublicAgentView (含完整 description)

# 安装到 ws(target ws 的 owner/editor 才能装)
POST   /api/v1/workspaces/{ws_id}/agent-installs                     body: {source_agent_id, alias_handle?}
GET    /api/v1/workspaces/{ws_id}/agent-installs                     → [InstallView]
DELETE /api/v1/workspaces/{ws_id}/agent-installs/{install_id}        → 204
```

**Error codes**:
- `409 handle_conflict` — alias_handle 撞了 ws 内已有 own handle 或别的 alias
- `403 not_public` — install 一个未 publish 的 agent
- `409 already_installed` — 同一 source_agent 已装

---

## Frontend

### 新路由

```
/marketplace                                  公开广场,搜索 + 列表
/marketplace/[agentId]                        agent 详情 + Install 按钮
```

### 现有页面改造

- `/w/[wsId]/agents` 当前列 `agent.workspace_id = ws`。改为列 `ListAvailableAgents` 结果,**用视觉区分** "自有"(可改可删) vs "已安装"(显示 publisher、有 Uninstall 按钮)
- 每个自有 agent 详情页(`/w/[wsId]/agents/[agentId]`)加 "Publish to marketplace" 切换 + description 编辑

### 新增组件

- `app/(app)/marketplace/page.tsx` — 搜索框 + 卡片列表
- `app/(app)/marketplace/[agentId]/page.tsx` — agent 详情 + "Install to..."(workspace 选择器,只显示 caller 是 owner/editor 的 ws)
- `components/agent/InstallAgentDialog.tsx` — 选 ws + 选 alias_handle(自动建议:原 handle 或 `handle-2`)

### Sidebar 入口

复用 Task 33 的 sidebar 全局区,加一项 **Marketplace** → `/marketplace`(无需 badge,主动浏览)。

---

## 配额(本期 out of scope)

发布的 agent 可能被海量调用,但目前 daemon 无 rate-limiter / per-agent quota。这是 **已知遗留风险**,本期不解决:
- 数据库层:不限制 pending queue 长度
- daemon 层:`capacity` 字段存在但 Claim 不参考
- 应对:文档里标注 "marketplace 仅小范围测试,公开发布需补 quota"

后续 task 候选:
- `agent_install_quota(install_id, daily_max_calls)` 表
- daemon Claim 加 `WHERE running_count < capacity`
- enqueue 时检查 publisher 的 pending queue 长度

---

## 关键改动文件清单(代表性)

**Backend new**:
- `migrations/000011_agent_marketplace.up.sql` / `.down.sql`
- `pkg/db/queries/marketplace.sql`(SearchPublicAgents, ListInstalls, Install/Uninstall, Publish/Unpublish)
- `internal/service/marketplace.go` + `marketplace_test.go`
- `internal/handler/marketplace.go` + `marketplace_test.go`

**Backend modify**:
- `internal/service/agent.go` — 新增 `ListAvailableAgents` + `AgentRef`,改 `List` 调用方
- `internal/service/message.go` — mention validation 走新接口
- `internal/handler/agent.go` — `List` handler 改返回 `AgentRef[]`
- `internal/daemon/workdir.go` — 路径加 ws 前缀
- `cmd/server/main.go` + `router.go` — 注册新 service + 路由
- `docs/API.md` — 新增 Marketplace 章节

**Frontend new**:
- `lib/api/marketplace.ts`(search, get, install, uninstall, publish, unpublish)
- `lib/api/types.ts` — `PublicAgentView`, `InstallView`, `AgentRef`
- `lib/api/keys.ts` — marketplace 查询 keys
- `app/(app)/marketplace/page.tsx` + `[agentId]/page.tsx`
- `components/agent/InstallAgentDialog.tsx`
- `components/agent/PublishAgentToggle.tsx`

**Frontend modify**:
- `/w/[wsId]/agents` 页面 — 列 AgentRef[],区分 own/installed
- `/w/[wsId]/agents/[agentId]` 详情页 — 加 publish toggle
- `components/nav/Sidebar.tsx` — 加 Marketplace 入口

---

## 验证

**End-to-end smoke**(两 user A、B,各自登录):

1. B 在自己 ws 创建 agent `@code-reviewer`(daemon 在 B 机器上)
2. B 在 agent 详情页点 "Publish to marketplace",填 description "Strict code review agent"
3. A 在 sidebar 点 "Marketplace" → 搜 "code" → 看到 B 的卡片
4. A 点 Install → 选自己 ws → alias 默认 `code-reviewer`(若 A ws 里有同名要求改 alias)→ 提交
5. A 在自己 ws 的 agent 列表看到 `@code-reviewer`(标 "installed from B")
6. A 在 task card 里 `@code-reviewer` 写 "review this code: ..." → 入队
7. B 的 desktop 上 daemon 收到 task → Claude CLI 跑起来 → 用 B 的 OAuth → 生成 message
8. A 看到回复(WS task scope 实时推送)
9. B 改 system prompt → A 下次 @ 行为变化(symlink 实时跟随)
10. B unpublish → A 已装的还能用,但 marketplace 搜不到 B 的 agent
11. A uninstall → A ws 里 `@code-reviewer` 失效

**测试覆盖**:
- service: PublishAgent owner-only、Install handle 冲突、跨 ws Claim 流程、UninstallAgent
- handler: 各 endpoint happy + RBAC 403 + 409 conflict
- E2E: 跨 ws task → daemon Claim → message 流回(用现有 `test/e2e/` harness 加场景)

---

## 已知遗留

- **无配额/限流** — marketplace agent 滥用风险
- **无 publisher 屏蔽机制** — B 无法拒绝某 ws 安装(只能 unpublish 全员失效)
- **alias_handle 撞自有 handle 用 service 层校验,不是 DB 约束** — 并发 install 极端情况下可能撞;若变高频再加 advisory lock

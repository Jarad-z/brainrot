# Agent 身份：option A（借用 owner PAT）→ option B（service-account）（BACKEND_GAPS #agent-identity）

> 日期：2026-06-01
> 范围：后端 `migrations/000021_agent_principal.*.sql`、`pkg/db/queries/auth.sql`、`pkg/db/queries/agents.sql`、`internal/service/auth.go`、`internal/service/workspace.go`、`internal/service/runtime.go`、`internal/service/approval.go`、`internal/handler/middleware/auth.go`、`internal/handler/auth_tokens.go`、`internal/handler/approval.go`、`internal/handler/workspace.go` 等写路径 handler
> 关联：`frontend/docs/BACKEND_GAPS.md` #agent-identity

## 问题

agent 在任务运行期间调用 `brainrot ...` CLI（发消息、批审批工具、读项目历史）需要一个 brainrot 身份。当前实现（**option A**，2026-05-28 落地）让 agent **借用注册该 daemon 的人类用户的身份**：

- `internal/service/runtime.go:255-263` — `ClaimTasks` 把 `runtimeOwnerID = rt.UserID`（`agent_runtime.user_id`，即 daemon 注册人）解析出来，整批 claim 的 run 都对这个 user 铸 PAT。
- `internal/service/runtime.go:384-394` — `s.auth.CreatePAT(ctx, runtimeOwnerID, "agent-run-"+r.ID[:8], &exp)`，TTL 见 `runtime.go:53 const agentTokenTTL = 2 * time.Hour`，结果塞进 `brainrotToken`。
- `pkg/protocol/tasks.go:43-58` — 经 `ClaimedTask.BrainrotToken` 下发到 daemon；字段 doc-comment 自陈"option A：agent borrows the human owner's identity ... the user's full RBAC"。
- `internal/daemon/backend/claude/claude.go:197-199` — daemon 把它注入子进程 `cmd.Env = append(cmd.Env, "BRAINROT_TOKEN="+task.BrainrotToken)`。
- `internal/handler/middleware/auth.go:51-64` — 这个 PAT 经 `ValidatePAT` 解析成**和人类 session 完全相同的 `service.User`**（owner 那个 user_id），注释明说"handlers don't need to know which credential was used"。`IsAuthViaPAT(ctx)` 只能区分"PAT vs session"，**不能区分"agent vs human"**。

**根因**：身份模型把 PAT / session / agent 三者全部坍缩到同一个 `service.User`（owner 的 user_id），agent 因此继承 owner 的**全部 RBAC**。这导致 gap doc 列出的四个缺陷：

1. **审计混淆（部分真，部分已解决）。** `message` 表早就分了 `author_user_id` / `author_agent_id`（`migrations/000004_project_core.up.sql:57-58`，CHECK 约束 `role='agent' AND author_agent_id IS NOT NULL AND author_user_id IS NULL`，line 66），所以 agent **发的消息**已经归到 agent 而非 human。真正混淆的是 **PAT 驱动的非消息 API 调用**——agent 借 owner PAT 调的每一个 mutation（批审批、改 workspace、铸 PAT 等）在服务端都记到 owner 的 user_id 上，无从分辨是人还是 agent。
2. **owner 离职级联 401。** PAT 挂在 `auth_token.user_id REFERENCES app_user(id) ON DELETE CASCADE`（`000013:7`）。owner 一被删，该 daemon 名下所有 agent 的 token 全 CASCADE 掉，集体 401。`agent_runtime.user_id`（`000008`）同样 `ON DELETE CASCADE`，runtime 行也跟着没。
3. **agent = owner 全权 → prompt-injection → 工作区接管。** agent 拿 owner PAT，能调 owner 才能调的接口：`POST /workspaces/{id}/members`（加成员）、`PATCH /workspaces/{id}`、`POST /auth/tokens`（铸新 PAT）、`POST /workspaces/{id}/install-tokens`（签发 install token）。一次 prompt 注入即可让 agent 邀请攻击者入伙或自铸长效 PAT。
4. **审批自批。** `internal/service/approval.go:141-170` 的 `Decide` 只 `requireRole(proj.WorkspaceID, decider, RoleOwner, RoleEditor)`（line 167），**不区分 decider 是 agent-minted PAT 还是人**。agent 用 owner PAT 即可批准自己发起的工具调用——人类审批门形同虚设。

**option B 当前零实现**（已逐项核对）：`app_user` 无 `kind` 列（`000002:1-9`）；无 agent-principal / service-account 表；`auth_token` 只 FK `app_user`（`000013`）；角色只有 owner/editor/viewer（`internal/service/workspace.go:27-29`）；`Approval.Decide` 不识别 agent PAT。

## 设计

option B 的目标：**agent 自己是一个 principal**，有独立的 user_id（审计与 human 分开）、一个**夹在 viewer 与 editor 之间的收紧角色**（能写消息 + 调审批保护的工具，但不能改 workspace / 邀请 / 铸 PAT / 签 install token / 批审批），daemon 改为对 **agent 自己的 service-account** 铸 PAT。

整体形状沿用仓库既有套路（owner-gated、幂等、`requireRole` 复用、`IsAuthViaPAT` 那种 ctx-seam 断路器），并刻意复用已有的 `Auth.CreatePAT(userID,...)` 与 `message.author_agent_id`。三个工作区特有决策点（D1/D2/D3）见下。

### 数据形状（migration `000021_agent_principal`）（决策点 D1）

**推荐：给 `app_user` 加 `kind` 列，并让 `agent.id == app_user.id`——即一个 agent *就是* 一个 principal。**

理由（1-2 行）：`auth_token.user_id` / `message.author_user_id` / `workspace_member.user_id` 全部 FK `app_user(id)`；若 agent 想拥有 PAT、能被 RBAC 识别，它的 principal 必须是 FK 兼容的 `app_user` 行。让 `agent.id` 直接复用同一个 UUID 作为它的 `app_user` 行主键，是**改动面最小**的做法：无需新建 `agent_principal` 表、无需在 `auth_token` 加第二种 owner、`Auth.CreatePAT` 原样可用（传 `agent.id` 即可）。**人类可覆盖**：若担心 `app_user` 语义被污染（agent 行无 email/password），可改为独立 `agent_principal(id, agent_id, kind)` 表并给 `auth_token` 加 `principal_id` 第二 FK——成本是改 `CreatePAT`/`ValidatePAT`/`message` 三处 FK 与全部 join，故不推荐。

`migrations/000021_agent_principal.up.sql`：

```sql
-- 1. principal 种类：human（默认，回填存量）/ agent（service-account）。
ALTER TABLE app_user ADD COLUMN kind TEXT NOT NULL DEFAULT 'human'
    CHECK (kind IN ('human','agent'));

-- agent service-account 行没有真实凭证：email 用合成的、password_hash 用哨兵串。
-- email 仍 NOT NULL UNIQUE，所以用 agent uuid 拼一个永不冲突的合成地址。
-- 这些行永远不能走 /auth/login（password_hash 是无法匹配的哨兵）。

-- 2. 给每个现存 agent 造一个 service-account app_user，主键 == agent.id。
--    （让 agent IS a principal：同一个 UUID 两张表。）
INSERT INTO app_user (id, email, name, password_hash, kind)
SELECT a.id,
       'agent+' || a.id::text || '@svc.brainrot.local',
       a.name,
       '!agent-no-login',          -- 哨兵：VerifyPassword 永不匹配
       'agent'
FROM agent a
ON CONFLICT (id) DO NOTHING;

-- 3. 把每个 agent service-account 以收紧角色加入它所在工作区。
--    role='agent' 是本迁移新增的第 4 个角色（见下 CHECK 扩展）。
ALTER TABLE workspace_member DROP CONSTRAINT IF EXISTS workspace_member_role_check;
ALTER TABLE workspace_member ADD CONSTRAINT workspace_member_role_check
    CHECK (role IN ('owner','editor','viewer','agent'));

INSERT INTO workspace_member (workspace_id, user_id, role)
SELECT a.workspace_id, a.id, 'agent'
FROM agent a
ON CONFLICT (workspace_id, user_id) DO NOTHING;

-- 4. 索引：按 kind 过滤 human-only 列表（成员管理 UI 不该列出 agent 行）。
CREATE INDEX idx_app_user_human ON app_user(id) WHERE kind = 'human';
```

`migrations/000021_agent_principal.down.sql`：

```sql
DROP INDEX IF EXISTS idx_app_user_human;

-- 先撤 agent 成员行，再缩回 3-role CHECK（否则残留 'agent' 行违反新约束）。
DELETE FROM workspace_member WHERE role = 'agent';
ALTER TABLE workspace_member DROP CONSTRAINT IF EXISTS workspace_member_role_check;
ALTER TABLE workspace_member ADD CONSTRAINT workspace_member_role_check
    CHECK (role IN ('owner','editor','viewer'));

-- agent service-account 行：auth_token / workspace_member 已 CASCADE/已删，
-- message.author_user_id 是 ON DELETE SET NULL（不会因删 principal 丢消息）。
DELETE FROM app_user WHERE kind = 'agent';

ALTER TABLE app_user DROP COLUMN IF EXISTS kind;
```

> **新 principal 与 agent 生命周期的绑定**：本 spec 只回填存量 agent。新建 agent（`Agent.Create`）必须**同事务**插入 service-account `app_user` 行 + `workspace_member(role='agent')` 行；删 agent（archive 不删行；硬删才删 principal）见 ## 范围边界。改 schema 后跑 `sqlc generate`——`dbgen.AppUser` 会多出 `Kind string`。**`pkg/db/generated` 不可手改。** 提交信息点名新迁移；拉分支者先 `./scripts/migrate.sh up` 否则首个 DB 调用 `column "kind" does not exist (SQLSTATE 42703)`。

### agent service-account 角色（`role='agent'`）

新增第 4 个工作区角色，能力**严格夹在 viewer 与 editor 之间**。下表逐项对齐 audit 实际查到的 RBAC 检查点（`requireRole` 的 allowed 集合）：

| 能力 | 真实 gate（file:line） | viewer | **agent** | editor | owner |
|---|---|---|---|---|---|
| 写消息（发 `@mention`、回贴） | `Message.AppendUser`（`message.go`，requireRole≥editor 或专门放行 agent） | ✗ | **✓** | ✓ | ✓ |
| 调审批保护的工具（agent 在 run 内产生的工具调用） | 经 daemon→server，落 `Approval.Create`（`approval.go`） | ✗ | **✓** | ✓ | ✓ |
| 读项目历史 / artifact | 各 GET handler | ✓ | **✓** | ✓ | ✓ |
| **批/拒审批（decide）** | `Approval.Decide` `requireRole(...RoleOwner,RoleEditor)`（`approval.go:167`） | ✗ | **✗（断路器，见下）** | ✓ | ✓ |
| 改 workspace（PATCH name/slug） | `Workspace.UpdateMemberRole`/Patch `requireRole(...RoleOwner)`（`workspace.go:114`） | ✗ | **✗** | ✗ | ✓ |
| 邀请 / 加成员 | `Workspace.AddMember` `requireRole(...RoleOwner)`（`workspace.go:98`） | ✗ | **✗** | ✗ | ✓ |
| 铸 PAT | `AuthTokenHandler.Create` `IsAuthViaPAT` 断路器（`auth_tokens.go:28`） | ✗ | **✗** | ✗ | ✓(session) |
| 签发 install token | `Workspace.*InstallToken` `requireRole(...RoleOwner)` | ✗ | **✗** | ✗ | ✓ |

实现要点——**`role='agent'` 在 `requireRole` 里既不等于 editor 也不等于 viewer**，所以默认它对任何 `requireRole(...)` 调用都失败（不在 allowed 集合即 `ErrForbidden`）。只在**明确要放行 agent 的两处**把 `RoleAgent` 加进 allowed：

```go
// internal/service/workspace.go
const RoleAgent = "agent" // 新增；夹在 viewer 与 editor 之间

// 写消息：editor 及以上 + agent 可写。
//   Message.AppendUser 把 requireRole(wsID, caller, RoleOwner, RoleEditor)
//   改为 requireRole(wsID, caller, RoleOwner, RoleEditor, RoleAgent)
// 调审批保护工具（Approval.Create）：同样把 RoleAgent 加入 allowed。
```

其余所有 `requireRole(...RoleOwner[, RoleEditor])` **保持不变**——agent 因不在集合内自动被拒，无需逐处加 `!= RoleAgent` 判断。这把"收紧"做成**白名单**（默认拒，只放两个口子），比黑名单安全。

### PAT 铸造改动（`internal/service/runtime.go` `ClaimTasks`）

把铸 PAT 的 principal 从 `agent_runtime.user_id`（owner）切到 **run 对应 agent 自己的 service-account（即 `r.AgentID`，因 D1 它 == 对应 app_user.id）**。`BrainrotToken` 线格式不变，daemon 侧零改动。

当前（`runtime.go:251-263, 384-394`）整批解析一个 `runtimeOwnerID`；改后**每个 run 用它自己的 agent id**：

```go
// 删除：批级 runtimeOwnerID 解析（runtime.go:255-263 整段）。
// 不再需要 GetRuntime 拿 user_id；principal 就是 r.AgentID。

for _, r := range rows {
    // ... snap / history / assets / artifacts / plugins 不变 ...

    // Mint a short-lived PAT for THIS agent's service-account principal.
    // option B: agent authenticates AS ITSELF (kind='agent' app_user whose
    // id == agent.id), not as the daemon-registering human. Audit log,
    // RBAC, and approval circuit-breaker all key off this distinct identity.
    var brainrotToken string
    if s.auth != nil {
        exp := time.Now().Add(agentTokenTTL)
        name := "agent-run-" + r.ID.String()[:8]
        // r.AgentID IS the principal id (app_user.id == agent.id, kind='agent').
        pat, perr := s.auth.CreatePAT(ctx, r.AgentID, name, &exp)
        if perr != nil {
            log.Printf("runtime.ClaimTasks: mint PAT for run %s agent %s: %v", r.ID, r.AgentID, perr)
        } else {
            brainrotToken = pat.Token
        }
    }
    // ... append ClaimedTask{ BrainrotToken: brainrotToken, ... } 不变 ...
}
```

`Auth.CreatePAT(ctx, userID, name, expiresAt)`（`auth.go:127`）**原样复用**——它只要一个 FK 兼容的 `app_user.id`，D1 保证 `r.AgentID` 就是。`pkg/protocol/tasks.go:43-58` 的 `BrainrotToken` doc-comment 要从"borrows the human owner's identity"改写为"authenticates as the agent's own service-account principal（kind='agent'）"。

### approval 自批断路器（`Approval.Decide`）

`Decide`（`approval.go:141-170`）当前只 `requireRole(...RoleOwner, RoleEditor)`。因 D1 让 agent principal 进了 `workspace_member`，必须**显式拒绝 agent principal 当 decider**——否则只要给 agent 角色升到 editor（或未来误配）就又能自批。两道防线：

1. **角色层**：`role='agent'` 不在 `Decide` 的 allowed 集合（仍是 `RoleOwner, RoleEditor`），所以 agent 默认就被 `ErrForbidden` 拒。这是主防线。
2. **principal-kind 断路器**（防御纵深，仿 `IsAuthViaPAT` 那种 seam）：在 `Decide` 入口加一层"caller 不能是 agent kind"的硬断路，即便未来有人把 agent 角色错配成 editor 也兜得住：

```go
// internal/service/approval.go，Decide 入口、requireRole 之前：
if a.ws != nil {
    if isAgent, err := a.ws.IsAgentPrincipal(ctx, decider); err != nil {
        return dbgen.ApprovalRequest{}, err
    } else if isAgent {
        return dbgen.ApprovalRequest{}, ErrAgentCannotDecide
    }
}
```

新增 `var ErrAgentCannotDecide = errors.New("approval: agent principals cannot decide approvals")`，handler 映射 **403**。`IsAgentPrincipal` 是 workspace.go 上一个轻查询：

```go
// internal/service/workspace.go
func (s *Workspace) IsAgentPrincipal(ctx context.Context, userID uuid.UUID) (bool, error) {
    kind, err := s.q.GetUserKind(ctx, userID) // SELECT kind FROM app_user WHERE id=$1
    if errors.Is(err, pgx.ErrNoRows) {
        return false, nil
    }
    return kind == RoleAgent, err // "agent"
}
```

这把 gap doc 的"service-account has no decide permission"做成**强制人类审批**：agent 发起的工具调用产生 approval，只有人能 decide。

### 审计日志（author 区分 agent != human）

- **消息**：已经分了（`author_agent_id` vs `author_user_id`，`000004:57-58`），**无需改**——这是 option B 已有的一半。
- **非消息 mutation 的 actor**：option A 下所有 agent 调用记到 owner user_id；option B 下记到 **agent 自己的 principal id**（kind='agent'）。任何按 `user_id` 聚合的审计/事件（如 events bus 的 actor 字段、`last_used_at` 落在 agent 自己的 `auth_token` 行）天然区分人 vs agent。无需新表——principal id + `app_user.kind` 即审计维度。
- **`auth_token` 归属**：agent PAT 现在 FK 到 agent service-account 行而非 owner，所以"列我的 PAT"（`/auth/tokens`，`auth_tokens.go:63`）不再混入 agent-run token——human 列表干净，且 owner 离职不再 CASCADE 掉 agent token（缺陷 2 自然消解，因为 agent principal 的存活只系于 agent 行，不系于 owner）。

### 接口契约

option B **不新增 REST 路由**（audit 确认 `/agents/...` 全是 CRUD/marketplace/plugin，无 principal 路由，也不需要）。改动全在既有 service/handler 的鉴权语义 + daemon 内部 CLI 调用的实际权限。对外可观察的契约变化：

```
agent 在 run 内经 BRAINROT_TOKEN 调用：
  POST /api/v1/tasks/{id}/messages            发消息   → 201（role=agent，author_agent_id=自己）
  （审批保护工具触发）→ Approval.Create        → 正常落 pending
  POST /api/v1/approvals/{id}/decide          自批     → 403 "agent principals cannot decide approvals"
  POST /api/v1/workspaces/{id}/members        加成员   → 403（role=agent 不在 allowed）
  PATCH /api/v1/workspaces/{id}               改 ws    → 403
  POST /api/v1/auth/tokens                    铸 PAT   → 403（既有 IsAuthViaPAT 断路器，PAT 不能铸 PAT）
  POST /api/v1/workspaces/{id}/install-tokens 签 token → 403
```

## 鉴权

| 操作 | owner | editor | **agent** | viewer | 非成员 |
|---|---|---|---|---|---|
| 写消息 `POST /tasks/{id}/messages` | 201 | 201 | **201** | 403 | 404 |
| 读历史 / artifact | 200 | 200 | **200** | 200 | 404 |
| 触发审批保护工具（→ Approval.Create） | n/a | n/a | **✓** | n/a | n/a |
| decide 审批 `POST /approvals/{id}/decide` | 200 | 200 | **403** | 403 | 404 |
| 加成员 / PATCH ws / 签 install token | 200 | 403 | **403** | 403 | 404 |
| 铸 PAT `POST /auth/tokens` | 200(session) | 403(PAT) | **403** | 403 | 401 |

状态码语义对齐仓库现状：

- **403 vs 404**：`requireRole` 失败统一回 `ErrForbidden`→403（`workspace.go:84-95`，现状不为非成员单独 404）；agent 撞写权之外的接口走同一条 403 路径。**保持既有约定。**
- **agent decide 的 403**：双层（角色不在 allowed + `ErrAgentCannotDecide` 断路器）都映射 403，body `text/plain`（仓库错误体不是 JSON envelope）。
- **401**：未登录由 `middleware.RequireSession`（`middleware/auth.go:42-44`）在路由层拦截；agent PAT 永不为空走这里——除非 mint 失败（`BrainrotToken=""`），那时 agent 的 CLI 调用确实 401，与 option A 行为一致。
- **agent PAT 仍是 PAT**：`IsAuthViaPAT(ctx)` 对 agent 调用返回 true，所以"PAT 不能铸 PAT"（`auth_tokens.go:28`）这条既有断路器对 agent 同样生效——零额外代码即堵住缺陷 3 的"自铸 PAT"子项。

## PAT-vs-session-vs-agent 三态区分

option A 把三者坍缩到同一 `service.User`。option B 后：

| 维度 | human session | human PAT | **agent PAT** |
|---|---|---|---|
| `service.User.ID` | human user_id | human user_id | **agent principal id** |
| `app_user.kind` | human | human | **agent** |
| `IsAuthViaPAT(ctx)` | false | true | **true** |
| `IsAgentPrincipal(user.ID)` | false | false | **true** |
| 工作区角色 | owner/editor/viewer | 同 human | **agent** |

`IsAuthViaPAT` 区分"凭证类型"，`IsAgentPrincipal` 区分"主体种类"——二者正交，断路器用后者（principal-kind），因为安全语义是"agent 不能 decide"，与凭证是不是 PAT 无关。

## 迁移分期（option A 持续可用直到 option B 落地）

option A **全程不下线**，灰度切换：

1. **阶段 0（schema-only，可单独 merge）**：跑 `000021` 回填存量 agent 的 service-account + 角色行。此时 `ClaimTasks` 仍对 owner 铸 PAT——agent 行存在但未被用，行为零变化。验证回填正确（每个 agent 一行 `app_user(kind='agent')` + 一行 `workspace_member(role='agent')`）。
2. **阶段 1（Agent.Create 同步建 principal）**：新建/删 agent 时同事务维护 principal 行。此后 schema 自洽，不依赖回填。
3. **阶段 2（切 mint site）**：`ClaimTasks` 从 `runtimeOwnerID` 切到 `r.AgentID`。**这一步是 option A→B 的真正切换。** 灰度可用环境变量 `BRAINROT_AGENT_IDENTITY_MODE=b`（默认 `a`）控制，验证一批 run 后翻默认。
4. **阶段 3（落 RBAC 收紧 + 断路器）**：放行 `RoleAgent` 写消息/调工具；`Approval.Decide` 加 `ErrAgentCannotDecide`；其余 `requireRole` 因白名单天然拒 agent。
5. **阶段 4（清理）**：删 `BRAINROT_AGENT_IDENTITY_MODE` 开关与 option A 的 owner-mint 分支；改 `ClaimedTask.BrainrotToken` doc-comment。

> 分期间不变量：`BrainrotToken` 线格式、daemon 注入逻辑（`claude.go:197-199`）全程不动；切换纯发生在服务端 mint 的 principal 上。

## 触发条件

gap doc 列出的触发条件——任一成立即应推进阶段 2-4（在此之前阶段 0-1 可提前 merge 作为 no-op 基建）：

- **第 2 个真实用户加入任一工作区**：owner 离职级联 401（缺陷 2）与"agent=owner 全权"（缺陷 3）从理论变现实风险。
- **marketplace 第三方 plugin 落地**：第三方代码跑在 agent 上下文里，prompt-injection→工作区接管（缺陷 3）不可接受。
- **生产数据 / PII / 外部 API key 进入工作区**：审批自批（缺陷 4）让人类审批门失效，合规上不可接受。

## 测试覆盖（`internal/service/agent_identity_test.go` + handler 级 e2e）

| Case | 场景 | 期望 |
|---|---|---|
| A | `000021` 回填后，每个 agent 有 1 行 `app_user(kind='agent', id==agent.id)` | principal 存在且 id 对齐 |
| B | 回填后每个 agent 有 1 行 `workspace_member(role='agent')` | 角色行存在 |
| C | `Agent.Create` 新建 agent | 同事务出 principal + 角色行 |
| D | `ClaimTasks`（mode=b）铸的 PAT | `auth_token.user_id == agent.id`，非 owner user_id |
| E | agent PAT 调 `POST /tasks/{id}/messages` | 201，消息 `author_agent_id` 落自己 |
| F | agent PAT 调 `POST /approvals/{id}/decide` | 403 `agent principals cannot decide approvals` |
| G | 误把某 agent 角色改成 editor 后再 decide | 仍 403（`ErrAgentCannotDecide` 断路器兜底） |
| H | agent PAT 调 `POST /workspaces/{id}/members` | 403（role=agent 不在 allowed） |
| I | agent PAT 调 `POST /auth/tokens` | 403（`IsAuthViaPAT` 既有断路器） |
| J | human session 调上述全部 owner 接口 | 不退化（owner 200，editor/viewer 403 如旧） |
| K | 删除 owner（`app_user` CASCADE） | agent principal + 其 PAT **不受影响**（缺陷 2 修复） |
| L | mode=a（默认）下 `ClaimTasks` | 仍对 owner 铸 PAT，行为与 option A 一致 |
| M | `IsAuthViaPAT` 对 agent PAT | true；`IsAgentPrincipal` 对 agent principal | true |

用真 postgres（沿用 `test/e2e` 风格 + sqlc generated），不 mock。本机注意：不传 `-race`（无 gcc）；migrate file URL 用 `file:D:/.../migrations` 不透明形式。

## 范围边界

不在本次：

- **独立 `agent_principal` 表方案**：D1 选 `app_user.kind` + `agent.id==app_user.id`。若产品要求 agent principal 与 app_user 物理隔离，另立子问题（成本：`CreatePAT`/`ValidatePAT`/`message` FK 全改）。
- **agent archive 的 principal 处理**：archive agent（`agent.archived=true`）**不删** principal 行——archive 是可逆的，删 principal 会丢历史 PAT 的 `last_used_at` 审计。只有**硬删 agent**才 CASCADE 删 principal。本 spec 只覆盖回填 + Create；archive/硬删的 principal 生命周期联动放阶段 1 的子任务。
- **跨工作区 agent**：当前 `agent` 一行只属一个 `workspace_id`（`000003:30`），principal 也只入一个工作区。多工作区 agent 不在本仓库模型内。
- **role='agent' 的成员可见性**：成员管理 UI 是否列出 agent 行由前端决定；后端给 `idx_app_user_human` 部分索引方便 human-only 查询，但不强制隐藏。前端契约另议。
- **撤销 in-flight run 的旧 owner PAT**：阶段 2 切换后已发出的、用 owner PAT 的 run 自然过期（2h TTL），不主动 revoke。
- **events bus actor 字段重构**：审计维度靠 principal id + kind 即可；不为本 spec 重构 `internal/events` 的事件 schema。
- **前端契约之外的 DTO 改名**：`dbgen.AppUser` 仅**新增** `kind`，`service.User` 不暴露 kind（除非前端需要）；`ClaimedTask.BrainrotToken` 仅改 doc-comment，线字段名/语义不变。

## 验收

- 新迁移 `000021_agent_principal.{up,down}.sql` 成对存在，`./scripts/migrate.sh up` 后 `dbgen.AppUser` 含 `Kind`，`workspace_member` CHECK 含 `'agent'`，`sqlc generate` 无手改 `pkg/db/generated/`。
- 回填后每个存量 agent 有 1 行 `app_user(kind='agent', id==agent.id)` + 1 行 `workspace_member(role='agent')`（Case A/B）。
- `Agent.Create` 同事务建 principal + 角色行（Case C）。
- `ClaimTasks`（mode=b）对 **agent 自己**（`r.AgentID`）铸 PAT，`auth_token.user_id` 非 owner（Case D）；`BrainrotToken` 线格式与 daemon 注入（`claude.go:197-199`）不变。
- agent PAT：能写消息（201，`author_agent_id` 落自己）、能触发审批保护工具；**不能** decide（403，双层断路器，Case E/F/G）、不能加成员 / 改 ws / 铸 PAT / 签 install token（403，Case H/I）。
- 删 owner 不再级联废掉 agent token（Case K）。
- human session/PAT 全部既有路径不退化（Case J）；mode=a 默认仍是 option A（Case L）。
- 测试表 A–M 全部通过；`go test -short ./...` 不退化。
- 提交信息点名新迁移，提醒拉分支者先 `./scripts/migrate.sh up`；按 backend/CLAUDE.md 在 commit 前跑 code-reviewer agent。

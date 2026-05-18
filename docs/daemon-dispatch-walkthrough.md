# Brainrot Daemon 派单流程详解

本文从 install token 开始，逐步讲清楚 brainrot 后端如何把一条 @mention 消息派给指定的 daemon 执行。

---

## 1. 系统角色

| 角色 | 说明 |
|---|---|
| **浏览器** | 用户操作的地方（下单方） |
| **后端 server** (`cmd/server/`) | 调度中心，存数据、收 HTTP/WS、不执行 agent |
| **daemon** (`cmd/daemon/`) | 独立进程，跑在用户/服务器机器上，真正执行 AI agent |
| **agent_task_queue 表** | 订单池，所有待派 / 在跑的 run 都挂这里 |
| **runtime** | 一台注册过的 daemon 机器，对应 DB `agent_runtime` 的一行 |

**核心架构**：后端只调度，daemon 才干活。算力在 daemon 那台机器上。

---

## 2. Install Token vs Runtime Secret

### Install Token = 一次性入职邀请码

- Owner 在 UI 签发，明文只显示一次
- **绑 workspace**：token 行记录 `workspace_id`
- **一次性**：`ConsumeInstallToken` SQL 原子地把 `consumed_at` 置位
- **有时效**：`expires_at > now()`，最长 24h
- DB 只存 `sha256(token)`，明文泄漏 DB 也换不出 bearer
- `bri_` 前缀方便日志/密钥扫描器识别

### Runtime Secret = 长期工卡

- daemon 第一次 `Register` 成功后由后端发放
- DB 存 `bcrypt` hash，明文只在响应时给 daemon 一次
- daemon 把 `(runtime_id, runtime_secret)` 存到本地配置，永久使用

### 它们的关系

**install_token 用来换 runtime_secret，换完就扔。** 两者从不共存：

```
[一次性]
install_token  ─Register─→  (runtime_id, runtime_secret)
                                  ↓
                            存 daemon 本地
                                  ↓
[从此每次请求]
HTTP Header:
  X-Runtime-Id:  <runtime_id>     ← 用户名
  Authorization: Bearer <secret>   ← 密码
```

类比：runtime_id 是用户名，runtime_secret 是密码。

### 为啥要分两张票

1. **runtime_secret 是永久凭证**，不能让 Owner 在 UI 里看到明文（会进截图/聊天记录）
2. **install_token 短命又一次性**，泄漏风险低
3. **审计**：`created_by` + `consumed_runtime_id` 记录"谁授权了哪台机器加入"

### 为啥必须 Owner 才能签发

签发 install token = 在 workspace 里**新增一台执行节点**。这台机器接入后能：

- 接收 @mention 跑 AI agent
- 写消息、产 artifact
- 执行工具调用（命令、文件操作）

等同于"邀请新成员"级别的工作区结构变更。`internal/service/runtime.go:45-48` 的 owner 检查：

```go
if s.ws != nil {
    if err := s.ws.requireRole(ctx, wsID, caller, RoleOwner); err != nil {
```

E2E 报告里 Bug 2：测试 harness 没 wire `.WithWorkspace()` 导致 RBAC **静默跳过**，Editor 居然能签发 token。这暴露的是整条 RBAC 路径没接上，比单点判断错误更隐蔽。

---

## 3. Daemon 注册：在干啥

### 注册做两件事（一个事务）

参考 `internal/service/runtime.go:69-108`：

1. **`ConsumeInstallToken`**：把 install token 标记已用
2. **生成 runtime_secret + 插 `agent_runtime` 行**：记录 host/os/arch/name + bcrypt hash，返回 `(runtime_id, plaintext_secret)` 给 daemon

### 之后的认证

`internal/handler/middleware/runtime_auth.go` 挂在所有 `/api/daemon/*` 前：

```
1. 解析 X-Runtime-Id
2. 拿 Authorization Bearer secret
3. VerifySecret(id, secret) → bcrypt 比对
4. 查 runtime 行拿 workspace_id
5. RuntimeIdentity{ID, WorkspaceID} 注入 context
```

**为啥要两个字段（id + secret）而不只用 secret**：光给 secret，后端得遍历所有行 bcrypt 比对（bcrypt 故意慢）。有了 id，主键定位 + 一次 bcrypt。

---

## 4. 绑定关系：不是 workspace 对 daemon 一对一

```
workspace ─┬─ agent A (runtime_id = R1)   ──→  daemon R1
           ├─ agent B (runtime_id = R1)   ──→  daemon R1
           ├─ agent C (runtime_id = R2)   ──→  daemon R2
           └─ agent D (runtime_id = R3)   ──→  daemon R3
```

- 一个 workspace 可挂**多台** daemon（每台一张 install token）
- 每台 daemon 可承载**多个** agent
- 每个 agent **只能选一台** daemon（`agent.runtime_id` 列）

**绑定粒度在 agent，不在 workspace**。这给了：

- agent 可以依赖特定机器的工具链 / 仓库 checkout / MCP server
- 会话连续性（`agent_task_queue.session_id` 是本地状态）
- 用户能确定地知道某 agent 跑在哪台机器上

代价：那台 daemon 挂了，绑在它身上的 agent 全停摆。`SweepStaleRuns` 把 offline 期间的 claimed/running run 标 `failed` with `error='runtime_offline'`。

---

## 5. "同一个 runtime 多个进程实例"

**runtime** 是逻辑身份（DB 一行），**进程**是物理化身。正常 1:1，但短暂多实例的现实场景：

1. **重启窗口**：`systemctl restart` 期间新旧进程并存
2. **误启两次**：用户手抖在两个 terminal 启动
3. **k8s 滚动更新**：老 pod 健康检查超时但还活着，新 pod 已起
4. **测试 harness 重启**：`RestartDaemon` 用原配置起新进程

两个进程读同一份 `~/.brainrot/daemon.yaml`，用同样的 `(runtime_id, runtime_secret)`，并发调 `/claim`。这就是为啥派单要靠原子 SQL，不能依赖 WS 直接派活。

---

## 6. 派单的核心数据流

### 关键 SQL 1：入队（`queue.sql:1-6`）

```sql
INSERT INTO agent_task_queue
  (workspace_id, task_card_id, agent_id, runtime_id,
   trigger_message_id, agent_snapshot, session_id)
```

`runtime_id` 在 INSERT 那一刻从 agent 表复制过来 —— **谁干在入队时就钉死了**。

`agent_snapshot` 是 agent 表当时配置的序列化 —— 在飞的 run 不受配置编辑影响。

### 关键 SQL 2：claim（`queue.sql:8-20`）

```sql
WITH picked AS (
  SELECT atq.id FROM agent_task_queue atq
   WHERE atq.runtime_id = $1 AND atq.status = 'pending'
   ORDER BY atq.created_at
   LIMIT $2
   FOR UPDATE SKIP LOCKED
)
UPDATE agent_task_queue q
   SET status = 'claimed', claimed_at = now()
  FROM picked WHERE q.id = picked.id
RETURNING q.*;
```

`FOR UPDATE SKIP LOCKED` 让并发 claim 不会派同一行：被锁的行其他事务直接跳过，不等。

### Claim 含义

英文 "claim" = "认领"。pending run 像外卖订单挂在池里，daemon 像外卖员，claim 就是点"接单"按钮的那一下。

### Run 状态机

```
pending  ──claim──→  claimed  ──started──→  running  ──┬→ done
                                              │        └→ failed
                                              ↓
                                       awaiting_approval
                                              ↓
                                            running
```

---

## 7. WS 的真实角色：门铃

`internal/daemonws/notifier.go`：

```go
func (n Notifier) Wakeup(runtimeID uuid.UUID) {
    n.Hub.Send(runtimeID, map[string]any{"type": "task_available", ...})
}
```

**WS 消息里没有 run_id、没有 agent、没有任何业务数据**。就一个"叮"。

**为啥这么设计**：WS 不可靠（断线、丢消息、重复）。如果 WS 塞业务数据，丢一条就丢一个任务。让 WS 只触发"去 claim"，可靠性转嫁给 Postgres 事务。

daemon 这边 (`internal/daemon/wakeup.go`)：

```go
case "task_available":
    d.tryClaim(ctx)
```

收到叮就反过来 POST `/claim`。

### 兜底：轮询

`internal/daemon/poll.go` 还有个 ticker，每隔 `PollInterval` 主动调一次 `tryClaim`。防 WS 断线、刚启动还没接 WS、wakeup 竞态丢消息。

---

## 8. 真正的派单数据：Claim 的响应

`pkg/protocol/tasks.go`：

```go
type ClaimedTask struct {
    RunID         uuid.UUID
    TaskCardID    uuid.UUID
    WorkspaceID   uuid.UUID
    AgentSnapshot AgentSnapshot     // ← 关键
    TriggerText   string
    History       []HistoryMessage
    SessionID     string             // 续 Claude 会话
    WorkdirHint   string
}

type AgentSnapshot struct {
    ID, Handle, Name, Model string
    Instructions string
    CustomEnv    map[string]string
    CustomArgs   []string
    MCPConfig    map[string]any
}
```

daemon **本地不缓存 agent 配置**，每次 claim 时后端把完整快照打包发过来。daemon 只是无状态执行器。

---

## 9. 完整时序图

```
浏览器          后端                  agent_task_queue 表       R2 daemon
  │              │                          │                      │
  │  发消息       │                          │                      │
  ├─────────────→│                          │                      │
  │              │ 查 agent → runtime_id=R2 │                      │
  │              │                          │                      │
  │              │ INSERT run_77            │                      │
  │              ├─────────────────────────→│                      │
  │              │                  [run_77, R2, pending]          │
  │              │                          │                      │
  │              │ Notifier.Wakeup(R2)      │                      │
  │              ├──────WS "task_available"────────────────────────→│
  │              │                          │                      │
  │              │                          │       tryClaim       │
  │              │←─────POST /claim (X-Runtime-Id: R2)──────────────│
  │              │                          │                      │
  │              │ SQL: SELECT...           │                      │
  │              │  WHERE runtime_id=R2     │                      │
  │              │  FOR UPDATE SKIP LOCKED  │                      │
  │              ├─────────────────────────→│                      │
  │              │                 [锁住 run_77，改 claimed]        │
  │              │                          │                      │
  │              │ 打包 ClaimedTask         │                      │
  │              ├──返回 {run_77, agent_snapshot, trigger, ...}────→│
  │              │                          │                      │
  │              │                          │           准备 workdir
  │              │                          │           起 Claude 进程
  │              │                          │                      │
  │              │←──POST /runs/run_77/messages (流式)─────────────│
  │←─WS event────│                                                 │
  │              │                          │                      │
  │              │←──POST /runs/run_77/complete (status=done)──────│
  │              │                  [run_77 → done]                 │
  │←─WS event────│                                                 │
```

---

## 10. 三条核心设计原则

1. **派单粒度在 agent，不在 daemon**
   每个 agent 创建时绑 `runtime_id`，入队时复制到 run 行。"谁干"在入队那一刻就确定。

2. **WS 是门铃，HTTP 是派单**
   WS 只触发 daemon 去 claim，业务数据走 HTTP + SQL 事务，保证可靠。

3. **claim 是一条原子 SQL**
   `UPDATE...WHERE status=pending FOR UPDATE SKIP LOCKED`，无论几个进程并发抢，每个 run 只派一次。

---

## 11. 异常分支

| 场景 | 行为 |
|---|---|
| 目标 daemon 离线 | WS 拨不上，Wakeup 找不到连接，run 留在 pending；daemon 重连后自己 claim（`TestE2E_DaemonOfflineThenDrain`） |
| daemon 满负载 | `tryClaim` 信号量满，return，run 留在 pending，等本机有槽位时下次 poll/wakeup 再抢 |
| 同 runtime 多进程 | `FOR UPDATE SKIP LOCKED` 保证每个 run 只被一个进程 claim |
| 前一个 run 占着同一张 card | 第二条消息排队，前一个 done 时自动提升（`TestE2E_QueueAutoPromoteOnDone`） |
| run 跑挂了 | daemon 报 `Complete(status=failed, error=...)`，DB 记录错误（`TestE2E_RunFailure`） |
| daemon 中途断电 | `SweepStaleRuns` 把卡在 claimed/running 的 run 标 `failed` with `error='runtime_offline'` |

---

## 关键文件索引

| 关注点 | 文件 |
|---|---|
| Install token 生成 / hash | `internal/auth/install_token.go` |
| Install token SQL | `pkg/db/queries/install_tokens.sql` |
| 签发 + 注册 service | `internal/service/runtime.go` |
| Runtime 认证中间件 | `internal/handler/middleware/runtime_auth.go` |
| Daemon WS 接入 | `internal/handler/daemon_ws.go` |
| WS 推送 | `internal/daemonws/notifier.go` |
| 队列 SQL（含 claim） | `pkg/db/queries/queue.sql` |
| Claim 响应结构 | `pkg/protocol/tasks.go` |
| Daemon HTTP 客户端 | `internal/daemon/client.go` |
| Daemon WS 收门铃 | `internal/daemon/wakeup.go` |
| Daemon 轮询兜底 | `internal/daemon/poll.go` |

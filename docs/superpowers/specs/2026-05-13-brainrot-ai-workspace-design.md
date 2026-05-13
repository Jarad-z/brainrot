# Brainrot — AI Workspace 设计文档

> **状态**：草案（待用户审阅）
> **日期**：2026-05-13
> **范围**：v1 后端 + daemon（不含前端）
> **技术栈**：Go 1.22+ / Chi / sqlc / pgx/v5 / gorilla/websocket / PostgreSQL 17
> **参考**：`docs/backend&daemon_design-reference.md`、`docs/daemon_and_agent_spawn_design-reference.md`、`docs/database_schema_design-reference.md`（multica 真实蓝图，本设计借鉴其架构模式但简化模型）

---

## 0. 产品定位

Brainrot 是一个**轻量 AI workspace 平台**：

- 用户在 **workspace** 协作，里面有多个 **project**
- 每个 project 有若干**并行任务卡（task card）**，无依赖、无顺序
- 任务卡 = `{标题、对话流、状态(open/done) + busy 标记}`，**无主 agent**
- 用户在对话框 `@<agent_handle>` 召唤 agent 回复
- project 级共享**素材池（asset）**和**产出池（artifact）**
- 用户在 workspace 自定义 **agent**（名字/提示词/模型/MCP）
- 每台用户机器跑一个 Go **daemon**，注册为 `agent_runtime`，spawn `claude` CLI 子进程跑任务
- agent 输出**流式**入库 + WebSocket 实时推浏览器
- agent 在 workdir 写出的文件**自动入产出池（标 auto，可剔除）**
- 单个 daemon **并发 spawn 多个 claude 子进程**（默认上限 4）

明确不做的：issue / autopilot / chat_session 这些 multica 概念，全部去掉。

---

## 1. 顶层架构

```
┌──────────────────────────────────────────────────────────────────┐
│                        Browser (前端,不在本期范围)                │
└──────────────────────────────────────────────────────────────────┘
        ▲                                              ▲
        │ HTTPS REST                                   │ WSS /ws
        │ (login, CRUD)                                │ (实时事件订阅)
        ▼                                              │
┌──────────────────────────────────────────────────────────────────┐
│                      Server (Go: brainrot-server)                 │
│                                                                   │
│  cmd/server/main.go                                               │
│    │                                                              │
│    ├── internal/handler (HTTP)        /api/v1/*                   │
│    │     auth · workspace · project · task · message · agent      │
│    │     asset · artifact · approval · daemon (register/.../ws)   │
│    │                                                              │
│    ├── internal/service (业务层)                                  │
│    │     WorkspaceSvc / ProjectSvc / TaskSvc / MessageSvc         │
│    │     AgentSvc / RuntimeSvc / AssetSvc / ArtifactSvc           │
│    │     ApprovalSvc / Sweeper                                    │
│    │                                                              │
│    ├── internal/realtime (浏览器 WS Hub)                          │
│    │     rooms[scope]={clients}; BroadcastToScope                 │
│    │                                                              │
│    ├── internal/daemonws (daemon WS Hub — 唤醒 + 取消 + 审批回传) │
│    │     clients map; NotifyTaskAvailable(runtimeID)              │
│    │                                                              │
│    ├── internal/events (内存 Bus, 进程内 pubsub)                  │
│    │     TaskCreated · MessageAppended · RunCompleted             │
│    │     AssetAdded · ApprovalRequested · ApprovalDecided · ...   │
│    │                                                              │
│    ├── internal/blob (BlobStore interface)                        │
│    │     impl: localfs (默认) · s3 (phase 2)                      │
│    │                                                              │
│    └── pkg/db (sqlc generated) → PostgreSQL                       │
└──────────────────────────────────────────────────────────────────┘
        ▲                                              ▲
        │ HTTPS REST                                   │ WSS
        │ (register/claim/messages/complete            │ /api/daemon/ws
        │  /approvals/artifacts)                       │ (任务唤醒+取消+审批)
        ▼                                              │
┌──────────────────────────────────────────────────────────────────┐
│                      Daemon (Go: brainrot-daemon)                 │
│                                                                   │
│   loop:  pollLoop (3s) ─┐                                         │
│                          │                                        │
│   ws  :  wakeupLoop ────┤   两个触发源都进同一个 tryClaim         │
│                          │                                        │
│                          ▼                                        │
│                    claimNextTask() → handleTask(task) [goroutine] │
│                                            │                      │
│                                            │  semaphore(N=4)      │
│                                            ▼                      │
│                              ┌────────────────────────────┐       │
│                              │ runTask(ctx, task):        │       │
│                              │  1. prepare workdir         │       │
│                              │  2. agent.Backend("claude") │       │
│                              │  3. exec claude CLI         │       │
│                              │  4. stream stdout → POST    │       │
│                              │     (含 permission 中断)    │       │
│                              │  5. complete / fail         │       │
│                              │  6. scan workdir → upload   │       │
│                              │     new files as artifact   │       │
│                              └────────────────────────────┘       │
│                                                                   │
│   heartbeatLoop (15s): POST /api/daemon/heartbeat                 │
└───────────────────────────────────────────────────────────────────┘
```

**两条 WebSocket 完全独立**：
- `/ws` → 浏览器订阅 scope（workspace/project/task），收 UI 事件
- `/api/daemon/ws` → daemon 收任务唤醒、取消通知、审批决策回传；HTTP 心跳兜底

**业务事件经 `events.Bus` 同步分发**，listener 决定推给哪条通道。

---

## 2. 目录结构

```
brainrot/
├── cmd/
│   ├── server/                       # brainrot-server 二进制
│   │   ├── main.go                   # 入口 + 优雅关闭
│   │   ├── router.go                 # Chi 路由 + 依赖注入装配
│   │   └── listeners.go              # events.Bus → realtime/daemonws 桥接
│   │
│   └── daemon/                       # brainrot-daemon 二进制
│       └── main.go                   # 入口 + 加载 config + 启动循环
│
├── internal/
│   ├── handler/                      # HTTP/WS handler (controller 层)
│   │   ├── auth.go
│   │   ├── workspace.go
│   │   ├── project.go
│   │   ├── task.go
│   │   ├── message.go
│   │   ├── agent.go
│   │   ├── asset.go
│   │   ├── artifact.go
│   │   ├── approval.go
│   │   ├── daemon.go                 # /api/daemon/* — register/claim/messages/...
│   │   ├── daemon_ws.go              # WS 升级 + runtime 鉴权
│   │   ├── browser_ws.go             # 浏览器 /ws 升级 + session 鉴权
│   │   └── middleware/               # auth / logging / recover / cors / rbac
│   │
│   ├── service/                      # 业务层 (无 HTTP/WS 依赖)
│   │   ├── workspace.go
│   │   ├── project.go
│   │   ├── task.go                   # 状态机 + busy 计算
│   │   ├── message.go                # @mention 解析 + 触发 enqueue
│   │   ├── agent.go                  # 含危险参数白/黑名单校验
│   │   ├── runtime.go                # agent_runtime 注册/心跳/revoke
│   │   ├── asset.go
│   │   ├── artifact.go
│   │   ├── approval.go               # 审批中断状态机
│   │   └── sweeper.go                # 心跳超时 / stale-run / approval timeout 清扫
│   │
│   ├── realtime/                     # 浏览器 WS (Server → Browser)
│   │   ├── hub.go                    # Hub + 房间订阅
│   │   ├── client.go                 # readPump/writePump
│   │   ├── broadcaster.go            # interface (方便测试 mock)
│   │   └── scopes.go                 # Workspace / Project / Task scope
│   │
│   ├── daemonws/                     # daemon WS (Server ↔ Daemon)
│   │   ├── hub.go                    # Hub + clients map (by runtime_id)
│   │   ├── client.go                 # readPump/writePump
│   │   └── notifier.go               # NotifyTaskAvailable / Cancel / ApprovalDecided
│   │
│   ├── events/                       # 内存 pubsub bus
│   │   ├── bus.go                    # Subscribe/Publish
│   │   └── types.go                  # 所有事件类型
│   │
│   ├── blob/                         # 文件存储抽象
│   │   ├── store.go                  # type BlobStore interface
│   │   ├── localfs.go                # 默认实现 (~/.brainrot/blobs/)
│   │   └── s3.go                     # 占位 (phase 2)
│   │
│   ├── auth/
│   │   ├── session.go                # 浏览器会话
│   │   ├── runtime_token.go          # daemon runtime secret 校验
│   │   └── install_token.go          # 一次性注册 token
│   │
│   └── daemon/                       # daemon 进程私有代码
│       ├── daemon.go                 # 主循环编排
│       ├── config.go                 # ~/.brainrot/daemon.yaml 解析
│       ├── register.go               # 首次启动: install_token → runtime_id+secret
│       ├── wakeup.go                 # WS 拨号 + 收唤醒/取消/审批决策
│       ├── poll.go                   # pollLoop + tryClaim
│       ├── heartbeat.go              # 15s 心跳
│       ├── runner.go                 # handleTask / runTask
│       ├── client.go                 # HTTP client (上报 messages/approvals/complete)
│       ├── workdir.go                # workdir 准备 + GC + 扫产出
│       ├── deadletter.go             # 失败上报本地持久化 + replay
│       └── backend/                  # agent backend interface
│           ├── backend.go            # type Backend interface
│           └── claude/               # claude CLI 实现
│               ├── claude.go         # exec.CommandContext + stream parse
│               └── stream.go         # stdout JSON 行解析 (含 permission_request)
│
├── pkg/
│   ├── protocol/                     # WS/HTTP 共享协议 (无 internal 依赖)
│   │   ├── envelope.go               # Message envelope
│   │   ├── events.go                 # 事件类型常量
│   │   └── tasks.go                  # Task / Message / Approval DTO
│   │
│   └── db/
│       ├── queries/                  # *.sql 源文件
│       ├── generated/                # sqlc 输出
│       └── schema/                   # 整库 dump (给 IDE 看)
│
├── migrations/                       # golang-migrate 格式
│   ├── 001_init.up.sql
│   ├── 001_init.down.sql
│   └── ...
│
├── configs/
│   ├── server.example.yaml
│   └── daemon.example.yaml
│
├── scripts/
│   ├── db-up.sh
│   └── sqlc-gen.sh
│
├── test/
│   └── e2e/                          # 端到端"剧本"测试
│
├── docs/
│   ├── backend&daemon_design-reference.md
│   ├── daemon_and_agent_spawn_design-reference.md
│   ├── database_schema_design-reference.md
│   └── superpowers/specs/
│       └── 2026-05-13-brainrot-ai-workspace-design.md   # 本文件
│
├── docker-compose.yml                # postgres
├── sqlc.yaml
├── go.mod
└── README.md
```

**关键边界**：
- `cmd/server` 和 `cmd/daemon` 两个独立二进制，**共享 `internal/` 和 `pkg/`**
- `internal/handler` **薄**（HTTP/WS 适配），业务逻辑全在 `internal/service`
- `internal/daemon/backend/` 用 interface 抽象，v1 只有 claude 实现，预留扩展位
- `pkg/protocol` 不依赖任何 `internal/*`，避免循环

---

## 3. 数据库 Schema

PostgreSQL 17，所有变更通过 `migrations/*.up.sql` 演进。

### 3.1 用户与协作层

```sql
CREATE TABLE app_user (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email           TEXT NOT NULL UNIQUE,
    name            TEXT NOT NULL,
    avatar_url      TEXT,
    password_hash   TEXT NOT NULL,                  -- bcrypt
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE workspace (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name            TEXT NOT NULL,
    slug            TEXT NOT NULL UNIQUE,
    owner_id        UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE workspace_member (
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    user_id         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    role            TEXT NOT NULL CHECK (role IN ('owner','editor','viewer')),
    joined_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace_id, user_id)
);

CREATE INDEX idx_workspace_member_user ON workspace_member(user_id);
```

**RBAC 规则**（在 service 层强制）：
- `owner`：全权（含删 workspace、增删 member、改 role）
- `editor`：CRUD project/task/message/agent/asset；不能改 workspace 元数据 / member
- `viewer`：**只读**——不能发消息、不能建任务卡、不能调任何写接口

### 3.2 Agent 双层模型

```sql
-- 执行层: 一台 daemon = 一个 runtime
CREATE TABLE agent_runtime (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    name            TEXT NOT NULL,                  -- 用户标签 "我的 Mac"
    host            TEXT,                           -- daemon 自报
    os              TEXT,                           -- darwin/linux/windows
    arch            TEXT,                           -- arm64/amd64
    secret_hash     TEXT NOT NULL,                  -- bcrypt(runtime_secret)
    capacity        INT NOT NULL DEFAULT 4,
    revoked         BOOLEAN NOT NULL DEFAULT false, -- 用户主动吊销
    online          BOOLEAN NOT NULL DEFAULT false,
    last_heartbeat  TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_runtime_workspace ON agent_runtime(workspace_id);
CREATE INDEX idx_runtime_online ON agent_runtime(workspace_id, online) WHERE online = true;

-- 一次性 install token
CREATE TABLE install_token (
    token_hash      TEXT PRIMARY KEY,               -- sha256(token)
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    created_by      UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    expires_at      TIMESTAMPTZ NOT NULL,
    consumed_at     TIMESTAMPTZ,
    consumed_runtime_id UUID REFERENCES agent_runtime(id) ON DELETE SET NULL
);

-- 人格层: agent 配置
CREATE TABLE agent (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    runtime_id      UUID NOT NULL REFERENCES agent_runtime(id) ON DELETE RESTRICT,

    handle          TEXT NOT NULL,                  -- @脚本; workspace 内唯一
    name            TEXT NOT NULL,
    avatar_url      TEXT,
    description     TEXT NOT NULL DEFAULT '',
    instructions    TEXT NOT NULL DEFAULT '',       -- 系统提示词

    backend_type    TEXT NOT NULL DEFAULT 'claude'
                        CHECK (backend_type IN ('claude')),
    model           TEXT,
    custom_env      JSONB NOT NULL DEFAULT '{}',
    custom_args     JSONB NOT NULL DEFAULT '[]',
    mcp_config      JSONB NOT NULL DEFAULT '{}',

    archived        BOOLEAN NOT NULL DEFAULT false,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, handle)
);

CREATE INDEX idx_agent_workspace ON agent(workspace_id) WHERE archived = false;
```

**handle 规则**：
- 只允许字母/数字/中文/下划线/连字符，长度 1–32
- 大小写规范化（统一 case-fold 比较）
- workspace 内唯一（`UNIQUE (workspace_id, handle)`）
- 修改 handle 允许，旧消息里的 mention 不联动改（历史快照）
- 软删（`archived=true`）时立即把 handle 改写为 `_archived_<id>`，释放原 handle

**危险参数校验**（service 层 `CreateAgent`/`UpdateAgent`）：
- v1 黑名单拒绝：`--dangerously-skip-permissions` 等强制权限 flag
- `custom_env` 白名单：只允许 `ANTHROPIC_*`、`MCP_*`、`CLAUDE_*` 前缀；禁 `PATH`、`HOME`、`USER`、`LD_PRELOAD` 等

### 3.3 Project / Task / Message

```sql
CREATE TABLE project (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    name            TEXT NOT NULL,
    description     TEXT NOT NULL DEFAULT '',
    archived        BOOLEAN NOT NULL DEFAULT false,
    created_by      UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_project_workspace ON project(workspace_id) WHERE archived = false;

-- 任务卡: open/done 两态; busy 由 agent_task_queue 实时计算
CREATE TABLE task_card (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id      UUID NOT NULL REFERENCES project(id) ON DELETE CASCADE,
    title           TEXT NOT NULL,
    summary         TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'open'
                        CHECK (status IN ('open','done')),
    sort_order      DOUBLE PRECISION NOT NULL DEFAULT 0,
    created_by      UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    done_at         TIMESTAMPTZ
);

CREATE INDEX idx_task_project ON task_card(project_id, sort_order);
CREATE INDEX idx_task_status ON task_card(project_id, status);

-- 对话流消息
CREATE TABLE message (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    task_card_id    UUID NOT NULL REFERENCES task_card(id) ON DELETE CASCADE,
    role            TEXT NOT NULL CHECK (role IN ('user','agent','system')),
    author_user_id  UUID REFERENCES app_user(id) ON DELETE SET NULL,
    author_agent_id UUID REFERENCES agent(id) ON DELETE SET NULL,
    content         JSONB NOT NULL,                 -- {"text":"...", "blocks":[...]}
    task_run_id     UUID,                           -- FK to agent_task_queue, NULLABLE
    seq             INT,                            -- daemon 单调递增, role='agent' 必填
    metadata        JSONB NOT NULL DEFAULT '{}',    -- 例: {"queued": true}
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (
        (role='user'   AND author_user_id  IS NOT NULL AND author_agent_id IS NULL) OR
        (role='agent'  AND author_agent_id IS NOT NULL AND author_user_id  IS NULL
                       AND task_run_id     IS NOT NULL AND seq             IS NOT NULL) OR
        (role='system' AND author_user_id  IS NULL     AND author_agent_id IS NULL)
    )
);

CREATE INDEX idx_message_card ON message(task_card_id, created_at);
-- agent 消息按 run 幂等: 同 run 同 seq 只能落地一次
CREATE UNIQUE INDEX idx_message_run_seq
  ON message(task_run_id, seq) WHERE task_run_id IS NOT NULL;
```

**Busy 计算**（查询任务卡时实时算）：

```sql
SELECT t.*,
  EXISTS(SELECT 1 FROM agent_task_queue q
          WHERE q.task_card_id = t.id
            AND q.status IN ('pending','claimed','running','awaiting_approval')) AS busy
FROM task_card t
WHERE t.project_id = $1;
```

### 3.4 任务队列

```sql
CREATE TABLE agent_task_queue (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    task_card_id    UUID NOT NULL REFERENCES task_card(id) ON DELETE CASCADE,
    agent_id        UUID NOT NULL REFERENCES agent(id) ON DELETE RESTRICT,
    runtime_id      UUID NOT NULL REFERENCES agent_runtime(id) ON DELETE RESTRICT,

    trigger_message_id UUID REFERENCES message(id) ON DELETE SET NULL,
    session_id      TEXT,                           -- claude resume session
    agent_snapshot  JSONB NOT NULL,                 -- agent 配置在 enqueue 时刻的快照

    status          TEXT NOT NULL DEFAULT 'pending'
                        CHECK (status IN
                          ('pending','claimed','running','awaiting_approval',
                           'done','failed','canceled')),
    error           TEXT,
    metadata        JSONB NOT NULL DEFAULT '{}',    -- 例: {"gap_detected": true}

    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    claimed_at      TIMESTAMPTZ,
    started_at      TIMESTAMPTZ,
    finished_at     TIMESTAMPTZ
);

-- 同一张卡同时至多一个 active 行
CREATE UNIQUE INDEX idx_task_queue_card_active
    ON agent_task_queue(task_card_id)
    WHERE status IN ('pending','claimed','running','awaiting_approval');

-- daemon claim 用
CREATE INDEX idx_task_queue_runtime_pending
    ON agent_task_queue(runtime_id, created_at)
    WHERE status = 'pending';

-- 补回 message.task_run_id 的 FK
ALTER TABLE message
    ADD CONSTRAINT message_task_run_fk
    FOREIGN KEY (task_run_id) REFERENCES agent_task_queue(id) ON DELETE SET NULL;
```

### 3.5 素材池 / 产出池（project 级）

```sql
CREATE TABLE asset (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id      UUID NOT NULL REFERENCES project(id) ON DELETE CASCADE,
    filename        TEXT NOT NULL,
    mime_type       TEXT NOT NULL,
    size_bytes      BIGINT NOT NULL,
    blob_key        TEXT NOT NULL,
    sha256          TEXT NOT NULL,
    uploaded_by     UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_asset_project ON asset(project_id, created_at DESC);

CREATE TABLE artifact (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id      UUID NOT NULL REFERENCES project(id) ON DELETE CASCADE,
    task_card_id    UUID REFERENCES task_card(id) ON DELETE SET NULL,
    task_run_id     UUID REFERENCES agent_task_queue(id) ON DELETE SET NULL,
    filename        TEXT NOT NULL,
    mime_type       TEXT NOT NULL,
    size_bytes      BIGINT NOT NULL,
    blob_key        TEXT NOT NULL,
    sha256          TEXT NOT NULL,
    source          TEXT NOT NULL CHECK (source IN ('auto','manual')),
    excluded        BOOLEAN NOT NULL DEFAULT false,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_artifact_project ON artifact(project_id, created_at DESC) WHERE excluded = false;
CREATE INDEX idx_artifact_card ON artifact(task_card_id) WHERE task_card_id IS NOT NULL;
```

### 3.6 审批中断

```sql
CREATE TABLE approval_request (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id          UUID NOT NULL REFERENCES agent_task_queue(id) ON DELETE CASCADE,
    task_card_id    UUID NOT NULL REFERENCES task_card(id) ON DELETE CASCADE,
    tool_name       TEXT NOT NULL,
    tool_input      JSONB NOT NULL,
    status          TEXT NOT NULL DEFAULT 'pending'
                        CHECK (status IN ('pending','approved','denied','timeout')),
    decided_by      UUID REFERENCES app_user(id) ON DELETE SET NULL,
    decided_at      TIMESTAMPTZ,
    decision_note   TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at      TIMESTAMPTZ NOT NULL
);

CREATE UNIQUE INDEX idx_approval_one_pending_per_run
  ON approval_request(run_id) WHERE status = 'pending';

CREATE INDEX idx_approval_card ON approval_request(task_card_id, created_at DESC);
```

---

## 4. HTTP / WebSocket 协议

### 4.1 浏览器 API（`/api/v1/*`）

**鉴权**：HTTP-only session cookie（`SameSite=Lax`）。所有 `/api/v1/*` 必须有效 session。

```
# Auth
POST   /api/v1/auth/register        {email, password, name}
POST   /api/v1/auth/login           {email, password}
POST   /api/v1/auth/logout
GET    /api/v1/me                   → {user}

# Workspace
GET    /api/v1/workspaces
POST   /api/v1/workspaces           {name, slug}
GET    /api/v1/workspaces/:ws_id
PATCH  /api/v1/workspaces/:ws_id
DELETE /api/v1/workspaces/:ws_id

GET    /api/v1/workspaces/:ws_id/members
POST   /api/v1/workspaces/:ws_id/members          {user_email, role}
PATCH  /api/v1/workspaces/:ws_id/members/:user_id {role}
DELETE /api/v1/workspaces/:ws_id/members/:user_id

# Agent
GET    /api/v1/workspaces/:ws_id/agents
POST   /api/v1/workspaces/:ws_id/agents
GET    /api/v1/agents/:agent_id
PATCH  /api/v1/agents/:agent_id
DELETE /api/v1/agents/:agent_id                   # 软删

# Runtime
GET    /api/v1/workspaces/:ws_id/runtimes
POST   /api/v1/workspaces/:ws_id/install-tokens   → {token, expires_at}
DELETE /api/v1/runtimes/:runtime_id               # 吊销

# Project
GET    /api/v1/workspaces/:ws_id/projects
POST   /api/v1/workspaces/:ws_id/projects
GET    /api/v1/projects/:project_id               → {project, task_cards[], asset_count, artifact_count}
PATCH  /api/v1/projects/:project_id
DELETE /api/v1/projects/:project_id               # 归档

# Task
GET    /api/v1/projects/:project_id/tasks
POST   /api/v1/projects/:project_id/tasks
GET    /api/v1/tasks/:task_id                     → {task, busy, messages[], runs[]}
PATCH  /api/v1/tasks/:task_id
DELETE /api/v1/tasks/:task_id
POST   /api/v1/tasks/:task_id/cancel-run

# Message
GET    /api/v1/tasks/:task_id/messages            ?cursor=...
POST   /api/v1/tasks/:task_id/messages            {content:{text, mentions:[agent_id]}}

# Asset (素材池)
GET    /api/v1/projects/:project_id/assets
POST   /api/v1/projects/:project_id/assets        multipart/form-data
GET    /api/v1/assets/:asset_id/download
DELETE /api/v1/assets/:asset_id

# Artifact (产出池)
GET    /api/v1/projects/:project_id/artifacts     ?include_excluded=false
GET    /api/v1/artifacts/:artifact_id/download
PATCH  /api/v1/artifacts/:artifact_id             {excluded:true|false}

# Approval (审批中断)
GET    /api/v1/tasks/:task_id/approvals           ?status=pending
POST   /api/v1/approvals/:approval_id/decide      {decision:'approved'|'denied', note?:'...'}
```

### 4.2 Daemon API（`/api/daemon/*`）

**鉴权**：`Authorization: Bearer <runtime_secret>`。每个请求 server 端校验 `runtime_id + secret_hash`，若 `revoked=true` 返回 401。

```
# Register (唯一用 install_token 的接口)
POST /api/daemon/register
Body: {install_token, host, os, arch, name}
→ {runtime_id, runtime_secret}    # secret 仅此一次返回

# Heartbeat
POST /api/daemon/heartbeat
Body: {runtime_id, online:true, active_tasks:N, capacity:N, reason?:'disk_full'}

# Claim
POST /api/daemon/claim
Body: {runtime_id, max:1}
→ {tasks: [{run_id, task_card_id, agent_snapshot, trigger_message, history, workdir_hint, session_id?}]}

# Stream messages (per agent message, daemon 边读边发)
POST /api/daemon/runs/:run_id/messages
Body: {seq, role:'agent', content:{...}}
→ {message_id}                    # 重复 seq → 200 + 原 message_id (幂等)

# Approval (运行中遇到敏感工具调用)
POST /api/daemon/runs/:run_id/approvals
Body: {tool_name, tool_input, expires_in_seconds}
→ {approval_id}

# Artifact upload (按文件)
POST /api/daemon/runs/:run_id/artifacts          multipart/form-data
Body: {file, relpath, sha256}
→ {artifact_id}

# Complete / Fail / Cancel ack
POST /api/daemon/runs/:run_id/complete
Body: {status:'done'|'failed'|'canceled', error?, session_id?}
```

### 4.3 WebSocket 通道

#### `/api/daemon/ws` — Daemon 唤醒 + 取消 + 审批回传

升级时校验 `runtime_id + secret`；登记到 `daemonws.Hub.clients[runtime_id]`。

```jsonc
// server → daemon
{ "type": "task_available", "runtime_id": "..." }
{ "type": "task_cancel",    "run_id": "..." }
{ "type": "approval_decided", "approval_id":"...", "run_id":"...",
  "decision":"approved"|"denied"|"timeout", "note"?:"..." }

// daemon → server
{ "type": "ping" }
{ "type": "pong" }
```

WS 断开后 daemon 指数退避重连（1s/2s/4s/8s/max 30s），期间 `pollLoop` 兜底不丢任务。

#### `/ws` — 浏览器订阅

登录后建立 WS（cookie 携带 session）；通过 `subscribe` 加房间。

```jsonc
// browser → server
{ "type": "subscribe",   "scope":"project|task|workspace", "id":"<uuid>" }
{ "type": "unsubscribe", "scope":"...", "id":"<uuid>" }

// server → browser (events.Bus 驱动)
{ "type": "task.created",      "scope":"project", "id":"...", "payload":{...} }
{ "type": "task.updated",      "scope":"task",    "id":"...", "payload":{...} }
{ "type": "message.appended",  "scope":"task",    "id":"...", "payload":{...} }
{ "type": "run.completed",     "scope":"task",    "id":"...", "payload":{...} }
{ "type": "approval.requested","scope":"task",    "id":"...", "payload":{...} }
{ "type": "approval.decided",  "scope":"task",    "id":"...", "payload":{...} }
{ "type": "asset.added",       "scope":"project", "id":"...", "payload":{...} }
{ "type": "artifact.added",    "scope":"project", "id":"...", "payload":{...} }
{ "type": "runtime.online",    "scope":"workspace","id":"...","payload":{...} }
{ "type": "runtime.offline",   "scope":"workspace","id":"...","payload":{...} }
```

**约束**：
- 单 client 最大 50 个 subscribe scope
- 单 user 最多 5 个 WS 连接（超出踢最老的）

---

## 5. Daemon 内部

### 5.1 进程主结构

```go
type Daemon struct {
    cfg         Config
    client      *http.Client      // 带 runtime_secret
    ws          *wakeupConn
    workdirRoot string             // ~/.brainrot/workspaces/
    sem         chan struct{}      // capacity 大小
    runs        sync.Map           // run_id -> *Run
    deadLetter  *DeadLetterStore
}

type Run struct {
    ID             string
    Cancel         context.CancelFunc
    approvalChans  map[string]chan ApprovalDecision  // approval_id -> 决策回调
    mu             sync.Mutex
}
```

**Config**（`~/.brainrot/daemon.yaml`）：

```yaml
server_url: https://brainrot.example.com
runtime_id:     <由 register 填充>
runtime_secret: <由 register 填充>
capacity: 4                    # 与 agent_runtime.capacity 同步: register 时上报, 之后改 yaml 后下次心跳上报新值
workdir_root: ~/.brainrot/workspaces
poll_interval: 3s
heartbeat_interval: 15s
workdir_retention: 7d
log_level: info
```

### 5.2 三个循环 + 共用入口

```go
func (d *Daemon) Run(ctx context.Context) error {
    go d.heartbeatLoop(ctx)
    go d.pollLoop(ctx)
    go d.wakeupLoop(ctx)
    go d.replayDeadLetter(ctx)        // 启动时 replay 失败消息
    <-ctx.Done()
    return nil
}
```

- `pollLoop`：每 3s 尝试 `tryClaim`
- `wakeupLoop`：连 `/api/daemon/ws`，收 `task_available` 调 `tryClaim`、收 `task_cancel` 调 `cancelRun`、收 `approval_decided` 调 `onApprovalDecided`
- `heartbeatLoop`：每 15s POST `/heartbeat`

`tryClaim` 是共用入口：先 acquire semaphore（满了直接返回），claim 拿到任务后起 goroutine 跑 `handleTask`，再递归 try 一次填满空位。

### 5.3 单任务执行 `handleTask`

```go
func (d *Daemon) handleTask(parentCtx context.Context, task ClaimedTask) {
    ctx, cancel := context.WithCancel(parentCtx)
    run := &Run{ID: task.RunID, Cancel: cancel,
                approvalChans: map[string]chan ApprovalDecision{}}
    d.runs.Store(task.RunID, run)
    defer d.runs.Delete(task.RunID)

    wd, err := d.prepareWorkdir(task)
    if err != nil { d.reportComplete(task.RunID, "failed", err.Error()); return }
    defer d.cleanupWorkdir(wd, task)  // 不立即删, 保留 7 天

    if err := d.fetchAssets(ctx, task, wd); err != nil { /* report & return */ }

    backend := claudebackend.New(task.AgentSnapshot)
    err = backend.Execute(ctx, wd, task, func(ev backend.Event) {
        if ev.Type == "permission_request" {
            approvalID := d.reportApproval(task.RunID, ev)
            decision := d.waitApproval(ctx, run, approvalID)
            backend.WriteApproval(approvalID, decision)   // yes/no 写回 claude stdin
            return  // 这条事件被吞掉, 不上报为 message
        }
        d.reportMessage(task.RunID, ev)
    })

    artifacts := d.scanNewFiles(wd, task)
    for _, f := range artifacts {
        d.uploadArtifact(ctx, task.RunID, f)
    }

    if err != nil {
        d.reportComplete(task.RunID, "failed", err.Error())
    } else {
        d.reportComplete(task.RunID, "done", "")
    }
}
```

**Workdir 布局**：

```
~/.brainrot/workspaces/
└── <task_card_id_short>/
    └── <run_id_short>/
        ├── workdir/                  # claude CLI cwd
        │   ├── inputs/               # daemon 下载的素材
        │   │   └── brief.pdf
        │   └── (claude 写出的文件)
        ├── stderr.log
        └── meta.json
```

每次 run 独立子目录，互不干扰。

### 5.4 Claude backend

```go
// internal/daemon/backend/backend.go
type Backend interface {
    Execute(ctx context.Context, workdir string, task Task,
            onEvent func(Event)) error
    WriteApproval(approvalID string, decision string)   // yes/no
}

type Event struct {
    Type    string         // assistant_text|tool_use|tool_result|thinking|system|permission_request
    Seq     int            // daemon 单调递增
    Payload json.RawMessage
}
```

**claude 实现**：

```go
func (c *Backend) Execute(ctx, wd, task, onEvent) error {
    args := []string{"-p", "--output-format","stream-json",
                     "--input-format","stream-json", "--verbose"}
    if task.AgentSnapshot.Model   != "" { args = append(args, "--model", task.AgentSnapshot.Model) }
    if task.SessionID             != "" { args = append(args, "--resume", task.SessionID) }
    args = append(args, task.AgentSnapshot.CustomArgs...)

    cmd := exec.CommandContext(ctx, "claude", args...)
    cmd.Dir = wd
    cmd.Env = mergeEnv(os.Environ(), task.AgentSnapshot.CustomEnv)

    // 注入 MCP 配置
    if mcp := task.AgentSnapshot.MCPConfig; mcp != nil {
        writeMCPConfig(wd, mcp)            // → workdir/.mcp.json
        args = append(args, "--mcp-config", ".mcp.json")
    }

    stdin,  _ := cmd.StdinPipe()
    stdout, _ := cmd.StdoutPipe()
    stderr, _ := cmd.StderrPipe()
    if err := cmd.Start(); err != nil { return err }

    go func() { defer stdin.Close(); writeStreamJSONInput(stdin, task) }()
    go tailStderr(stderr, c.stderrTail)    // 环形 buffer 最近 N KB

    scanner := bufio.NewScanner(stdout)
    scanner.Buffer(make([]byte, 1024*1024), 16*1024*1024)  // 16MB max line
    seq := 0
    for scanner.Scan() {
        line := scanner.Bytes()
        if len(line) == 0 { continue }
        seq++
        ev := parseClaudeStreamLine(line, seq)
        if ev.Type == "system" { c.sessionID = extractSessionID(ev) }
        onEvent(ev)
    }
    return cmd.Wait()
}
```

**关键细节**：
1. `exec.CommandContext`：ctx cancel 时自动 kill 子进程（SIGKILL on unix / TerminateProcess on windows）
2. `bufio.Scanner` 加大 buffer 到 16MB（base64 图、长 transcript）
3. stderr 单独 goroutine tail，失败时附在 error 上报
4. stdin 写超时 30s（防 hang）
5. `session_id` 从第一条 `system` 消息提取，complete 时回报给 server 写入 `agent_task_queue.session_id`

### 5.5 流式上报

```go
func (d *Daemon) reportMessage(runID string, ev backend.Event) {
    if err := d.client.PostRetry("/api/daemon/runs/"+runID+"/messages",
        MessageReport{Seq: ev.Seq, Role: "agent", Content: ev.Payload}); err != nil {
        d.deadLetter.Write(runID, ev)   // 3 次重试失败后落地
    }
}
```

启动时 `replayDeadLetter` 把磁盘上 dead-letter 文件按 `(run_id, seq)` 重新 POST；
若 replay 仍然失败（如 server 端 run 已被 sweeper 标 failed）→ **直接删除 dead-letter 文件并写 warning log**（避免堆积）。

### 5.6 取消

```go
func (d *Daemon) cancelRun(runID string) {
    if v, ok := d.runs.Load(runID); ok {
        v.(*Run).Cancel()   // ctx.Cancel → exec.CommandContext 自动 kill
    }
}
```

### 5.7 工程细节

1. **Workdir GC**：每 6h 一次，删除超过 `workdir_retention`（默认 7 天）的 run 目录；最近 50 个永远保留
2. **磁盘配额**：启动时和每次 heartbeat 前检查 `workdir_root` 剩余空间；< 5GB 上报 `online=false, reason='disk_full'`，拒绝 claim
3. **claude CLI 探测**：启动时 `exec.LookPath("claude")` 失败 → fatal 退出（不进循环）
4. **MCP 注入**：`agent.mcp_config` → `workdir/.mcp.json`，附 `--mcp-config`
5. **环境变量白名单**：daemon 端二次过滤（双保险，server 端已校验）
6. **session_id 复用**：同卡同 agent 二次 enqueue 时，server 把上次 complete 时回报的 `session_id` 写入 `agent_snapshot`，claude 启动加 `--resume`

---

## 6. 错误处理 & 边界场景

### 6.1 Daemon 端故障

| 场景 | 处理 |
|------|------|
| claude CLI 不存在 | 启动 fatal + 退出 1 |
| claude 子进程崩溃 | `reportComplete(failed, <stderr tail>)`，workdir 保留 |
| stdout 单行 JSON 无效 | 写 stderr.log + 跳过（不中断） |
| stdin 写超时 30s | ctx.Cancel → kill；上报 `failed: stdin_timeout` |
| 磁盘 < 5GB | 拒绝 claim；heartbeat 上报 disk_full |
| HTTP 上报失败 | 重试 3 次指数退避，仍败 → dead-letter 文件 |
| WS 断 | 重连退避；pollLoop 兜底 |
| daemon 进程被 kill | server sweeper 标 stale run 为 failed |

### 6.2 Server 端故障

| 场景 | 处理 |
|------|------|
| runtime 心跳超时 (> 60s) | sweeper 标 `online=false`，广播 `runtime.offline` |
| runtime 已离线但 run 还活 | 同 sweeper 标 run failed (`runtime_offline`) |
| install_token 过期/已用 | 410 Gone + 明确 error code |
| runtime_secret 错误 | 401；daemon 收到 401 直接 fatal 退出（不重试） |
| WS 订阅 leak | 单 client 最多 50 subscribe；超出拒绝并断开 |
| 单 user WS 连接过多 | 最多 5 个；超出踢最老的 |
| 消息 seq 重复 | `idx_message_run_seq` 触发冲突 → 返回 200 + 原 id（幂等） |
| 消息 seq 跳号 | 不报错；`metadata.gap_detected=true` 记录 |
| artifact 上传途中失败 | 事务：blob 成功才插表；blob 失败清理已写部分 |
| blob 写入失败（磁盘满） | 507；daemon 走 dead-letter |

### 6.3 Sweeper（每 30s）

```sql
-- 1. 标 runtime 离线
UPDATE agent_runtime SET online=false
 WHERE online=true
   AND (last_heartbeat IS NULL OR last_heartbeat < now() - INTERVAL '60 seconds');

-- 2. 失败 stale runs
UPDATE agent_task_queue q
   SET status='failed', error='runtime_offline', finished_at=now()
  FROM agent_runtime r
 WHERE q.runtime_id=r.id AND r.online=false
   AND q.status IN ('claimed','running','awaiting_approval');

-- 3. 超时 approval
UPDATE approval_request SET status='timeout'
 WHERE status='pending' AND expires_at < now();

-- 4. 超时 approval 对应 run 标 failed
UPDATE agent_task_queue q
   SET status='failed', error='approval_timeout', finished_at=now()
  FROM approval_request a
 WHERE q.id=a.run_id AND a.status='timeout' AND q.status='awaiting_approval';
```

之后通过 `events.Bus` 广播相应 `run.completed`/`runtime.offline` 事件。

### 6.4 取消任务全链路

```
浏览器 POST /tasks/:id/cancel-run
    → service.TaskSvc.CancelActiveRun
        → UPDATE agent_task_queue SET status='canceled'
          WHERE task_card_id=? AND status IN ('pending','claimed','running','awaiting_approval')
          RETURNING run_id, runtime_id
        → daemonws.Hub.Send(runtime_id, {"type":"task_cancel","run_id":...})
        → events.Bus.Publish(RunCanceled)
            → realtime.Hub.BroadcastToScope(task, ...)
```

daemon 收到 `task_cancel` → `d.cancelRun(runID)` → ctx.Cancel → 子进程 SIGKILL。

### 6.5 用户消息串行化

用户连发两条 `@脚本`：

```sql
INSERT INTO agent_task_queue (...) VALUES (...)
ON CONFLICT DO NOTHING       -- 撞 partial unique index
RETURNING id;
```

冲突时（说明已有 active run）：

```sql
UPDATE message SET metadata = jsonb_set(metadata,'{queued}','true')
 WHERE id = $msg_id;
```

当前 run 完成 → `service.RunSvc.OnComplete` 检查同卡是否有 `metadata.queued=true` 的最近用户消息 → 自动 enqueue 新 run。

效果：用户消息不丢，但同卡串行执行。

### 6.6 安全边界

| 项 | 处理 |
|----|------|
| install_token 泄漏 | 过期 1h、单次、hash 存储；UI 仅一次显示 |
| runtime_secret 泄漏 | 用户 UI `revoke`；daemon 401 后 fatal 退出 |
| custom_env 注入 | 白名单 `ANTHROPIC_*/MCP_*/CLAUDE_*`；禁 `PATH/HOME/USER/LD_PRELOAD` |
| custom_args 注入 | v1 黑名单（`--dangerously-skip-permissions` 等强制权限 flag） |
| 跨 workspace 访问 | service 层强制 `WHERE workspace_id=current`；handler 不裸 SQL |
| RBAC | viewer 只读；editor 不能改 workspace/member；owner 全权 |
| 文件大小 | asset 上限 100MB（可配） |
| path traversal | `filepath.Rel(workdir, file)` 校验；symlink 跟踪关闭 |

### 6.7 审批中断（Approval Pause）

**触发**：claude stream-json 输出 `permission_request` 事件，daemon 拦截。

**流程**：

```
daemon 拦截 permission_request
    │
    ├─ POST /api/daemon/runs/:run_id/approvals  → {approval_id}
    │
    ├─ server: INSERT approval_request
    │           UPDATE agent_task_queue status='awaiting_approval'
    │           events.Bus.Publish(ApprovalRequested)
    │             → realtime: 浏览器收到 approval.requested
    │
    ├─ daemon: waitApproval(run, approval_id) [阻塞]
    │
    │   (用户在 UI 决策)
    │   浏览器 POST /api/v1/approvals/:id/decide
    │     → service.ApprovalSvc.Decide
    │     → UPDATE approval_request status/decided_by/decided_at
    │     → UPDATE agent_task_queue status='running'
    │     → daemonws.Hub.Send(runtime, {"type":"approval_decided",...})
    │     → events.Bus.Publish(ApprovalDecided)
    │
    ├─ daemon: 收到 approval_decided → 找到对应 chan 投递 decision
    │           waitApproval 返回 → backend.WriteApproval(id, "yes"|"no")
    │
    └─ claude 子进程从 stdin 读到决策, 继续/中止由 claude 自己决定
```

**关键约束**：
- 同一 run 同时至多一个 pending approval（partial unique index）
- 默认 1h 超时；超时 → sweeper 标 `timeout`，run 标 `failed: approval_timeout`，daemon 收到 `approval_decided: timeout` cancel 子进程
- **denied 不强制终止**：daemon 把 "no" 透传给 claude stdin，由 claude 决定继续做别的还是终止
- v1 简化：审批等待**仍占 daemon semaphore 槽**（实现简单，将来按需优化）
- `task_card.busy` 包含 `awaiting_approval` 状态（UI 上 busy 但语义不同；细分通过 `runs[].status` 查询）

### 6.8 危险参数与审批的关系

| 概念 | 处理 |
|------|------|
| `--dangerously-skip-permissions` CLI flag | v1 在 service 层**直接拒绝**；UI 不暴露配置 |
| claude 正常 permission 流程 | 走 §6.7 审批中断；用户在 UI 决策 |

两者互斥：拒绝危险参数就是为了让审批流程必经过 UI。

---

## 7. 测试策略

### 7.1 单元测试

`internal/service/*`、`internal/auth/*`、`internal/blob/localfs.go`、`internal/events/bus.go`、`pkg/protocol/*`、`internal/daemon/backend/claude/stream.go`。

工具：`testing` + `testify` + `gomock`（必要时）。**stream.go 用 golden file 覆盖 100%。**

### 7.2 集成测试（service ↔ DB）

`testcontainers-go` 起 `postgres:17`；每 test function 独立 schema 并行隔离；migrations 在 setup 跑。

必测：
- `agent_task_queue` partial unique index（同卡串行）
- `approval_request` partial unique index（同 run 单审批）
- stale-run sweeper
- RBAC（viewer 写接口 403）
- 危险参数校验
- install_token 单次消费
- session_id 复用

### 7.3 HTTP / Handler 测试

`httptest.NewServer` 起完整 Chi router + 真 PG。

必测：
- 未登录 401；跨 workspace 403
- `/tasks/:id/cancel-run` 完整链路（含 daemonws mock 收到 `task_cancel`）
- `/daemon/runs/:id/messages` seq 重复幂等 + 跳号不阻塞
- 文件上传 multipart 落地

### 7.4 WebSocket 测试

`httptest.NewServer` + `gorilla/websocket` client，多 client 并发。

必测：
- subscribe/unsubscribe；跨 scope 隔离
- 单 user 第 6 个连接踢第 1 个
- 单 client 最多 50 scope
- daemonws: `task_available` / `task_cancel` / `approval_decided` 收发
- 心跳超时清理

### 7.5 Daemon 测试

`backend.Backend` interface 用 `fakeBackend` mock，HTTP/WS server 用 `httptest`。

真 claude CLI 测试加 `//go:build claude_cli` tag，CI 可选跑。

必测：
- claim → run → complete 全流程
- 流式 seq 单调
- dead-letter 写入 + replay；replay 失败删除文件
- 取消（WS `task_cancel` → ctx.Done → run canceled）
- 审批 approved：`permission_request` → POST approval → 阻塞 → 模拟 `approval_decided: approved` → `WriteApproval("yes")` 被调用
- 审批 denied：同上路径，模拟 `denied` → `WriteApproval("no")` 被调用；run 不立即终止，继续读 claude stdout
- 审批 timeout：模拟 sweeper 触发 → daemon 收到 `decision:timeout` → run cancel
- workdir 并发隔离
- 磁盘满拒绝 claim
- stream.go golden file

### 7.6 端到端（E2E）

`test/e2e/`，1-2 个剧本：
- happy path：注册 → 建 ws → install_token → 启 daemon（fakeBackend build tag） → 建 agent → 建 project → 建 task → @ agent → 流式消息 → run done → artifact 入池
- 审批剧本：用户在 UI approve → run 继续 → 完成

### 7.7 覆盖率 & CI

| 模块 | 目标 |
|------|------|
| `internal/service/*` | **≥ 85%**（CI 红线） |
| `internal/handler/*` | ≥ 70% |
| `internal/realtime`、`internal/daemonws` | ≥ 80% |
| `internal/daemon/*` | ≥ 75% |
| `internal/daemon/backend/claude/stream.go` | **100%** |
| `pkg/protocol/*` | ≥ 90% |
| `pkg/db/generated` | 不测 |

**TAD 为主、关键模块 TDD**：
- TDD：`stream.go`、`agent_task_queue` partial index 行为、`approval_request` partial index 行为、sweeper 状态机
- TAD：其余实现完紧跟着补测试

**CI 流水线**：
```
1. go vet ./...
2. golangci-lint run
3. go test -race -short ./...                # 单元 + handler/ws (无 PG)
4. go test -race -tags=integration ./...     # PG testcontainer
5. go test -race -tags=e2e ./test/e2e        # E2E (慢, 独立 job)
6. (可选) go test -race -tags=claude_cli     # 需要环境
7. 覆盖率检查: service ≥ 85% 否则 fail
```

---

## 8. 范围外（v2+ 留口）

明确**不在本期**的事，但代码结构留好扩展点：

- 多 backend：`openai` CLI、`midjourney`/`sora` 重资产 worker（backend interface 已就位）
- S3 BlobStore（interface 已就位）
- 多 daemon 之间负载均衡（capacity-aware dispatcher）
- 平台级官方 MCP（v1 用户自备 MCP）
- 任务卡间依赖 DAG（v1 完全并行）
- 任务卡级素材/产出（v1 是 project 级）
- 计费/订阅
- SSE 替代 WS（保留可能性）
- 审批等待不占 semaphore 槽位（v1 占）

---

## 附：本设计与 multica 参考的核心差异

| 项 | multica | brainrot |
|----|---------|----------|
| 主业务实体 | issue | task_card（去掉 issue 概念） |
| 任务环节关系 | issue + chat_session + autopilot | 并行任务卡，无依赖 |
| 任务卡归属 agent | issue.assignee_id | **无主**，对话内 @ 召唤 |
| 状态机 | open/in_progress/blocked/done/... | open/done + busy 派生 |
| 素材/产出 | 多层级 | **project 级共享池** |
| Backend 多样性 | claude + 多种 | v1 仅 claude（interface 留扩展） |
| 审批中断 | (multica 用 dangerous-skip) | UI 走审批中断 |

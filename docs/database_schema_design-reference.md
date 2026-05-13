# Multica 后端表设计 — 以 Agent 为核心

> 目标读者：另一个 build agent。
> 数据库：PostgreSQL（CI 用 `pgvector/pgvector:pg17`），所有表通过 `server/migrations/*.up.sql` 演进。
> 这份文档**只讲 Agent 相关的部分**——通用的 `user / workspace / member / issue / comment` 这些只在需要解释关联时才提一下。

---

## 0. 核心心智模型

如果只能记住一件事：**"Agent" 这个概念在数据库里被拆成了两层。**

```
        ┌──────────────────────────────────────────────────┐
        │              逻辑层  (产品里"那个 Agent")          │
        │                                                  │
        │    agent  ── 一张人格卡：名字、头像、提示词、       │
        │              技能、可见性、归档状态               │
        │              ⤷ 谁是它的"主人"(owner_id)          │
        │              ⤷ 它会用哪个 runtime (runtime_id)   │
        └─────────────────────────────┬────────────────────┘
                                      │
        ┌─────────────────────────────┴────────────────────┐
        │              执行层  (真正能跑代码的"机器")        │
        │                                                  │
        │  agent_runtime ── 一条 daemon 进程：在哪台机器、  │
        │                   哪个 provider、有没有在线、     │
        │                   最近啥时候心跳过                │
        └──────────────────────────────────────────────────┘
```

这个拆分是 migration **004_agent_runtime_loop** 做的（从那以后所有 `agent` 都必须 `NOT NULL` 指向一个 `agent_runtime`）。原因是同一个 daemon 可以承载多个 agent 人格；同一个 agent 人格也可以在 runtime 失联后被搬到别的机器上跑。**人格 ≠ 机器**，所以是两张表。

第二件要记住的事：**任务队列也分两层**。

```
issue (业务事实)
   │   "MUL-123 加个登录页" — assignee_type='agent', assignee_id=<agent.id>
   │
   ▼
agent_task_queue (执行意图)
       一行 = 一次执行尝试
       runtime_id + agent_id + (issue_id 或 chat_session_id) + status
```

`issue` 是"想干什么"，`agent_task_queue` 是"已经派给 runtime 让它跑了"。一条 issue 在生命周期里会产生多条 task 行（重试、resume、comment 触发的二次跑）。

---

## 1. Agent 人格层

### 1.1 `agent`

**源头**：`001_init.up.sql`，之后被 12+ 个 migration 改造。下面是**当前形态**（截至 migration 083）。

```sql
CREATE TABLE agent (
    id                    UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id          UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    runtime_id            UUID NOT NULL REFERENCES agent_runtime(id) ON DELETE RESTRICT,

    -- 身份/外观
    name                  TEXT NOT NULL,
    avatar_url            TEXT,
    description           TEXT NOT NULL DEFAULT '',
    instructions          TEXT NOT NULL DEFAULT '',   -- 系统提示词

    -- 运行时模式（冗余于 runtime，但保留方便单表查询）
    runtime_mode          TEXT NOT NULL CHECK (runtime_mode IN ('local','cloud')),
    runtime_config        JSONB NOT NULL DEFAULT '{}',

    -- 启动参数注入
    custom_env            JSONB NOT NULL DEFAULT '{}',  -- 注入子进程的环境变量
    custom_args           JSONB NOT NULL DEFAULT '[]',  -- 附加到 CLI 后面的参数
    mcp_config            JSONB,                        -- MCP server 配置
    model                 TEXT,                         -- 显式模型选择

    -- 可见性 / 归属
    visibility            TEXT NOT NULL DEFAULT 'private'
                              CHECK (visibility IN ('workspace','private')),
    owner_id              UUID REFERENCES "user"(id),

    -- 调度
    status                TEXT NOT NULL DEFAULT 'offline'
                              CHECK (status IN ('idle','working','blocked','error','offline')),
    max_concurrent_tasks  INT  NOT NULL DEFAULT 6,

    -- 归档（软删除替代品）
    archived_at           TIMESTAMPTZ,
    archived_by           UUID REFERENCES "user"(id),

    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now(),

    CONSTRAINT agent_workspace_name_unique UNIQUE (workspace_id, name)
);

CREATE INDEX idx_agent_workspace ON agent(workspace_id);
```

#### 关键设计点

| 字段 | 为什么这么设计 | 哪个 migration 改的 |
|---|---|---|
| `runtime_id NOT NULL` | 没有 runtime 的 agent 没意义，强制关联 | 004 |
| `runtime_mode` 重复存 | 列表查询不需要 join，前端直接读 | 001 / 004 |
| `instructions TEXT` | 每个 agent 一段独立的 system prompt，daemon 启动子进程时拼进去 | 021 |
| `custom_env JSONB` | 用户可以为单个 agent 设 `ANTHROPIC_BASE_URL` 走代理 / Bedrock / Vertex | 040 |
| `custom_args JSONB` | 形如 `["--model","o3","--max-turns","50"]`，拼到 CLI 末尾 | 041 |
| `mcp_config JSONB` | 让 agent 启动时挂载特定 MCP server | 046 |
| `model TEXT` | 一等公民字段，省得在 `custom_args` 里塞 `-m`（Codex 那类 server-side provider 会拒绝 `-m`） | 050 |
| `visibility DEFAULT 'private'` | 初版默认 workspace，发现"私人 agent"才是高频需求，反转默认 | 030 |
| `max_concurrent_tasks DEFAULT 6` | 初版 1，跑起来发现 1 卡顿太严重；6 是经验值 | 023 |
| `archived_at` 而非 `DELETE` | 引用太多（comment / activity / task），硬删会留一地悬空外键 | 031 |
| `UNIQUE(workspace_id, name)` | 让 API 能干净返回 409，而不是 500 或者悄悄重复 | 046 |

#### 历史教训（DROP 掉的列）

- `skills TEXT` → 被 `agent_skill` 多对多表替代（008）
- `tools JSONB` / `triggers JSONB` → 工具一直没真用上；触发器（on_assign / on_comment / on_mention）改为**硬编码恒开**（032）。**给抄实现的人的建议：别把这俩列加回来。** 业务行为应该是确定的，不应被一个用户没认真填过的 JSON 决定。

### 1.2 `skill` + `skill_file` + `agent_skill`（migration 008）

```sql
skill          (id, workspace_id, name, description, content, config JSONB)
skill_file     (id, skill_id, path, content)   -- 一个 skill 可附带多个文件
agent_skill    (agent_id, skill_id)            -- 多对多
```

- `skill` 是 **workspace 级**资源（`UNIQUE(workspace_id, name)`），多个 agent 可挂同一个 skill
- `skill_file` 是 skill 的附件——比如一个 "fix-flaky-tests" skill 可能带几个示例 patch 文件
- daemon 启动 agent 子进程前会把 `agent_skill` 拼出来的 skill 列表注入到工作目录

---

## 2. Runtime 执行层

### 2.1 `agent_runtime`（migration 004，后续 032/048/081/083 增强）

```sql
CREATE TABLE agent_runtime (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,

    -- 身份
    daemon_id       TEXT,            -- 持久化 UUID，迁移后取代 hostname
    legacy_daemon_id TEXT,           -- 旧的 hostname 形式，留作 audit
    name            TEXT NOT NULL,
    provider        TEXT NOT NULL,   -- 'claude_code' / 'codex' / 'copilot' / ...
    runtime_mode    TEXT NOT NULL CHECK (runtime_mode IN ('local','cloud')),

    -- 状态
    status          TEXT NOT NULL DEFAULT 'offline' CHECK (status IN ('online','offline')),
    last_seen_at    TIMESTAMPTZ,     -- 心跳更新它；超阈值 sweeper 把 status 改 offline
    device_info     TEXT NOT NULL DEFAULT '',
    metadata        JSONB NOT NULL DEFAULT '{}',
    timezone        TEXT NOT NULL DEFAULT 'UTC',   -- 用量按这个时区切日

    -- 归属与可见性
    owner_id        UUID REFERENCES "user"(id),
    visibility      TEXT NOT NULL DEFAULT 'private' CHECK (visibility IN ('private','public')),

    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),

    UNIQUE (workspace_id, daemon_id, provider)
);

CREATE INDEX idx_agent_runtime_workspace ON agent_runtime(workspace_id);
CREATE INDEX idx_agent_runtime_status    ON agent_runtime(workspace_id, status);
```

#### 关键设计点

- **`UNIQUE(workspace_id, daemon_id, provider)`**：同一台机器上 `claude` 和 `codex` 是两条 runtime，但 `claude` 只会有一条。这就是为什么 daemon 一启动会扫 PATH 扫到几个 CLI 就 upsert 几条 runtime。
- **`daemon_id` 持久 UUID**（migration 048）：早期是 `os.Hostname()`，但用户改主机名后 runtime 就重复了。改成持久 UUID 之后，`legacy_daemon_id` 保留旧 hostname 用作排查。
- **`timezone`**（migration 081）：用量统计按 runtime 所在时区切日，不是统一 UTC。是产品决策——用户看到的"今天用了 X token"应当符合本地直觉。历史数据不回填。
- **`visibility = 'public'`**（migration 083）：让 workspace 内别的成员能看到（甚至共享）这条 runtime。否则只有 `owner_id` 自己看得见。

### 2.2 `daemon_token`（migration 029）

```sql
CREATE TABLE daemon_token (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    token_hash   TEXT NOT NULL,
    workspace_id UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    daemon_id    TEXT NOT NULL,
    expires_at   TIMESTAMPTZ NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX idx_daemon_token_hash ON daemon_token(token_hash);
```

Daemon 连 `/api/daemon/ws` 时带这个 token；server 端只存哈希。**注意 029 同时做了 `DROP TABLE daemon_pairing_session`**——早期配对流程废弃，现在直接走 token。

### 2.3 已废弃的表（别在新实现里加）

| 表 | 干啥的 | 何时被弃 | 为啥 |
|---|---|---|---|
| `daemon_connection` (001) | 跟踪 daemon 连接状态 | 实际未被使用，被 `agent_runtime.status + last_seen_at` 取代 | 状态散落两张表会漂移 |
| `daemon_pairing_session` (005) | 一次性配对流程 | 029 直接删表 | 改用预生成 token |
| `runtime_usage` (013) | 按 (runtime, date, model) 聚合用量 | 046 删表 | 改在 `task_usage` + 后期 rollup |

---

## 3. 任务队列层

### 3.1 `agent_task_queue` — 这是整个 agent 系统的"心脏"

**初始版本**（001）只有 11 列。现在（截至 083）有 25 列。下面是当前形态，按"为什么而存在"分组列出。

```sql
CREATE TABLE agent_task_queue (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    agent_id     UUID NOT NULL REFERENCES agent(id) ON DELETE CASCADE,
    runtime_id   UUID NOT NULL REFERENCES agent_runtime(id) ON DELETE CASCADE,  -- 004 加
    issue_id     UUID REFERENCES issue(id) ON DELETE CASCADE,                   -- 033 改可空（chat 任务无 issue）

    -- 状态机
    status       TEXT NOT NULL DEFAULT 'queued' CHECK (status IN
                     ('queued','dispatched','running','completed','failed','cancelled')),
    priority     INT  NOT NULL DEFAULT 0,

    -- 触发来源
    trigger_comment_id UUID REFERENCES comment(id) ON DELETE SET NULL,  -- 028
    chat_session_id    UUID REFERENCES chat_session(id) ON DELETE SET NULL,  -- 033
    autopilot_run_id   UUID REFERENCES autopilot_run(id) ON DELETE SET NULL, -- 042
    trigger_summary    TEXT,  -- 061，给 UI 显示"被什么触发的"一句话总结

    -- 上下文快照（dispatch 时冻结）
    context      JSONB,  -- 003，daemon 拿到就能跑，不再回查

    -- Resume / Session 持久化
    session_id   TEXT,   -- 020，Claude Code 的 session id，可被 --resume 重用
    work_dir     TEXT,   -- 020，本次跑的工作目录

    -- Retry / 生命周期
    attempt           INT NOT NULL DEFAULT 1,           -- 055
    max_attempts      INT NOT NULL DEFAULT 2,           -- 055
    parent_task_id    UUID REFERENCES agent_task_queue(id) ON DELETE SET NULL,  -- 055
    failure_reason    TEXT,                             -- 055：agent_error/timeout/runtime_offline/runtime_recovery/manual

    -- 时间戳
    dispatched_at TIMESTAMPTZ,
    started_at    TIMESTAMPTZ,
    completed_at  TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),

    result        JSONB,
    error         TEXT
);
```

#### 关键索引——它们决定了 daemon 拉任务的姿势

```sql
-- 003: daemon 高频拉"我有什么待干的"
CREATE INDEX idx_agent_task_queue_pending
    ON agent_task_queue(agent_id, priority DESC, created_at ASC)
    WHERE status IN ('queued','dispatched');

-- 004: 按 runtime 拉（取代 agent 拉）
CREATE INDEX idx_agent_task_queue_runtime_pending
    ON agent_task_queue(runtime_id, priority DESC, created_at ASC)
    WHERE status IN ('queued','dispatched');

-- 022: 同一 issue 不能同时有两条 pending 任务（合并队列的兜底）
CREATE UNIQUE INDEX idx_one_pending_task_per_issue
    ON agent_task_queue(issue_id)
    WHERE status IN ('queued','dispatched');
```

#### 教训（每条都对应一次 incident）

- **`runtime_id` 是 dispatch 时的快照，不是当前归属**。Agent 的 `runtime_id` 后来可能被改，但已经派出去的 task 还得回去那台 runtime（resume 才有意义）。
- **`session_id + work_dir` 让"延续上下文"成为可能**（020）。同一个 (agent, issue) 的后续 task 会复用 `session_id`，daemon 调起子进程时带 `--resume <session_id>` 接着上一轮跑。
- **`attempt + parent_task_id` 把"重试链"变成 self-foreign-key 链表**（055）。orphan sweeper 把超时 task 标 `failed/runtime_offline`，根据 `failure_reason` 决定要不要插一条 `parent_task_id = <旧 id>, attempt = 旧+1` 的新行。**不要原地 UPDATE 旧行的 status 后再 dispatch**——丢失审计痕迹。
- **`UNIQUE WHERE status IN ('queued','dispatched')`**（022）是"重复触发"的最后防线。前端、API、autopilot 都可能误派两次。

### 3.2 `task_message`（migration 026）— 子进程的逐条输出

```sql
CREATE TABLE task_message (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    task_id    UUID NOT NULL REFERENCES agent_task_queue(id) ON DELETE CASCADE,
    seq        INTEGER NOT NULL,
    type       TEXT NOT NULL,     -- 'text' / 'tool_use' / 'tool_result' / 'error' / ...
    tool       TEXT,
    content    TEXT,
    input      JSONB,
    output     TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_task_message_task_id_seq ON task_message(task_id, seq);
```

Daemon 把 Claude Code / Codex 子进程的 stdout 流式拆成结构化消息推上来。**`seq` 是 daemon 自己分配的递增整数**——server 不去重，全靠 daemon 单调写入。前端按 `seq` 排序即可重建对话。

### 3.3 `task_usage`（migration 032，由 072–078 扩展）— Token 计费

```sql
CREATE TABLE task_usage (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    task_id            UUID NOT NULL REFERENCES agent_task_queue(id) ON DELETE CASCADE,
    provider           TEXT NOT NULL DEFAULT '',
    model              TEXT NOT NULL,
    input_tokens       BIGINT NOT NULL DEFAULT 0,
    output_tokens      BIGINT NOT NULL DEFAULT 0,
    cache_read_tokens  BIGINT NOT NULL DEFAULT 0,
    cache_write_tokens BIGINT NOT NULL DEFAULT 0,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (task_id, provider, model)
);
```

- `UNIQUE(task_id, provider, model)`：一个 task 同模型只一条；多模型（如 fallback 到 Haiku）会插多条
- 后期（072–078）加了 `updated_at`、按日 rollup 物化视图、pg_cron 失效任务——目的是让"昨天用了多少 token"不必每次扫全表
- 早期 `runtime_usage` 表（013→046 drop）做了同样的事但粒度太粗，扔了

---

## 4. Polymorphic Actor — `(type, id)` 二元组

这是 Multica 数据库**最重要的一个模式**，决定了"agent 是不是一等公民"。

```sql
-- issue
assignee_type TEXT CHECK (assignee_type IN ('member','agent'))
assignee_id   UUID
creator_type  TEXT CHECK (creator_type IN ('member','agent'))
creator_id    UUID

-- comment
author_type   TEXT CHECK (author_type IN ('member','agent'))
author_id     UUID

-- inbox_item
recipient_type TEXT CHECK (recipient_type IN ('member','agent'))
recipient_id   UUID

-- issue_subscriber
user_type     TEXT CHECK (user_type IN ('member','agent'))
user_id       UUID

-- activity_log
actor_type    TEXT CHECK (actor_type IN ('member','agent','system'))
actor_id      UUID  -- 可空（system 行动没 actor）

-- autopilot
created_by_type TEXT CHECK (created_by_type IN ('member','agent'))
created_by_id   UUID
```

#### 这么干的理由

- **任何"人能做的事"agent 都能做**：assign / 创建 / 评论 / 订阅 / 收 inbox。统一 schema 让上游业务代码不必分支。
- **不用 `EXCLUSIVE FK`**：Postgres 不直接支持"二选一外键"。这里**故意不加** FK，让应用层负责完整性。代价是孤儿数据可能存在（agent 被硬删后还能有 comment 引用它），收益是 schema 灵活——这就是为什么 agent 要用 `archived_at` 软删而不是 `DELETE`。
- **`actor_type = 'system'`**：仅 `activity_log` 有，代表系统自动行为（自动 close、自动迁移等）。

#### 给抄实现的人的建议

- 在 Go 类型里把 `(type, id)` 包装成一个 `Actor` 结构体；handler 入参也接受 `Actor`，别在每个端点重写一遍 type 校验
- 写一个 `LoadActor(ctx, type, id)` 工具，内部 switch 到 `LoadMember` 或 `LoadAgent`，返回带名字/头像的统一 DTO
- WS 推送时也只推 `(type, id)`，前端按需缓存解析——避免把 agent / member 详情塞进每条消息

---

## 5. 触发 Agent 干活的三条路径

数据库里有**三种**方式让一个 task 出现在 `agent_task_queue`，分别对应三套触发字段：

### 5.1 Issue 派单（assign / comment / mention）

```
issue.assignee_type = 'agent'
   ↓
插入 agent_task_queue (issue_id=<>, trigger_comment_id=<或NULL>)
```

- `trigger_comment_id`（028）记录是哪条评论触发的（@mention 或 reply）
- `idx_one_pending_task_per_issue` 兜底，重复 mention 不会刷出多条 task

### 5.2 Chat 会话（在 issue 之外直接和 agent 聊）

```
chat_session (workspace, agent, creator, session_id, work_dir, runtime_id)
   ↓
chat_message (role=user) 触发
   ↓
插入 agent_task_queue (chat_session_id=<>, issue_id=NULL)
```

- migration 033 把 `agent_task_queue.issue_id` 改为可空就是为了这个
- `chat_session.runtime_id`（060）使会话锁定到一台 runtime——切换会丢 `session_id`，体验不一致

### 5.3 Autopilot（定时/Webhook/手动）

```
autopilot (workspace, project, assignee=agent, execution_mode, ...)
   │
   ├── autopilot_trigger (cron / webhook / api)
   │
   ▼
autopilot_run (source, status, issue_id?, task_id?)
   ↓
   ├─ execution_mode='create_issue' → 先建 issue，再正常走 5.1
   └─ execution_mode='run_only'     → 直接插 agent_task_queue (issue_id=NULL, autopilot_run_id=<>)
```

`autopilot_run.status` 自有一套流转：`pending → issue_created → running → (completed|failed|skipped)`，不要和 task 状态混淆。`concurrency_policy` (`skip|queue|replace`) 决定上一轮还没跑完时怎么办——这是产品级语义，schema 里写死成 CHECK。

---

## 6. 一个最小可抄的"Agent 子集"是哪些表？

如果你只想做 "issue 派给 agent，agent 跑完回写评论" 这一最小闭环，**必须**有：

1. `workspace` / `user` / `member` — 多租户基础
2. `agent` — 人格
3. `agent_runtime` — 执行机器（即使你只支持单机，也别省，留扩展余地）
4. `issue` + `comment` — 业务事实 + polymorphic actor 字段
5. `agent_task_queue` — 队列本身
6. `task_message` — daemon 流式回传
7. `daemon_token` — 鉴权

**可以先不做**：
- `skill / skill_file / agent_skill` — 等"复用解决方案"成为痛点再加
- `task_usage / runtime_usage rollup` — 计费上线再说
- `autopilot*` — 是产品特性而非架构基石
- `chat_session / chat_message` — 同上
- `inbox_item / issue_subscriber / notification_preference` — 通知系统，独立演进
- `activity_log` — 早期可以打日志代替

**强烈建议从第一天就引入的设计**：
- `(type, id)` polymorphic actor — 后期再加成本很高
- `agent → runtime` 两层拆分 — 一开始合并，要拆的时候要写复杂的 backfill（004 就是反面教材）
- `agent_task_queue` 的 partial unique index `WHERE status IN ('queued','dispatched')` — 不加迟早被重复触发坑一次

---

## 7. 关键源代码索引

| 想看啥 | 去哪 |
|---|---|
| 完整 schema | `server/migrations/001_init.up.sql` + 依序读到 083 |
| Agent CRUD handler | `server/internal/handler/agent.go`（loadAgentForUser 是 UUID/slug 安全解析的范例） |
| Runtime 注册流程 | `server/internal/handler/daemon.go` + `daemon_ws.go` |
| Task 派单 / sweeper | `server/internal/service/task.go` + `internal/handler/heartbeat_scheduler.go` |
| Polymorphic actor 加载 | grep `loadActor` / `assignee_type` |
| sqlc 查询 | `server/pkg/db/queries/*.sql`（修改后跑 `make sqlc`） |

读 migration 时按数字顺序 + **同号文件按字母序**（如 `032_drop_agent_triggers` 在 `032_issue_search_index` 之前跑），这是 golang-migrate 的默认排序行为。

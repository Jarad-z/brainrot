# Brainrot Backend API

> **Breaking change (2026-05-23):** `POST /api/v1/workspaces/{ws_id}/invitations` body changed from `{email, role}` to `{invitee_user_id, role}`. Inviting a user now requires accepted friendship — see the new "Friends" and "Workspace Invitations (v2)" sections below.

> **Breaking change (2026-05-24):** `GET /api/v1/workspaces/{ws_id}/agents` now returns `AgentRefView[]` (a strict superset of the old `AgentView`) so own agents and installed marketplace agents share one list. New fields: `effective_handle`, `is_installed`, `install_id?`, `publisher_workspace_id`. The response's `workspace_id` is the *viewing* workspace, not the publisher's. See the new "Agent Marketplace" section below.

供前端 coding agent 使用的 HTTP + WebSocket 接口手册。所有路径以 server 监听地址为基（默认 `http://localhost:8080`）。

## 总览

| 类别 | 前缀 | 鉴权 |
|---|---|---|
| 用户 / 工作区 / 项目 / 任务卡 / 消息 / 审批 / 资产 | `/api/v1` | Cookie session（除注册/登录） |
| 实时事件（浏览器） | `/ws` | Cookie session |
| Daemon 内部接口 | `/api/daemon` | `X-Runtime-Id` + `Authorization: Bearer <runtime_secret>` |

前端**只需关心** `/api/v1` 和 `/ws`。`/api/daemon/*` 是 self-hosted Claude Code daemon 用的，前端不要直接调。

---

## 鉴权

### 注册

```
POST /api/v1/auth/register
Content-Type: application/json

{ "email": "alice@example.com", "name": "Alice", "password": "min8chars" }
```

- `201 Created` → `{ "ID": "<uuid>", "Email": "...", "Name": "..." }`
- `400` 邮箱已被占用或参数非法。

### 登录

```
POST /api/v1/auth/login
Content-Type: application/json

{ "email": "alice@example.com", "password": "min8chars" }
```

- `204 No Content`，响应 `Set-Cookie: brainrot_session=<token>; HttpOnly; Path=/`，30 天有效。
- `401 Unauthorized` 凭据错。

> 前端 fetch 必须带 `credentials: 'include'`，否则 cookie 不会跟随。

### 当前用户

```
GET /api/v1/me           （需要 session）
```

- `200` → `{ "ID": "<uuid>", "Email": "...", "Name": "..." }`
- `401` 未登录。

### 登出

```
POST /api/v1/auth/logout
```

- `204` 清空 cookie。

### Personal Access Tokens (PATs)

PAT 是给 `brainrot` CLI / 外部脚本用的长寿 Bearer 凭证。在浏览器里登录后通过 web UI 或 `brainrot auth tokens create` 创建一条 PAT，之后所有非浏览器调用都用：

```
Authorization: Bearer brp_<random-base64url>
```

PAT 拥有签发者的全部权限（同 session 等价 RBAC），所以泄漏视同登录态泄漏，按需 `revoke`。**PAT 不能用来 mint / list / revoke 其它 PAT**——这条路径只接受 session cookie，防止"PAT 被偷 → 偷者用它生新 PAT 持续访问"。

#### 创建 PAT（仅 session）

```
POST /api/v1/auth/tokens          （需要 session cookie）
Content-Type: application/json

{ "name": "laptop CLI", "expires_at": "2027-05-26T00:00:00Z" }
```

- `name` 必填，自由文本，用于日后列表辨识。
- `expires_at` 可选；省略 → 永不过期；非法时间或过去时间 → `400`。
- `201` → `{ id, name, prefix, expires_at, revoked_at, last_used_at, created_at, token }`
  - **`token` 字段是唯一一次明文返回 PAT 的地方**，后续任何接口都查不到明文。客户端必须立即保存。
  - `prefix` 是 PAT 去掉 `brp_` 后取前 8 字符，便于 UI / 日志识别。
- `400` body 非法 / name 空。
- `403` 调用来源是 PAT（PAT 不能 mint PAT）。

#### 列出我的 PAT（仅 session）

```
GET /api/v1/auth/tokens           （需要 session cookie）
```

- `200` → `PATSummary[]`（`id, name, prefix, expires_at, revoked_at, last_used_at, created_at`），按 `created_at DESC`，**永不**包含明文 / hash。
- `403` 调用来源是 PAT。

#### 撤销 PAT（仅 session）

```
DELETE /api/v1/auth/tokens/{id}   （需要 session cookie）
```

- `204` 已撤销（幂等：再次撤销同一条返回同样的 204）。
- `400` id 非法。
- `403` 调用来源是 PAT。
- `404` 该 PAT 不存在或不属于当前用户。

#### 用 PAT 调其它接口

```
GET /api/v1/me
Authorization: Bearer brp_abc123...
```

- 任何接受 session 的接口都同时接受 PAT（除 `POST/GET/DELETE /api/v1/auth/tokens` 这三条）。
- PAT 失效（撤销 / 过期）→ `401 unauthorized`，body 文本与 session 失效一致。
- 每次成功使用会异步更新 `last_used_at`，不阻塞响应。

---

## 工作区

### 列出我能进的工作区

```
GET /api/v1/workspaces
```

- `200` → `Workspace[]`，按 `created_at DESC`，无分页。新用户返回 `[]`。
- `401` 未登录。
- 用途：前端登录后用它决定默认 `wsId`；空数组就跳新建工作区流程。

### 单个工作区详情

```
GET /api/v1/workspaces/{ws_id}
```

- `200` → `Workspace`（不含 role）。
- `403` 调用者不是该工作区成员。

### 列出工作区的 daemon runtime

```
GET /api/v1/workspaces/{ws_id}/runtimes
```

- `200` → `AgentRuntime[]`，按 `created_at DESC`；已 `revoked` 的不返回。
- `403` 不是工作区成员。
- 用途：sidebar 显示"哪些 daemon 在线"；与 WS `runtime.online`/`runtime.offline` 事件互补，REST 给首屏初始集合。

### 创建工作区

```
POST /api/v1/workspaces
{
  "name": "My Team",
  "slug": "my-team"      // 工作区短码，全局唯一
}
```

- `201` → `Workspace`（见下方对象表）。

### 添加成员（已知 user_id）

```
POST /api/v1/workspaces/{ws_id}/members
{ "user_id": "<uuid>", "role": "editor" }   // role: "owner" | "editor" | "viewer"
```

- `204`，`403` 不是 owner，`409` 已经是成员（`ErrAlreadyMember`）。

### 按 email 邀请成员

```
POST /api/v1/workspaces/{ws_id}/invitations
{ "email": "alice@example.com", "role": "editor" }
```

- `204` 直接入会（v1 无 pending/accept 流，邀请即生效）。
- `403` 不是 owner。
- `404` 该 email 在系统里没有对应用户 — 让对方先 `/auth/register`。
- `409` 已经是成员。

### 列出成员

```
GET /api/v1/workspaces/{ws_id}/members
```

- `200` → `WorkspaceMember[]`，按 `joined_at` 升序。
- `403` 不是工作区成员。

每条字段：`workspace_id` / `user_id` / `role` / `joined_at` / `email` / `name` / `avatar_url`（`pgtype.Text` 形态 `{String, Valid}`）。

### 改成员角色

```
PATCH /api/v1/workspaces/{ws_id}/members/{user_id}
{ "role": "viewer" }
```

- `204`，`403` 不是 owner。

### 移除成员

```
DELETE /api/v1/workspaces/{ws_id}/members/{user_id}
```

- `204`，`403` 不是 owner。

### 自助离开工作区

```
DELETE /api/v1/workspaces/{ws_id}/members/me
```

- `204` 成功 — 调用者从该工作区移除自己。任意成员（owner / editor / viewer）可调，无需 owner 介入。
- `403` 调用者不是该工作区成员。
- `409` 调用者是该工作区**唯一 owner** — 拒绝以避免工作区无主；先让 owner 把另一名成员升级为 owner 再走此接口。

路径里的 `me` 是字面量（不是调用者的 UUID）。owner 删除**其他**成员仍走 `DELETE /workspaces/{ws_id}/members/{user_id}`。

### 改工作区名称 / slug

```
PATCH /api/v1/workspaces/{ws_id}
{ "name"?: "New Name", "slug"?: "new-slug" }   // 字段可选，nil = 不改
```

- `200` → `Workspace`，`403` 不是 owner，`400` slug 冲突。
- 软归档（`POST /workspaces/{ws}/archive`）尚未实现，已立项延后。

### 签发 daemon 安装 token

```
POST /api/v1/workspaces/{ws_id}/install-tokens
{}                                          // 请求体允许为空，TTL 默认 1h
```

- `201` → `{ "token": "bri_xxx...", "expires_at": "RFC3339" }`
- token 是单次使用的明文，**只在本响应里出现一次**，把它给 daemon 跑 `--register` 用。
- 任意 workspace 成员（owner / editor / viewer）都可以为自己签发——daemon 是 per-(user, workspace) 的本机资源，不是工作区共享资源，每个成员都在自己机器上跑自己的 daemon。`403` 仅当调用者**不在**这个工作区里。

### 列出工作区内 agent

```
GET /api/v1/workspaces/{ws_id}/agents
```

- `200` → `Agent[]`（无分页，全量返回；服务端已过滤掉 `archived=true` 的行，前端不会看到归档项）。
- `403` 不是工作区成员。

### 注册 agent（即"工作区里的一个 @handle"）

```
POST /api/v1/workspaces/{ws_id}/agents
{
  "runtime_id":   "<uuid>",      // 必填，指向已注册的 daemon
  "handle":       "writer",      // 必填，@handle 字符，工作区内唯一
  "name":         "Writer",
  "avatar_url":   "",
  "description":  "Drafts copy",
  "instructions": "You are ...", // 系统提示
  "model":        "claude-opus-4-7",
  "custom_env":   { "ANTHROPIC_API_KEY": "sk-..." },
  "custom_args":  ["--flag"],
  "mcp_config":   { "mcpServers": { ... } },  // 折叠进 plugin.json.mcpServers
  "plugin_name":  "writer",       // 可选，省略时取 handle
  "skills": [
    { "name": "ship", "description": "...", "content": "# ship\n..." }
  ],
  "commands": [
    { "name": "review", "description": "...", "content": "# /review\n..." }
  ],
  "subagents": [
    { "name": "fact-checker", "description": "...", "content": "---\nmodel: ...\n---\n..." }
  ],
  "hooks": {                       // 直接透传到 <plugin>/hooks/hooks.json
    "PostToolUse": [ { "matcher": "Edit", "hooks": [ { "type": "command", "command": "..." } ] } ]
  }
}
```

- `201` → `Agent`。`custom_env` / `custom_args` / `mcp_config` / `skills` / `commands` / `subagents` / `hooks` 都是裸 JSON（对象/数组）。
- **MCP fold-in**：`mcp_config` 在 wire 上保持不变。Daemon 把它折进 plugin 树的 `.claude-plugin/plugin.json` 的 `mcpServers` 字段，**不再**产出 `<workdir>/.mcp.json`，CLI 也不再传 `--mcp-config`。一个 plugin 目录承载所有能力。
- **Hooks 信任模型**：hooks 内容**不做语义校验**（命令字符串就是 raw shell）。当前 agent owner == runtime owner，本机自负责。后续若上线跨用户 agent 分发（PluginHub），hooks 的信任模型必须重新设计。

#### Limits（service 层硬限制，超过即 400）

| 字段 | 上限 |
|------|------|
| `instructions` | 32 KB（响应里 `instructions_bytes` 告知客户端实际长度，可用于 8 KB 软警告） |
| `skills` | 最多 20 个，单个 content ≤ 64 KB |
| `commands` | 最多 20 个，单个 content ≤ 64 KB |
| `subagents` | 最多 20 个，单个 content ≤ 64 KB |
| `hooks` | 整个 JSON blob ≤ 32 KB，且必须解出为对象 |
| skill/command/subagent `name` | 必须匹配 `^[a-z][a-z0-9_-]{0,63}$`，**大小写不敏感唯一** |
| `custom_env` | key 必须以 `ANTHROPIC_` / `MCP_` / `CLAUDE_` 之一开头；禁用 `PATH` / `HOME` / `LD_PRELOAD` 等 |

### 单个 agent 详情

```
GET /api/v1/agents/{agent_id}
```

- `200` → `Agent`。响应里 `custom_env` / `custom_args` / `mcp_config` 已解码为对象/数组（与请求体形状对称）。
- `403` 不是工作区成员。
- `404` agent 不存在或已归档。

### 修改 agent

```
PATCH /api/v1/agents/{agent_id}
{
  "name"?:         "New",
  "avatar_url"?:   "",
  "description"?:  "",
  "instructions"?: "...",
  "model"?:        "claude-sonnet-4-6",
  "custom_env"?:   { "ANTHROPIC_API_KEY": "sk-..." },
  "custom_args"?:  ["--flag"],
  "mcp_config"?:   { "mcpServers": { ... } },
  "skills"?:       [ { "name": "...", "content": "..." } ],
  "commands"?:     [ { "name": "...", "content": "..." } ],
  "subagents"?:    [ { "name": "...", "content": "..." } ],
  "hooks"?:        { ... }
}
```

- `200` → `Agent`（与 list/get 同形）。
- `403` 不是 owner / editor。
- `handle` **不可改**（保持工作区内唯一约束的稳定性）。
- 语义：字段**省略或 `null`** = 保留原值；**`{}` / `[]`** = 显式清空。注意区分。
- `skills` / `commands` / `subagents` / `hooks` 都遵循同样的「省略保留、空清空」语义。

### 归档 agent

```
DELETE /api/v1/agents/{agent_id}
```

- `204` 软删除（`archived=true`），后续 list 接口不再返回该行。
- `403` 不是工作区 owner / editor。

---

## 项目 + 任务卡

### 项目

```
POST /api/v1/workspaces/{ws_id}/projects
{ "name": "Launch Plan", "description": "..." }
→ 201 Project

GET  /api/v1/workspaces/{ws_id}/projects
→ 200 [Project, ...]

GET  /api/v1/projects/{project_id}
→ 200 Project
```

### 任务卡

```
POST /api/v1/projects/{project_id}/tasks
{ "title": "Write press release", "summary": "...", "sort_order": 0 }
→ 201 TaskCard

GET  /api/v1/projects/{project_id}/tasks
→ 200 [TaskCard, ...]

PATCH /api/v1/tasks/{task_id}
{
  "status":  "open" | "in_progress" | "done" | "blocked" | "archived",  // optional
  "title":   "<new title>",                                              // optional; rejected if empty after trim
  "summary": "<new summary>",                                            // optional; "" is allowed (clears the field)
  "auto_callback": true | false                                          // optional; toggles cross-card auto-callback for this card
}
→ 204
// 四组字段都是可选；客户端只需要带要改的字段。status 与 title/summary
// 可以同时下发：服务端会先应用 status 再应用 title/summary，最后应用 auto_callback。
// title/summary 走的 sqlc 是 UpdateTaskCardMeta，nil 字段保持原值。
// auto_callback=true 时，该卡的 run 完成会自动向本 project 的 main 卡发跨卡回调（见下）。

POST /api/v1/tasks/{task_id}/cancel-run
→ 204             // 取消该任务卡当前活跃的 run（若有）

POST /api/v1/tasks/{task_id}/callback
→ 204             // 手动跨卡回调（"回调 Jeff" 按钮）
// 取该卡最新的终态 run（done/failed/canceled），向本 project 的 main 卡 append 一条
// role='system' 的 BRAINROT_CALLBACK 消息（含 run 状态 + 子卡 agent 最后那段话 + 深链），
// 唤醒 main 卡里的 Jeff 聚合。鉴权 owner/editor。
// 400 情形：该卡无终态 run；该卡本身是 main 卡；本 project 无 main 卡 / main 卡无 manager。
```

**`cancel-run` 语义（重要）**：

- **取消范围**：只取消该任务卡当前唯一的活跃 run（`status IN ('pending','claimed','running','awaiting_approval')`）。受 partial unique index `idx_task_queue_card_active` 保证，每张任务卡同一时刻**至多**一条活跃 run，因此不存在"批量取消"语义。
- **排队消息清除（同一事务）**：取消操作在同一数据库事务内，把该 card 上所有 `message.metadata.queued=true` 的用户消息的 `queued` 键删掉。这样未来某次成功 run 的 `Complete -> promoteQueued` 不会把被取消那一轮背后的旧排队消息"复活"成新 run。
- **排队消息处理**：被取消的 run 状态记为 `canceled`，**不会**触发自动晋升排队消息。换言之：取消之后，用户需**重新 @mention** agent 才会再次入队。⚠️ 这与"自动晋升"直觉不同，前端文案不要承诺"队列会接着跑"。
- **daemon 迟报保护**：daemon 若在收到取消通知前已完成处理并随后上报 `Complete(status='done')`，服务端会识别到 run 已处于终态（`canceled`）并**静默丢弃**该报告，不会把 status 翻回 `done`。
- **审批联动**：若取消时 run 处于 `awaiting_approval`，对应的 `ApprovalRequest` 行状态**不会**被自动改写（仍是 `pending`），但 daemon 已被通知该 run 终止；sweeper 最终会按 TTL 把它打 `timeout`。
- **并发幂等性**：多次调用幂等——后续调用 SQL UPDATE 命中 0 行，service 当前会因 `pgx.ErrNoRows` 返回 400。前端遇到这种 400 视作"已被人取消过"处理即可。
- **WS 通知**：取消完成后通过 daemon 通道触发 `run.completed` (`status="canceled"`)；前端用它来 toast "X 的运行已取消"，**不需要**响应体里带 `run_id`。
- **返回值**：当前为 `204 No Content`；不返回 `run_id`。改成 `200 + {"canceled_run_id":"..."}` 的提案 still pending（参见 BACKEND_GAPS #16）。

---

## 消息（核心 — 触发 agent）

任务卡内一条对话线。`@handle` 会在 body 解析为 `mentions[]`（agent ID 数组），由后端入队为 run。

### 列出消息（历史 / 分页）

```
GET /api/v1/tasks/{task_id}/messages
GET /api/v1/tasks/{task_id}/messages?before=<RFC3339Nano>&limit=N    // cursor 分页
```

- **不带任何参数**：返回 `Message[]`，按 `created_at` **升序**，全量无分页（旧行为，前端兼容）。⚠️ 长 task 下一次能拉出数千行 message，**生产前端建议始终带 `limit`**。
- **带 `limit`（推荐，长流场景）**：返回 `{ "messages": Message[], "next_cursor": "<RFC3339Nano>" | "" }`。
  - `messages` 仍按 `created_at` **升序**（直接 append 到聊天流末端）。
  - `next_cursor` 是本批最早一条的 `created_at`；再次请求时作 `before=` 传入；为空 (`""`) 表示已到头。
  - `limit` 上限 `500`，缺省 `50`。
- `403` 不是任务所属工作区成员（或任务不存在 — service 层用 `ErrForbidden` 兜底，不区分）。
- `400` `before` 不是合法 RFC3339Nano。

### 追加消息

```
POST /api/v1/tasks/{task_id}/messages
{
  "content": {
    "text": "@writer 请草拟一段开场白",
    "mentions": ["<agent_uuid>", "<agent_uuid_2>"]    // 直接传 agent ID，不是 handle
  }
}
```

- `201` →

```jsonc
{
  "message": Message,                              // 见对象表
  "runs": [
    { "RunID": "<uuid>", "AgentID": "<uuid>", "RuntimeID": "<uuid>" },
    ...
  ]
}
```

每个被 mention 的 agent 都会产生一个 run；如果该任务卡已有同 agent 的活跃 run，新消息会被打 `metadata.queued=true`，等当前 run 完成后自动晋升。

### 消息内容（content / metadata 都是结构化对象）

`Message.content` 和 `Message.metadata` 在 JSON 响应里都是**已解码的对象**——服务端在 `writeJSON` 之前用 `MessageView` 把 jsonb 列反序列化。前端可以直接 `message.content.text` / `message.metadata.queued`，**不要**再 `atob` + `JSON.parse`。

`content` 内的字段约定：

| `content.type` | 来源 | 关键字段 |
|---|---|---|
| 缺省（用户消息） | 用户发送 | `text` (string), `mentions` (uuid[]) |
| `"system"` | claude stream | `payload` 是 stringified JSON，包含 `type`, `subtype` 等 |
| `"assistant_text"` | claude stream | `payload` 是 stringified `{"text":"..."}` |
| `"tool_use"` | claude stream | `payload` 含 `tool_name`, `tool_use_id`, `input` |
| `"tool_result"` | claude stream | `payload` 含 `tool_use_id`, `is_error`, `content` |
| `"permission_request"` | server（创建审批时同步写入） | payload: `approval_id`, `tool_name`, `tool_input`, `expires_at`, `agent_id`, `agent_handle`。前端可用此消息在聊天流就地渲染审批卡。同时会发 WS `approval.requested` 事件。 |
| `"thinking"` | claude stream | `payload.text` 是思考内容 |
| `"result"` | claude stream | 标记 run 结束，`payload.duration_ms`, `payload.result` |
| `"rate_limit_event"` | claude stream | 速率限制提示 |

`metadata` 关键字段：

| 字段 | 含义 |
|---|---|
| `queued` (bool) | 用户消息发出时已有同卡活跃 run，被打成"排队"；当前 run 完成后会被 `promoteQueued` 自动晋升。 |
| `promoted_agents` (uuid[]) | 已经为该排队消息派工过的 agent ID 列表，幂等去重防止 promote 二次入队。 |

提取助手文本的 SQL 形式作参考：`(content->>'payload')::jsonb->>'text'`。

---

## 审批

`tool_use` 是受限工具时（agent 配置里默认所有写操作都要审批），daemon 会创建一条 `ApprovalRequest`。前端需要让用户决策然后回传：

```
POST /api/v1/approvals/{approval_id}/decide
{
  "decision": "approved" | "denied" | "approved_with_edits",
  "note":     "可选说明"                            // 显示给 agent
}
→ 200 ApprovalRequest
```

- 决策窗口默认 1 小时；超时会被 sweeper 标 `timeout` 并让 run 失败。
- 审批的 `tool_input` 字段仍是 jsonb-as-`[]byte`（base64）—— 与 message 的 `content`/`metadata` 不同，本批未顺手解码。前端读 REST 响应里的 `ApprovalRequest.tool_input` 时仍需 `JSON.parse(atob(...))`；WS `approval.requested` 事件的 payload 里则是已解码的对象（见对应章节）。

### 列出任务的审批历史

```
GET /api/v1/tasks/{task_id}/approvals
```

- `200` → `TaskApprovalItem[]`，按 `created_at DESC`。`TaskApprovalItem` = `ApprovalRequest` 所有字段 + `agent_id` + `agent_handle`（避免前端 N+1 反查 agent）。
- `403` 不是任务所属工作区成员。

### 工作区审批 hub（跨任务）

```
GET /api/v1/workspaces/{ws_id}/approvals?status=pending|approved|denied|timeout|approved_with_edits
```

- `200` → `ApprovalHubItem[]`：每条是 `ApprovalRequest` 的所有字段 + `project_id` + `project_name` + `task_id` + `task_title` + `agent_id` + `agent_handle`，按 `created_at DESC`。
- 不带 `status` 参数 → 返回工作区内所有审批（不过滤）。
- `403` 不是工作区成员。

### 当前用户跨工作区 pending 审批

```
GET /api/v1/me/pending-approvals                  // 全量
GET /api/v1/me/pending-approvals?count_only=1     // 只算数
```

- 默认 `200` → 裸 `PendingItem[]`（与 ws-scope `/workspaces/{ws}/approvals` 风格对齐）。`PendingItem` 是 `ApprovalHubItem` + `workspace_id`。
- `count_only=1` → `{ "count": N }`，省去 join；用于 navbar bell badge。
- 语义：扫调用者所有 workspace membership 下 `status='pending'` 且 `expires_at > now()` 的审批。
- ⚠️ 历史变更：本接口默认形态原为 `{count, items}` 包裹，2026-05-19 起改为裸数组。前端如还在解 `r.items`，会拿到 `undefined`。

---

## 资产（项目级文件上传）

```
POST /api/v1/projects/{project_id}/assets
Content-Type: multipart/form-data
  file=<binary>
→ 201 Asset
```

- 限制 100 MB；MIME 由 form 决定。
- agent 触发期间生成的产物走另一条线（artifacts），由 daemon 直接上传，前端只读。

### 列出项目资产

```
GET /api/v1/projects/{project_id}/assets
```

- `200` → `Asset[]`，按 `created_at DESC`。
- `403` 不是项目所属工作区成员。

### 列出任务产出 (artifacts)

```
GET /api/v1/tasks/{task_id}/artifacts
```

- `200` → `Artifact[]`，按 `created_at DESC`；`excluded=true` 的不返回。
- `403` 不是任务所属工作区成员。

### 切换 artifact 排除状态

```
PATCH /api/v1/artifacts/{artifact_id}
{ "excluded": true }
```

- `204` 成功。
- `400` 请求体缺 `excluded` 字段 / 非法 JSON。
- `403` 调用者是 viewer（仅 owner / editor 可改）。
- `404` artifact 不存在。

被标 `excluded=true` 的 artifact 不会出现在 `GET /tasks/{task_id}/artifacts` 列表里；再 PATCH 回 `false` 即可恢复。

### 读取 artifact / asset 原始字节 (blob, gap-31)

```
GET /api/v1/artifacts/{artifact_id}/blob
GET /api/v1/assets/{asset_id}/blob
```

面向用户的原始字节端点，供前端内联预览图片 / PDF（`<img src>` / PDF.js）。两端点行为一致：

- 鉴权：任意工作区成员（owner / editor / viewer 均可读）。
- `200` → 完整字节流；`Content-Type` 取自行的 `mime_type`（空则 `application/octet-stream`），`Content-Disposition: inline; filename="…"`，`ETag: "<sha256>"`，`Accept-Ranges: bytes`。
- `206` → 合法 `Range: bytes=<start>-<end>` 命中（由 `http.ServeContent` 产出 `Content-Range`）。
- `304` → `If-None-Match` 命中 `ETag`。
- `416` → `Range` 越界。
- `400` → `artifact_id` / `asset_id` 非合法 uuid。
- `401` → 无有效会话（`RequireSession` 拦截）。
- `403` → 已登录但非该资源所属工作区成员。
- `404` → 资源不存在（先查行，不存在直接 404，不泄露存在性）。

被 `excluded=true` 标记的 artifact **仍可经 `/blob` 读取**（excluded 只控制列表可见性 / daemon 注入，不是访问控制）。asset 的旧下载路由 `GET /projects/{project_id}/assets/{asset_id}` 仍保留给 desktop 使用。

### 列出任务的 run 历史

```
GET /api/v1/tasks/{task_id}/runs
```

- `200` → `RunView[]`，按 `created_at DESC`。
- `403` 不是任务所属工作区成员。

`RunView` 字段：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | uuid | run id |
| `workspace_id` / `task_card_id` / `agent_id` / `runtime_id` | uuid | 关联 |
| `trigger_message_id` | uuid \| null | 触发本 run 的用户消息 |
| `session_id` | pgtype.Text | claude session resume token |
| `status` | string | `pending` / `claimed` / `running` / `awaiting_approval` / `done` / `canceled` / `failed` |
| `error` | pgtype.Text | 失败原因（`runtime_offline` 表示 sweeper 因 runtime 离线判失败） |
| `created_at` / `claimed_at` / `started_at` / `finished_at` | time | 生命周期戳 |

⚠️ **不返回 `agent_snapshot` 和 `metadata`**：`agent_snapshot` 内嵌 agent 的 `custom_env`（含 API key），裸返回会让 workspace viewer 拿到密钥；`metadata` 是 server 内部状态（如 promote 进度），不暴露给客户端。

---

## 实时事件 WebSocket

```
GET /ws
Upgrade: websocket
Cookie: brainrot_session=...
```

握手必须带 session cookie（与 HTTP 同一套）。连上后默认**不订阅任何房间**，需要客户端发送订阅消息。

### 客户端 → 服务端

```jsonc
// 订阅
{ "type": "subscribe",   "scope": "workspace" | "project" | "task", "id": "<uuid>" }
// 取消
{ "type": "unsubscribe", "scope": "...",                            "id": "<uuid>" }
```

- 一个连接可以同时订阅多个房间。
- scope 的 `id` 是对应资源的 UUID（如 task scope 就是 task_card_id）。

### 服务端 → 客户端

事件统一形如：

```jsonc
{ "type": "<event>", "scope": "<scope>", "id": "<uuid>", "payload": { ... } }
```

| `type` | scope | 触发时机 | payload 主要字段 |
|---|---|---|---|
| `task.created` | `project` | 任务卡新建 | `task`: TaskCard |
| `task.updated` | `project` | 状态/字段变更 | `task`: TaskCard |
| `message.appended` | `task` | 用户/agent 消息新增 | `message`: Message, `runs`: EnqueuedRun[]（user）或 `message_id`+`seq`+`content`（agent） |
| `run.completed` | `task` | run 终止 | `run_id`, `status` (`done`/`failed`/`canceled`), `error` |
| `task.callback` | `task` | 跨卡回调落到 main 卡 | `child_card_id`, `run_id`, `status`；scope 的 `id` 是 **main 卡** id。子卡 run 完成后服务端把回调系统消息 append 到 main 卡时发出，前端可用来提示"Jeff 收到了一个回调"。 |
| `approval.requested` | `task` | 新审批请求 | `approval_id`, `run_id`, `tool_name`, `tool_input`, `expires_at`, `agent_id`, `agent_handle` |
| `approval.decided` | `task` | 审批决策 | `approval_id`, `decision`, `note` |
| `asset.added` | `project` | 项目资产上传完成 | `asset`: Asset |
| `artifact.added` | `project` | agent 产物上传完成 | `artifact`: Artifact |
| `runtime.online` | `workspace` | daemon 上线 | `runtime_id` |
| `runtime.offline` | `workspace` | daemon 心跳过期 | `runtime_id` |

> ⚠️ `approval.requested` 事件里的 `tool_input` 是**解码后的 JSON 对象**（直接在 payload 里），而 REST `ApprovalRequest.tool_input` 是 base64 编码的字符串。前端处理 WS 事件时**不要**再 `atob()`。

### Ping / 重连建议

- 服务端每 45s 发一次 ping，连接保持。
- 读超时为 2 分钟（pong 重置），客户端**不需要**主动发 ping。
- 断线后 exponential backoff 重连，重连完成后**重新发送一次所有订阅**。

---

## 对象 schema

> 字段名都是 JSON 形态（snake_case，除非另注）。可空字段在响应里要么省略，要么为 `null` / `""`。

### Workspace
```ts
{
  id: string, name: string, slug: string,
  owner_id: string, created_at: string, updated_at: string
}
```

### Agent
```ts
{
  id: string, workspace_id: string, runtime_id: string,
  handle: string, name: string, avatar_url: string | null,
  description: string, instructions: string,
  instructions_bytes: number,              // len(instructions)，给客户端做软警告
  plugin_name?: string,                    // 省略则 daemon 端 derive 自 handle
  backend_type: "claude",
  model: string | null,
  custom_env:  { [k: string]: string },   // 已解码对象
  custom_args: string[],                   // 已解码数组
  mcp_config:  Record<string, any>,        // 已解码对象；daemon 把它折进 plugin.json.mcpServers
  skills:    { name: string, description?: string, content: string }[],
  commands:  { name: string, description?: string, content: string }[],
  subagents: { name: string, description?: string, content: string }[],
  hooks:     Record<string, any>,         // 已解码对象；空对象 {} = 未配置 hooks
  archived: boolean,
  created_at: string, updated_at: string
}
```

### Project
```ts
{
  id: string, workspace_id: string,
  name: string, description: string,
  archived: boolean, created_by: string,
  created_at: string, updated_at: string
}
```

### TaskCard
```ts
{
  id: string, project_id: string,
  title: string, summary: string,
  status: "open" | "in_progress" | "done" | "blocked" | "archived",
  sort_order: number,
  created_by: string,
  created_at: string, updated_at: string,
  done_at: string | null,
  kind: "main" | "normal",            // "main" = 本 project 自动创建的总管卡（住 Jeff）；"normal" = 普通卡。每 project 恰好一张 main 卡，随 project 自动创建，不可删。
  manager_agent_id: string | null,    // 仅 main 卡非空：本卡的内置 Jeff agent uuid（跨卡回调要唤醒的对象）。normal 卡为 null。
  auto_callback: boolean,             // true = 本卡 run 完成时自动向本 project 的 main 卡发跨卡回调。
  busy: boolean,             // 只在 list 接口返回；true = 该卡有 pending/claimed/running/awaiting_approval 的 run
  agents: string[]           // 只在 list 接口返回；该卡历史上派过工的所有 agent uuid（DISTINCT，来自 agent_task_queue）。空数组 = 尚未触发过任何 agent。前端用这个字段渲染任务卡底部的 agent 头像组。
}
```

### Message
```ts
{
  id: string, task_card_id: string,
  role: "user" | "agent" | "system",
  author_user_id:  string | null,
  author_agent_id: string | null,
  content:  Record<string, any>,  // 已解码对象（见上面"消息内容"小节）
  task_run_id: string | null,     // agent 消息会带 run_id
  seq: number | null,             // agent 消息流内序号；user 消息为 null
  metadata: Record<string, any>,  // 已解码对象；user 排队会含 {"queued":true,"promoted_agents":[...]}
  created_at: string
}
```

### EnqueuedRun
```ts
{ RunID: string, AgentID: string, RuntimeID: string }
```

注意字段是 PascalCase（Go 字段名直出），不是 snake_case。

### ApprovalRequest
```ts
{
  id: string, run_id: string, task_card_id: string,
  tool_name: string,
  tool_input: string,                 // base64 编码的 jsonb
  status: "pending" | "approved" | "denied" | "approved_with_edits" | "timeout",
  decided_by:    string | null,
  decided_at:    string | null,
  decision_note: string | null,
  created_at: string, expires_at: string
}
```

### Asset / Artifact
```ts
// 共同字段
{
  id: string, project_id: string,
  filename: string, mime_type: string,
  size_bytes: number, blob_key: string, sha256: string,
  created_at: string
}
// Asset 额外: uploaded_by
// Artifact 额外: task_card_id, task_run_id, source, excluded
```

### AgentRuntime（daemon 元数据，供前端展示）
```ts
{
  id: string, workspace_id: string,
  user_id: string,                 // 这个 runtime 跑在哪个 workspace 成员的机器上
  name: string,
  host: string | null, os: string | null, arch: string | null,
  capacity: number,
  revoked: boolean,
  online:  boolean,
  last_heartbeat: string | null,
  created_at: string
}
```

> `secret_hash` **不**在响应里，仅服务端用于鉴权 daemon 长连接。前端把 `user_id` 与 `GET /workspaces/{id}/members` 返回的列表 join，就能展示「这是谁的机器」。

> 列出 runtime 的 REST 是 `GET /api/v1/workspaces/{ws_id}/runtimes`（见上文）。WS `runtime.online`/`runtime.offline` 事件用于维护增量。

---

## 鉴权矩阵

下面这张表是从 service 层 `requireRole(...)` 调用反推出来的，描述每个**写接口**实际要求的 workspace role。角色等级：`owner > editor > viewer`（`viewer` 只读）。

| Endpoint | 需要的 role | 失败码 | 备注 |
|---|---|---|---|
| `POST /auth/register`, `POST /auth/login`, `POST /auth/logout` | — | — | 无需 session |
| `GET /me`, `GET /me/pending-approvals` | 任意已登录 | `401` | |
| `POST /workspaces` | 任意已登录 | `401` | 创建者自动成为 `owner` |
| `GET /workspaces`, `GET /workspaces/{id}` | 调用者必须是该 ws 成员 | `403` | |
| `PATCH /workspaces/{id}` (name/slug) | `owner` | `403` | |
| `POST /workspaces/{id}/members` | `owner` | `403` / `409`(已是成员) | |
| `POST /workspaces/{id}/invitations` | `owner` | `403` / `404`(用户未注册) / `409`(已是成员) | |
| `GET /workspaces/{id}/members` | 任意成员 | `403` | |
| `PATCH /workspaces/{id}/members/{user_id}` | `owner` | `403` | 改 role |
| `DELETE /workspaces/{id}/members/{user_id}` | `owner` | `403` | |
| `POST /workspaces/{id}/install-tokens` | 任意成员（owner/editor/viewer） | `403` | daemon 是 per-(user, workspace) 本机资源 |
| `GET /workspaces/{id}/runtimes` | 任意成员（owner/editor/viewer） | `403` | |
| `GET /workspaces/{id}/agents` | 任意成员 | `403` | |
| `POST /workspaces/{id}/agents` | 任意成员 + **必须是 runtime 的归属用户** | `403` | 只能在自己的机器上发布 agent |
| `GET /agents/{id}` | 任意 ws 成员 | `403` / `404` | |
| `PATCH /agents/{id}` | **agent 跑在哪个用户的 runtime 上** | `403` | self-only：发布者本人才能改 |
| `DELETE /agents/{id}` | **agent 跑在哪个用户的 runtime 上** | `403` | self-only：发布者本人才能归档 |
| `POST /workspaces/{id}/projects` | `owner` / `editor` | `403` | |
| `GET /workspaces/{id}/projects` | 任意成员 | `403` | |
| `GET /workspaces/{id}/approvals` | 任意成员 | `403` | |
| `GET /projects/{id}` | 任意 ws 成员 | `403` | |
| `POST /projects/{id}/tasks` | `owner` / `editor` | `403` | |
| `GET /projects/{id}/tasks` | 任意 ws 成员 | `403` | |
| `POST /projects/{id}/assets` | `owner` / `editor` | `403` | upload |
| `GET /projects/{id}/assets` | 任意 ws 成员 | `403` | |
| `PATCH /tasks/{id}` (status / title / summary) | `owner` / `editor` | `403` | |
| `POST /tasks/{id}/cancel-run` | `owner` / `editor` | `403` | |
| `POST /tasks/{id}/callback` | `owner` / `editor` | `403` | 跨卡回调 Jeff |
| `GET /tasks/{id}/messages` | 任意 ws 成员 | `403` | |
| `POST /tasks/{id}/messages` | `owner` / `editor` | `403` | 触发 agent |
| `GET /tasks/{id}/artifacts` | 任意 ws 成员 | `403` | |
| `PATCH /artifacts/{id}` | `owner` / `editor` | `403` | viewer 不可改 excluded；未知 id → `404` |
| `GET /tasks/{id}/approvals` | 任意 ws 成员 | `403` | |
| `GET /tasks/{id}/runs` | 任意 ws 成员 | `403` | run 历史，不含 agent_snapshot |
| `POST /approvals/{id}/decide` | `owner` / `editor` | `403` | |
| `DELETE /workspaces/{id}/members/me` | 任意成员（自助离开） | `403` / `409` | `403` 非成员；`409` 调用者是唯一 owner |
| `POST /projects/{id}/publish` | `owner` / `editor` | `403` | 把 project 注册为 template |
| `POST /templates/{id}/versions` | template 所属 ws 的 `owner` / `editor` | `403` / `409`(version 重复) | 冻结当前状态为新版本 |
| `PATCH /templates/{id}/visibility` | template 所属 ws 的 `owner` / `editor` | `403` | 上架/下架全局市场 |
| `GET /workspaces/{id}/templates` | 任意 ws 成员 | `403` | |
| `GET /marketplace/projects`, `GET /marketplace/projects/{id}` | 任意已登录 | `401` / `404`(非公开) | 全局发现 |
| `POST /workspaces/{id}/project-forks` | 目标 ws 的 `owner` / `editor` | `403` / `404`(template 非公开) | fork template 进来 |

## 错误模型

所有错误用纯文本响应体（`text/plain`）+ HTTP 状态码，**不是** JSON envelope。常见码：

| 状态 | 含义 |
|---|---|
| `400` | 请求体不合法 / 业务前置失败 |
| `401` | 未登录 / cookie 过期 |
| `403` | 越权（不是工作区成员 / owner） |
| `404` | 资源不存在 |
| `409` | 冲突（如同一 run 已有 pending 审批） |
| `410` | 安装 token 已失效 |
| `413` | 上传超出 100 MB |
| `500` | 服务器错（应该在前端做兜底重试 + 提示） |

前端模式建议：

```ts
const resp = await fetch(url, { credentials: 'include', ... });
if (!resp.ok) {
  const msg = await resp.text();
  throw new Error(`${resp.status} ${msg}`);
}
return resp.json();
```

---

## 典型前端流程（端到端）

1. **登录** → cookie 落地。
2. **`GET /me`** → 拿到 user.id。
3. **列工作区** *(待加 REST，现在通过 db 或新建获取)*；选一个 ws_id。
4. **列项目** `GET /workspaces/{ws_id}/projects`，选一个 project_id。
5. **列任务卡** `GET /projects/{project_id}/tasks`，选一个 task_id。
6. **列工作区 agent** `GET /workspaces/{ws_id}/agents`，用来渲染 @mention 候选列表（按 `handle` 模糊匹配）。
7. **拉历史消息** `GET /tasks/{task_id}/messages`，按 `created_at` 升序渲染初始流。
8. **WS 连接 `/ws`，订阅** `{scope:"task", id: task_id}` 以及 `{scope:"project", id: project_id}`，对增量 `message.appended` 与历史按 `id` 去重合并。
9. **发消息** `POST /tasks/{task_id}/messages`，body 里 mentions 写要 @ 的 agent uuid。
10. **监听 WS** 事件：
    - `message.appended` 增量渲染聊天流；
    - `approval.requested` 弹审批 UI；
    - `run.completed` 把"正在思考"loading 关掉，刷新任务状态。
11. **审批** 时 `POST /approvals/{id}/decide`。
12. **任务完成** 时 `PATCH /tasks/{id}` 设 `status: "done"`。

---

## 速查 cheat sheet

```http
POST   /api/v1/auth/register
POST   /api/v1/auth/login
POST   /api/v1/auth/logout
GET    /api/v1/me
GET    /api/v1/me/pending-approvals

GET    /api/v1/workspaces
POST   /api/v1/workspaces
GET    /api/v1/workspaces/{ws_id}
PATCH  /api/v1/workspaces/{ws_id}
POST   /api/v1/workspaces/{ws_id}/members
GET    /api/v1/workspaces/{ws_id}/members
PATCH  /api/v1/workspaces/{ws_id}/members/{user_id}
DELETE /api/v1/workspaces/{ws_id}/members/{user_id}
POST   /api/v1/workspaces/{ws_id}/invitations
POST   /api/v1/workspaces/{ws_id}/install-tokens
GET    /api/v1/workspaces/{ws_id}/runtimes
GET    /api/v1/workspaces/{ws_id}/agents
POST   /api/v1/workspaces/{ws_id}/agents
GET    /api/v1/agents/{agent_id}
PATCH  /api/v1/agents/{agent_id}
DELETE /api/v1/agents/{agent_id}
POST   /api/v1/workspaces/{ws_id}/projects
GET    /api/v1/workspaces/{ws_id}/projects
GET    /api/v1/workspaces/{ws_id}/approvals

GET    /api/v1/projects/{project_id}
POST   /api/v1/projects/{project_id}/tasks
GET    /api/v1/projects/{project_id}/tasks
POST   /api/v1/projects/{project_id}/assets
GET    /api/v1/projects/{project_id}/assets

PATCH  /api/v1/tasks/{task_id}
POST   /api/v1/tasks/{task_id}/cancel-run
POST   /api/v1/tasks/{task_id}/callback
GET    /api/v1/tasks/{task_id}/messages
POST   /api/v1/tasks/{task_id}/messages
GET    /api/v1/tasks/{task_id}/artifacts
GET    /api/v1/tasks/{task_id}/approvals
GET    /api/v1/tasks/{task_id}/runs

POST   /api/v1/approvals/{approval_id}/decide

POST   /api/v1/projects/{project_id}/publish
POST   /api/v1/templates/{template_id}/versions
PATCH  /api/v1/templates/{template_id}/visibility
GET    /api/v1/workspaces/{ws_id}/templates
GET    /api/v1/marketplace/projects
GET    /api/v1/marketplace/projects/{template_id}
POST   /api/v1/workspaces/{ws_id}/project-forks

GET    /ws                                              // WebSocket
```

---

## Friends

Friend graph + email-based user discovery. All endpoints require an authenticated session.

### POST /api/v1/users/search

Exact-match user lookup by email. Used to find people to friend.

**Request body:** `{"email": "alice@example.com"}`
**Success (200):** `UserSummary` JSON — `{id, name, email, avatar_url?, relationship_status}` where `relationship_status ∈ {"none","pending_outgoing","pending_incoming","accepted","blocked_by_me","blocked_by_them"}`.
**Errors:**
- 400 `email required`
- 404 `user_not_found` — also returned when the target has blocked the caller (leakage prevention; the caller cannot distinguish "doesn't exist" from "has blocked me").

### GET /api/v1/friends

List all accepted friends.

**Success (200):** `UserSummary[]`. Each entry has `relationship_status = "accepted"`.

### GET /api/v1/friends/requests

List pending incoming friend requests (people who sent me a request I haven't yet accepted/declined).

**Success (200):** `UserSummary[]` with `relationship_status = "pending_incoming"`.

### POST /api/v1/friends/requests

Send a friend request.

**Request body:** `{"to_user_id": "<uuid>"}`
**Success (204):** No content.
**Errors:**
- 400 `bad json` / `self_target` (caller is self)
- 403 `blocked` — target has blocked me
- 409 `friend: already friends` / `friend: request already pending` / `already_blocked` (caller has blocked target)

**WS event emitted:** `friend.request.sent` to target user scope.

### PATCH /api/v1/friends/requests/{from_user_id}

Accept or decline a pending request from `from_user_id`.

**Request body:** `{"action": "accept"}` or `{"action": "decline"}`
**Success (204):** No content.
**Errors:** 400 on bad action, on no-such-pending, on bad UUID.

**WS event emitted:** `friend.request.accepted` or `friend.request.declined` to requester's user scope. Accept also lazily creates a conversation row.

### DELETE /api/v1/friends/{user_id}

Unfriend. Keeps DM history intact (per spec).

**Success (204).** Error 400 if no accepted relationship.

**WS event:** `friend.removed` to other party's user scope.

### POST /api/v1/friends/{user_id}/block

Block a user. Silent — no WS event emitted to the blocked party. Atomically deletes any pending workspace invitations between the pair.

**Success (204).** 400 `self_target` if blocking self.

### DELETE /api/v1/friends/{user_id}/block

Unblock. Silent — no WS event.

**Success (204).** No-op if not currently blocking that user.

### GET /api/v1/friends/blocked

List users I have blocked.

**Success (200):** `UserSummary[]` with `relationship_status = "blocked_by_me"`.

---

## Workspace Invitations (v2)

Replaces the old `POST /workspaces/{ws_id}/invitations` `{email, role}` flow. Inviter and invitee must be accepted friends, and the invitee must explicitly accept before joining.

### POST /api/v1/workspaces/{ws_id}/invitations

Owner-only. Create a pending invitation for an existing friend.

**Request body:** `{"invitee_user_id": "<uuid>", "role": "editor"}` — role ∈ {`owner`, `editor`, `viewer`}.
**Success (204).**
**Errors:**
- 400 bad ws_id / bad json / unknown role
- 403 `forbidden` (caller not owner) / `not_friends`
- 409 `invitee_blocked_inviter` (UI: "user has declined to receive invitations from you") / `already_member` / `invitation_exists` (duplicate pending)

**WS event:** `workspace.invitation.created` to invitee's user scope.

### GET /api/v1/workspaces/{ws_id}/invitations

Owner-only. List pending invitations on this workspace.

**Success (200):** `InvitationView[]` — `{id, workspace_id, inviter_id, invitee_id, invitee_name, invitee_email, role, created_at}`.

### DELETE /api/v1/workspaces/{ws_id}/invitations/{inv_id}

Owner-only. Revoke a pending invitation.

**Success (204).** **WS event:** `workspace.invitation.revoked` to invitee's user scope.

### GET /api/v1/invitations

List my incoming invitations (across all workspaces).

**Success (200):** `InvitationView[]` — includes `workspace_name`, `workspace_slug`, `inviter_name` for display.

### PATCH /api/v1/invitations/{inv_id}

Accept or decline a workspace invitation. Only the invitee can call this.

**Request body:** `{"action": "accept"}` or `{"action": "decline"}`
**Success (204).** Accept is atomic: creates `workspace_member` + deletes the invitation in one transaction.

**WS events:**
- Accept: `workspace.invitation.accepted` to inviter's user scope AND to the workspace scope (so all current members see the new member).
- Decline: `workspace.invitation.declined` to inviter's user scope.

---

## Direct Messages

1:1 text DM between accepted friends. Read state is per-user and monotonic.

### GET /api/v1/conversations

List my conversations sorted by `last_message_at DESC NULLS LAST`.

**Success (200):** `ConvSummary[]` — `{id, peer: UserSummary, last_message_preview?, last_message_at?, unread_count}`.

### POST /api/v1/conversations

Send a DM. Lazy-creates the conversation row if needed.

**Request body:** `{"peer_user_id": "<uuid>", "body": "text"}`
**Success (200):** `DirectMessage` — `{id, conversation_id, sender_id, body, created_at}`. `sender_id` is nullable (becomes null when the sender account is deleted).
**Errors:**
- 403 `not_friends` / `blocked` (either side has blocked)
- 400 bad json / empty body

**WS event:** `dm.sent` to BOTH participants' user scopes (sender included for multi-device sync). Payload: `{conversation_id, message: DirectMessage}`.

### GET /api/v1/conversations/{conv_id}/messages

Paginate messages in a conversation. Reverse chronological.

**Query params:**
- `before` (RFC3339): only return messages with `created_at < before`. Omit for "latest page".
- `limit` (int, default 50, max 200): page size.

**Success (200):** `DirectMessage[]` in DESC order.
**Errors:** 403 `forbidden` if caller is not a participant.

### POST /api/v1/conversations/{conv_id}/read

Mark the conversation read up to a timestamp. Monotonic (will not move the pointer backwards).

**Request body:** `{"up_to": "<RFC3339 timestamp>"}` — omit `up_to` (or pass zero) to mean "now".
**Success (204).**

**WS event:** `dm.read` to caller's own user scope only (multi-device badge sync).

---

## WebSocket events (new for friend / DM / invitation)

All events delivered on the `user` scope (auto-subscribed on WS connect):

| Event | Payload |
|---|---|
| `friend.request.sent` | `{from_id}` |
| `friend.request.accepted` | `{by_user_id}` |
| `friend.request.declined` | `{by_user_id}` |
| `friend.removed` | `{by_user_id}` |
| `workspace.invitation.created` | `{invitation_id, workspace_id, inviter_id, role}` |
| `workspace.invitation.accepted` | `{invitation_id, workspace_id, by_user_id}` (user scope) or `{user_id, role}` (workspace scope) |
| `workspace.invitation.declined` | `{invitation_id, workspace_id, by_user_id}` |
| `workspace.invitation.revoked` | `{invitation_id, workspace_id}` |
| `dm.sent` | `{conversation_id, message: DirectMessage}` |
| `dm.read` | `{conversation_id, last_read_at}` |

Block and unblock do NOT emit events — silent by design.

## Agent Marketplace

Cross-workspace agent sharing. A user publishes an agent from their own workspace; other workspace owners/editors browse the marketplace and "install" the agent into their workspace. Installed agents are @-callable in the target workspace; the task runs on the publisher's daemon (publisher pays Claude OAuth cost, provides compute).

### PATCH /api/v1/agents/{agent_id}/publish

Publish own agent to marketplace. Caller must be the agent owner (runtime.user_id == caller).

**Request body:** `{"description": "Strict code reviewer"}` — description is optional; if omitted, the agent's existing description is kept.
**Success (204).**
**Errors:** 403 `forbidden` (not the agent owner).

### PATCH /api/v1/agents/{agent_id}/unpublish

Hide own agent from marketplace search. Existing installs remain functional. Caller must be the agent owner.

**Success (204).** Errors: 403 `forbidden`.

### GET /api/v1/marketplace/agents

Browse public agents. Open to any logged-in user.

**Query params:**
- `q` (optional) — case-insensitive substring match against handle/name/description
- `limit` (default 20, max 100)
- `offset` (default 0)

**Success (200):** `PublicAgentView[]`:

```ts
{
  id: string,
  handle: string,
  name: string,
  avatar_url?: string,
  description: string,
  published_at?: string,
  install_count: number,
  publisher_id: string,
  publisher_name: string,
  publisher_avatar_url?: string,

  // Plugin capability summary (names + descriptions only; markdown bodies,
  // shell commands, and MCP server configs are NOT exposed — those are the
  // publisher's IP).
  skills:     { name: string, description?: string }[],
  commands:   { name: string, description?: string }[],
  subagents:  { name: string, description?: string }[],
  hooks_count: number,        // total matcher entries across all lifecycle events
  mcp_servers: string[]       // server names only, sorted; no command/args/env
}
```

`instructions`, full `mcp_config`, `custom_env`, `custom_args`, hook command strings, and skill/command/subagent **content bodies** are deliberately omitted. Installers see capability counts and names so they can judge what an agent does; the runtime they install it on never sees the bodies because the agent runs on the publisher's daemon.

### GET /api/v1/marketplace/agents/{agent_id}

Public agent detail. Returns same shape as Search row.
**Errors:** 404 `not_found` (private or archived).

### POST /api/v1/workspaces/{ws_id}/agent-installs

Install a public marketplace agent into a workspace. Caller must be owner/editor on the target workspace.

**Request body:** `{"source_agent_id": "<uuid>", "alias_handle": "my-reviewer"}` — `alias_handle` is optional. If null, the source agent's handle is used in the target workspace.
**Success (204).**
**Errors:**
- 403 `forbidden` (caller not owner/editor of target ws)
- 403 `not_public` (source agent not published)
- 409 `handle_conflict` (alias collides with own agent handle or existing install alias in target ws)
- 409 `already_installed` (this source agent already installed in this ws)

**WS event:** `agent.installed` to `ScopeWorkspace(target)`.

### GET /api/v1/workspaces/{ws_id}/agent-installs

List installed marketplace agents in a workspace. Any ws member.
**Success (200):** `InstallView[]` — `{id, workspace_id, source_agent_id, source_handle, source_name, source_avatar_url?, source_description, effective_handle, alias_handle?, publisher_id, publisher_name, installed_at}`.

### DELETE /api/v1/workspaces/{ws_id}/agent-installs/{install_id}

Uninstall. Caller must be owner/editor of `install.workspace_id`.
**Success (204).** Errors: 404 `not_found`, 403 `forbidden`.
**WS event:** `agent.uninstalled` to `ScopeWorkspace(install.workspace_id)`.

### GET /api/v1/workspaces/{ws_id}/agents (changed shape)

This existing endpoint now returns `AgentRefView[]` — a strict superset of the old `AgentView`. New fields:
- `effective_handle` (string) — the handle to use in @-mentions in this workspace (= alias for installs, = handle for own agents)
- `is_installed` (bool) — `true` if from marketplace, `false` if own
- `install_id` (uuid, only when installed)
- `publisher_workspace_id` (uuid) — the publisher's home workspace (= `workspace_id` for own agents)

The old `workspace_id` field on the response is set to the *viewing* workspace, not the publisher's, so the frontend can treat the list as "agents in current ws" uniformly.

### Cross-workspace task execution

When a user in wsB @-mentions an installed agent (`agent.runtime_id` points to publisher Alice in wsA), the `agent_task_queue` row is created with `runtime_id = alice's runtime`, `workspace_id = wsB`. Alice's daemon claims the task by runtime_id (workspace-agnostic), runs Claude CLI in her local workdir (path is `<WorkdirRoot>/_projects/<projectID>/cards/<cardShort>`, keyed by projectID + cardShort — projectID scoping avoids collisions with her own wsA tasks rather than a workspace prefix), and streams the result back via the standard `POST /api/daemon/runs/{run_id}/messages` path. The viewing workspace wsB sees the message live via task scope WS broadcast.

## Project Template Marketplace

Cross-workspace **project** sharing — the project-level parallel to the Agent Marketplace above. An owner/editor publishes a project as a `project_template`, freezes its current state (cards + agents + full chat history) into an immutable, versioned snapshot, and optionally lists it on the global marketplace. Other workspaces browse the marketplace and fork a template into a brand-new project of their own. Forks clone agents as fresh private rows bound to the forking workspace's own daemon, so no compute or IP crosses workspace boundaries (unlike installed marketplace *agents*, which run on the publisher's daemon).

The marketplace browse surface exposes a **capability summary only** — card titles, agent count, per-agent skill/command names+descriptions, and the version list. Instructions, hook bodies, MCP config, and skill/command/subagent content bodies are never exposed (the publisher's IP).

### POST /api/v1/projects/{project_id}/publish

Register a project as a template. Creates a new `project_template` (or reuses the existing one for this project) with visibility `private`. Caller must be owner/editor of the project's workspace.

**Request body:** `{"name"?: string, "description"?: string}` — both optional; default to the project's own name/description.
**Success (200):** `{id, owner_workspace_id, name, description, visibility, created_at}`.
**Errors:** 403 `forbidden` (not owner/editor of the project's workspace).

### POST /api/v1/templates/{template_id}/versions

Freeze the source project's current state (cards + agents + full chat history) into an immutable version. Caller must be owner/editor of the template's owner workspace.

**Request body:** `{"version": string}` — semver string, unique per template.
**Success (200):** `{id, template_id, version, checksum_sha256, created_at}`.
**Errors:** 403 `forbidden` (not owner/editor of the template's owner workspace); 409 on duplicate `version` for this template.

### PATCH /api/v1/templates/{template_id}/visibility

List/unlist the template on the global marketplace. Caller must own the template's workspace.

**Request body:** `{"public": boolean}`.
**Success (204).**
**Errors:** 403 `forbidden` (caller does not own the template's workspace).

### GET /api/v1/workspaces/{ws_id}/templates

List templates owned by this workspace. Any ws member may view.

**Success (200):** template list owned by `ws_id`.
**Errors:** 403 `forbidden` (not a ws member).

### GET /api/v1/marketplace/projects

Search public templates. Open to any logged-in user.

**Query params:**
- `q` (optional) — substring match against template name/description
- `limit` (optional) — page size
- `offset` (optional) — page offset

**Success (200):** `PublicTemplateView[]` — capability summary only: card titles, agent count, per-agent skill/command names+descriptions, and the version list. **No** instructions, hook bodies, or MCP config.

### GET /api/v1/marketplace/projects/{template_id}

Single public template detail — full version list plus the capability summary (same fields as the search row).
**Errors:** 404 `not_found` (private or unlisted).

### POST /api/v1/workspaces/{ws_id}/project-forks

Fork a template into this workspace. Caller must be owner/editor of the target workspace.

**Request body:** `{"template_id": "<uuid>", "version_id"?: "<uuid>"}` — `version_id` optional (defaults to the latest version). The forked project's name comes from the template manifest.
**Success (201):** the newly created project `{id, workspace_id, name, description, created_at}`.
**Errors:** 403 forbidden; 404 `not_found` (template not public / version not on this template).
**Errors:** 403 `forbidden` (caller not owner/editor of target ws).

Agents are cloned as new private rows bound to the workspace's default daemon (or left unbound if the workspace has none). Full chat history is cloned and re-grounded onto the new project's cards.

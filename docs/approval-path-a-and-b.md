# Agent 审批：路径 A（当前）+ 路径 B（未来）

**状态：** 决策文档
**日期：** 2026-05-20
**决策：** 短期落地路径 A；中长期演进到路径 B；路径 C/D 暂不考虑

**关联：**
- `docs/test-design-approval-flow.md` —— 审批协议真相的测试套件设计
- `docs/agent-instructions-and-skills-proposal.md` —— Phase 1/2 已落地
- `internal/daemon/backend/claude/approval_cli_test.go` / `approval_bypass_cli_test.go` —— 已跑过的对照实验

---

## 背景：为什么需要决策

裸 spawn `claude` CLI（不走 Agent SDK）+ `--input-format stream-json` + `--permission-mode default` 的组合下：

- Claude CLI **不发** `permission_request` 事件——这种事件类型只在 Agent SDK 内部 IPC 里存在，不在 stream-json 流里
- 工具调用走到 `canUseTool` 那一步时没人接听，CLI **自己合成** `tool_result{is_error:true, "you haven't granted it yet"}` 兜底，run 还会标记 `is_error:false / stop_reason:end_turn`
- 结果：**agent 写不了文件**，但 brainrot 看不出来；agent 回 "done"，owner 以为成功了

brainrot 现有的 `permission_request` 解析分支、`WriteApproval` 方法、`runner.handlePermissionRequest` 全是**死代码**，基于一份从未存在过的协议假设构造。

---

## 路径 A：bypassPermissions + deny rules（**短期落地**）

### A.1 做什么

1. **默认开 `--permission-mode bypassPermissions`**——brainrot daemon 在 spawn 时永远附加这个 flag，agent 至少能写文件 / 跑命令
2. **暴露 `--disallowedTools` 到 agent 配置**——让 owner 在 brainrot UI 上为每个 agent 设置一份"硬禁用列表"，比如：
   - `Bash(rm -rf *)` 禁删除
   - `Bash(curl *)`、`Bash(wget *)` 禁外网拉东西
   - `Write(/etc/*)`、`Write(C:/Windows/*)` 禁写系统目录
3. **文档化"该 agent 是被信任的整体"**——owner 在创建 agent 时明确这个 agent 在 workspace 里被全信任，没有逐工具审批

### A.2 deny rules 在 bypassPermissions 下仍生效

来自官方文档（agent-sdk/permissions）：

> Deny rules behave differently depending on whether they name a tool or scope a pattern within one.
>
> `disallowed_tools=["Bash(rm *)"]` — Bash stays available. Calls matching `rm *` are denied in **every permission mode, including `bypassPermissions`**.

这一点是路径 A 的关键安全网——bypassPermissions 不等于"完全放飞"，可以叠加 deny pattern。

### A.3 改动清单

| 文件 | 改动 |
|---|---|
| `internal/daemon/backend/claude/claude.go` | `Execute()` 的 `args` 默认加 `--permission-mode bypassPermissions`；如果 task.CustomArgs 已经显式指定了 permission-mode 就不覆盖 |
| `migrations/000008_agent_disallowed_tools.{up,down}.sql` | agent 表加 `disallowed_tools JSONB NOT NULL DEFAULT '[]'` |
| `pkg/db/queries/agents.sql` | Create/Update 加 disallowed_tools 列 |
| `pkg/protocol/tasks.go` | `AgentSnapshot.DisallowedTools []string` |
| `internal/daemon/backend/backend.go` | `Task.DisallowedTools []string` |
| `internal/daemon/backend/claude/claude.go` | 把 task.DisallowedTools 转成 `--disallowedTools` flag |
| `internal/service/agent.go` | `AgentInput.DisallowedTools []string`；校验（非空字符串、长度限制） |
| `internal/handler/agent.go` | createAgentReq / patchAgentReq 加 DisallowedTools |
| `internal/handler/jsonb.go` | AgentView 加 DisallowedTools |
| `internal/service/agent.go marshalAgentSnapshot` | 把 disallowed_tools 也带进 snapshot |
| 文档 | `docs/agent-instructions-guide.md` 加一段"为什么默认 bypassPermissions、deny list 怎么用" |

### A.4 测试

| 测试 | tag | 内容 |
|---|---|---|
| 单元 | none | agent service 校验 disallowed_tools 项非空 / 总条目 ≤ N |
| 集成 | integration | agent CRUD 含 disallowed_tools；snapshot 透传 |
| claude_cli | claude_cli | E2E：配 `disallowed_tools=["Bash(rm *)"]`，让 Claude 跑 `rm`，断言被拒；让它跑 `ls`，断言通过 |
| claude_cli | claude_cli | E2E：不配 disallowed_tools，默认 bypassPermissions，让 Claude 写文件，断言文件存在 |
| 回归 | claude_cli | 已有 S4/S5/S6 + E4（skill 在 bypassPermissions 下也加载） |

### A.5 取舍

| 维度 | 路径 A |
|---|---|
| **粒度** | 工具级（粗）——不能"这次 rm 拒、下次允许" |
| **owner 介入** | 配置时（设 deny list），不是运行时 |
| **安全模型** | 默认信任 agent；通过 deny list 兜底高危操作 |
| **工程量** | 1-2 天（参考 Phase 2 skills 的工作量） |
| **可逆性** | 高——未来切路径 B 时，路径 A 的代码大部分可保留（CustomArgs / DisallowedTools 都仍有用） |

### A.6 落地顺序

1. 改 spawn args 默认带 bypassPermissions（最小改动，立刻让 agent 能写文件）
2. 加 disallowed_tools 字段（migration + protocol + daemon + service + handler）
3. UI 在 agent 编辑页加 deny list 编辑区
4. 写使用指南文档

---

## 路径 B：PreToolUse hook（**未来真审批**）

### B.1 思路

Claude Code CLI 支持 `.claude/settings.json` 里配 PreToolUse hook——CLI 在工具调用前 fork 一个子进程跑 hook 脚本，把工具调用信息（tool_name + input）通过 stdin 喂给它，根据 hook 输出（allow / deny）决定是否放行。

**这是裸 CLI 路径下唯一可能的真审批通路**——不切 SDK 就能拿到工具级、运行时的 owner 介入能力。

### B.2 完整数据流

```
┌──────────────────────────────────────────────────────────────────┐
│ Claude CLI 子进程                                                  │
│   └─ 想用 Write 工具                                               │
│        ↓ fork 子进程                                               │
│   PreToolUse hook 脚本 (brainrot daemon 写到 isolated HOME)        │
│        ↓ stdin: {tool: "Write", input: {...}}                     │
│        │                                                          │
│        │  HTTP POST 或 Unix socket                                │
│        ↓                                                          │
│ brainrot daemon 主进程                                            │
│        │                                                          │
│        │  通过 WS 推给 server                                      │
│        ↓                                                          │
│ brainrot server                                                   │
│        │                                                          │
│        │  通过 browser WS 推给 owner UI                            │
│        ↓                                                          │
│ owner 浏览器                                                       │
│        ↓ 点 "Allow" / "Deny"                                       │
│ owner 浏览器 → server → daemon → hook 脚本（同步阻塞返回）            │
│        ↑                                                          │
│        │  stdout: {decision: "allow"}                            │
│   PreToolUse hook 脚本                                             │
│        ↑                                                          │
│ Claude CLI 收到 hook 决定，放行 / 拒绝 Write                        │
└──────────────────────────────────────────────────────────────────┘
```

### B.3 关键前置：hook 在 `claude -p --input-format stream-json` 下能不能用

**这是路径 B 整个可行性的决定性问题**，对应测试设计 §A8。

要先跑一个最小验证：
- 在临时目录写一个 `.claude/settings.json` 含 PreToolUse hook（脚本简单 always-deny 或 always-allow）
- spawn `claude -p --output-format stream-json --input-format stream-json --permission-mode default --include-hook-events`
- trigger Write
- 看：（1）hook 脚本有没有被 fork；（2）事件流里有没有 hook 相关事件；（3）文件按 hook 决策存在 / 不存在

**A8 通过 = 路径 B 可行；A8 失败 = 退回路径 A 或切路径 C（Agent SDK）**。

### B.4 改动清单（A8 通过后才做）

| 阶段 | 改动 |
|---|---|
| **基础设施** | hook 脚本怎么部署：每次 run 由 daemon 写到 `<isolated_home>/.claude/settings.json` + 同时写一份 hook 可执行（Go 子命令、shell 脚本或独立小二进制） |
| **基础设施** | daemon ↔ hook 进程间通信：localhost HTTP（最简单）或 Unix socket。hook 启动时拿一个 daemon 给它的 secret（防同机其他用户假冒） |
| **协议** | 新增事件类型 `tool_approval_request` / 决策动作 `tool_approval_decision`（daemon ↔ server ↔ browser）|
| **daemon** | hook 脚本启动一个 HTTP 服务（runId 限定）；daemon 收到 hook 请求 → 通过 events bus 推给 server；等 owner 决策回来 → 回 hook |
| **server** | events bus 加 `tool_approval_request` 事件类型；browser ws 转发 |
| **browser UI** | 工具调用审批 UI（modal 或 inline banner）|
| **DB** | 审批历史表 `tool_approval`（runId、toolName、input、decision、deciderId、timestamps）——审计 |
| **service** | 审批 RBAC（谁能批准？默认 workspace owner + agent 创建者；可配置）|
| **超时策略** | hook 等多久？默认 5 min；超时按 owner 默认策略走（deny / allow / ask-next-time）|
| **离线策略** | owner 不在线时怎么办？排队等 owner 上线、或回退到 agent.default_approval_policy |

### B.5 协议设计草稿（待 A8 验证后细化）

#### hook 脚本（伪代码）

```bash
#!/bin/sh
# 由 brainrot daemon 写入 <isolated_home>/.claude/brainrot-approval-hook.sh
# 同一目录 settings.json 里 PreToolUse 指向这个脚本

set -e
TOOL_INPUT=$(cat)  # CLI 通过 stdin 喂 {tool_name, tool_input, ...}

RESPONSE=$(curl -fsS -X POST \
  -H "Authorization: Bearer ${BRAINROT_RUN_SECRET}" \
  -H "Content-Type: application/json" \
  -d "$TOOL_INPUT" \
  "${BRAINROT_DAEMON_URL}/runs/${BRAINROT_RUN_ID}/approval")

echo "$RESPONSE"  # CLI 期望的 hook 输出格式
```

(具体输出格式要按 Claude Code hooks 文档来 —— `{"decision": "approve"}` / `{"decision": "block", "reason": "..."}` 之类，A8 时确认)

#### daemon HTTP endpoint

```
POST /runs/{run_id}/approval
  Headers: Authorization: Bearer <run_secret>
  Body: {tool_name, tool_input, ...}
  Behavior: block 直到 owner 决策或超时
  Response: {decision, reason?}
```

#### events bus 新事件

```go
type ToolApprovalRequest struct {
    RunID       uuid.UUID
    RequestID   uuid.UUID  // 等同 hook 等待的 token
    ToolName    string
    ToolInput   json.RawMessage
    RequestedAt time.Time
}

type ToolApprovalDecision struct {
    RequestID  uuid.UUID
    Decision   string  // "approve" | "deny"
    Reason     string  // 可选
    DeciderID  uuid.UUID
    DecidedAt  time.Time
}
```

### B.6 测试

| 测试 | tag | 内容 |
|---|---|---|
| claude_cli | claude_cli | **A8**：hook 在裸 CLI 是否被 fork、stdin/stdout 协议是什么 |
| claude_cli | claude_cli | hook 同步阻塞 30s 等 daemon 回应，CLI 是否正常等 |
| integration | integration | daemon HTTP endpoint 收到 hook 请求 → events bus 发出 → 模拟 owner 回 → daemon 回 hook |
| integration | integration | 审批历史表正确写入 |
| integration | integration | 超时策略（默认 deny） |
| e2e | e2e | 真起 server + daemon + 真 CLI + 真 hook，跑一个 message，UI 上 simulate owner 点 approve，断言文件落盘 |

### B.7 取舍

| 维度 | 路径 B |
|---|---|
| **粒度** | 工具调用级（细）——每次 Write 都可以单独审批 |
| **owner 介入** | 运行时（block 在 hook 上等回应）|
| **安全模型** | 默认不信任 agent；每次敏感操作 owner 必须看 |
| **工程量** | 大——新增 IPC 通道、新协议事件、UI 改动、超时/离线策略 |
| **风险** | A8 未验证；hook 可能在 stream-json 模式下不可用，或行为跟交互模式不同 |
| **延迟** | hook 阻塞期间 CLI 在等，run 整体变慢——owner 响应慢 = run 慢 |

### B.8 落地前置

- **必做：A8 验证** —— 不通过就别开始路径 B
- **建议同步**：路径 A 已落地，agent 现在能用——路径 B 是从"全信任"升级到"运行时审批"的演进，不是从 0 起步

---

## 决策记录

| 项 | 决策 |
|---|---|
| **当前默认** | 路径 A（bypassPermissions + deny rules）|
| **未来方向** | 路径 B（PreToolUse hook），但需先跑测试 §A8 验证可行 |
| **路径 C（切 SDK）** | 暂不考虑——daemon 多语言依赖代价太高，路径 B 通则不需要 |
| **路径 D（自实现 SDK IPC）** | 不可行——SDK 内部 IPC 协议未公开 |

---

## 死代码清理（路径 A 落地时一并做）

按测试设计 §B 的清单：

- [ ] 删 `internal/daemon/backend/claude/stream.go` 的 `case "permission_request"` 分支
- [ ] 删 `internal/daemon/backend/claude/testdata/permission_request.jsonl`
- [ ] 删 `internal/daemon/runner.go handlePermissionRequest`
- [ ] 删 `internal/daemon/backend/claude/claude.go WriteApproval`
- [ ] 删 `internal/daemon/backend/backend.go` interface 的 `WriteApproval` 方法
- [ ] 删 `internal/daemon/backend/fake/fake.go` 的 fake WriteApproval
- [ ] 更新 `docs/superpowers/specs/2026-05-13-brainrot-ai-workspace-design.md` §5.4 把凭空协议改成事实（路径 A 的行为）

待路径 B 落地时再加回相关接口（届时是基于 hook 的真协议，不是凭空构造）。

---

## 实施 Checklist

### 路径 A
- [ ] spawn args 默认带 `--permission-mode bypassPermissions`
- [ ] migration 000008 加 agent.disallowed_tools JSONB
- [ ] sqlc 重生成
- [ ] AgentSnapshot.DisallowedTools 协议字段
- [ ] backend.Task.DisallowedTools
- [ ] daemon 把它转成 `--disallowedTools` flag
- [ ] service 校验
- [ ] handler / API
- [ ] UI 编辑区（如果有前端）
- [ ] 测试：单元 + 集成 + claude_cli E2E
- [ ] 文档：使用指南 `docs/agent-instructions-guide.md` 补一段"权限与禁用列表"
- [ ] 死代码清理（按上面清单）

### 路径 B（**路径 A 完成后启动**）
- [ ] **§A8 验证**——hook 在裸 CLI 下能不能用（决定 GO / NO-GO）
- [ ] 设计 hook ↔ daemon IPC 协议（HTTP / Unix socket）
- [ ] 写 plan 文档（这份 doc 的 §B 只是骨架）
- [ ] 实施

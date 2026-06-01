# daemon 真实 LLM call 端到端验证 sprint（BACKEND_GAPS #35）

> 日期：2026-06-01
> 范围：验证 sprint（无新接口、无迁移）；可选改动 `internal/events/types.go`、`internal/service/run.go`、`internal/realtime`（新增 `run.started` 事件）+ 前端 `lib/ws/handlers.ts` / `hooks/useActiveRuns.ts`；测试 `internal/daemon/backend/claude/*_cli_test.go`、`test/e2e/`
> 关联：`frontend/docs/BACKEND_GAPS.md` #35；前置依赖 S6 D/E 项

## 问题

整套 daemon ↔ 真实 `claude` CLI 集成**代码早已写好，但从未端到端跑通过哪怕一次**。开发期 daemon 一直回 `(fake) ok`，并非因为 LLM 集成没实现，而是用户机器上 `claude` 不在 PATH → daemon 自动 fallback 到 fake backend。

根因（精确定位）：

- `cmd/daemon/main.go:47-50` —— `realClaude, claudeErr := claudebackend.New()`；`claudeErr != nil` 时 `useFake = true`，打印 `claude CLI not found; using fake backend (set CLAUDE on PATH for real)`，`factory` 改吐两条固定假事件（`system{session_id:"fake_sess"}` + `assistant_text{"(fake) ok"}`，`main.go:54-56`）。
- 所以**只要 `claude` CLI 不在 PATH，所有真实路径都不会被执行**——M1–M4 全链路代码从未被真 CLI 触发过。

这不是"缺接口"，是"缺一次真实运行 + 把每个集成缝逐一验证"。本 spec 给出验证 sprint 的步骤、待验证清单、和唯一一个真正需要新增的东西（可选的 `run.started` 事件，详见决策点）。

## 现状：代码已实现（逐缝核对，2026-06-01）

以下全部已在 `main` 分支实现，**但都没在真 CLI 环境跑过**：

| 缝 | 实现位置 | 已实现什么 |
|---|---|---|
| CLI 探测 + fallback | `cmd/daemon/main.go:47-50` | `claudebackend.New()` 探测；不在 PATH → fake |
| 子进程拉起 + flags | `internal/daemon/backend/claude/claude.go:38 Execute`、`:46` | `-p --output-format stream-json --input-format stream-json --verbose`；`--model`（:48）、`--session-id` / `--resume`（:51-71，二选一，CLI 2.1.150 不许同传）、`--mcp-config`（见 `mcp.go`） |
| custom_env 注入 | `claude.go:190` `cmd.Env = mergeEnv(baseEnv, task.CustomEnv)` | agent 的 `custom_env`（含 `ANTHROPIC_API_KEY`）合并进子进程环境；server 端白名单到 `ANTHROPIC_*`/`MCP_*`/`CLAUDE_*` |
| token 注入 | `claude.go:198` `cmd.Env = append(..., "BRAINROT_TOKEN="+task.BrainrotToken)`、`:208` `BRAINROT_SERVER_URL` | 最后追加，不可被 custom_env 遮蔽（见 BACKEND_GAPS "Agent identity"） |
| stdout 流解析 | `internal/daemon/backend/claude/stream.go` | stream-json 逐事件解析 |
| MCP 配置写盘 | `internal/daemon/backend/claude/mcp.go` | agent MCP config 落临时文件，`--mcp-config` 引用 |
| task 处理主流程 | `internal/daemon/runner.go:13 handleTask` | prepareWorkdir(:19) → before-snapshot → `backend.Execute` → 每事件 `Client.ReportMessageWithRetry`(:116) → 完成时 `scanNewFiles`(:138) → `Client.UploadArtifact`(:140) → `Client.Complete`(:158) |
| 审批回环 | `runner.go:163 handlePermissionRequest`、`:171 ReportApproval` → 等 decision channel → `b.WriteApproval(tool_use_id, decision)`（`claude.go:280`）写回 Claude stdin | tool_use → 审批请求 → 人审 → 决策写回子进程 |
| 完成事件 | `internal/service/run.go:103` 发 `events.RunCompleted`（`events/types.go:22 = "run.completed"`），payload `{run_id, status, error}`，status ∈ done/failed/canceled | 前端 `lib/ws/handlers.ts:206 onRunCompleted` 已接 + invalidate runs query（:138-139 路由） |

**结论**：不需要新接口。需要的是 (1) 一次真实端到端运行、(2) 把上表每个缝逐一打勾、(3) 决定要不要补 `run.started` 事件。

## 验证 sprint 步骤

### 环境准备

1. **装 `claude` CLI 并确认在 PATH**：daemon 启动日志**不应**出现 `claude CLI not found; using fake backend`。可先 `claude --version` 确认 ≥ 2.1.150（`claude.go:51-53` 注释提到的版本行为基线）。
2. **建一个真 agent，配 `custom_env`**：通过 `POST /api/v1/workspaces/{ws}/agents` 建 agent，`custom_env` 放 `{"ANTHROPIC_API_KEY": "sk-ant-..."}`（确认 key 在 server 白名单内，能透传到子进程）。
3. **起全栈**：按根 `CLAUDE.md` 的 5 步起 server / daemon / 前端 / dev-proxy / Electron（或直接 server+daemon+curl，省 UI）。确认 daemon WS connected + runtime `online=true`。
4. **发一条真消息**：在某 task card 发 `@<handle> 写一个 hello.txt，内容是 "hi from claude"`——这条 prompt 同时触发 (a) 文本输出、(b) 写文件工具调用 → artifact 扫描、(c) 写文件工具大概率触发 permission_request，一次覆盖三条缝。

### 待验证的集成缝（逐行打勾）

每条都给"怎么验"和"最可能挂在哪"。这是 sprint 的核心 checklist。

| # | 集成缝 | 怎么验证 | 最可能的失败模式 |
|---|---|---|---|
| V1 | `custom_env` → 子进程环境 | daemon 侧临时在 `claude.go:190` 后打印 `cmd.Env` 是否含 `ANTHROPIC_API_KEY`；或观察 Claude 是否 401（key 没透传就会 401） | server 白名单把 key 滤掉；`mergeEnv` 顺序问题；key 名大小写 |
| V2 | stream-json stdout 解析兼容当前 CLI | `stream.go` 解析不报 `unknown event type` / JSON unmarshal err；每条 assistant/tool 事件都被 `ReportMessageWithRetry` 上报 | CLI 新版改了 stream-json 事件 shape，字段名/嵌套对不上 `stream.go` 的 struct |
| V3 | tool_use → permission_request shape | 触发写文件工具时，`handlePermissionRequest`(`runner.go:163`) 能反序列化出 `tool_use_id` + `tool_name` + `tool_input`，前端弹出 ApprovalCard | CLI 的 tool-permission JSON 字段名/层级与 `handlePermissionRequest` 反序列化目标不一致 → approval 永远不弹或 panic |
| V4 | 审批决策写回子进程 | 在 UI 点"批准"→ `ReportApproval` 拿到 decision → `b.WriteApproval`(`claude.go:280`) 写回 stdin → Claude 真的继续执行工具 | decision channel 死锁/超时（1h）；`WriteApproval` 的 JSON 格式 CLI 不认；stdin 已关 |
| V5 | `scanNewFiles` 找到 Claude 写的文件 | run 完成后 `scanNewFiles`(`runner.go:138`) 在 workdir 真扫到 `hello.txt`；before/after snapshot diff 正确 | workdir 路径不对（per-card workdir，`workdir_unix.go`/`workdir_windows.go` 平台差异）；权限；Claude 写到了别的 cwd |
| V6 | `UploadArtifact` | `hello.txt` 经 `Client.UploadArtifact`(`runner.go:140`) 落 blob store，`GET /tasks/{id}/artifacts` 能列出且 `GET /artifacts/{id}/blob`（见 #31）能下回原字节 | 大文件/二进制；mime 探测；blob_key 冲突 |
| V7 | `Complete` + RunCompleted 事件 | `Client.Complete`(`runner.go:158`) status=done → `service/run.go:103` 发 `run.completed` → 前端 `onRunCompleted` invalidate runs，UI run 翻 done | status 误判（工具失败但报 done）；event payload 缺字段 |
| V8 | session resume | 同 card 同 agent 再发一条 → `claude.go:51-71` 走 `--resume <session>`，Claude 记得上一轮上下文 | session_id 源（见 memory `project_claude_session_id`）；jsonl 路径；`--session-id`/`--resume` 误同传被 CLI 拒 |

> **打勾原则**：每条缝验过就在本表对应行追加 ✅ + 一行实测结论（真实 payload 片段 / 真实失败信息），让这份 spec 同时变成验证记录。失败的缝再决定是改小 bug 还是改 shape。

### 决策点 D1：是否新增 `run.started` 事件 → 推荐**新增**

**现状**：只有 `run.completed`（done/failed/canceled 三态都走它，`events/types.go:22`），**没有 `run.started`**（全仓 grep 无命中）。前端 ThinkingBar 想知道"run 开始了 → 显示思考中"没有 WS 触发，只能靠 `hooks/useActiveRuns.ts` 的 5s `refetchInterval` 轮询 `/runs` 兜底。

**推荐新增 `run.started`**（决策点，人可否决）。理由：(a) 去掉 5s 轮询，状态即时；(b) 改动极小、与 `run.completed` 完全对称。落点：

```go
// internal/events/types.go —— 与 RunCompleted 并列
RunStarted = "run.started"
```

```go
// internal/service/run.go —— 在 run 被 claim/进入 running 的那一刻（与 RunCompleted 对称位置）
s.bus.Publish(events.Event{
    Type:  events.RunStarted,
    Scope: "task",
    ID:    run.TaskCardID,
    Payload: mustJSON(map[string]any{
        "run_id":   run.ID,
        "agent_id": run.AgentID,
        "status":   "running",
    }),
})
```

> 发出点选 run **真正开始执行**那一刻（daemon claim 成功、状态置 running 时），而不是入队时——入队但未被 claim 的 run 还不该让 ThinkingBar 转。具体函数名以 `service/run.go` 里 `RunCompleted` 的对称写入点为准。

前端配套（`frontend/lib/ws/handlers.ts`）：

```ts
// 路由表加一支（对照 :138 的 run.completed 分支）
case "run.started":
  return onRunStarted(data, queryClient);

export function onRunStarted(ev, queryClient) {
  // invalidate runs query，让 ThinkingBar 立刻看到 running 态
  queryClient.invalidateQueries({ queryKey: queryKeys.tasks.runs(ev.task_id) });
}
```

并把 `hooks/useActiveRuns.ts` 的 `refetchInterval: 5000` 删除，改为纯 WS 事件驱动（`run.started` 点亮 / `run.completed` 熄灭）。

**若否决**：保留 5s 轮询，ThinkingBar 体验略钝但功能不缺；本 sprint 其余部分不受影响。

## claude_cli build-tag 测试计划

仓库已有 4 个 `//go:build claude_cli` 测试（`claude_test.go`、`approval_cli_test.go`、`approval_bypass_cli_test.go`、`skills_cli_test.go`），跑法 `go test -tags=claude_cli ./internal/daemon/backend/claude/...`（见 `backend/CLAUDE.md`）。本 sprint 在此基础上补：

- **`stream_cli_test.go`（新）**：真 CLI 跑一条 prompt，断言 `stream.go` 把每类事件都解析出来、无 `unknown event`（覆盖 V2）。
- **扩 `approval_cli_test.go`**：补一个"工具调用 → permission_request shape → WriteApproval → 工具继续"的真回环断言（覆盖 V3/V4），目前两个 approval 测试侧重 bypass/基础路径。
- **`artifact_cli_test.go`（新）**：真 CLI 写文件 → `scanNewFiles` 扫到 → 断言 artifact 路径/内容（覆盖 V5；V6 的 UploadArtifact 因依赖 server，放 `test/e2e/` 而非这里）。
- **端到端**（`test/e2e/`，`-tags=e2e`）：起真 server + daemon + 真 CLI，发消息 → 断言 messages 流、artifact 出现、approval 可决策、run 翻 done（覆盖 V6/V7/V8 + `run.started`/`run.completed` 全链路）。这条是验收的硬指标。

> 这些测试默认不进 CI（无 `claude` CLI + 无 API key），靠 build tag 隔离；本地手动 + 记录结果即可。

## 范围边界

不在本 sprint：

- 任何**新业务接口**（本 gap 不缺接口）。
- daemon 重连 / 多 daemon 调度 / 并发多 run 的压力验证（另立）。
- Claude CLI 版本矩阵兼容（只验当前用户机器上这一版；shape 变了再说）。
- agent service-account 身份（见 BACKEND_GAPS "Agent identity" 独立 spec）——本 sprint 沿用 option A 的 `BRAINROT_TOKEN` 注入即可，不阻塞验证。
- MCP server 真实拉起的深度验证（`mcp.go` 写盘 + `--mcp-config` 已实现，但 MCP 工具真调通是 stretch，本轮只确认不报错即可）。

## 验收

- **一次真实端到端运行**：装好 CLI + 配好 agent key + 发一条会写文件的 prompt，结果满足：
  1. 文本回复真实流式出现（V2）。
  2. 写文件工具触发 permission_request、UI 能批准、批准后工具继续（V3/V4）。
  3. run 完成后 artifact 列表出现该文件，`/artifacts/{id}/blob` 下回原字节（V5/V6）。
  4. run 状态翻 done，前端经 `run.completed` 即时更新（V7）。
  5. 同 card 同 agent 再发一条，Claude 记得上下文（V8 session resume）。
- 待验证缝表 V1–V8 每行打 ✅ 或记录真实失败 + 已修。
- `run.started` 决策落地：若采纳，前端去掉 5s 轮询且 ThinkingBar 由事件驱动；若否决，在本 spec 记录否决理由。
- 新增/扩充的 `claude_cli` 测试在装了 CLI 的机器上 `go test -tags=claude_cli ./internal/daemon/backend/claude/...` 全绿；e2e 关键路径 `go test -tags=e2e ./test/e2e/...` 通过。
- 全量回归 `go test -short ./...` 不退化。

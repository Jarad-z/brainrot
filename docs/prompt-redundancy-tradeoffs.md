# Prompt 重传冗余 —— 优化决策文档

**状态：** 已决策 2026-05-19，走 Path A（buildPrompt 在 resume 时跳过 history）
**最后更新：** 2026-05-19
**相关代码：** `internal/daemon/backend/claude/claude.go`、`internal/service/message.go`
**相关文档：** [`per-card-workdir-proposal.md`](./per-card-workdir-proposal.md)、[`agent-instructions-and-skills-proposal.md`](./agent-instructions-and-skills-proposal.md)、[`three-proposals-revision-spec.md`](./three-proposals-revision-spec.md)

---

> **阅读顺序建议（三篇相关提案）**
>
> 1. 先读 [`three-proposals-revision-spec.md`](./three-proposals-revision-spec.md) 了解整体顺序
> 2. 所有动作的前置条件：**Phase 0 验证假设**（见本文 §3），一行日志的事
> 3. 三篇提案的依赖：
>    - 方案 A (instructions as CLAUDE.md) ── 任意时间可做
>    - per-card-workdir ── 依赖 Phase 0 结论
>    - **本提案路径 1/2** ── 依赖 per-card-workdir 落地
>    - agent skills 方案 B ── 共享 per-card-workdir 的 `seedIsolatedHome` 改动

---

> **关于本文档结构**
>
> 之前的版本基于一个**错误假设**：session 状态存在 Anthropic 服务端。查证 Claude Code
> 官方文档后结论翻转。**正文 §1-§4 是修订后的当前结论**；旧版基于错误前提的分析
> 全部移到 [附录 A](#附录-a历史分析基于错误前提保留作档案)，保留作历史档案。

---

## 1. 当前事实（基于 Claude Code 官方文档查证）

### 1.1 session 存在客户端**本地磁盘**，不在 Anthropic 服务端

引自 https://code.claude.com/docs/en/agent-sdk/sessions：

> "The SDK writes it to disk automatically so you can return to it later."
>
> "Sessions are stored under `~/.claude/projects/<encoded-cwd>/*.jsonl`, where
> `<encoded-cwd>` is the absolute working directory with every non-alphanumeric
> character replaced by `-`."

session 文件路径由两个东西决定：
- HOME 目录（Claude CLI 启动时的 `~`）
- 当时的 cwd（编码进文件名）

`--resume <id>` 的工作方式：**在 `~/.claude/projects/<encoded-cwd>/` 下找 `<id>.jsonl` 文件，读出来重建对话**。

#### 1.1.a 完整路径推导（brainrot 当前架构下）

brainrot 当前把 HOME 改写到 `<workdir>/.claude_home`（`claude.go:58`），同时 `CLAUDE_CONFIG_DIR` 也指到 `<homeDir>/.claude`（`claude.go:260`）。**两者在隔离环境下指向同一个地方**。所以 session jsonl 的完整路径是：

```
<workdir>/.claude_home/.claude/projects/<encoded-cwd>/sess_xxx.jsonl
```

> **TODO（P0 期间实测）**：确认 Claude CLI 实际把 jsonl 写到 HOME/.claude 还是 CLAUDE_CONFIG_DIR。两者目前指向同处所以不影响行为，但如果以后任一变更就会出问题，落地前最好 `ls` 一次实际盘上路径。

### 1.2 brainrot 当前架构下 `--resume` **几乎肯定从未生效过**

每个 run 在 brainrot 里：
- `prepareWorkdir` 创建全新 cwd：`<root>/<cardShort>/<runShort>/workdir`（`workdir.go:11-15`）
- `seedIsolatedHome` 创建全新 HOME：`<workdir>/.claude_home`（`claude.go:58`）
- `seedIsolatedHome` 只复制 `.claude.json` 和 `.credentials.json`，**不复制 `.claude/projects/`**

所以：
- 上一个 run 的 session 文件躺在**上一个 run 的隔离 HOME** 里
- 下一个 run 起来 cwd 不同 + HOME 不同 → `~/.claude/projects/<新 encoded-cwd>/` 是空的
- `--resume sess_xxx` 找不到对应 jsonl 文件 → Claude CLI 起新 session

文档里的明确警告：

> "If a `resume` call returns a fresh session instead of the expected history,
> the most common cause is a mismatched `cwd`."

这跟 GitHub issue [#43696](https://github.com/anthropics/claude-code/issues/43696) 描述的现象完全吻合：
"the prior conversation context is not restored... no workaround currently exists"。

> **2026-05-19 更新**：本节描述的是 per-card-workdir 修复前的状态。
> 修复后 + 实测确认 --resume 已生效，详见 §6 决策记录。

### 1.3 system prompt **从不被 resume 恢复**

> "These [system prompt] flags apply only to the current invocation."

即使 resume 成功，system instructions 也必须每次重传。

**这意味着 `buildPrompt` 里"无条件拼 instructions"是对的，不是冗余**。

### 1.4 history 重传是当前**唯一在工作的**上下文延续机制

既然 `--resume` 实际没在帮 brainrot 续上对话历史，那 agent 能跟上前文**完全靠 stdin 里塞的 `task.History`**。这正是 `buildPrompt` 拼 `# Recent history` 那一段的作用。

> 把 history 拿掉，agent 立刻失忆。
> 把 `--resume` 拿掉，没有任何可见影响（猜测，需实测）。

---

## 2. 当前可选的真正优化路径

| 路径 | 做什么 | 收益 | 代价 |
|---|---|---|---|
| **A. 让 `--resume` 真正工作** | 改 cwd/HOME 稳定 → 见 [`per-card-workdir-proposal.md`](./per-card-workdir-proposal.md) | resume 真生效后能省 history（但 instructions 仍要传） | 放弃 per-run 干净状态，artifact 收集需重做 |
| **B. 承认 session 没用，删死代码** | 删 `--resume` 参数 + `session_id` 列 + `resumeSession` 查询 | 代码更简洁，没有沉默失败的优化 | 损失（理论上）未来修好 resume 后能省的 token |
| **C. 自己镜像 jsonl** | 在 `seedIsolatedHome` 里复制上一个 run 的 jsonl 进新 HOME | 兼顾隔离和复用 | 依赖 jsonl 格式 + cwd encoding 规则；Claude CLI 改实现就崩。**不推荐**。 |
| **D. 先什么都不做** | 加一行日志验证假设（见 §3） | 成本最低 | 不是终态，只是前置门禁 |

路径 A 的具体实施见 [`per-card-workdir-proposal.md`](./per-card-workdir-proposal.md)，本文不重复。

### 2.1 路径 B 的删除清单（如果选 B）

如果 Phase 0 验证后决定 per-card-workdir 不做（或者做了但 resume 还是不稳），路径 B 的具体改动是：

| 改动点 | 文件 | 行号 |
|---|---|---|
| 删 `--resume` 参数拼装 | `internal/daemon/backend/claude/claude.go` | 42-44 |
| 删 `ClaimedTask.SessionID` 字段 | `pkg/protocol/tasks.go` | 13 |
| 删 `resumeSession` 查询 | `internal/service/message.go` | 148-161 |
| 删 `agent_task_queue.session_id` 列 | 新建 down migration | - |
| 删回写 SessionID 逻辑 | `internal/daemon/runner.go` | 85-89 |
| 删 `Backend.sessionID` 字段和 `SessionID()` 方法 | `internal/daemon/backend/claude/claude.go` | 25-26, 141-145 |

加 E2E 测试断言 history 重传机制本身仍然可靠（即 agent 跨 run 仍能续上上下文）。

---

## 3. P0：验证假设（任何代码改动之前）

成本最低，结论最直接。一行日志确认假设：

在 `internal/daemon/backend/claude/stream.go` 解析 system init 事件那里加：

```go
log.Printf("claude session: requested_resume=%q actual_session=%q match=%v",
    requestedSessionID, sys.SessionID, requestedSessionID == sys.SessionID)
```

跑一次连续 `@agent` mention 同一张 card 的场景。

**预测**：第二次 run 的 `requested_resume` 跟 `actual_session` **不相等**。

- 如果预测对 → §1 的"resume 当前未生效"结论确认，去走路径 A 或 B
- 如果预测错（两者相等）→ §1 推断有偏，回头重新读文档

### 3.1 顺便测一件事：`--append-system-prompt` 在 resume 下的行为

如果未来切到 `--append-system-prompt` 传 instructions：

- **如果 Claude CLI 在 resume 后仍能把 append-system-prompt 注入 system prompt** → §1.3 的"instructions 必须每次传"前提是对的，但路径 A 的收益可能更大（resume + 短 prompt）
- **如果 resume 后 append-system-prompt 被忽略** → 必须用 stdin 拼接，跟当前实现一致

简单实验：起一个 session 用 `--append-system-prompt A`，resume 时用 `--append-system-prompt B`，看 agent 行为按哪个走。

---

## 4. 验证完后的决策树

```
P0 验证 --resume 当前是否生效
   │
   ├─ 验证失败（resume 没在工作，符合预期）
   │   │
   │   ├─ 想拿回那部分理论收益 → 走 per-card-workdir 提案 = 路径 A
   │   │      落地后回到本文档实验：去掉 buildPrompt 的 history 拼接，
   │   │      看 agent 是否还能跟上前文
   │   │
   │   └─ 不想动那么多 → 路径 B（删死代码）
   │
   └─ 验证成功（resume 居然在工作）
         └─→ §1 推断错了，回头重读文档；本提案暂停
```

### 4.1 路径 A 落地后的 follow-up 实验

per-card-workdir 落地后，要确认 history 是否还需要重传：

| 实验 | 操作 | 期望 |
|---|---|---|
| `--resume` 真生效 | 看 P0 加的日志，requested_resume == actual_session | 第二次 run 起匹配 |
| history 是否冗余 | `buildPrompt` 里临时把 history 拼接逻辑去掉，跑连续多轮 mention | ✅ 已确认（2026-05-19 落地） |
| instructions 是否可省 | 进一步把 instructions 也去掉 | 按 §1.3，agent 会丢失人设 → 必须保留 |

> **2026-05-19 更新**："history 是否冗余"实验已替换为生产代码 + e2e 锁定。
> buildPrompt 在 SessionID 非空时跳过 history 拼接（claude.go），
> ClaimedTask.History 已正确接通到 backend.Task（runner.go 5eec8e5），
> TestE2E_HistoryNotRetransmittedOnResume 端到端守护契约。

记录实验结果，更新本文档"决策记录"表格。

---

## 5. 已经省下的部分（背景，不需要再优化）

`--resume` 本来设计上**会省 Anthropic 服务端那边的 prompt cache 命中**，不用每次重新过 attention。但由于 §1.2 brainrot 当前架构下 resume 根本没生效，这部分省的钱目前是 **0**。

所以路径 A 的真正收益不是"加速"，而是"从 0 变成正"。

正交但独立的优化方向（不在本文档范围）：

- 进程长连 / 进程池：减少 daemon 进程冷启动（~2-5s）
- MCP server 预热
- Node.js 预创建

---

## 6. 决策记录

| 日期 | 决策 | 决策人 | 依据 |
|---|---|---|---|
| 2026-05-19 | Path A 落地：buildPrompt 在 task.SessionID != "" 时跳过 history 拼接；同步把 ClaimedTask.History 接通到 backend.Task（原 runner.go 漏接）。Phase 0 实测确认 --resume 在 per-card-workdir 修复后已生效。 | zhangtema | commits: ff97ff4, 5eec8e5；e2e: TestE2E_HistoryNotRetransmittedOnResume |

---

## 7. 参考链接

- [Claude Code CLI reference](https://code.claude.com/docs/en/cli-reference) — `--resume`, `--continue`, system prompt flags
- [Agent SDK: Work with sessions](https://code.claude.com/docs/en/agent-sdk/sessions) — session 存储位置、cwd 编码规则、跨主机限制
- [GitHub issue #43696](https://github.com/anthropics/claude-code/issues/43696) — `--continue`/`--resume` 不恢复上下文的报告
- 关键 quote："Sessions are stored under `~/.claude/projects/<encoded-cwd>/*.jsonl`"
- 关键 quote："[system prompt flags] apply only to the current invocation"
- 关键 quote："If a `resume` call returns a fresh session instead of the expected history, the most common cause is a mismatched `cwd`"

---

## 附：关键代码位置

| 代码点 | 文件 | 行号 |
|---|---|---|
| prompt 拼装 | `internal/daemon/backend/claude/claude.go` | `buildPrompt` 171-185 |
| `--resume` 拼参数 | `internal/daemon/backend/claude/claude.go` | 42-44 |
| session_id 复用查询 | `internal/service/message.go` | `resumeSession` 148-161 |
| session_id 入队写入 | `internal/service/message.go` | `EnqueueTask` 调用 116 |
| session_id 回写 DB | `internal/daemon/runner.go` | Complete 调用 85-89 |
| AgentSnapshot 协议 | `pkg/protocol/tasks.go` | 17-26 |
| ClaimedTask 包含 SessionID | `pkg/protocol/tasks.go` | 13 |

---

# 附录 A：历史分析（基于错误前提，保留作档案）

> 下面内容是本文档**修订前**的版本，基于"session 状态存在 Anthropic 服务端"
> 这个错误假设。所有结论已被正文 §1 翻转。保留在这里仅作历史档案，**实施时
> 请以正文为准**。

## A.1 旧版的问题陈述

旧版描述的冗余：每次 run 启动 Claude CLI 时，daemon 同时做两件功能上重叠的事：

### A. 通过 stdin 传完整 prompt（`claude.go:171-185` `buildPrompt`）

每次都拼 instructions + history + current request。

### B. 通过 `--resume sess_xxx` 续 Anthropic session

让 Anthropic 服务端从 KV cache 恢复上次的对话状态。

旧版推断：第二轮及之后的 run，如果 B 命中，A 又把同样的内容再传一遍是冗余。

**为什么这个推断错**：B 实际从未命中，因为 brainrot 当前 cwd/HOME 不稳定（见正文 §1.2）。所以根本没有"冗余"——A 是当前唯一在工作的机制。

## A.2 旧版列举的"为什么不优化"的 4 个原因

为完整性保留，但请注意全部基于错误前提：

### 原因 1：Anthropic session 持久性不掌控（错）

实际：session 不在 Anthropic 服务端，是本地 jsonl 文件。

### 原因 2：`--resume` 对 instructions 的语义不确定（部分对）

实际：官方文档明确说 system prompt flags 仅当次有效。所以 instructions 必须每次重传。这条结论**仍然成立**，但理由跟旧版写的不一样。

### 原因 3：history 包含 card 上其他来源的消息（仍成立）

旧版说 history 包含别的 agent、用户讨论、系统通知，这些未必都在 Claude session 里。这条**仍然有效**，是 history 重传的一个独立动机。

### 原因 4：两套机制本质不同源（仍成立）

把 brainrot 这边的 message 表当 source of truth、session 当优化，逻辑更干净。这条**仍然有效**。

## A.3 旧版的三条优化路径（已全部翻转）

| 旧路径 | 旧假设 | 实际 |
|---|---|---|
| 路径 1 信任 session 省到底 | session 在服务端能续 instructions + history | ❌ session 在本地、cwd 不匹配根本读不到，instructions 也不被恢复 |
| 路径 2 传增量 | session 能续旧部分，只需传新部分 | ❌ 同上，旧部分根本没续上 |
| 路径 3 配置化选择 | trade-off 在容错性 vs 性能 | ❌ 没什么可 trade-off 的，session 当前不起作用 |

详细的旧版路径 1/2/3 描述已删除，避免实施者误读。如需考古请看 git 历史。

## A.4 旧版的"measure 冗余真实成本"建议（部分仍适用）

正文 §4.1 follow-up 实验里"history 是否冗余"那一项，其实可以看作旧版"measure 冗余"的延伸 —— 但前提是路径 A 落地后 resume 真生效。在那之前测冗余成本意义不大，因为 resume 根本没工作。

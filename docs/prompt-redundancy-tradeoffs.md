# Prompt 重传冗余 —— 优化决策文档

**状态：** 待决策（已补充 Claude Code 官方文档验证结论 —— 见 §2.5）
**最后更新：** 2026-05-18
**相关代码：** `internal/daemon/backend/claude/claude.go`、`internal/service/message.go`

---

## 1. 问题陈述

当前实现中，**每次 run 启动 Claude CLI 时，daemon 同时做两件功能上重叠的事**：

### A. 通过 stdin 传完整 prompt（`claude.go:171-185` `buildPrompt`）

每次都拼：

```
# System instructions
<agent.Instructions 全文>

# Recent history
[user] 第一轮用户消息
[assistant] 第一轮 agent 回复
...

# Current request
<本轮触发消息>
```

### B. 通过 `--resume sess_xxx` 续 Anthropic session（`claude.go:42-44`）

让 Anthropic 服务端从 KV cache 恢复上次的对话状态。

### 冗余在哪

第二轮及之后的 run，如果 B 命中：
- Anthropic 服务端**已经有了** instructions + history（上次跑时就喂过）
- A 又把同样的内容再传一遍
- 多花了：网络传输、prompt token 计费、Claude 内部处理时间

理想状态：第二轮起**只传新消息**，靠 `--resume` 续上其他全部。

---

## 2. 为什么当前代码不这么做（已知原因）

### 原因 1：Anthropic session 持久性不掌控

`session_id` 存在 brainrot DB 里，但**对应的服务端状态什么时候过期 brainrot 不知道**。可能几小时也可能几天，由 Anthropic 自己决定。

场景：一张 card 上周聊到一半，今天用户又来发消息：
- session_id 还在 DB 里
- `--resume sess_xxx` 发过去可能：
  - 命中 → 完美
  - **服务端已经清了** → Claude CLI 行为不确定（报错？降级到无 history？）

每次拼全 prompt 是**容错兜底**：哪怕 resume 失效，agent 仍能看到完整上下文，不会"突然失忆"。

### 原因 2：`--resume` 对 instructions 的语义不确定

**未实测**：Claude CLI 在 `--resume` 时是否会恢复 system instructions。

如果它只恢复对话历史但不恢复 system prompt，那 instructions 必须每次重传。

当前代码无条件重传是保守选择——instructions 不传就出错（agent 没人设了），传了顶多浪费 token。

### 原因 3：history 包含 card 上其他来源的消息

`claude.go:176-181` 的 history 是**整张 card 上所有消息**，不只是这个 agent 跟用户的对话。可能包括：
- 别的 agent 在这张 card 上说过的话
- 用户之间的讨论
- 系统通知

这些**未必**都在 Anthropic session 里（session 只记录 Claude 自己看过的输入输出）。每次重传 history 也是为了让 agent 看到**更广的上下文**。

### 原因 4：两套机制本质不同源

- **history（来自 brainrot 的 message 表）**：应用层事实。永远准确、永远可读、可审计。
- **session（来自 Claude Code）**：本地文件 ID，恢复对话上下文用。

把 brainrot 这边的"事实"作为 source of truth，session 当优化，逻辑上更干净。两边不一致时事实那边能救回来。

---

## 2.5 重要：Claude Code 文档查证结论（2026-05-18 更新）

之前的分析基于一个**错误假设**——session 状态存在 Anthropic 服务端。
查了官方文档 (https://code.claude.com/docs/en/agent-sdk/sessions) 后**结论翻转**：

### 事实 1：session 存在客户端**本地磁盘**

> "The SDK writes it to disk automatically so you can return to it later."
>
> "Sessions are stored under `~/.claude/projects/<encoded-cwd>/*.jsonl`, where
> `<encoded-cwd>` is the absolute working directory with every non-alphanumeric
> character replaced by `-`."

session 文件路径由两个东西决定：
- HOME 目录（Claude CLI 启动时的 `~`）
- 当时的 cwd（编码进文件名）

`--resume <id>` 的工作方式：**在 `~/.claude/projects/<encoded-cwd>/` 下找 `<id>.jsonl` 文件，读出来重建对话**。

### 事实 2：brainrot 当前架构下 `--resume` **几乎肯定从未生效过**

每个 run 在 brainrot 里：
- `prepareWorkdir` 创建全新 cwd：`<root>/<cardShort>/<runShort>/workdir`（`claude.go:11-15`）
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
该 issue 被标记 duplicate，但状态未明确修复。

### 事实 3：system prompt **从不被恢复**

> "These [system prompt] flags apply only to the current invocation."

即使 resume 成功，system instructions 也必须每次重传。

**这意味着 `buildPrompt` 里"无条件拼 instructions"是对的，不是冗余**。

### 事实 4：history 重传是当前唯一在工作的"上下文延续"机制

既然 `--resume` 实际没在帮 brainrot 续上对话历史，那 agent 能跟上前文**完全靠 stdin 里塞的 `task.History`**。这正是 `buildPrompt` 拼 `# Recent history` 那一段的作用。

> 把 history 拿掉，agent 立刻失忆。
> 把 `--resume` 拿掉，没有任何可见影响（猜测，需实测）。

### 修正后的优化决策框架

**之前的三条路径全部需要重新评估**：

| 原路径 | 假设 | 实际 |
|---|---|---|
| 路径 1 信任 session 省到底 | session 在服务端能续 instructions + history | ❌ session 在本地、cwd 不匹配根本读不到，instructions 也不被恢复 |
| 路径 2 传增量 | session 能续旧部分，只需传新部分 | ❌ 同上，旧部分根本没续上 |
| 路径 3 配置化选择 | trade-off 在容错性 vs 性能 | ❌ 没什么可 trade-off 的，session 当前不起作用 |

**真正的优化方向变了**：

1. **新方向 A：让 `--resume` 真正工作**
   - 不再 per-run 重建 cwd 和 HOME
   - 改成 per-(card, agent) 共享 cwd 和 HOME
   - 这样下一轮 run 能找到上一轮的 session 文件
   - **代价**：放弃 per-run workdir 隔离，跟 `isolateClaudeEnv` 的"宁可慢要可复现"哲学冲突
   - **收益**：session 真正生效后能少传 history（但 instructions 仍要每次传）

2. **新方向 B：承认 session 没用，删掉相关代码**
   - 删 `--resume` 参数和 `resumeSession` 查询
   - 删 `agent_task_queue.session_id` 列读写
   - history 继续靠 stdin 传，作为唯一上下文机制
   - **收益**：代码更简洁，没有沉默失败的优化
   - **代价**：损失（理论上）未来修好 `--resume` 后能省的 token —— 但当前没在省

3. **新方向 C：自己镜像 session jsonl**
   - 在 `seedIsolatedHome` 里把上一个 run 的 jsonl 文件复制进新的 HOME，
     并保证 encoded-cwd 一致（这意味着 cwd 也得稳定）
   - 等价于"软"复用 session，不强制 cwd 共享
   - **代价**：要懂 jsonl 格式 + cwd encoding 规则；Claude CLI 改实现就崩
   - **收益**：兼顾隔离和 session 复用，但脆弱

4. **新方向 D：什么都不做，先验证假设**
   - 加一行日志记录 Claude CLI 的 system init 事件
     检查 `--resume` 时返回的 session_id 跟传入的是否一致
   - 如果不一致 → 确认 session 确实没续上
   - 如果一致 → 我对文档的解读可能有偏，再细查

### 优先建议：先做新方向 D

成本最低，结论最直接。一行日志（在 `stream.go` 解析 system init 事件那里）就能确认假设。在没确认之前不要动核心代码。

---

## 3. 三条优化路径（已作废，保留作历史记录）

### 路径 1：信任 session，省到底

```go
func buildPrompt(task backend.Task) string {
    out := ""

    // 只在没 session 时拼 instructions + history
    if task.SessionID == "" {
        if task.Instructions != "" {
            out += "# System instructions\n" + task.Instructions + "\n\n"
        }
        if len(task.History) > 0 {
            out += "# Recent history\n"
            for _, h := range task.History {
                out += "[" + h.Role + "] " + h.Content + "\n"
            }
            out += "\n"
        }
    }

    // 永远拼当前请求
    out += "# Current request\n" + task.TriggerText + "\n"
    return out
}
```

**收益：**
- 第二轮起 prompt 体积大幅减少（只传当前请求）
- token 计费降到最低
- 处理时间最短

**风险：**
- session 服务端失效时 agent 失忆（无任何 fallback）
- 依赖 `--resume` 确实会恢复 instructions（未确认）
- agent 看不到这次跑之间其他人在 card 上发的消息

**改动量：** 小（改 `buildPrompt` 一个函数 + 加 test）

**适用场景：** 高频对话、对延迟/成本极度敏感、能容忍偶尔失忆

---

### 路径 2：传增量

只传"上次 done 之后新增的内容"——既保留 history fallback，又不全量重复。

实现思路：
- `resumeSession` 同时返回上次 done run 的 `finished_at`
- `EnqueueTask` 时把 `since finished_at` 之后的 message 作为 history 传
- 之前的对话靠 `--resume` 续

```go
// 伪代码
type Task struct {
    ...
    SessionID         string
    HistorySince      time.Time      // 新增字段
    History           []HistoryMessage  // 现在只包含 since 之后的
}

// buildPrompt：instructions 仍然每次传（无确定证据 resume 能恢复），
// history 只传增量部分
```

**收益：**
- prompt 体积显著减少（取决于多久没活动）
- 保留部分 fallback：session 失效时至少有近期消息，不至于完全失忆
- 看得到 card 上其他来源的新消息

**风险：**
- 复杂度更高（schema 不变，但 service 层和 backend 层都要改）
- session 失效时 fallback 不完整（只有 since 之后的）
- "增量起点"怎么定有 trade-off（上次 done 的 finished_at？还是上次本 agent 看过的最新 message？）

**改动量：** 中（service.message.resumeSession + protocol.tasks + backend.buildPrompt）

**适用场景：** 想优化但不想完全放弃容错的稳健派

---

### 路径 3：让 agent 配置选择

加个 agent 配置字段 `trust_session: bool`（或类似的策略字段）：

- 默认 false → 路径 0（当前行为，每次全量）
- 设为 true → 路径 1 的省略策略
- 未来可加 enum 支持路径 2

让 Owner 在了解 trade-off 后**按 agent 明确选择**。

**收益：**
- 不破坏默认行为，所有现有 agent 不受影响
- 高频 agent 主动 opt-in 拿收益
- 失败时 blast radius 限制在主动 opt-in 的 agent

**风险：**
- 配置项增多，UI 和文档需要解释清楚
- agent 创建者需要理解这个 trade-off 才能做选择
- 长期可能积累技术债（多种行为分支）

**改动量：** 中大（agent schema + AgentSnapshot 字段 + UI + buildPrompt 分支）

**适用场景：** 想兼顾稳健和优化，愿意把决策权交给 agent 配置者

---

## 4. 决策前必须做的事（已被 §2.5 部分取代）

> 下面的"必做实测"已经被 §2.5 的文档查证回答了：
> - `--resume` 后 stdin 再发 system instructions：**instructions 永远不被 resume 恢复，必须每次传**
> - session 在服务端失效行为：**session 根本不在服务端，是本地文件**
> - `--resume` 恢复的状态包含 system prompt 吗：**不包含**
>
> 保留下面内容作为决策路径参考，但具体测项以 §2.5 的"新方向 D"为准。



### Measure 当前冗余的真实成本（必做）

**不知道实际多痛，别动代码。**

需要测量的指标：
- 一次 run 的 prompt 体积分布：P50 / P95 / P99（KB 单位）
- 其中 instructions / history / trigger 各占多少
- input token 计费里 cached vs uncached 的比例
- 第二轮+ run 的首 token 延迟分布

埋点位置建议：
- `claude.go:Execute` 进入时记录 task.History 长度、Instructions 长度
- 接收第一个 stream event 时记录耗时
- 上报到日志或 metrics 系统

**判定标准：**
- 如果 cache 命中后单次冗余成本 < 1¢ 且延迟差 < 200ms → 不优化，当前代码的容错性更值钱
- 如果冗余成本 > 5¢ 或延迟差 > 1s → 值得做
- 中间区间 → 看产品定位再决定

### 实测 Claude CLI 的 `--resume` 语义（必做）

需要明确的三个问题：

1. **`--resume` 后 stdin 再发 system instructions，会被忽略 / 覆盖 / 冲突？**
   - 设计实验：先建一个 session 用 instructions A，再 resume 时用 instructions B，看 agent 行为按哪个走

2. **session 在服务端失效时，`--resume sess_xxx` 的行为？**
   - 报错退出？
   - 静默忽略 resume，按新 session 跑？
   - 行为可预测吗？是否能从输出里检测到"resume 失败"？

3. **`--resume` 恢复的状态包含 system prompt 吗，还是只有对话历史？**
   - 这决定了路径 1 是否可行
   - 如果只恢复 history → 路径 1 的"省 instructions"会让 agent 没人设
   - 如果 instructions 也恢复 → 路径 1 安全

**判定标准：**
- 如果三个问题答案都明确且符合预期 → 路径 1 可行
- 如果有任何一个不确定 → 优先路径 2（保留 fallback）
- 如果 `--resume` 行为本身不可靠 → 别优化，当前实现的"双保险"就是对的

---

## 5. 推荐决策树

```
Step 1: measure 冗余成本
   │
   ├─ 冗余成本可忽略（< 1¢ / < 200ms）
   │     └─→ 不优化，结束
   │
   └─ 冗余成本明显（> 5¢ 或 > 1s）
         │
         ↓
Step 2: 实测 --resume 语义
   │
   ├─ --resume 行为不可靠或不可预测
   │     └─→ 不优化，记录在已知技术债，结束
   │
   ├─ --resume 恢复 history 但不恢复 instructions
   │     └─→ 路径 2（增量）或 路径 3（带 agent 配置）
   │
   └─ --resume 恢复全部（含 instructions）
         │
         ↓
Step 3: 选实现路径
   │
   ├─ 产品定位是"高频对话"，容错优先级低
   │     └─→ 路径 1（最激进）
   │
   ├─ 想要稳健 + 优化
   │     └─→ 路径 2（增量）
   │
   └─ 不同 agent 需求不同
         └─→ 路径 3（配置化）
```

---

## 6. 相关上下文（用来佐证决策）

### 当前架构的设计哲学

参考 `docs/daemon-dispatch-walkthrough.md`：daemon 的环境隔离设计（`isolateClaudeEnv`、`seedIsolatedHome`、per-run workdir）整体倾向"宁可慢，要可复现"。当前的 prompt 重传跟这个哲学一致——双保险、不依赖外部状态。

任何"靠 session 省 prompt"的优化都是在这个原则上**让步**，需要明确认知到这件事。

### 已经省下的部分

`--resume` **已经在省 Anthropic 服务端那边的 prompt cache 命中**，不用每次重新过 attention。模型那边的成本和延迟其实已经被压平了，剩下的是：

- daemon 进程冷启动（~2-5s，本文档不覆盖）
- daemon → Anthropic 的 prompt 传输 / token 计费

后者就是本文档讨论的优化目标。

### 关联但独立的优化方向

- 进程长连 / 进程池：减少 daemon 进程启动开销（参考 `prompt-redundancy-tradeoffs.md` 范畴外）
- MCP server 预热：减少 MCP 启动时间
- Node.js 预创建：减少 fork+exec 开销

这些是另一类优化，跟 prompt 冗余正交。可以分别评估。

---

## 7. 决策记录（待填）

| 日期 | 决策 | 决策人 | 依据 |
|---|---|---|---|
| | | | |

---

## 8. 参考链接

- [Claude Code CLI reference](https://code.claude.com/docs/en/cli-reference) — `--resume`, `--continue`, system prompt flags 的官方说明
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

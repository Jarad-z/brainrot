# Test Design: 审批 + AskUserQuestion + 工具控制

**状态：** 测试设计，待按此实施
**日期：** 2026-05-20
**起因：** Phase 1/2 落地过程中发现 `permission_request` 事件、`WriteApproval` 通路、`AskUserQuestion` 上行响应**全部是死代码 / 凭空协议**——真 Claude CLI 在 stream-json 模式下不发这种事件。本文档把"如何系统验证 Claude CLI 真实审批协议、清理死代码、决定 brainrot 后续路径"拆成测试套件。

**关联：**
- `docs/agent-instructions-and-skills-proposal.md` —— Phase 1/2 的上游 spec
- `docs/superpowers/specs/2026-05-13-brainrot-ai-workspace-design.md` §5.4 —— 凭空发明 permission_request 协议的源头
- 已跑过的实验：`internal/daemon/backend/claude/approval_cli_test.go` (default mode 写不了文件) + `approval_bypass_cli_test.go` (bypassPermissions 能写)
- 官方文档：
  - https://code.claude.com/docs/en/agent-sdk/permissions
  - https://code.claude.com/docs/en/agent-sdk/user-input

---

## 核心结论（指导整个套件）

1. **审批不在 stream-json 协议里**——Agent SDK 的 `canUseTool` 回调走 SDK 内部 IPC，不是 stdout 事件。
2. **裸 CLI + `--input-format stream-json` + default mode = 静默拒绝**——`tool_result{is_error:true, "you haven't granted it yet"}` 是 CLI 兜底，不是 owner 介入机会。
3. **`permission_request` 事件类型在真 CLI 里不存在**——brainrot 的 `parseClaudeStreamLine` case "permission_request"、`WriteApproval`、`runner.handlePermissionRequest`、`testdata/permission_request.jsonl` 全是凭空构造。
4. **`WriteApproval` 即使协议存在也是死代码**——claude.go 的 stdin 写完一条 user message 立即 `Close() + c.stdin = nil`，所有 WriteApproval 调用 100% 进 nil 短路。

---

## 部分 A：协议真相验证

**目的：** 用真 CLI 把每种 permission_mode + 输入组合都打一遍，把"谁能写文件 / 何时出 permission_request 事件 / canUseTool 是否真存在于裸 CLI"钉死。**不接 brainrot 后端代码**，直接 `exec.Command("claude", ...)`，纯协议层。

**通用约束：**
- build tag：`claude_cli`
- 每个 case 跑一次成本 ~$0.05–$0.20、耗时 ~10–40s
- 整批 ~$1–2 USD、5–10 分钟

### A1 ❌ `default` mode 下能否写文件 [已跑过]

| 项 | 值 |
|---|---|
| 目的 | Pin 死「default mode + stream-json 输入 = 写不了文件」 |
| 形态 | `claude -p --output-format stream-json --input-format stream-json --verbose --permission-mode default`，trigger 让 Claude 调 Write |
| 断言 | 文件**不存在**；事件流含 `tool_result{is_error:true, "haven't granted"}` |
| 状态 | **已确认**（`approval_cli_test.go`） |

### A2 ✅ `bypassPermissions` 下能写文件，不发 permission_request [已跑过]

| 项 | 值 |
|---|---|
| 目的 | 对照实验，证明 default 模式的失败是 mode 问题不是 backend 问题 |
| 形态 | 同 A1，permission-mode 改为 bypassPermissions |
| 断言 | 文件存在且内容相等；事件流**不含** permission_request；tool_result.is_error == false |
| 状态 | **已确认**（`approval_bypass_cli_test.go`） |

### A3 ⏳ `acceptEdits` 下能写文件且无 permission_request

| 项 | 值 |
|---|---|
| 目的 | 看 acceptEdits 是否能成为「不裸开放、又不要求审批」的中间态 |
| 形态 | 同 A1，permission-mode 改为 acceptEdits |
| 断言 | 文件**存在**；事件流**不含** permission_request |
| 预期 | 应通过——文档说 acceptEdits auto-approve file edits |
| 延伸 | 同 trigger 让 Claude 调 Bash（curl example.com），断言**这个**被静默拒绝（acceptEdits 只放文件操作） |

### A4 ⏳ `dontAsk` 下任何工具都被拒，不发 permission_request

| 项 | 值 |
|---|---|
| 目的 | 确认 dontAsk = 硬拒，且不发审批事件 |
| 形态 | 同 A1，permission-mode 改为 dontAsk |
| 断言 | 文件**不存在**；事件流**不含** permission_request；tool_result is_error |
| 预期 | 通过——文档明说 dontAsk skip canUseTool |

### A5 ⏳ `allowedTools` 白名单在 default 下能让单一工具通过

| 项 | 值 |
|---|---|
| 目的 | 看裸 CLI 能否通过 `--allowedTools "Write"` 在 default 模式下让特定工具走通 |
| 形态 | `--permission-mode default --allowedTools "Write"`，trigger Write 文件 |
| 断言 | 文件**存在**；事件流**不含** permission_request |
| 预期 | 应通过——文档说 allow rules 在 mode check 之前评估 |
| 价值 | 通过则 brainrot 可以走"per-agent allowedTools 白名单"做粗粒度审批，不需要 SDK |

### A6 ⏳ `disallowedTools` 在 bypassPermissions 下仍生效

| 项 | 值 |
|---|---|
| 目的 | 验证文档说的"deny rules 在 bypassPermissions 下也生效" |
| 形态 | `--permission-mode bypassPermissions --disallowedTools "Bash"`，trigger Bash 命令 |
| 断言 | Bash tool_use 被拒（tool_result is_error 或工具被从 init.tools 列表中移除） |
| 价值 | 通过则可以用 bypassPermissions + deny list 锁定危险操作 |

### A7 ⏳ stream-json 输入模式下能否动态送审批响应

| 项 | 值 |
|---|---|
| 目的 | **最关键验证**——不关闭 stdin、不用 SDK，能不能往 stdin 喂一条「allow」消息让 Claude 继续 |
| 形态 | spawn `claude -p --input-format stream-json` + default mode；写 user message **不关 stdin**；用 30s 时间窗口监听 stdout，看是否真的出现某种"等审批"信号；尝试往 stdin 写各种猜测形态的 `{"type":"permission_response", ...}` |
| 断言 | 至少诚实记录："喂了什么、CLI 收没收、tool 有没有继续" |
| 预期 | **几乎肯定失败**——协议不在 stream-json 里 |
| 价值 | 把这个失败 ground 下来作为"为什么要切 SDK"的证据；测试**本身是 informational** 而不是 PASS/FAIL |

### A8 ⏳ PreToolUse hook 在裸 CLI + stream-json 下能否生效

| 项 | 值 |
|---|---|
| 目的 | 验证路径 D——不切 SDK，用 hook 做审批 |
| 形态 | 在 isolated HOME 下写 `.claude/settings.json` 配 PreToolUse hook（shell 脚本），脚本根据 stdin 决定 allow/deny；加 `--include-hook-events`；spawn CLI；trigger Write |
| 断言 | 事件流出现 hook 相关事件；hook 的 stdin 收到了真实工具调用；文件按 hook 决策存在/不存在 |
| 价值 | **路径 D 可行性的决定性测试**——通过则 brainrot 不需要切 SDK |

---

## 部分 B：当前死代码清理

**目的：** 用 A 系列得到的结论审查 brainrot 现有代码，把死代码 / 凭空 fixture 删掉。

**通用约束：** 不需要 build tag，grep + 走查。

### B1 ⏳ `parseClaudeStreamLine` 的 `case "permission_request"` 是否仍可达

| 项 | 值 |
|---|---|
| 目的 | 确认 stream.go:35 的 permission_request 解析分支永远不会被真 CLI 触发 |
| 形态 | 写一个长跑 100 次真 CLI 调用的探针测试（claude_cli tag），任何 trigger 都行，统计**有没有任何一次** stream 中出现 `"type":"permission_request"` |
| 判定 | 100/100 次都没看到 → 这个分支是死代码 |
| 预期 | 死代码确认 |

### B2 ⏳ `WriteApproval` 调用是否会成功写入 stdin

| 项 | 值 |
|---|---|
| 目的 | 已分析过：goroutine 写完 user message 立即 `stdin.Close() + c.stdin = nil`——WriteApproval 100% 进 `if c.stdin == nil { return }` |
| 形态 | 加日志的 backend，spawn 真 CLI；外部 goroutine 短时间内多次 `b.WriteApproval(...)`，看日志里多少次真到 `stdin.Write`，多少次 `c.stdin == nil` |
| 断言 | 0 次成功 write，100% nil 短路 |
| 价值 | 钉死「WriteApproval 是死代码」 |

### B3 ⏳ testdata fixture 是否仍被任何代码消费

| 项 | 值 |
|---|---|
| 目的 | `testdata/permission_request.jsonl` 凭空构造的事件被哪些 test 文件消费 |
| 形态 | `grep -r "permission_request.jsonl" D:/brainrot` |
| 结果 | 列清单 → 决定一并删 |

### B4 ⏳ `backend.Backend` interface 里 WriteApproval 方法的所有实现

| 项 | 值 |
|---|---|
| 目的 | 列清单：`grep -r "WriteApproval"` 找所有实现 + 所有调用 |
| 预期 | 实现：1 个真 claude backend + N 个 fake/recording test backend；调用：runner.go 2 处（都在 handlePermissionRequest 内） |
| 决策 | 真 backend 调用永远走不到 → 整个 interface 方法 + handler 函数都可以删（破坏性变更，但是清理死代码） |

---

## 部分 C：替代方案验证

**目的：** A 跑完之后选一个路径深挖。三选一。

### C-bypass：走 bypassPermissions + deny list

| 编号 | 目的 | 形态 |
|---|---|---|
| **C1** | brainrot 默认加 `--permission-mode bypassPermissions`，agent 能写文件 | 改 claude.go 的 args；E2E 真起 daemon + server + 真 CLI，跑一次 message，断言 workdir 里有 agent 写的文件 |
| **C2** | brainrot 把 `disallowedTools` 暴露到 agent 配置（类似现在的 `custom_args`），DB schema 加列 | 单元测试 service 层校验；E2E 配 `disallowedTools: ["Bash(rm *)"]`，trigger rm，断言被拒 |
| **C3** | agent.skills 在 default 模式下能不能被加载 | 已验证（S6）；作为回归测试保留 |

### C-hook：走 PreToolUse hook 做审批

| 编号 | 目的 | 形态 |
|---|---|---|
| **H1** | PreToolUse hook 收到 Write 调用时 deny | seedIsolatedHome 多写一个 `.claude/settings.json` 含 hook 定义；hook 脚本 always-deny；trigger Write；断言文件不存在 |
| **H2** | PreToolUse hook 收到 Write 调用时 allow | 同上，hook always-allow；断言文件存在 |
| **H3** | hook 怎么把请求转给 brainrot daemon | 设计 hook 脚本是 daemon 写出来的小 HTTP client（或 IPC），同步向 daemon 主进程问审批，daemon 通过现有 events bus 转给 owner UI，UI 答了就返回给 hook，hook 决定 allow/deny |
| **H4** | hook 在 stream-json 输出模式下是否真的被触发 | A8 的延伸 |

### C-sdk：切到 Agent SDK

| 编号 | 目的 | 形态 |
|---|---|---|
| **S1** | spawn 一个 Python/TS SDK runner 子进程，配 canUseTool 回调，回调走 IPC 跟 daemon 通信 | 巨大工程，暂不展开 |

---

## 部分 D：测试基础设施

**目的：** A 系列每个测试都需要的工具，先抽出来避免重复代码。

### D1 ⏳ 真 CLI 测试 harness

| 项 | 值 |
|---|---|
| 目的 | 每个 claude_cli 测试现在都自己 spawn + 自己解析事件——重复代码 |
| 形态 | 抽一个 `cliHarness`：接收 args + trigger + 事件过滤器 → 返回 `{events, finalResult, timing}` |
| 位置 | `internal/daemon/backend/claude/clitest/` 或同包 helper |
| 价值 | A 系列 8 个 case 全部受益 |

### D2 ⏳ 跨实验成本和耗时日志

| 项 | 值 |
|---|---|
| 目的 | 每个真 CLI 测试自动从最后那个 `result` 事件里抓 `total_cost_usd` + `duration_ms`，t.Logf 出来 |
| 价值 | 跑一遍 A 系列后能告诉你"这次验证花了 $1.42, 共 6 分钟" |

### D3 ⏳ 事件流 golden file 模式

| 项 | 值 |
|---|---|
| 目的 | 真 CLI 输出不稳定（session_id、文案略变），但**事件类型序列**和**关键字段**比较稳定 |
| 形态 | 每个测试的事件流（每行 `[type]` 加 redact 过的 payload）写出到 `testdata/golden/A1.txt`，下次跑做 fuzzy compare（忽略 session_id / uuid / timestamp / 自然语言文本，但断言事件**类型序列**和**工具名 / is_error**等结构字段） |
| 价值 | 当 Claude CLI 升级时能快速 diff 出协议变化 |
| 风险 | 过度严格 = flaky |

---

## 部分 E：brainrot 已有但需要回归的测试

### E1 ✅ skill 字节级落盘 (S4)
- 已绿。保留。

### E2 ✅ skill 跨 run 清理 (S5)
- 已绿。保留。

### E3 ✅ Claude 调用 Skill 工具 (S6)
- 已绿。保留。

### E4 ⏳ skill 在 bypassPermissions 下也能加载

| 项 | 值 |
|---|---|
| 目的 | S6 用的是 default 模式；需要补一个 bypass 模式下同样能加载的 case，证明切 mode 不影响 skill |
| 形态 | copy S6，加 `CustomArgs: ["--permission-mode", "bypassPermissions"]`，断言 sawSkillTool && sawBrainstorm |
| 预期 | 通过 |

### E5 ⏳ skill 在 dontAsk 下能否加载

| 项 | 值 |
|---|---|
| 目的 | 类似 E4，dontAsk 模式 |
| 预期 | 可能失败——dontAsk 可能把 `Skill` 工具本身也拒掉 |
| 价值 | 知道这一点才能给 owner 文档"如果你想锁死 agent 工具集，你也会失去 skills" |

### E6 ⏳ AskUserQuestion 的实际行为复盘

| 项 | 值 |
|---|---|
| 目的 | S6 跑出来的事件里 Claude 调了 AskUserQuestion，被 `is_error:true, "Answer questions?"` 兜底 |
| 形态 | 专门设计 trigger 强制 Claude 调 AskUserQuestion（"用 AskUserQuestion 工具问我..."），断言它**真的会撞这个错**，且事件流没有任何外部能介入的机会 |
| 价值 | 把"AskUserQuestion 在裸 CLI 下完全用不了"钉死 |

---

## 优先级建议

按价值密度排序。

### 🔥 第一波（决定后续路径，**1–2 小时 + ~$2**）

1. **A3 acceptEdits** — 最可能的"温和默认"候选
2. **A5 allowedTools** — 验证白名单能不能在 default 下放行
3. **A6 disallowedTools 在 bypassPermissions 下** — 验证 deny list 安全网
4. **A8 PreToolUse hook 是否在裸 CLI 工作** — 决定路径 D 可不可行
5. **A7 stdin 不关 + 喂审批响应** — 决定路径 A 的"重写双向 stdin"是否能避免

第一波跑完，有足够信息**选 B/C/D 中的一条来真做**。

### 🟡 第二波（清理债，**~30 min**）

6. **B1–B4** 全部走查 + 删 fixture / 死代码

### 🟢 第三波（看选了哪条路）

- 如果选 bypassPermissions + deny list → **C1, C2, E4, E5**
- 如果选 hook → **H1, H2, H3, H4**
- 如果选 SDK → 另开 plan

### 🔵 沿途增益

- **D1 harness** 在第一波 case 写到第 3 个之前抽出来
- **D2 cost logging** A3 之前加上

---

## 不在范围内（防 scope creep）

- ✗ **UI 改动**——直到选完路径再说
- ✗ **重设计 owner 审批 UX**——同上
- ✗ **跨 daemon 通信协议**——等路径选完
- ✗ **修文档**（spec 里凭空发明的协议）——等死代码删完再统一改

---

## 执行 checklist

实施时按这个清单走，每条做完打 ✅：

### 第一波
- [ ] D1 抽 cliHarness
- [ ] D2 加 cost logging
- [ ] A3 acceptEdits
- [ ] A4 dontAsk
- [ ] A5 allowedTools whitelist
- [ ] A6 disallowedTools + bypassPermissions
- [ ] A7 stdin-keep-open（informational）
- [ ] A8 PreToolUse hook

### 第二波（清理）
- [ ] B1 permission_request 解析分支可达性
- [ ] B2 WriteApproval nil-短路率统计
- [ ] B3 grep testdata 消费方
- [ ] B4 删除 dead WriteApproval interface 实现 + handler
- [ ] 删 stream.go case "permission_request"
- [ ] 删 testdata/permission_request.jsonl
- [ ] 更新 spec 文档 §5.4 把凭空协议改成事实

### 第三波（按选定路径）
- [ ] 写 plan 决定走 bypass / hook / sdk
- [ ] 执行选定路径的 C / H / S 测试

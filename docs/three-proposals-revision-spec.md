# 三份提案的修订建议 Spec

**状态：** Review 中
**日期：** 2026-05-18
**作者：** Claude (基于对源码和三份文档的交叉核对)
**输入文档：**
- [`per-card-workdir-proposal.md`](./per-card-workdir-proposal.md)
- [`prompt-redundancy-tradeoffs.md`](./prompt-redundancy-tradeoffs.md)
- [`agent-instructions-and-skills-proposal.md`](./agent-instructions-and-skills-proposal.md)

---

## 0. 总览

三份文档质量都很高，但放在一起看，存在 **重复、顺序错位、关键假设未验证** 的问题。本 spec 目的不是重写它们，而是：

1. **指出每篇里需要修正的点**（事实/逻辑/代码引用）
2. **理清三者间的依赖关系和落地顺序**
3. **给一个合并后的执行清单**，避免三个提案各自为政互相踩脚

---

## 1. 三份提案的依赖关系（重要 —— 顺序错了）

当前三份提案之间的关系如下（实际依赖图，不是文档里写的）：

```
[D] 验证 --resume 是否真的没生效（一行日志，5 分钟）
         │
         ↓
   ┌─────┴─────┐
   ↓           ↓
真没生效       真生效了
   │           │
   ↓           ↓
[per-card-workdir]  [prompt-redundancy 的前提需要重写]
   │
   ↓
[prompt-redundancy 路径 1/2 才有意义]
   │
   ↓
[agent-skills 方案 B 顺带能落（共用 seedIsolatedHome 改动）]

[agent-instructions 方案 A] —— 任何时候都能做，零依赖
```

**问题**：三篇文档分别是三个作者视角写的，没有一篇明确指出"**先做 Step D 那一行日志**"是所有后续动作的前置条件。`per-card-workdir-proposal.md` 在 §6 Step 1 提到了，但被埋在第六节；`prompt-redundancy-tradeoffs.md` §2.5 提到了"新方向 D"但同样不够突出。

**修订建议**：把"验证假设"提到三篇文档的顶部，作为 P0 待办。在动任何代码之前，先跑一次实测。

---

## 2. `per-card-workdir-proposal.md` 的修订建议

整体结论：**方向正确，可以落地**。但有几处需要修。

### 2.1 §3.1 函数签名改动不够（漏掉一个 caller）

文档说改 `prepareWorkdir(runID, taskCardID)` → `prepareWorkdir(taskCardID, agentID)`，但没列举所有 caller。

**实际 caller**：grep `prepareWorkdir` 应该只有 runner 一个调用点，但 spec 应该明确列出来，避免漏改导致编译失败。建议增加一节"调用点清单"。

另外 **`runID` 还是要保留** —— 因为日志、metric、artifact 归属都按 run 算。建议签名是：

```go
func (d *Daemon) prepareWorkdir(runID, taskCardID, agentID uuid.UUID) (string, error)
```

runID 不参与路径，但保留它对日志和错误信息更友好（"run X failed to prepare workdir for (card,agent)"）。

### 2.2 §3.2 artifact 收集方案 A 有个隐患

文档推荐 snapshot-based diff。但漏了一个细节：

**Claude CLI 写出来的 `.claude_home/` 也会被 `scanNewFiles` 扫到** —— 现在 per-run 没问题（反正整个目录都丢），但 per-(card, agent) 之后，session jsonl 每次都 mtime 更新，会被误认为 artifact 上传到后端。

**修订建议**：`scanNewFiles` 必须显式 skip 两个目录：
- `inputs/`（原本就 skip）
- `.claude_home/`（新增 —— 这是 Claude 私有状态，不是用户产出）

也要考虑 Claude CLI 自己可能在 cwd 下写其他 dotfile（比如 `.claude/` 软链或缓存）。建议改成 **白名单语义** —— 只收 cwd 根目录下不带 `.` 前缀的文件 + `outputs/` 之类约定子目录。这比"黑名单 skip 几个目录"更稳健。

### 2.3 §3.4 串行约束 —— 需要在代码里加 assertion 而不只是文档

文档说"DB partial unique index 已经强制了"，建议**额外加一道防线**：

`prepareWorkdir` 进入时尝试取一个文件锁（`<workdir>/.brainrot_lock`，flock 或 Windows 上 `LockFileEx`），加不上就 fail fast。即使 DB 约束被人改坏，这里也能挡住第二个并发 run 把同一个 session jsonl 写花。

成本极低，价值很高。建议加入 spec。

### 2.4 §3.5 清理策略 —— 缺一个关键情况

文档列了 4 种清理触发，漏了一个：

**workspace 删除时**。如果整个 workspace 被删，下面所有 card 和 agent 都没了，但 daemon WorkdirRoot 还留着一堆孤儿目录。需要级联清理。

建议补到清理表里：

| 触发 | 清理什么 |
|---|---|
| **workspace 删除** | 清该 workspace 下所有 card 的所有 (card, agent) 目录 |

### 2.5 §6 Step 1 应该是 Step 0 + 独立任务

如本 spec §1 所说，验证假设是所有动作的前置条件。建议从 §6 拆出来，提到文档顶部 TL;DR 之后单独成节"P0：验证假设"，并明确：

> 在确认 `--resume` 当前没在工作之前，本提案 §3 全部不要动。

### 2.6 §7 开放问题 1：Workdir 残留 —— 我有一个清晰倾向

文档里"什么都不清"的倾向其实有风险。建议明确两个层次：

- **Claude 私有状态**（`.claude_home/`）：不清，让 session 续上
- **agent 产出文件**（cwd 下的工作文件）：保留，让 agent 看到自己上次留下的东西
- **`inputs/`**：每次清空重建（文档里已经说了，但建议在这里再强调一次）

如此可以避免"什么都不清"被实施者解读成"连 inputs 也不清"。

---

## 3. `prompt-redundancy-tradeoffs.md` 的修订建议

整体结论：**§2.5 已经把整篇文档结论翻转，但前面 §1-§4 还在按旧前提写**，导致整篇文档自己跟自己打架，读者很容易看花。

### 3.1 结构重构（这是最大的问题）

当前结构：
```
§1 问题陈述（基于错误前提：session 在服务端）
§2 当前代码为什么不优化（4 个原因，部分基于错误前提）
§2.5 等等！文档查证发现前提错了 ← 整篇翻转的地方
§3 三条优化路径（标记"已作废"）
§4 决策前必做的事（标记"已被取代"）
§5 决策树（基于错误前提）
```

读者读到 §2.5 才发现前面全错，但 §3-§5 还在那里占地方，必须翻到底才能确认作废范围。

**修订建议**：彻底重构成两段式：

```
§1 当前事实（融合原 §2.5）：
   - --resume 当前不生效（原因：HOME/cwd 不稳定）
   - history 重传是唯一在工作的上下文延续机制
   - instructions 必须每次传（resume 不恢复 system prompt）

§2 当前的真正优化路径（融合原 §2.5 的"新方向 A/B/C/D"）：
   - A: 让 --resume 工作（→ per-card-workdir 提案）
   - B: 删 --resume 相关死代码
   - C: 自己镜像 jsonl（不推荐，脆弱）
   - D: 验证假设（前置 P0）

§3 实施前置：P0 验证（一行日志的事）

§4 验证完后的决策树（简化版）

附录 A：历史分析（保留原 §1-§5 的内容，明确标记"基于错误前提"）
```

把"作废的旧分析"扔到附录，正文只留新结论。否则文档体感很乱。

### 3.2 §2.5 事实 1 引用要补完整路径

文档引用了 `.claude/projects/<encoded-cwd>/` 但没说 brainrot 当前 HOME 是 `<workdir>/.claude_home`，所以**完整路径**是：

```
<workdir>/.claude_home/.claude/projects/<encoded-cwd>/sess_xxx.jsonl
```

注意这里有个微妙点：Claude CLI 在 isolated HOME 下，会把 projects 放在 `HOME/.claude/projects/` 还是 `CLAUDE_CONFIG_DIR/projects/`？

看 `isolateClaudeEnv`（`claude.go:260`）：

```go
"CLAUDE_CONFIG_DIR="+filepath.Join(homeDir, ".claude"),
```

CLAUDE_CONFIG_DIR 被设到 `<homeDir>/.claude`，所以两者**指向同一个地方**。但这件事文档没说清楚，per-card-workdir 提案落地时要确认 Claude CLI 实际把 jsonl 写到 CLAUDE_CONFIG_DIR 还是 HOME/.claude —— 这俩在隔离环境下重合，但如果以后哪个变了就会出问题。

**修订建议**：在 §2.5 事实 1 后加一段"完整路径推导"，并加 TODO "实测确认 jsonl 实际落盘位置"。

### 3.3 §2.5 新方向 B（删死代码）值得展开

文档把"删 `--resume` 相关代码"列为新方向 B 但只给了一句话。如果 per-card-workdir 真的不做（或者做了但发现 resume 还是不稳），删死代码也是一个合法选项，应该给具体的删除清单：

- `claude.go:42-44`：`--resume` 参数拼接
- `pkg/protocol/tasks.go`：`ClaimedTask.SessionID` 字段
- `internal/service/message.go:148-161`：`resumeSession` 查询
- `agent_task_queue.session_id` 列：DB migration 删列
- `internal/daemon/runner.go:85-89`：回写 SessionID 的逻辑

这样如果路径 B 被选中，实施者一打开 spec 就知道改哪。

### 3.4 §2.5 新方向 A 跟 per-card-workdir 提案的关系应该明示

文档说"新方向 A → per-card-workdir 提案"，但没明示**这两个文档说的是同一件事的两个视角**：

- prompt-redundancy 视角：让 `--resume` 工作以省 history token
- per-card-workdir 视角：让 cwd/HOME 稳定以让 `--resume` 工作

**修订建议**：在 §2.5 新方向 A 加一句"具体实施见 [`per-card-workdir-proposal.md`](./per-card-workdir-proposal.md)，本节不重复"。同样 per-card 提案那边也应该交叉引用回来。

---

## 4. `agent-instructions-and-skills-proposal.md` 的修订建议

整体结论：**方案 A 完美无需改，方案 B 有几个具体问题**。

### 4.1 方案 A：建议立刻做，但加一项

文档说方案 A 零代码改动。**几乎对，但 instructions 字段当 CLAUDE.md 用之后，长度会暴涨**。建议同步做一件事：

**在后端入队时校验 instructions 长度上限**（比如 32 KB 硬上限 + 8 KB 软警告）。
现在估计没有这个校验，owner 粘贴一大坨 markdown 进去会让每次 run 的 prompt 都背着它。

加在 `internal/service/agent.go` 的 `CreateAgent`/`UpdateAgent`，几行代码。

### 4.2 方案 B：skills 的"name 校验"太松

文档 §3.4 `validateSkillName` 禁了 `/ \ .`，但漏了：

- Windows 上的保留名（`CON`、`PRN`、`AUX`、`NUL`、`COM1`-`9`、`LPT1`-`9`）
- 控制字符（`\x00`-`\x1f`）
- 空白字符（空格、Tab、换行 —— 会让目录名诡异）
- 大小写冲突在 Windows/macOS 上（`Foo` vs `foo` 会撞）

**修订建议**：改成严格白名单 —— `^[a-z0-9][a-z0-9_-]{0,63}$`（小写字母数字、下划线、连字符；不能数字开头；总长 ≤ 64）。

这跟 Claude Code 官方 skill name 约定一致。

### 4.3 方案 B：跟 per-card-workdir 的交互没说清楚

文档 §5 提到了 per-card-workdir 但只说"agent 可以自己在 workdir 写 CLAUDE.md"。漏了一个更重要的交互：

**skills 写到哪个 HOME？**

- 当前（per-run）：每次 run 都重写 `<run_workdir>/.claude_home/.claude/skills/`，没问题
- per-(card, agent) 之后：HOME 跨 run 持久，**skills 会累积 / 残留旧版本**

举例：
- T1: agent 配置里有 skill `foo` v1，daemon 写盘
- Owner 编辑 skill `foo` v2
- T2: 新 run 起来，daemon 写 v2

这本身没问题（覆盖写入）。但如果 owner **删除**了 skill `foo`：
- T3: 新 run 起来，daemon 不写 foo，但 **磁盘上 v1 还在**，Claude CLI 仍然加载它

**修订建议**：`writeAgentSkills` 第一步应该是 **清空 `<home>/.claude/skills/` 目录** 然后再按 agent 配置写盘。每次 run 当作权威重建。这件事 per-run 隔离时不需要做（反正整个 HOME 都丢），per-(card, agent) 之后必须做。

```go
func writeAgentSkills(homeDir string, skills []SkillSpec) error {
    skillsRoot := filepath.Join(homeDir, ".claude", "skills")
    // 关键：先清空，避免跨 run 残留
    if err := os.RemoveAll(skillsRoot); err != nil {
        return err
    }
    if len(skills) == 0 {
        return nil
    }
    // ... 后续写盘逻辑同原文档
}
```

### 4.4 方案 B：sqlc 生成路径建议明示

文档 §3.5 说"重跑 sqlc 生成"，但 brainrot 仓库里 sqlc 的具体命令是什么没说。建议加一行：

```bash
# 在仓库根目录
sqlc generate -f sqlc.yaml
# 生成产物：pkg/db/generated/agent.sql.go 等
```

减少实施者查脚手架的时间。

### 4.5 §7 开放问题 1（`--append-system-prompt`）值得提到方案 B 里

如果未来切到 `--append-system-prompt` 传 instructions，**有可能 `--resume` 之后 instructions 仍能生效**（取决于 Claude CLI 实现）。这件事跟 prompt-redundancy 的"instructions 必须每次传"结论挂钩 —— 是另一个值得实测的点。

建议把这个问题升级，跟"P0 验证假设"放一起：

> **P0.b 验证项**：试 `--append-system-prompt` 在 `--resume` 模式下的行为。

---

## 5. 合并后的执行清单

按推荐顺序：

### Phase 0：验证假设（1 天）

| # | 任务 | 工作量 | 验收 |
|---|---|---|---|
| 0.1 | `stream.go` 解析 system init 加日志，记录 `requested_resume` vs `actual_session_id` | 30 分钟 | 跑一次连续 mention，日志确认两者关系 |
| 0.2 | 跑一次实测：连续 mention 同 (card, agent)，看日志 | 30 分钟 | 确认 `--resume` 当前是否生效 |
| 0.3 | 顺便测 `--append-system-prompt` 是否在 resume 后保留 instructions | 1 小时 | 记录到 prompt-redundancy 文档 |

**门禁**：Phase 0 不出结论之前，下面所有 Phase 都不动。

### Phase 1：方案 A（agent instructions 当 CLAUDE.md）—— 1-2 小时

| # | 任务 |
|---|---|
| 1.1 | UI placeholder / help text 改文案 |
| 1.2 | 后端加 instructions 长度上限校验（32KB hard / 8KB warn） |
| 1.3 | 写一段使用指南文档 |

**独立于 Phase 0 的结论**，可以并行做。

### Phase 2：per-card-workdir（per-(card, agent) 隔离）—— 1-2 周

仅在 Phase 0 确认 `--resume` 当前不生效后启动。

| # | 任务 | 关键点 |
|---|---|---|
| 2.1 | 改 `prepareWorkdir` 签名和路径 | 保留 `runID` 参数（用于日志） |
| 2.2 | 改 `scanNewFiles` 为白名单语义 | 显式 skip `.claude_home/`、`inputs/`、所有 dotfile |
| 2.3 | 在 `prepareWorkdir` 加文件锁防并发 | flock / LockFileEx，加不上 fail fast |
| 2.4 | 改 `workdir_gc` 清理策略 | 4 + workspace 删除 = 5 个触发 |
| 2.5 | 加 E2E 测试 `TestE2E_SessionPersistsAcrossRuns` | 同 (card, agent) 第二个 run 的 actual_session_id 等于第一个 |
| 2.6 | 写迁移脚本清理旧 workdir + DB session_id | 一次性，部署时跑 |

### Phase 3：prompt-redundancy（让 history 不重传）—— ✅ 已完成 2026-05-19，走 Path A

详见 [`docs/superpowers/plans/2026-05-19-prompt-redundancy.md`](./superpowers/plans/2026-05-19-prompt-redundancy.md)。

仅在 Phase 2 落地且 §2.5 日志显示 `--resume` 真生效后启动。

| # | 任务 |
|---|---|
| 3.1 | 实验：去掉 `buildPrompt` 的 history 拼接，看 agent 是否还能跟上前文 |
| 3.2 | 如果能：删 history 拼接（保留 instructions），加 E2E 测试 |
| 3.3 | 如果不能：保留现状，文档记录"history 重传是必须的" |
| 3.4 | 更新 prompt-redundancy 文档的决策记录 |

### Phase 4：agent skills（方案 B）—— 1-2 周

依赖 Phase 2（共享 `seedIsolatedHome` 改动）。

| # | 任务 |
|---|---|
| 4.1 | DB migration 加 `skills` 列 |
| 4.2 | sqlc 重生成 |
| 4.3 | protocol 加 `SkillSpec` |
| 4.4 | service 改 CreateAgent / UpdateAgent / GetAgent |
| 4.5 | daemon: `seedIsolatedHome` 签名 + `writeAgentSkills`（含先清空逻辑） |
| 4.6 | 严格 name 白名单校验 `^[a-z0-9][a-z0-9_-]{0,63}$` |
| 4.7 | UI: agent 编辑页 skills 区块 |
| 4.8 | E2E 测试 `TestE2E_AgentSkills` |

---

## 6. 文档间交叉引用建议

三份文档应该在彼此顶部加一段统一的"阅读顺序"导航：

```markdown
> **阅读顺序建议（三篇相关提案）**：
> 1. 先读本系列的 [`three-proposals-revision-spec.md`](./three-proposals-revision-spec.md) 了解整体顺序
> 2. 所有动作的前置条件：Phase 0 验证假设（一行日志）
> 3. 三篇提案的依赖：
>    - 方案 A (instructions as CLAUDE.md) ── 任意时间可做
>    - per-card-workdir ── 依赖 Phase 0 结论
>    - prompt-redundancy 路径 1/2 ── 依赖 per-card-workdir 落地
>    - agent skills 方案 B ── 共享 per-card-workdir 的 seedIsolatedHome 改动
```

---

## 7. 评审讨论点（请 review 时关注）

1. **Phase 0 的实测是否足够**？我列了两件事（resume 日志 + append-system-prompt 测试）。还有别的实测维度吗？

2. **§2.2 的 `scanNewFiles` 白名单语义**：把"只收 cwd 根目录下不带 `.` 前缀的文件 + `outputs/`"作为约定 —— 这个约定够不够 Claude 实际产物的形态？需要看一次现网产物分布确认。

3. **§2.3 文件锁**：会不会跟 Windows 上的反病毒锁定文件冲突？需要先小范围验证。

4. **§4.3 skills 先清空再写**：会不会跟用户预期"我配的 skill 一直在那"冲突？应该不会（agent snapshot 冻结了 skills 列表），但需要确认。

5. **执行清单 §5 中的顺序**：方案 A 是否真应该排在最前？还是应该让 Phase 0 + 方案 A 并行（反正一个零代码一个一行日志）？

6. **prompt-redundancy 文档的重构**：把旧分析扔附录这件事，是否过于激进？保留 §1-§5 当历史档案可能更平和，但会让现役文档信噪比下降。

7. **是否需要给三份提案一个 umbrella 标题 / 项目代号**？比如 "session-persistence-revamp"？方便后续 PR / issue 关联。

---

## 8. 附：本 spec 没回答但值得后续讨论的

- daemon 跨机器迁移时 session 文件的处理（per-card-workdir §7.4 提到了但没解）
- skills 跨 workspace / workspace 内共享库（agent-skills §7.3）
- agent 自己写 CLAUDE.md 的可能性（agent-skills §5）
- MCP config 跟 skills 的能力边界（agent-skills §7.5）

这些都是 P2 议题，不影响当前三份提案的落地。

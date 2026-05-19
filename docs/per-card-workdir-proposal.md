# 改 workdir 隔离粒度：per-run → per-(card, agent)

**状态：** 提案，待评审
**日期：** 2026-05-18
**关联文档：** [`prompt-redundancy-tradeoffs.md`](./prompt-redundancy-tradeoffs.md)、[`agent-instructions-and-skills-proposal.md`](./agent-instructions-and-skills-proposal.md)、[`three-proposals-revision-spec.md`](./three-proposals-revision-spec.md)
**关联代码：** `internal/daemon/workdir.go`、`internal/daemon/backend/claude/claude.go`、`internal/daemon/workdir_gc.go`

---

> **阅读顺序建议（三篇相关提案）**
>
> 1. 先读 [`three-proposals-revision-spec.md`](./three-proposals-revision-spec.md) 了解整体顺序
> 2. 所有动作的前置条件：**Phase 0 验证假设**（见本文 §0），一行日志的事
> 3. 三篇提案的依赖：
>    - 方案 A (instructions as CLAUDE.md) ── 任意时间可做
>    - **本提案 (per-card-workdir)** ── 依赖 Phase 0 结论
>    - prompt-redundancy 路径 1/2 ── 依赖本提案落地
>    - agent skills 方案 B ── 共享本提案的 `seedIsolatedHome` 改动

---

## 0. P0：先验证假设（动代码之前的硬前置）

**在动本提案任何代码之前**，先用一行日志确认 `--resume` 当前确实没在工作。否则本提案的整个动机就站不住。

在 `internal/daemon/backend/claude/stream.go` 解析 system init 事件那里加：

```go
log.Printf("claude session: requested_resume=%q actual_session=%q match=%v",
    requestedSessionID, sys.SessionID, requestedSessionID == sys.SessionID)
```

跑一次连续 `@agent` mention 同一张 card 的场景。

**预测**：第二次 run 的 `requested_resume` 跟 `actual_session` **不相等**（Claude CLI 静默起新 session）。

- 如果预测对 → 本提案 §1-§7 全部成立，继续推进
- 如果预测错（两者相等）→ 我对文档的解读有偏，停下来重新研究，**本提案 §3 全部不要动**

顺便测一下 `--append-system-prompt` 在 `--resume` 模式下是否会保留 instructions（关系到 prompt-redundancy 提案的优化空间）。

---

## TL;DR

> **Resolved 2026-05-19:** per-card-workdir 落地后，prompt-redundancy 走 Path A
> 已完成：buildPrompt 在 task.SessionID != "" 时跳过 history 拼接，
> ClaimedTask.History 已接通到 backend.Task。
> 详见 [`./superpowers/plans/2026-05-19-prompt-redundancy.md`](./superpowers/plans/2026-05-19-prompt-redundancy.md)。

把 daemon 的 workdir 隔离粒度从**每个 run 一个新目录**改成**每张 task_card 上的每个 agent 一个固定目录**。这样：

1. Claude Code 的 `--resume <session>` 真正能工作（当前架构下它从未生效过）
2. 同一张 card 上、同一个 agent 的连续对话保留上下文
3. 跨 card 或跨 agent 仍然完全隔离
4. 代价：跨 run 的工作目录污染、artifact 收集语义需要调整、需要新的清理策略

---

## 1. 当前架构的问题

### 1.1 现状回顾

`internal/daemon/workdir.go:11-15`：

```go
func (d *Daemon) prepareWorkdir(runID, taskCardID uuid.UUID) (string, error) {
    cardShort := taskCardID.String()[:8]
    runShort := runID.String()[:8]
    wd := filepath.Join(d.Cfg.WorkdirRoot, cardShort, runShort, "workdir")
    ...
}
```

每个 run 一个全新目录。run 跑完后由 `workdir_gc` 清理。

`internal/daemon/backend/claude/claude.go:58`：

```go
isolatedHome := filepath.Join(workdir, ".claude_home")
```

HOME 也是 per-run 隔离，挂在每个 run 自己的 workdir 下。`seedIsolatedHome` 只复制 `.claude.json` 和 `.credentials.json`，**不复制 `.claude/projects/`**。

### 1.2 为什么这让 `--resume` 失效

Claude Code 官方文档明确说：

> "Sessions are stored under `~/.claude/projects/<encoded-cwd>/*.jsonl`, where
> `<encoded-cwd>` is the absolute working directory with every non-alphanumeric
> character replaced by `-`."

也就是说，`--resume <id>` 要工作，需要两件事在前后两次 run 之间**保持一致**：

1. **HOME**：决定 `~/.claude/projects/` 在哪
2. **cwd**：决定 `<encoded-cwd>` 子目录叫什么

brainrot 当前架构两个都不稳定：

| 维度 | run_77 | run_78（同 card 同 agent） |
|---|---|---|
| HOME | `<root>/card_abc/run_77/workdir/.claude_home` | `<root>/card_abc/run_78/workdir/.claude_home` ❌ |
| cwd | `<root>/card_abc/run_77/workdir` | `<root>/card_abc/run_78/workdir` ❌ |
| encoded-cwd | `-root-card_abc-run_77-workdir` | `-root-card_abc-run_78-workdir` ❌ |

run_77 把 session jsonl 写在自己的 HOME 里。run_78 起来时去**另一个目录**找，找不到，静默起新 session。

DB 里的 `agent_task_queue.session_id` 一直在被读写，但 Claude CLI 那边永远是"陌生 id"。

### 1.3 实际后果

- `--resume` 沉默失败，每次都是新 session
- agent 能跟上前文**完全**靠 stdin 里塞的 `task.History`（应用层 history 重传）
- session_id 在 DB 里的存在变成纯空转
- 每轮对话 Claude CLI 都要从零冷启 + 重新处理完整 prompt

参考 GitHub issue [#43696](https://github.com/anthropics/claude-code/issues/43696) — 跟当前现象完全吻合。

---

## 2. 提案：per-(card, agent) workdir

### 2.1 核心改动

把 workdir 路径从：

```
<root>/<cardShort>/<runShort>/workdir
```

改成：

```
<root>/<cardShort>/<agentShort>/workdir
```

含义：**同一张 card 上、同一个 agent 的所有 run 共享同一个工作目录**。

为什么粒度是 (card, agent) 而不是更粗或更细：

| 粒度 | 行为 | 问题 |
|---|---|---|
| per-workspace | 所有 run 共享一个 workdir | 跨 card / 跨 agent 串扰，安全 / 审计无法接受 |
| per-card | 同 card 不同 agent 共享 | 不同 agent 的 session 会撞 |
| **per-(card, agent)** | 同 card 同 agent 共享 | 跟 brainrot 的会话模型一致（@agent 在一张 card 上是一个连续对话） |
| per-run | 每 run 一个 | 当前实现，`--resume` 失效 |

(card, agent) 是 brainrot 数据模型里"连续对话"的天然单位 —— `internal/service/message.go:148-161` 的 `resumeSession` 也是按 (card, agent) 找上次的 session_id。

### 2.2 改完后的目录树

```
<WorkdirRoot>/
├── <cardShort_1>/
│   ├── <agentShort_A>/
│   │   └── workdir/                    ← 同 card_1 + agent_A 的所有 run 共享
│   │       ├── inputs/                 ← project assets，每次 run 前刷新
│   │       ├── .claude_home/           ← HOME，跨 run 持久
│   │       │   ├── .claude.json
│   │       │   └── .claude/
│   │       │       ├── .credentials.json
│   │       │       └── projects/       ← ★ session jsonl 在这里，跨 run 累积
│   │       │           └── -.../sess_xxx.jsonl
│   │       └── (Claude 产出的文件，跨 run 持久)
│   │
│   └── <agentShort_B>/
│       └── workdir/                    ← 同 card_1 + agent_B 共享，跟 A 隔离
│           └── ...
│
└── <cardShort_2>/                      ← 完全不同的 card，独立
    └── ...
```

跨 (card, agent) 仍然物理隔离。同 (card, agent) 内跨 run 共享。

### 2.3 改动后 `--resume` 怎么工作

```
T1: 用户 @agent_A 在 card_1 发消息 → run_77
    daemon prepareWorkdir(run_77, card_1, agent_A)
      → 创建 / 复用 <root>/card_1/agent_A/workdir/
    Claude CLI 启动：
      HOME = <root>/card_1/agent_A/workdir/.claude_home
      cwd  = <root>/card_1/agent_A/workdir
    session 写在：
      <root>/card_1/agent_A/workdir/.claude_home/.claude/projects/
        <encoded-cwd>/sess_xyz789.jsonl
    跑完上报 session_id=sess_xyz789

T2: 用户再次 @agent_A 在 card_1 发消息 → run_78
    daemon prepareWorkdir(run_78, card_1, agent_A)
      → 复用同一个 <root>/card_1/agent_A/workdir/
    Claude CLI 启动：
      HOME = <root>/card_1/agent_A/workdir/.claude_home   ← 同 T1
      cwd  = <root>/card_1/agent_A/workdir                ← 同 T1
      --resume sess_xyz789
    Claude CLI 找：
      <root>/card_1/agent_A/workdir/.claude_home/.claude/projects/
        <encoded-cwd>/sess_xyz789.jsonl
      ✅ 文件就在那！session 真正续上！
```

---

## 3. 实施需要改的东西

按重要性从高到低：

### 3.1 `prepareWorkdir` 函数签名和路径

`internal/daemon/workdir.go`：

```go
// 当前
func (d *Daemon) prepareWorkdir(runID, taskCardID uuid.UUID) (string, error) {
    cardShort := taskCardID.String()[:8]
    runShort := runID.String()[:8]
    wd := filepath.Join(d.Cfg.WorkdirRoot, cardShort, runShort, "workdir")
    ...
}

// 改成
func (d *Daemon) prepareWorkdir(runID, taskCardID, agentID uuid.UUID) (string, error) {
    // runID 不参与路径，但保留下来供日志/错误信息使用：
    //   "run X failed to prepare workdir for (card Y, agent Z)"
    cardShort := taskCardID.String()[:8]
    agentShort := agentID.String()[:8]
    wd := filepath.Join(d.Cfg.WorkdirRoot, cardShort, agentShort, "workdir")
    if err := os.MkdirAll(wd, 0o755); err != nil {
        return "", err
    }
    // 加文件锁防并发（见 §3.4）
    if err := acquireWorkdirLock(wd); err != nil {
        return "", fmt.Errorf("run %s: workdir busy (concurrent run on same card+agent?): %w", runID, err)
    }
    // inputs/ 每次 run 前清空重建（project assets 是 per-run 决策）
    inputsDir := filepath.Join(wd, "inputs")
    if err := os.RemoveAll(inputsDir); err != nil {
        return "", err
    }
    if err := os.MkdirAll(inputsDir, 0o755); err != nil {
        return "", err
    }
    return wd, nil
}
```

注意：**`inputs/` 仍是 per-run 重置**，因为它代表"这次 run 用到的 project assets"，不该跨 run 累积。

### 3.1.a 调用点清单（避免漏改导致编译失败）

`prepareWorkdir` 当前的 caller 只有一个（在 `internal/daemon/runner.go`），但落地时要明确扫一遍：

```bash
# 落地前在仓库根跑一次
grep -rn "prepareWorkdir(" internal/ cmd/
```

每个 caller 都得改成传 `runID, taskCardID, agentID` 三参数。

签名变了 → caller 需要传 agent_id 进来。看 `ClaimedTask`：

```go
type ClaimedTask struct {
    ...
    AgentSnapshot AgentSnapshot  // ← AgentSnapshot.ID 就是 agent_id
    ...
}
```

直接用 `task.AgentSnapshot.ID` 即可，不需要新加字段。

### 3.2 `scanNewFiles` 语义改变

`internal/daemon/workdir.go:25-41`：

```go
// 当前：扫描所有非 inputs 下的 regular 文件，全部当本次 run 的产出
func (d *Daemon) scanNewFiles(workdir string) ([]string, error) {
    ...
    if info.Mode().IsRegular() {
        out = append(out, path)
    }
    ...
}
```

**问题**：跨 run 共享 workdir 后，上一个 run 留下的文件也会被认作"本次 run 新产出"，导致重复上传 artifact。

需要改成"本次 run 启动后新增 / 修改的文件"。几种实现方式：

| 方案 | 怎么做 | 优劣 |
|---|---|---|
| A. 启动前快照 | run 开始前记录 workdir 里所有文件的 (path, mtime, size)，结束后 diff | 简单稳健，但目录大时扫描慢 |
| B. 时间戳基准 | 记下 run 开始时间 `t0`，结束后只收 `mtime >= t0` 的文件 | 简单，但依赖文件系统时间戳精度，并发 run 在同一目录会互相干扰（虽然同 (card, agent) 不会并发，见 §3.4） |
| C. 文件系统监听 | 用 `fsnotify` 监听 workdir，run 启动后收到的所有 create/modify 事件就是新文件 | 精确，但复杂、跨平台行为不一、对大量小文件可能漏事件 |

**推荐方案 A + 白名单语义**：跟"per-(card, agent) 不并发"的约束（见 §3.4）配合时，简单可靠。

但只 snapshot 还不够，必须配合**白名单语义**显式排除 Claude CLI 自己写的私有状态目录，否则：

- `.claude_home/` 下的 session jsonl 每次 mtime 都更新 → 会被当 artifact 上传到后端
- Claude CLI 可能在 cwd 下写其他 dotfile / 缓存目录

具体规则改成"**只收 cwd 根目录下不以 `.` 开头的 regular 文件 + 约定的输出子目录**"：

```go
type WorkdirSnapshot map[string]struct {
    Mtime time.Time
    Size  int64
}

func snapshotWorkdir(wd string) (WorkdirSnapshot, error) { ... }
func diffSnapshot(before, after WorkdirSnapshot) []string { ... }

// 显式排除的 path 前缀（相对 workdir）
var artifactSkipPrefixes = []string{
    "inputs",       // project assets，不是产出
    ".claude_home", // Claude CLI 私有 HOME，含 session jsonl
    ".brainrot_lock", // workdir 锁文件（见 §3.4）
}

// 命中以下任一条件就 skip：
//   1. 路径在 artifactSkipPrefixes 任一前缀下
//   2. 文件名以 . 开头（保险起见排除所有 dotfile）
```

run 启动前 snapshot，结束后再 snapshot，diff 出来的就是本次产出。**实施前需要观察一次现网 Claude 实际产物分布**，确认白名单规则不会误杀正常产出（比如有些 agent 可能会写 `.gitignore` 这种合法的 dotfile —— 那种情况下要把它们移到 `outputs/` 之类约定子目录）。

### 3.3 `seedIsolatedHome` 改成幂等

`internal/daemon/backend/claude/claude.go:202-213`：

```go
func seedIsolatedHome(homeDir string) error {
    if err := os.MkdirAll(filepath.Join(homeDir, ".claude"), 0o755); err != nil {
        return err
    }
    srcHome, err := os.UserHomeDir()
    if err != nil || srcHome == "" {
        return nil
    }
    copyIfExists(filepath.Join(srcHome, ".claude.json"), filepath.Join(homeDir, ".claude.json"))
    copyIfExists(filepath.Join(srcHome, ".claude", ".credentials.json"), filepath.Join(homeDir, ".claude", ".credentials.json"))
    return nil
}
```

当前实现已经是"目录存在就跳过，文件已存在就覆盖"，幂等性其实问题不大。但需要明确决定：

- **凭证文件每次覆盖**：如果 daemon 操作员的 `.credentials.json` 过期更新，新 run 需要拿到新凭证。建议保持每次覆盖。
- **`.claude/projects/` 不动**：这是核心，session 文件不能被这一步清掉。

调整后逻辑：

```go
func seedIsolatedHome(homeDir string) error {
    if err := os.MkdirAll(filepath.Join(homeDir, ".claude"), 0o755); err != nil {
        return err
    }
    srcHome, _ := os.UserHomeDir()
    if srcHome == "" {
        return nil
    }
    // 凭证类文件：每次覆盖，保证最新
    copyIfExists(filepath.Join(srcHome, ".claude.json"),
                 filepath.Join(homeDir, ".claude.json"))
    copyIfExists(filepath.Join(srcHome, ".claude", ".credentials.json"),
                 filepath.Join(homeDir, ".claude", ".credentials.json"))
    // .claude/projects/ 不动，跨 run 保留
    return nil
}
```

实际上**当前实现可能就够**，只是需要在文档里把"`projects/` 故意不复制是为了让 Claude CLI 自己创建并跨 run 累积"这件事写清楚。

### 3.4 串行约束（关键）

跨 run 共享 workdir 的**硬前提**：**同 (card, agent) 的 run 必须串行执行，不能并发**。

否则两个 run 同时写同一份 session jsonl / 同一片文件 → 竞争、损坏。

好消息是 brainrot **已经有这个约束**了。看 `pkg/db/queries/queue.sql` 和 `internal/service/message.go` 的"排队 vs 立即入队"逻辑（E2E 测试 `TestE2E_QueueAutoPromoteOnDone` 测的就是这个）：

> "同一张 task 上已有 active run 时，第二条 @mention 排队；前一个 run 完成后自动接力。"

DB 上的 partial unique index 也强制了这一点（E2E 报告 `TestE2E_MultiAgentMention` 提到："DB 上的 partial unique index 是 `task_card_id` 单字段，每张卡片只允许一个 active run"）。

**所以这个约束已经在 brainrot 数据层强制了**，per-(card, agent) workdir 共享是安全的。

需要做的：在 workdir.go 文档注释里把这条依赖**写明**，防止以后有人放松 DB 约束时无意打破假设。

#### 3.4.1 额外加一道文件锁（推荐）

只靠 DB 约束太薄。建议在 `prepareWorkdir` 里再加一道**文件锁**作为兜底：

```go
// <workdir>/.brainrot_lock，进程 crash 后由 OS 自动释放
func acquireWorkdirLock(wd string) error {
    lockPath := filepath.Join(wd, ".brainrot_lock")
    // Linux/macOS: syscall.Flock + LOCK_EX | LOCK_NB
    // Windows: LockFileEx with LOCKFILE_EXCLUSIVE_LOCK | LOCKFILE_FAIL_IMMEDIATELY
    ...
}
```

加锁失败立即 fail（不阻塞等待）。哪怕 DB 约束被人改坏，第二个并发 run 也会在 `prepareWorkdir` 里直接退出，不会把同一份 session jsonl / 工作文件写花。

**已知风险**：Windows 上反病毒软件可能会临时持有文件句柄。落地前需要小范围验证锁拿不到的频率。

锁文件本身在 §3.2 `scanNewFiles` 的白名单里已经排除了，不会被当 artifact。

### 3.5 清理策略

`internal/daemon/workdir_gc.go` 目前是按 run 清理。需要改成：

| 触发 | 清理什么 |
|---|---|
| run 完成 | 不动（workdir 跨 run 持久） |
| **workspace 删除** | **级联清该 workspace 下所有 card 的所有 (card, agent) 目录** |
| card 被归档 / 删除 | 清整张 card 下所有 (card, agent)/ 目录 |
| agent 被归档 / 删除 | 清那个 agent 在所有 card 下的目录 |
| **agent 绑定的 runtime 改了** | 清该 agent 在所有 card 下的目录（新 runtime 上没旧 session，强制重建） |
| 长时间未活动 | LRU 清理（比如 30 天没新 run 的 (card, agent) 目录可清） |
| 磁盘紧张 | 优先清最旧的、非 active 的 (card, agent) |

需要后端事件通知 daemon 做清理，或者 daemon 周期性扫描 DB 比对存活状态。后者更简单：

```go
// 周期任务：
// 1. 扫描 WorkdirRoot 下所有 <cardShort>/<agentShort>/
// 2. 对每个，查 DB 检查 (card, agent) 是否仍存活
// 3. 若 card 已删 / agent 已归档 / 超过 N 天没新 run → 清理
```

### 3.6 测试调整

现有 E2E 测试需要重新看：

- `TestE2E_AssetAndArtifact`：测的是 project asset 上传 + artifact 收集。`scanNewFiles` 改了之后需要确保 artifact 收集仍正确（不收旧 run 留下的文件）
- `TestE2E_HappyPath` 和涉及多轮 mention 的测试：理论上**应该**会因为 `--resume` 真生效而出现新的可观察行为（少传 token？session_id 保持稳定？需要新加断言来验证）
- 加新测试：`TestE2E_SessionPersistsAcrossRuns` 验证同 (card, agent) 第二个 run 复用第一个的 session

---

## 4. 收益和代价

### 4.1 收益

1. **`--resume` 真正工作**
   - Claude CLI 续上完整对话历史 + 工具调用 + 工具结果
   - 不靠 brainrot 这边每次重传 history 也能续上前文

2. **可能可以省去重传 history**（需要进一步验证）
   - 如果 `--resume` 完全恢复了对话，stdin 里就不需要再塞 `task.History`
   - 这是 [`prompt-redundancy-tradeoffs.md`](./prompt-redundancy-tradeoffs.md) 讨论的优化第一次有可能落地
   - **注意**：instructions 仍要每次传（文档明确说 `--system-prompt` 不被 resume 恢复）

3. **跨 run 工作产物可访问**
   - agent 上一轮做的修改、产生的文件，下一轮直接能看到
   - 用户体验上更像"一个持续工作的助手"，而不是"每次失忆的对话伙伴"

4. **磁盘占用可能更省**
   - 不再为每个 run 起空目录、copy 凭证文件
   - 可复用同一个 `.claude_home`

### 4.2 代价

1. **放弃 per-run 干净状态保证**
   - 当前 daemon 设计哲学（参考 `claude.go:53-57` 的注释）是"每个 run 从干净的 Claude 状态启动"
   - 改完后同 (card, agent) 的 run 会**继承**上一轮的 workdir、`.claude_home` 状态
   - 跨 card / 跨 agent 仍然隔离，所以"工作区级别的隔离"还在

2. **artifact 收集需要重做**
   - `scanNewFiles` 当前的"扫所有非 inputs 文件"语义不能用了
   - 需要 snapshot/diff 或时间戳基准（见 §3.2）

3. **磁盘累积**
   - 跨 run 产物不再自动随 run 消失
   - 需要新的清理策略（见 §3.5）
   - 长期看可能积累 GB 级数据，需要监控

4. **故障恢复语义变了**
   - 当前一个 run 跑挂了，下一个 run 从全新状态起，自带"重置"效果
   - 改完后如果某次 run 留下了坏状态（损坏的文件、不一致的 jsonl）会持续影响后续 run
   - 需要考虑"卡死的 (card, agent) 怎么重置"的机制（手动 / 自动）

5. **跨 daemon 不能直接复用 session**
   - 文档明确说"Session files are local to the machine that created them"
   - 如果某张 card 上的 agent 被绑到的 daemon 换了机器（运维迁移、机器换了），session 文件不在新机器上 → 续不上
   - brainrot 当前 agent → runtime 是固定绑定（参考 [`daemon-dispatch-walkthrough.md`](./daemon-dispatch-walkthrough.md) §4），所以**单 daemon 内**这个问题不存在，但**需要在文档里写明 daemon 迁移会让 session 失效**

6. **数据敏感性提升**
   - workdir 内累积的工作产物可能包含 agent 处理过的敏感数据
   - per-run workdir 时 GC 后数据消失；per-(card, agent) 时数据持续存在
   - 安全 / 合规角度需要重新评估保留策略

---

## 5. 跟现有代码的兼容性

### 5.1 不需要改动的东西

- `agent_task_queue.session_id` 列、`resumeSession` 查询逻辑：当前已经按 (card, agent) 找 session_id，跟新的 workdir 粒度天然对齐
- `ClaimedTask.SessionID` 字段：协议不变
- `--resume` 参数拼装（`claude.go:42-44`）：不变
- 入队、claim、wakeup 流程：完全不变

### 5.2 行为上微妙的变化

- **第一次 `--resume` 会找不到文件**：迁移到新架构后，所有现存 session_id 都是按旧 workdir 写的，新 workdir 下找不到。**第一次会失败，回退到新 session，从此往后正常**。需要在迁移注释里写清楚。
- **DB 里历史 session_id 永远续不上**：旧数据迁不过来。需要决定：(a) 接受丢失，所有现存 (card, agent) 视作新会话；(b) 提供工具迁移旧 session jsonl（如果还能找到）。**推荐 (a)**，简单清晰。

---

## 6. 实施步骤

按风险从低到高排：

### Step 1：先验证假设（最重要）

在动任何代码之前，**先确认 `--resume` 当前确实没在工作**。最便宜的验证（5 分钟）：

在 `internal/daemon/backend/claude/stream.go:24-27` 解析 system init 时加一行日志：

```go
log.Printf("claude session: requested_resume=%q actual_session=%q match=%v",
    requestedSessionID, sys.SessionID, requestedSessionID == sys.SessionID)
```

跑一次有连续 mention 的场景。**预测**：两个 id 永远不一样。

如果预测错了（id 一样），说明我对文档的解读有偏，整个提案的前提就错了，停下来重新研究。

### Step 2：实现 per-(card, agent) workdir

按 §3 顺序：

1. 改 `prepareWorkdir` 签名和路径
2. 改 `scanNewFiles` 为 snapshot-based
3. 调整 `seedIsolatedHome` 注释（行为不变）
4. 在 workdir.go 加注释明确"同 (card, agent) 必须串行"的约束
5. 实现新清理策略

### Step 3：验证 `--resume` 生效

回到 Step 1 加的日志。**这次预测**：第一个 run 后，第二个 run 的 `requested_resume` 跟 `actual_session` 一致 → resume 真生效。

### Step 4：测验证 history 是否还需要重传

实验：在 `buildPrompt` 里临时把 history 拼接逻辑去掉（保留 instructions 和 current request），看连续多轮 mention 时 agent 是否还能跟上前文。

- 如果能跟上 → `--resume` 单独足以续上对话，可以从 buildPrompt 删 history（省 token）
- 如果跟不上 → `--resume` 续的内容不完整，history 还得留着（不省 token，但 `--resume` 仍可能加速 prompt cache 命中）

记录实验结果，更新 `prompt-redundancy-tradeoffs.md` 的决策记录。

### Step 5：迁移和清理

- 写一个一次性脚本：扫现有 `WorkdirRoot/<cardShort>/<runShort>/`，全部删除（让新架构从干净状态起）
- 把 DB 里所有现存 session_id 清 NULL（可选；不清也能 work，只是第一次会浪费一次 resume 尝试）
- 部署到 staging 跑一段时间观察 GC、磁盘占用、是否有跨 run 状态污染问题

---

## 7. 开放问题

写出来给评审时讨论：

1. **第一次跑该 agent 时怎么处理 workdir 残留？**
   - 比如 (card_X, agent_A) 第一次跑，workdir 不存在 → 创建空目录，没问题
   - (card_X, agent_A) 之前跑过几轮，现在又跑 → 复用，但要不要清掉某些临时文件？
   - **明确分三层**：
     - **Claude 私有状态**（`.claude_home/`）：**不清**，让 session 续上
     - **agent 产出文件**（cwd 根下的工作文件）：**保留**，让 agent 看到自己上次留下的东西
     - **`inputs/`**：**每次清空重建**（§3.1 已实现）
   - 这样分层后实施者不会把"什么都不清"误读成"连 inputs 也不清"

2. **Owner 编辑了 agent 配置后怎么办？**
   - 当前 `agent_snapshot` 入队时冻结，所以 daemon 拿到的 instructions 仍是入队那一刻的版本
   - 但 workdir 里可能有按旧 instructions 跑出来的文件，跟新 instructions 不一致
   - 倾向：不做特殊处理，agent 自己处理这种"上下文跟当前指令不一致"的场景

3. **如果 agent 绑定的 runtime 改了怎么办？**
   - 新 runtime 上没有旧 workdir 和 session 文件
   - 倾向：在 agent.runtime_id 修改时清掉对应的 (card, agent) workdir，让所有相关 (card, agent) 在新 runtime 上重新建状态。需要后端给 daemon 发清理通知。

4. **跨 daemon 故障转移**
   - 当前 daemon offline 时 `SweepStaleRuns` 把 run 标 failed，恢复要么换 daemon 要么等
   - 如果未来想做"agent 自动迁移到健康 daemon"，session 文件本地的特性是个硬约束
   - 倾向：暂不解决，记入未来工作

5. **Skills / CLAUDE.md 怎么处理（呼应之前的讨论）**
   - 现在 workdir 跨 run 持久了，如果在 workdir 根放 CLAUDE.md，每次 run 都能自动加载
   - 这变成"按 (card, agent) 的本地记忆"——可能很有价值，也可能让 agent 行为变得难以预测
   - 倾向：先不主动放 CLAUDE.md，让 agent 自己决定要不要在 workdir 里建持久笔记

---

## 8. 决策记录（待填）

| 日期 | 决策 | 决策人 | 依据 |
|---|---|---|---|
| | | | |

---

## 附：关键代码位置

| 关注点 | 文件 | 行号 |
|---|---|---|
| workdir 创建 | `internal/daemon/workdir.go` | `prepareWorkdir` 11-22 |
| 新文件扫描 | `internal/daemon/workdir.go` | `scanNewFiles` 25-41 |
| HOME 隔离 | `internal/daemon/backend/claude/claude.go` | `seedIsolatedHome` 202-213 |
| 环境变量重写 | `internal/daemon/backend/claude/claude.go` | `isolateClaudeEnv` 227-263 |
| `--resume` 拼参 | `internal/daemon/backend/claude/claude.go` | 42-44 |
| session_id 复用查询 | `internal/service/message.go` | `resumeSession` 148-161 |
| 单卡单 active run 约束 | `pkg/db/queries/queue.sql` + DB partial unique index | (确认位置) |
| 工作目录 GC | `internal/daemon/workdir_gc.go` | (整个文件) |

## 附：相关参考

- [Claude Code: Work with sessions](https://code.claude.com/docs/en/agent-sdk/sessions)
- [Claude Code: CLI reference](https://code.claude.com/docs/en/cli-reference)
- [GitHub issue #43696 — session context lost](https://github.com/anthropics/claude-code/issues/43696)
- [`prompt-redundancy-tradeoffs.md`](./prompt-redundancy-tradeoffs.md) — 上下游讨论
- [`daemon-dispatch-walkthrough.md`](./daemon-dispatch-walkthrough.md) — 现有架构总览

# 给 Agent 加 CLAUDE.md 和 Skills 能力

**状态：** 提案，待评审
**日期：** 2026-05-18
**关联文档：**
- [`three-proposals-revision-spec.md`](./three-proposals-revision-spec.md) — 三份提案的修订建议（整体顺序）
- [`daemon-dispatch-walkthrough.md`](./daemon-dispatch-walkthrough.md) — 现有架构总览
- [`per-card-workdir-proposal.md`](./per-card-workdir-proposal.md) — workdir 隔离改造（方案 A 不依赖；方案 B 共享其 `seedIsolatedHome` 改动）
- [`prompt-redundancy-tradeoffs.md`](./prompt-redundancy-tradeoffs.md) — prompt 重传优化讨论
- Claude Code skills 文档：https://platform.claude.com/docs/en/agents-and-tools/agent-skills/overview

---

> **阅读顺序建议（三篇相关提案）**
>
> 1. 先读 [`three-proposals-revision-spec.md`](./three-proposals-revision-spec.md) 了解整体顺序
> 2. 所有动作的前置条件：**Phase 0 验证假设**（一行日志，见 per-card-workdir 提案 §0）
> 3. 三篇提案的依赖：
>    - **本提案方案 A** (instructions as CLAUDE.md) ── 任意时间可做，零代码
>    - per-card-workdir ── 依赖 Phase 0 结论
>    - prompt-redundancy 路径 1/2 ── 依赖 per-card-workdir 落地
>    - **本提案方案 B** (skills 字段) ── 共享 per-card-workdir 的 `seedIsolatedHome` 改动

---

## TL;DR

让 brainrot 的 agent 配置支持两类"长期能力描述"：

1. **CLAUDE.md 等价物**：通过 agent 的 `instructions` 字段（已有），不需要任何代码改动
2. **Skills**：通过给 `agent` 表加一个 `skills` JSONB 列 + AgentSnapshot 增字段 + daemon 在隔离 HOME 里写文件

两件事互相独立，可以分别推进。

---

## 1. 背景：当前是怎么处理的

### 1.1 agent 配置当前包含

`migrations/000003_runtime_agent.up.sql` 里 `agent` 表：

```sql
CREATE TABLE agent (
    id              UUID PRIMARY KEY,
    workspace_id    UUID NOT NULL,
    runtime_id      UUID NOT NULL,
    handle          TEXT NOT NULL,
    name            TEXT NOT NULL,
    description     TEXT NOT NULL DEFAULT '',
    instructions    TEXT NOT NULL DEFAULT '',   -- ★ 系统提示词
    model           TEXT,
    custom_env      JSONB NOT NULL DEFAULT '{}',
    custom_args     JSONB NOT NULL DEFAULT '[]',
    mcp_config      JSONB NOT NULL DEFAULT '{}',
    ...
);
```

每次 run 通过 `agent_task_queue.agent_snapshot` 把整行序列化进队列行（参考
`internal/service/message.go:108`），daemon claim 时反序列化进
`pkg/protocol/tasks.go:AgentSnapshot`。

### 1.2 daemon 把 agent 配置喂给 Claude 的方式

`internal/daemon/backend/claude/claude.go:171-185` `buildPrompt`：

```go
func buildPrompt(task backend.Task) string {
    out := ""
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
    out += "# Current request\n" + task.TriggerText + "\n"
    return out
}
```

`Instructions` 直接拼成 `# System instructions` 喂进 stdin，**本质上跟 Claude Code
的 CLAUDE.md 等价**——都是"附加到默认 system prompt 上的长期指令"。

### 1.3 当前 skills 是被显式屏蔽的

`claude.go:227-263` `isolateClaudeEnv`：

```go
stripped := map[string]bool{
    "HOME":               true,
    "USERPROFILE":        true,
    "APPDATA":            true,
    "LOCALAPPDATA":       true,
    "XDG_CONFIG_HOME":    true,
    ...
    "CLAUDE_CONFIG_DIR":  true,
    "CLAUDE_HOME":        true,
    "CLAUDE_PLUGIN_ROOT": true,
}
```

HOME 被改写到 per-run 的 isolated home，且 `seedIsolatedHome`
(`claude.go:202-213`) 只复制 `.claude.json` 和 `.credentials.json`，
**不复制 `.claude/skills/` 或 `.claude/plugins/`**。

注释 (`claude.go:53-57`) 写得很清楚这是有意为之：

> Isolate the claude subprocess from the daemon operator's ~/.claude so global
> plugins, SessionStart hooks, memory, and prior session history don't leak
> into agent runs.

**当前 agent 跑起来时看不到任何 skills**，daemon 操作员机器上的 `~/.claude/skills/`
被严格隔离掉。

---

## 2. 方案 A：用 `instructions` 字段当 CLAUDE.md

### 2.1 为什么这就够了

`instructions` 字段在数据流里走的路径：

```
Owner 编辑 agent.instructions
   ↓
agent 表 instructions 列
   ↓ message.go:108 整行 json.Marshal
agent_task_queue.agent_snapshot JSONB（冻结）
   ↓ runtime.go:186-187 反序列化
ClaimedTask.AgentSnapshot.Instructions
   ↓ buildPrompt 拼成 stdin
Claude CLI 看到："# System instructions\n<...>"
```

Claude Code 自己的 CLAUDE.md 机制做的是同一件事：在调用模型时把 CLAUDE.md
内容拼进 system prompt。两条路径输出形态一致，**对模型来说看不出区别**。

而且 `instructions` 比 CLAUDE.md 有几个额外好处：

| 维度 | `instructions` 字段 | CLAUDE.md 文件 |
|---|---|---|
| 修改入口 | Owner 在 UI 上编辑 | 改 workdir 里的文件 |
| 跨 run 一致性 | DB 单一源，每次入队冻结快照 | 依赖 workdir 文件持久存在 |
| 历史 run 一致性 | `agent_snapshot` 冻结，老 run 不受新编辑影响 | CLAUDE.md 改了，所有未来 run 都跟着变（含还没跑的 pending） |
| 跨 agent 独立 | 一个 agent 一份 | 同 workdir 下所有 agent 共享 |
| 在 brainrot 当前架构下 | 直接可用 | per-run 新 workdir，CLAUDE.md 写哪都没法持久 |

### 2.2 给 Owner 的使用建议

把 `instructions` 当 CLAUDE.md 写就行：

```markdown
# 项目背景
brainrot 是一个 AI 工作区，agent 通过 daemon 在用户机器上跑 Claude Code。

# 代码规范
- Go 用 gofmt
- 提交信息用 conventional commits（feat / fix / docs / refactor 等）
- 不要主动加注释，除非有非显然的 why
- E2E 测试运行 `go test -tags=e2e -timeout 10m ./test/e2e/...`

# 项目结构
- `cmd/server/` 后端入口
- `cmd/daemon/` daemon 入口
- `internal/service/` 业务逻辑
- `internal/handler/` HTTP handler
- `pkg/protocol/` daemon ↔ server 通信协议

# 偏好
- 优先复用现有抽象，别引入新的库
- 改动 SQL 时同时更新 migrations 和 pkg/db/queries
```

### 2.3 实施

**几乎零代码改动**。文档 / UI 提示语调整一下：

- agent 编辑界面 `instructions` 字段的 placeholder 改成 "类似 CLAUDE.md
  的项目说明 / 代码规范 / agent 长期指令"
- 增加一段帮助文档说明"这个字段会作为 agent 的 system prompt 一部分，
  每次它处理你的消息时都会读到"

#### 2.3.1 加一项长度校验（推荐同步做）

instructions 字段当 CLAUDE.md 用之后，长度会暴涨。owner 粘贴一大坨
markdown 进去，每次 run 都会背着它发给 Claude。建议同步在后端入队时加：

- **32 KB 硬上限**：超过 reject 入队，返回错误让 owner 精简
- **8 KB 软警告**：UI 上显示黄色提示"内容较长，每次 run 都会消费 token"

加在 `internal/service/agent.go` 的 `CreateAgent` / `UpdateAgent`，几行代码。

```go
const (
    instructionsHardLimit = 32 * 1024
    instructionsWarnLimit = 8 * 1024
)

if len(req.Instructions) > instructionsHardLimit {
    return fmt.Errorf("instructions too long: %d bytes (max %d)", len(req.Instructions), instructionsHardLimit)
}
```

### 2.4 注意事项

1. **长度成本**：`instructions` 越长，每次 run 的输入 token 越多。建议在
   UI 上显示当前字符 / token 估算。
2. **改 instructions 不影响在飞的 run**：因为 `agent_snapshot` 入队时冻结。
   新 instructions 只对**之后**入队的 run 生效。
3. **跟 `--system-prompt` flag 不冲突**：daemon 当前没用 `--system-prompt`，
   instructions 走的是 stdin 注入路径。如果以后切到 `--append-system-prompt`
   方式（让 Claude 默认 system prompt 仍生效），是个独立优化点。

---

## 3. 方案 B：扩展 AgentSnapshot 加 skills 字段

### 3.1 设计目标

让 Owner 在 brainrot UI 上为每个 agent 配置 skills，每次该 agent 跑起来时，
daemon 把对应 skill 文件写进 isolated HOME 的 `.claude/skills/` 下，
让 Claude CLI 像识别本地 skills 一样识别它们。

**关键约束**：

- skills 必须是 agent 配置的一部分（不是 daemon 操作员的本地资源）
- 跟当前 `isolateClaudeEnv` 的隔离哲学一致（不依赖操作员 HOME）
- 可审计、可复现（不同 daemon 上跑同一个 agent 行为一致）

### 3.2 数据模型

在 `agent` 表新增 `skills` JSONB 列：

```sql
-- 新建 migration 000007_agent_skills.up.sql
ALTER TABLE agent
    ADD COLUMN skills JSONB NOT NULL DEFAULT '[]';

-- 对应 .down.sql
ALTER TABLE agent DROP COLUMN skills;
```

JSONB 结构（建议）：

```json
[
  {
    "name": "ship-pr",
    "description": "Ship a PR with conventional commits",
    "content": "# Ship a PR\n\nUse `git status` to check changes...\n\n..."
  },
  {
    "name": "investigate-bug",
    "description": "Systematic debugging workflow",
    "content": "..."
  }
]
```

**为什么用 JSONB 而不是单独建 `skill` 表**：

- skills 跟 agent 是 1:N，没有跨 agent 共享需求
- 入队时跟着 `agent_snapshot` 一起冻结
- 改起来简单，未来真需要共享再升级到独立表

**为什么 `content` 直接内联进 JSONB，不存文件路径**：

- 跨 daemon 一致性：daemon 不需要预先在本地装好 skill 文件
- snapshot 完整：入队冻结时 skills 内容一起冻结，飞行中的 run 不受 agent 编辑影响
- 跟现有 `mcp_config` 的处理方式一致（也是 JSONB 内联）

### 3.3 协议改动

`pkg/protocol/tasks.go`：

```go
type AgentSnapshot struct {
    ID           uuid.UUID         `json:"id"`
    Handle       string            `json:"handle"`
    Name         string            `json:"name"`
    Model        string            `json:"model,omitempty"`
    Instructions string            `json:"instructions"`
    CustomEnv    map[string]string `json:"custom_env"`
    CustomArgs   []string          `json:"custom_args"`
    MCPConfig    map[string]any    `json:"mcp_config"`
    Skills       []SkillSpec       `json:"skills,omitempty"`   // ★ 新增
}

type SkillSpec struct {
    Name        string `json:"name"`
    Description string `json:"description,omitempty"`
    Content     string `json:"content"`
}
```

`omitempty` 让老 daemon / 没配 skills 的 agent 行为完全不变（向后兼容）。

### 3.4 daemon 端实施

`internal/daemon/backend/claude/claude.go:seedIsolatedHome` 改造：

```go
func seedIsolatedHome(homeDir string, task backend.Task) error {
    if err := os.MkdirAll(filepath.Join(homeDir, ".claude"), 0o755); err != nil {
        return err
    }
    srcHome, _ := os.UserHomeDir()
    if srcHome != "" {
        copyIfExists(filepath.Join(srcHome, ".claude.json"),
                     filepath.Join(homeDir, ".claude.json"))
        copyIfExists(filepath.Join(srcHome, ".claude", ".credentials.json"),
                     filepath.Join(homeDir, ".claude", ".credentials.json"))
    }

    // 新增：把 agent 配置里的 skills 写到 isolated HOME
    if err := writeAgentSkills(homeDir, task.Skills); err != nil {
        return err
    }
    return nil
}

func writeAgentSkills(homeDir string, skills []SkillSpec) error {
    skillsRoot := filepath.Join(homeDir, ".claude", "skills")
    // 关键：先清空整个 skills 目录，避免跨 run 残留旧 skill。
    //
    // per-run workdir 时这步可省（HOME 本身就是新的），但 per-(card, agent)
    // workdir 落地后 HOME 跨 run 持久，owner 删除一个 skill 后，磁盘上旧
    // 文件还在 → Claude CLI 仍会加载它。每次 run 把 agent 配置当权威重建。
    if err := os.RemoveAll(skillsRoot); err != nil {
        return err
    }
    if len(skills) == 0 {
        return nil
    }
    if err := os.MkdirAll(skillsRoot, 0o755); err != nil {
        return err
    }
    seen := make(map[string]bool) // 防大小写冲突（Windows/macOS）
    for _, s := range skills {
        if err := validateSkillName(s.Name); err != nil {
            return fmt.Errorf("skill %q: %w", s.Name, err)
        }
        lc := strings.ToLower(s.Name)
        if seen[lc] {
            return fmt.Errorf("skill name conflict (case-insensitive): %q", s.Name)
        }
        seen[lc] = true
        // Claude Code 的 skill 目录结构是 ~/.claude/skills/<name>/SKILL.md
        skillDir := filepath.Join(skillsRoot, s.Name)
        if err := os.MkdirAll(skillDir, 0o755); err != nil {
            return err
        }
        skillFile := filepath.Join(skillDir, "SKILL.md")
        if err := os.WriteFile(skillFile, []byte(s.Content), 0o644); err != nil {
            return err
        }
    }
    return nil
}

// 严格白名单：小写字母数字 + 下划线 + 连字符，不能数字开头，长度 1-64。
// 这跟 Claude Code 官方 skill name 约定一致，并避免：
//   - 路径穿越 (/ \ . ..)
//   - Windows 保留名（CON, PRN, AUX, NUL, COM1-9, LPT1-9）—— 白名单天然挡掉
//   - 控制字符 / 空白字符
//   - 大小写冲突（白名单只允许小写，所以不会有 Foo vs foo）
var skillNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

func validateSkillName(name string) error {
    if !skillNameRE.MatchString(name) {
        return errors.New("invalid skill name: must match ^[a-z][a-z0-9_-]{0,63}$")
    }
    return nil
}
```

`seedIsolatedHome` 签名变了，需要在 `Execute` 里把 `task` 传进去：

```go
// 当前
if err := seedIsolatedHome(isolatedHome); err != nil {

// 改成
if err := seedIsolatedHome(isolatedHome, task); err != nil {
```

### 3.5 后端 service 改动

`internal/service/agent.go`（或类似）需要支持 skills 的增删改：

- 创建 agent 时接受 skills 字段
- 更新 agent 时支持局部更新 skills
- 列表查询时返回 skills（或单独提供 GET skills endpoint）

具体 SQL 改动：

- `pkg/db/queries/agents.sql` 的 `CreateAgent` / `UpdateAgent` 加 `skills` 列
- 重跑 sqlc 生成：

  ```bash
  # 在仓库根目录
  sqlc generate -f sqlc.yaml
  # 生成产物：pkg/db/generated/agent.sql.go 等
  ```

### 3.6 UI 改动

agent 编辑页面新增 skills 编辑区：

- 列表展示已有 skills（name + description 摘要）
- 每个 skill 可编辑 name / description / content（content 用大文本框 + markdown 预览）
- 加新 skill / 删除 skill
- name 校验（不能含 `/ \ .`，长度限制）
- 显示该 agent 当前总 skill 体积估算（提醒别堆太多）

### 3.7 安全考虑

由于 skills 内容会被 daemon 写到 isolated HOME 并被 Claude CLI 加载执行（取决于
Claude Code 的 skill 实现，skills 里可能含可执行 hook），需要：

1. **路径穿越防护**：skill name 严格校验（已在 `validateSkillName`）
2. **RBAC**：只有 workspace owner / agent 创建者能编辑 skills
   （沿用现有 agent 编辑权限即可）
3. **审计**：skills 的修改进 audit log（agent 表本身的 `updated_at` 已经有，
   但 skills 改动是个高敏感操作，可能值得单独记录）
4. **大小限制**：单 skill content 上限（建议 64KB），skills 数组长度上限（建议 20）
5. **content sanitization**：skill 文件就是 markdown，不需要执行，
   但要小心 Claude Code 是否会从 frontmatter 触发任意 hook

---

## 4. 两个方案的关系

| 方案 | 解决什么 | 改动量 | 风险 |
|---|---|---|---|
| **A. instructions 当 CLAUDE.md** | 长期项目说明、代码规范、agent 人设 | 零代码 | 低 |
| **B. skills 字段** | 可复用的工作流模板、领域知识包 | 中（migration + protocol + daemon + UI） | 中 |

**互不冲突，可以分别上线**。建议顺序：

1. 先做 A（文档调整 + UI placeholder），让用户立刻能用现有字段当 CLAUDE.md
2. 收集"哪些指令在多个 agent 里重复出现"的实际反馈
3. 再做 B，把高频重复的指令模块化成 skills

如果一开始就上 B，可能造出 owner 用不起来的复杂功能。

---

## 5. 跟 [`per-card-workdir-proposal.md`](./per-card-workdir-proposal.md) 的关系

### 5.1 方案 B 共享 per-card-workdir 的 HOME 持久化语义

per-card-workdir 落地后，`<workdir>/.claude_home` 跨 run 持久。这对方案 B 是**关键依赖**：

- **正面**：skills 写一次就能跨 run 复用，省 IO
- **负面（必须处理）**：owner 删除一个 skill 后，磁盘上旧文件还在 → Claude CLI 仍会加载它

这就是 §3.4 的 `writeAgentSkills` 第一步要 `RemoveAll(skillsRoot)` 的根本原因 —— 每次 run 都把 agent snapshot 当权威重建 skills 目录。

per-run workdir 时这步可省（HOME 本身就是新的），但仍然建议加上，防御性写法。

### 5.2 顺带的可能性：让 agent 自己在 workdir 里写 CLAUDE.md

per-card-workdir 落地后还**额外**带来：

跨 run 持久的 workdir 让 CLAUDE.md 这种"文件级" memory 第一次成为可能：
- 第一次 run：agent 可以自己把"我学到的东西"写到 workdir 根的 CLAUDE.md
- 后续 run：Claude Code 自动加载这个 CLAUDE.md

这是个有趣但**单独的特性**，跟本提案的方案 A/B 都不冲突。本提案的 instructions
和 skills 都是 owner 配的、跨 run 冻结的；agent 自己写的 CLAUDE.md 是动态的、
不可审计的。两者并存能形成"owner 设定基线 + agent 自己积累经验"的双层结构。

但要等 per-card-workdir 落地才能做。本提案方案 A 不依赖那个改动，方案 B 共享其改动。

---

## 6. 实施步骤

### Phase 1：方案 A（一两小时）

1. 更新 UI 上 `instructions` 字段的 placeholder 和 help 文本
2. 写一段使用指南文档（或加进 README）
3. 可选：在 agent 编辑界面显示 instructions 的字符数估算

### Phase 2：方案 B（一两周）

1. **DB migration**：加 `skills` JSONB 列（带 default `[]`，兼容现有 agent）
2. **sqlc 重生成**：`pkg/db/generated/*` 跟着更新
3. **protocol 加字段**：`AgentSnapshot.Skills` + `SkillSpec`
4. **service 改动**：CreateAgent / UpdateAgent / GetAgent 支持 skills
5. **daemon 改动**：`seedIsolatedHome` 签名 + `writeAgentSkills` 实现
6. **测试**：
   - 单元测试 `writeAgentSkills`（包括路径穿越校验）
   - E2E 测试 `TestE2E_AgentSkills`：建 agent 带 skills，跑 run，验证 daemon
     workdir 下 `.claude/skills/<name>/SKILL.md` 内容正确
7. **UI**：agent 编辑页面新增 skills 区块
8. **文档**：写一篇"如何为 agent 配置 skills"的使用指南

---

## 7. 开放问题

1. **方案 A 是否需要把 `instructions` 也走 `--append-system-prompt` 而不是 stdin 拼接？**
   - 当前 stdin 拼接，每次都按"用户消息"发给 Claude
   - 切到 `--append-system-prompt` 后 Claude 会把它当真正的 system prompt
   - 收益：跟 Claude 默认 system prompt（含工具指引、安全规则）共存
   - 风险：未测过的路径，行为可能微妙变化
   - **跟 prompt-redundancy 提案的 P0 验证挂钩**：建议在那个 P0（一行日志）期间
     顺便测一下 `--append-system-prompt` 在 `--resume` 模式下是否会保留 instructions。
     如果保留 → 路径 A 落地后可能能省 instructions 重传；如果不保留 → 必须 stdin 拼接，跟现状一致。
   - **建议**：本提案方案 A 先保持现状（stdin 拼接），等 P0 测完结果再决定切不切

2. **方案 B 的 skills 是否要支持 frontmatter（用法说明、触发关键词等）？**
   - Claude Code 原生 skills 文档建议 frontmatter 写触发场景
   - 第一版可以让 owner 自己在 content 里写 frontmatter，daemon 原样写盘
   - 未来可以加结构化字段，但第一版先简单

3. **skills 数量多了后的 UI 体验？**
   - 单 agent skills 数量上限定多少？建议 20 起步
   - 如果常用 skills 跨 agent 重复怎么办？v1 先复制粘贴，v2 考虑 workspace 级共享库

4. **skills 怎么测试 / 调试？**
   - owner 写完 skill 想验证它对 agent 行为的影响，需要个回路
   - 可以提供 "dry-run preview" 显示 skill 会被写到哪个路径、内容长什么样
   - 但端到端验证只能跑一次真实 run

5. **MCP config 跟 skills 的边界**
   - 有些能力 MCP 和 skills 都能做（比如"如何调用某 API"）
   - 经验法则：能用工具调用解决的走 MCP，纯指令 / 工作流模板走 skills
   - 文档里写清楚帮 owner 选

---

## 8. 决策记录（待填）

| 日期 | 决策 | 决策人 | 依据 |
|---|---|---|---|
| | | | |

---

## 附：关键代码位置

| 关注点 | 文件 | 行号 |
|---|---|---|
| agent 表 schema | `migrations/000003_runtime_agent.up.sql` | 28-46 |
| instructions 在 buildPrompt 中拼接 | `internal/daemon/backend/claude/claude.go` | `buildPrompt` 171-185 |
| AgentSnapshot 协议 | `pkg/protocol/tasks.go` | 17-26 |
| HOME 隔离 | `internal/daemon/backend/claude/claude.go` | `seedIsolatedHome` 202-213 |
| 环境变量剥离 | `internal/daemon/backend/claude/claude.go` | `isolateClaudeEnv` 227-263 |
| agent 入队冻结 | `internal/service/message.go` | 108 |
| ClaimedTask 反序列化 | `internal/service/runtime.go` | 186-187 |

## 附：相关参考

- [Claude Code agent skills](https://platform.claude.com/docs/en/agents-and-tools/agent-skills/overview)
- [Claude Code memory & CLAUDE.md](https://code.claude.com/docs/en/memory)
- [`daemon-dispatch-walkthrough.md`](./daemon-dispatch-walkthrough.md) — 现有架构
- [`per-card-workdir-proposal.md`](./per-card-workdir-proposal.md) — workdir 持久化提案
- [`prompt-redundancy-tradeoffs.md`](./prompt-redundancy-tradeoffs.md) — prompt 优化讨论

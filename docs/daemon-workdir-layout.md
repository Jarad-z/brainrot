# Daemon workdir 布局：单 ws 时代 → marketplace 时代

> ⚠️ **已被取代（commit `8aacecc`，card 级共享 cwd 重构）。** 本文以下描述的
> `<wsShort>_<cardShort>/<agentShort>/workdir/` 布局、`.claude_home/` 隔离 HOME、
> `.brainrot-plugin/ --plugin-dir` 加载机制都是**历史**，已不再是当前行为。
>
> **当前布局（速查）：**
> ```
> <WorkdirRoot>/_projects/<projectID>/cards/<cardShort>/   ← card 级，同卡所有 agent 共享
>     ├── inputs/                       （每次 run 清空）
>     ├── .claude/skills|commands|agents/  （loose files，claude 启动自动发现，无 --plugin-dir）
>     ├── CLAUDE.md                     （daemon 写的目录约定，不上传为 artifact）
>     └── ...（agent 产出，跨 run、跨 agent 保留）
> <WorkdirRoot>/_projects/<projectID>/assets/       （只读项目素材池）
> <WorkdirRoot>/_projects/<projectID>/artifacts/<cardShort>-<title>/  （只读跨卡产物池，--add-dir 暴露）
> ```
> 要点：① 路径按 projectID + cardShort，不再含 ws 前缀（daemon 本身就 per-workspace）；
> ② 同一张卡的所有 agent **共享一个 cwd**，跨 agent 的 `--resume` 隔离由 claude 自己的
> per-session-id jsonl 提供，不再靠 per-agent 目录；③ 不再有隔离 HOME（操作者真 `~/.claude`
> 直接继承）；④ 老 session jsonl 不迁移（硬切），升级后每张卡首跑开新 session。
> 代码见 `internal/daemon/workdir.go` 的 `prepareWorkdir`、`artifacts.go`、`workdir_gc.go`。
>
> 以下原文保留作为**历史记录** —— 它解释了旧布局以及那次 `--resume` 事故的来龙去脉。

> 解释 daemon 把每个 task run 跑在哪个目录、为什么改了路径前缀、跑别人 marketplace 上的 agent 时具体在哪台机器上的哪个目录工作。
>
> 写本文的直接动因是一次"@agent 不回我"的事故：跑了几天的 task card 一夜之间 `--resume` 失败 ——
> 因为 marketplace PR 改了 workdir 路径前缀但没迁移老目录，旧 session jsonl 留在了孤儿目录里。

## Workdir 是什么

Daemon 接到一个 task run 时，要给它一个**工作目录**。这一个目录承担三件事：

1. **CLI 的 cwd** —— `cmd.Dir = workdir`，claude CLI 的 Read/Write tool 默认从这里出发。
2. **隔离的 HOME** —— `workdir/.claude_home/` 被设成 claude CLI 的 `$HOME` / `$USERPROFILE`，里面塞 OAuth 凭证（从操作者真 `~/.claude` 复制过来）、`.claude/projects/<cwd-encoded>/<sessionID>.jsonl`（session 历史）、`.brainrot-plugin/`（`--plugin-dir` 加载的 skills/commands/subagents/hooks/mcpServers）。
3. **产物 staging** —— `workdir/inputs/` 每次 run 清空放当前任务的资产；其他文件被 daemon 扫成 artifact 上传。

Workdir 在同一个 (workspace, task card, agent) 的多次 run 之间**复用**。这是 claude CLI 的 `--resume <session_id>` 能工作的前提 —— jsonl 文件是按 `HOME + dash-encoded(cwd)` 二级寻址的，两者任何一个变了都找不到。

## 路径模板：改动前后对比

### 老版本（commit `2297dd4` 之前）

```
<WorkdirRoot>/
└── <cardShort>/             ← 任务卡 UUID 前 8 字符
    └── <agentShort>/        ← agent UUID 前 8 字符
        └── workdir/
            ├── inputs/                  （每次 run 清空）
            ├── .claude_home/
            │   ├── .claude/
            │   │   ├── .credentials.json
            │   │   └── projects/
            │   │       └── <cwd-encoded>/
            │   │           └── <sessionID>.jsonl
            │   └── AppData/...
            ├── .brainrot-plugin/        （--plugin-dir 加载点）
            │   ├── .claude-plugin/plugin.json
            │   ├── skills/<name>/SKILL.md
            │   ├── commands/<name>.md
            │   ├── agents/<name>.md
            │   └── hooks/hooks.json
            └── （agent 真正产出的文件）
```

`<WorkdirRoot>` 由 daemon 配置 `~/.brainrot/daemons/<daemonId>.yaml` 决定，通常长这样：

```
~/.brainrot/workspaces/<daemon-注册时的 wsId>/
```

### 新版本（commit `2297dd4 feat(daemon): prefix workdir path with workspace shortcode`，今天的 main）

只多了**最外层那个 `<wsShort>_` 前缀**：

```
<WorkdirRoot>/
└── <wsShort>_<cardShort>/   ← 加了 ws 前缀
    └── <agentShort>/
        └── workdir/
            ├── inputs/
            ├── .claude_home/...
            ├── .brainrot-plugin/...
            └── ...
```

代码上：`internal/daemon/runner.go:19` 调用 `prepareWorkdir` 多传一个 `t.WorkspaceID`；`internal/daemon/workdir.go:44-48` 在路径里拼上 `wsShort + "_"`。其他什么都没变。

### 为什么要加这个前缀

Marketplace 让一个 daemon 可以同时接**多个 workspace** 的 task —— publisher 的 daemon 注册在 wsA，但 wsB / wsC 里 install 了它发布的 agent 后，wsB / wsC 的 task 都会路由到这个 daemon。

老路径只到 `<cardShort>/<agentShort>/`。`cardShort` 取自 task card UUID 前 8 字符 —— task_card_id 是**ws 内唯一**而非**全局唯一**，所以两个不同 ws 的 task card 如果恰好前 8 字符相同（生日悖论概率不大但非零），就会复用同一个目录。两个 ws 的 task 一旦撞 dir，cwd / session jsonl / artifacts 全部串味儿。

加上 `<wsShort>_` 之后路径里多一段绑定原始 ws，碰撞概率塞到天文数字之外了。

## 跑别人 marketplace agent 时具体在哪里工作

**核心：agent 永远在 publisher 的 daemon 上跑，不在 installer 的 daemon 上跑。**

Marketplace install 等于"在你 ws 里挂一个 @alias 指向 publisher 的 agent"。触发后 server 把 run 路由到 publisher 的 daemon，installer 的 daemon **完全不参与执行**。

### 场景：Alice 发布了 `@writer`，Bob install 后在 ws-B 的某个 task card 里 @ 调用

```
                          marketplace agent 调用全流程
+------------------+                           +-------------------+
| Bob 的浏览器     |                           | Alice 的电脑      |
| ws-B / card-X    |   1. @writer 发消息       |                   |
| @writer ────────────────────────────────→    |                   |
|                  |                           |                   |
+------------------+                           |   Server 路由     |
        ↑                                       |                   |
        | 6. event stream                       |   ↓               |
        |                                       |                   |
        |                                       | Alice 的 daemon   |
        |                                       |  2. claim         |
        |                                       |  3. prepareWorkdir|
        |                                       |     ↓             |
        |                                       |  ~/.brainrot/     |
        |                                       |   workspaces/     |
        |                                       |    <wsA>/         | ← daemon 注册 ws
        |                                       |     <wsB-short>_  | ← Bob 的 ws !!
        |                                       |       <cardB-short>/
        |                                       |        <writer-short>/
        |                                       |         workdir/  ← agent 工作的地方
        |                                       |  4. spawn claude  |
        |                                       |  5. stream-json   |
        +───────────────────────────────────────+
```

`prepareWorkdir(runID, workspaceID=wsB, cardID=B_card, agentID=writer)` 在 Alice 机器上跑：

- `<WorkdirRoot>` = Alice 的 `~/.brainrot/workspaces/<wsA>/`（按 daemon 注册时的 ws）
- `<wsShort>` = `wsB` 的前 8 字符（**Bob 的 ws，不是 Alice 的**）
- `<cardShort>` = Bob 那个 task card 的前 8 字符
- `<agentShort>` = `@writer` agent 的前 8 字符

这就是 `<wsShort>_` 前缀的具体价值 —— Alice 的 daemon root 是 `<wsA>`，但子目录的 wsShort 是 wsB；Alice 同时还可能接 wsC / wsD 的 task，每个 ws 关在自己的 `<wsX-short>_<cardX-short>/` 子树里，互不干扰。

### Bob 这边

- Bob 的浏览器只看 stream JSON。
- 即使 Bob 自己也有 daemon，那个 daemon **不知道这次 run 存在** —— 它只接它自己 ws 里 Bob 自己 agent 的 task。
- Artifact / 产物文件、`.claude_home` 历史（含 OAuth、session jsonl）、plugin 物化树全在 Alice 机器上，Bob 拿不到。

这也是为什么 marketplace 上 publisher's IP（instructions / mcp_config / hooks shell 命令 / skill content）都不下发到 installer：**installer 根本碰不到 publisher 的 workdir**。`PublicAgentView` 只暴露元数据（skill 名 + description、hooks count、MCP server names），不暴露 content。

## 路径模板改动的副作用：session 锁死

这次改动**没做老 workdir 迁移**。任何在 `2297dd4` 之前跑过的 task card，其 session jsonl 留在老路径 `<root>/<cardShort>/<agentShort>/workdir/.claude_home/...`，新 daemon 起来以后用新路径 `<root>/<wsShort>_<cardShort>/<agentShort>/workdir/`，老 jsonl 它根本不去看。

更狠一层：claude CLI 找 session jsonl 不光按 sessionID，还按"**cwd 经过 dash-encoding 后的子目录名**"二级定位。即使把老 jsonl 拷到新 `.claude_home/.claude/projects/<old-encoded-cwd>/`，因为 cwd 路径变了（多了 `<wsShort>_`），CLI 仍然按**新 cwd 编码**找子目录 —— miss。所以**老 session 实际上无法迁移**，只能放弃，开 fresh。

### 触发链

1. Server 在 `internal/service/message.go:resumeSession` 里查最近一次 status=done 的 run 的 `session_id`，塞进 `ClaimedTask.SessionID` 给 daemon。
2. Daemon `internal/daemon/backend/claude/claude.go:49-51` 见 `SessionID != ""` 就加 `--resume <id>`。
3. Claude CLI 在新 `.claude_home/` 下找不到那个 sessionID 对应的 jsonl → exit 1，stderr `No conversation found with session ID: ...`。
4. Task card 锁死：每次 @agent 都拉到同一个 done run 的旧 sessionID，每次都死。

### 一次性 unblock

清掉这个 task card 上所有 done run 的 session_id：

```sql
UPDATE agent_task_queue
SET session_id = NULL
WHERE task_card_id = '<card-uuid>'
  AND status = 'done';
```

server 下次再问 `resumeSession` 找不到 done + session_id 的行，返回空 SessionID，daemon 不加 `--resume`，CLI 开新 session 写新的 jsonl。

### 真正的 fix（应该进 PR）

`internal/daemon/backend/claude/claude.go:49-51` 加 `--resume` 之前检查 jsonl 文件是否存在；不存在就丢掉 SessionID，silently 走 fresh。

这样任何"isolated HOME 找不到 session"的场景（路径迁移、换 daemon 主机、HOME 被手动清、jsonl 被 GC、用户跨设备同步丢失等）都自愈，不锁死 task card。

```go
// pseudocode
if task.SessionID != "" {
    jsonlPath := filepath.Join(isolatedHome, ".claude", "projects",
        encodeCwd(workdir), task.SessionID+".jsonl")
    if _, err := os.Stat(jsonlPath); err == nil {
        args = append(args, "--resume", task.SessionID)
    } else {
        log.Printf("--resume skipped: jsonl missing for session %s (likely workdir migration or HOME reset)", task.SessionID)
    }
}
```

注意 `encodeCwd` 要复刻 claude CLI 自己的 dash-encoding 规则（Windows 上把 `:` `\` 换成 `-`）。

## 这次事故的实际形态

我跑了一次自家 `@writer`（**不是**别人 marketplace 上的 agent，是自己 ws 里自己的 agent），从 5/23 到 5/24 一直好好的，5/25 第一次失败。三天的 jsonl 还在硬盘上：

```
~/.brainrot/workspaces/65fc698e-.../
├── 844c15ce/                         ← 老路径（5/23、5/24 跑的）
│   └── 5b653019/workdir/.claude_home/
│       └── .claude/projects/
│           └── C--Users-zhongpeisen--brainrot-workspaces-65fc698e-...-844c15ce-5b653019-workdir/
│               └── 35944295-...jsonl  ← 老 session 历史在这
└── 65fc698e_844c15ce/                ← 新路径（5/25 daemon 启动后新建，空的）
    └── 5b653019/workdir/.claude_home/
        └── AppData/                  ← 只有空 AppData，没有 projects/
```

新老路径**并列存在**，daemon 只看新的，老的成孤儿。Server 仍然拿 5/24 那次 done 的 session_id 让 daemon `--resume`，daemon 在新 `.claude_home/` 里找不到 → 失败。

不是 marketplace 调用别人 agent 引起的，**纯路径模板变化**。

## 相关代码索引

- `internal/daemon/workdir.go:14-89` —— `prepareWorkdir`，拼路径 + 获取 file lock + 重置 `inputs/`
- `internal/daemon/runner.go:19` —— 调用点，传 `(runID, workspaceID, cardID, agentID)`
- `internal/daemon/backend/claude/claude.go:49-51` —— `--resume` 注入点（待修）
- `internal/daemon/backend/claude/claude.go:73-80` —— `isolatedHome = filepath.Join(workdir, ".claude_home")` + `seedIsolatedHome` 拷 `.credentials.json` + 物化 plugin tree
- `internal/service/message.go:resumeSession` —— server 端决定下一次 run 用哪个 sessionID

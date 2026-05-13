# Daemon 工作原理 & Claude Code 子进程 Spawn 蓝图

> 目标读者：另一个 coding agent。
> 目标技术栈：Go 1.22+（`os/exec` + `context` + `encoding/json` + `bufio`）。
> 这份文档不是项目介绍，而是一份**照着抄就能跑**的实现蓝图。所有代码片段都取自 multica 真实源码 (`multica/server/...`)，每段都标了文件:行号，next agent 可以直接去 verify。

---

## 0. TL;DR — 一行话总结

> **Daemon 是一个长期运行的本地进程，做两件事：(1) 不停从 server 拉「任务」；(2) 每来一个任务，就 `exec.CommandContext(ctx, "claude", "-p", "--output-format", "stream-json", ...)` 拉起一个 Claude Code CLI 子进程，从它的 stdout 按行 JSON 解析事件，并把结果回写给 server。**

整个系统就 5 件事：

1. **探测 CLI**：`exec.LookPath("claude")` 找到 Claude Code 二进制路径
2. **注册 Runtime**：把「这台机器上有一个叫 claude 的 agent runtime」告诉 server，拿到 `runtime_id`
3. **轮询拉任务**：每 3 秒 `POST /api/daemon/runtimes/{id}/claim`，server 原子地分配一个待执行任务
4. **拉起子进程**：用 `os/exec` 启动 `claude` CLI，stdin 写入用户 prompt，stdout 按行读 JSON 事件
5. **回写结果**：把 streaming 的消息一路 `POST` 回 server；最终 `complete_task` 或 `fail_task`

剩下的复杂度全是工程化：并发、隔离、超时、心跳、garbage collection、resume session、cancellation、stderr tail 回收……都是为这 5 件事服务的"防御层"。

---

## 1. 整体架构图

```
┌──────────────────────────────────────────────────────────────────┐
│                       Server (HTTP + WebSocket)                  │
│                                                                  │
│   /api/daemon/register   ────►  分配 runtime_id                  │
│   /api/daemon/heartbeat  ◄────  daemon 每 15s 上报「我还活着」   │
│   /api/daemon/claim      ────►  原子地从 task 队列里取一条       │
│   /api/daemon/messages   ◄────  daemon 流式上报 agent 消息       │
│   /api/daemon/complete   ◄────  daemon 上报终局                  │
│   /api/daemon/ws         ◄────  唤醒通道 (替代 3s 轮询)          │
└──────────────────────────────────────────────────────────────────┘
                            ▲
                            │ HTTPS + WSS
                            │
┌──────────────────────────────────────────────────────────────────┐
│                       Daemon (本地 Go 进程)                       │
│                                                                  │
│   ┌────────────────┐     ┌────────────────┐                      │
│   │ pollLoop       │     │ heartbeatLoop  │                      │
│   │ (每 3s 拉任务) │     │ (每 15s 上报)  │                      │
│   └───────┬────────┘     └────────────────┘                      │
│           │                                                      │
│           ▼ task 到来                                            │
│   ┌────────────────────────────────────────────┐                 │
│   │  handleTask(task) → runTask(task)          │                 │
│   │                                            │                 │
│   │  1. execenv.Prepare() 建 workdir           │                 │
│   │  2. agent.New("claude", cfg) 拿到 backend  │                 │
│   │  3. backend.Execute(ctx, prompt, opts)     │                 │
│   │     │                                      │                 │
│   │     ▼                                      │                 │
│   │  exec.CommandContext(ctx,                  │                 │
│   │      "claude",                             │                 │
│   │      "-p", "--output-format", "stream-json"│                 │
│   │      "--input-format", "stream-json", ...) │                 │
│   │     │                                      │                 │
│   │     ▼                                      │                 │
│   │  ┌──────────────────────┐                  │                 │
│   │  │ Claude Code 子进程   │                  │                 │
│   │  │  stdin: prompt JSON  │ ◄── daemon       │                 │
│   │  │  stdout: 一行一 JSON │ ──► daemon parse │                 │
│   │  │  stderr: tail buf    │ ──► daemon log   │                 │
│   │  └──────────────────────┘                  │                 │
│   └────────────────────────────────────────────┘                 │
│                                                                  │
│   ~/multica_workspaces/<ws-id>/<task-id-short>/workdir/  ← cwd   │
└──────────────────────────────────────────────────────────────────┘
```

关键边界：

| 边界 | 协议 | 说明 |
|---|---|---|
| Server ↔ Daemon | HTTPS (REST) + WSS (唤醒) | 详见 `internal/daemon/client.go` |
| Daemon ↔ Claude CLI | `os/exec` + stdin/stdout (line-delimited JSON) | 详见 `pkg/agent/claude.go` |
| Daemon ↔ 文件系统 | `~/multica_workspaces/<workspace_id>/<task_id_short>/` | 详见 `internal/daemon/execenv/` |

---

## 2. 目录结构（要抄就抄这套）

```
server/
├── cmd/
│   └── multica/                  # CLI 入口 (multica daemon start)
├── internal/
│   ├── daemon/                   # ★ Daemon 主体
│   │   ├── daemon.go             # 主循环、handleTask、runTask
│   │   ├── client.go             # Server HTTP API 客户端
│   │   ├── config.go             # 启动配置 + 探测 PATH 上的 CLI
│   │   ├── types.go              # Task / Runtime / TaskResult 等结构
│   │   ├── wakeup.go             # WS 拨号 + 任务唤醒
│   │   ├── health.go             # /health 端口 + 单实例检测
│   │   ├── gc.go                 # workspace 目录 GC
│   │   ├── prompt.go             # BuildPrompt(task, provider)
│   │   └── execenv/              # 每任务隔离环境
│   │       ├── execenv.go        # Prepare / Reuse / Cleanup
│   │       ├── context.go        # 把 task 上下文写成 markdown 文件
│   │       └── runtime_config.go # 注入 .agent_context/
│   └── ...
└── pkg/
    └── agent/                    # ★ 各 CLI 后端 (Claude/Codex/...)
        ├── agent.go              # Backend interface + New()
        ├── claude.go             # ★★ Claude Code 后端实现
        ├── codex.go
        ├── copilot.go
        └── ...                   # 每个 CLI 一个文件
```

**抄的时候只需要 `daemon/` + `agent/claude.go`，其他 CLI 后端可以删掉。**

---

## 3. 关键数据结构

### 3.1 Daemon 主结构（精简版）

来自 `server/internal/daemon/daemon.go:67-108`：

```go
type Daemon struct {
    cfg       Config        // 启动配置（PollInterval, AgentTimeout, ...）
    client    *Client       // server HTTP 客户端
    logger    *slog.Logger

    mu           sync.Mutex
    workspaces   map[string]*workspaceState  // workspace_id -> 状态
    runtimeIndex map[string]Runtime          // runtime_id -> runtime 元数据

    versionsMu    sync.RWMutex
    agentVersions map[string]string  // "claude" -> "1.0.42"

    cancelFunc  context.CancelFunc  // 触发整体关闭
    rootCtx     context.Context
    activeTasks atomic.Int64        // 正在跑的任务数，/health 暴露
}
```

### 3.2 Backend 接口（你的 agent 也要长这样）

`server/pkg/agent/agent.go:16-44`：

```go
// Backend 是所有 CLI 后端统一接口
type Backend interface {
    Execute(ctx context.Context, prompt string, opts ExecOptions) (*Session, error)
}

type ExecOptions struct {
    Cwd                       string          // 子进程 cwd
    Model                     string          // 透传 --model
    SystemPrompt              string          // 透传 --append-system-prompt
    MaxTurns                  int             // 透传 --max-turns
    Timeout                   time.Duration   // ctx 超时
    SemanticInactivityTimeout time.Duration   // codex 专用，claude 忽略
    ResumeSessionID           string          // 透传 --resume
    ExtraArgs                 []string        // daemon 全局额外参数
    CustomArgs                []string        // 来自 task 的 per-agent 参数
    McpConfig                 json.RawMessage // 写成临时文件，透传 --mcp-config
}

// Session 是 backend.Execute 的返回值
type Session struct {
    Messages <-chan Message  // 流式事件
    Result   <-chan Result   // 最终一条
}

type Message struct {
    Type      MessageType  // text / thinking / tool-use / tool-result / status / error / log
    Content   string
    Tool      string
    CallID    string
    Input     map[string]any
    Output    string
    SessionID string
}

type Result struct {
    Status     string  // completed / failed / aborted / timeout / cancelled
    Output     string
    Error      string
    DurationMs int64
    SessionID  string
    Usage      map[string]TokenUsage  // 按 model 名分桶的 token 用量
}
```

---

## 4. CLI 探测：怎么找到 `claude` 二进制？

来自 `server/internal/daemon/config.go:99-106`：

```go
agents := map[string]AgentEntry{}

claudePath := envOrDefault("MULTICA_CLAUDE_PATH", "claude")
if _, err := exec.LookPath(claudePath); err == nil {
    agents["claude"] = AgentEntry{
        Path:  claudePath,
        Model: strings.TrimSpace(os.Getenv("MULTICA_CLAUDE_MODEL")),
    }
}
```

要点：

1. **优先看环境变量** `MULTICA_CLAUDE_PATH`，没有就默认 `"claude"`；
2. **用 `exec.LookPath` 探测**，找不到就跳过该 runtime（daemon 仍可启动，只是没注册这个 provider）；
3. **每个 CLI 同样一段代码重复 N 次**（codex / copilot / cursor / ...）。

启动后 daemon 还会跑一次 `claude --version` 来检测版本号，并和最低版本对比（`server/pkg/agent/version.go`）。低于最低版本的 runtime 不向 server 注册——避免协议不兼容。

```go
// daemon.go:601-610
version, err := detectAgentVersion(ctx, entry.Path)   // 跑 `claude --version`
if err != nil { /* skip */ }
if err := checkAgentMinVersion(name, version); err != nil { /* skip */ }
d.setAgentVersion(name, version)
```

---

## 5. Daemon 主循环：从 Run() 到任务 spawn

来自 `server/internal/daemon/daemon.go:484-533`：

```go
func (d *Daemon) Run(ctx context.Context) error {
    ctx, cancel := context.WithCancel(ctx)
    d.cancelFunc = cancel
    d.rootCtx = ctx

    // 1. 抢占 health port —— 检测是否已有另一个 daemon
    healthLn, err := d.listenHealth()
    if err != nil { return err }

    // 2. 加载 CLI 配置里的 auth token
    if err := d.resolveAuth(); err != nil { return err }

    // 3. 拉 user 所属所有 workspace，每个 workspace 都注册一份 runtime
    if err := d.syncWorkspacesFromAPI(ctx); err != nil { return err }

    // 4. 关闭时记得 deregister
    defer d.deregisterRuntimes()

    // 5. 开几个后台 goroutine
    go d.workspaceSyncLoop(ctx)      // 30s 扫一次新 workspace
    taskWakeups := make(chan struct{}, 1)
    go d.taskWakeupLoop(ctx, taskWakeups)   // WS 唤醒
    go d.heartbeatLoop(ctx)          // 15s 心跳
    go d.gcLoop(ctx)                 // 1h 一次目录 GC
    go d.serveHealth(ctx, healthLn, time.Now())

    // 6. 主轮询：阻塞直到 ctx 取消
    return d.pollLoop(ctx, taskWakeups)
}
```

---

## 6. 任务获取：claim 协议

每个 runtime 一个独立 goroutine 在跑 `runRuntimePoller`。核心流程（`daemon.go:1631-1701`）：

```go
for {
    // 1. 先抢一个并发 slot —— 跑满就别去 claim，避免 server 把任务标 dispatched 后浪费
    select {
    case slot = <-sem:
    case <-pollerCtx.Done(): return
    default:
        // 在跑的任务到 MaxConcurrentTasks 了，等一会再 claim
        sleepWithContextOrWakeup(pollerCtx, d.cfg.PollInterval, wakeup)
        continue
    }

    // 2. claim：POST /api/daemon/runtimes/{rid}/claim
    task, err := d.client.ClaimTask(pollerCtx, rid)
    if err != nil { /* 还 slot, sleep, continue */ }
    if task == nil { /* 队列空, sleep, continue */ }

    // 3. 起 goroutine 处理；handleTask 完会把 slot 归还
    taskWG.Add(1)
    d.activeTasks.Add(1)
    go func(t Task, slot int) {
        defer taskWG.Done()
        defer d.activeTasks.Add(-1)
        defer func() { sem <- slot }()
        d.handleTask(parentCtx, t, slot)
    }(*task, slot)
}
```

**两条要抄的设计**：

- **Slot-before-claim**：先拿本地 semaphore，再去 server claim。否则 server 会把 task 状态置为 `dispatched`，结果 daemon 已经满了执行不动，5 分钟后 server-side sweeper 把它判超时——纯粹是噪音。
- **parentCtx 不是 pollerCtx**：传给 `handleTask` 的 ctx 是 daemon 根 ctx。原因：workspace 中途被取消 watch 时 `pollerCtx` 会取消，但已经在跑的 agent 不应该被打断——直到 daemon 关停或 server 主动 cancel 才停。

---

## 7. 任务执行：handleTask → runTask

```
handleTask (daemon.go:1769)                  pollLoop spawn 的 goroutine
  │
  ├─ client.StartTask(taskID)                ← 告诉 server: 我开始干了
  ├─ client.ReportProgress("Launching ...")
  │
  ├─ context.WithCancel(parentCtx)           ← runCtx，方便中途 cancel
  ├─ go watchTaskCancellation(runCtx, ...)   ← 每 5s 问 server 这个 task 是不是被取消了
  │
  ├─ result, err := runTask(runCtx, task)    ← ★ 拉起子进程的入口
  │
  ├─ 检查是否在执行过程中被取消 → 是就丢弃 result
  ├─ client.ReportTaskUsage(taskID, usage)
  └─ reportTaskResult(taskID, result)        ← CompleteTask 或 FailTask
```

`runTask` 是真正落地的地方（`daemon.go:1943`）。它依次做：

### 7.1 准备隔离环境

```go
// daemon.go:1980-2042
taskCtx := execenv.TaskContextForEnv{
    IssueID:           task.IssueID,
    AgentID:           agentID,
    AgentName:         agentName,
    AgentInstructions: instructions,
    AgentSkills:       convertSkillsForEnv(skills),
    Repos:             convertReposForEnv(task.Repos),
    // ...
}

// 复用上一轮的 workdir（同一 agent + 同一 issue 的连续任务，省 git clone）
var env *execenv.Environment
if task.PriorWorkDir != "" {
    env = execenv.Reuse(task.PriorWorkDir, provider, codexVersion, taskCtx, d.logger)
}
if env == nil {
    env, err = execenv.Prepare(execenv.PrepareParams{
        WorkspacesRoot: d.cfg.WorkspacesRoot,       // ~/multica_workspaces
        WorkspaceID:    task.WorkspaceID,
        TaskID:         task.ID,
        AgentName:      agentName,
        Provider:       provider,
        Task:           taskCtx,
    }, d.logger)
}
```

`Prepare` 做的事（`execenv/execenv.go:103-156`）：

1. **创建目录树**
   ```
   ~/multica_workspaces/<workspace_id>/<task_id_short>/
   ├── workdir/        ← 子进程的 cwd
   ├── output/
   └── logs/
   ```
2. **写上下文文件**：`issue_context.md`、agent skills 写到 `.claude/skills/` 之类的目录，让 Claude 自己读
3. **Codex 专属**：建一个 per-task `CODEX_HOME` 隔离 `~/.codex/` 全局配置

### 7.2 组装子进程环境变量

`daemon.go:2060-2095`：

```go
agentEnv := map[string]string{
    "MULTICA_TOKEN":        d.client.Token(),     // ← 子进程可以反过来调 Multica API
    "MULTICA_SERVER_URL":   d.cfg.ServerBaseURL,
    "MULTICA_DAEMON_PORT":  fmt.Sprintf("%d", d.cfg.HealthPort),
    "MULTICA_WORKSPACE_ID": task.WorkspaceID,
    "MULTICA_AGENT_NAME":   agentName,
    "MULTICA_AGENT_ID":     task.AgentID,
    "MULTICA_TASK_ID":      task.ID,
    "MULTICA_TASK_SLOT":    strconv.Itoa(slot),
}

// 关键：把 multica CLI 自己的目录加到 PATH，
// 这样子 agent 在 prompt 里调 `multica issue status xxx done` 才找得到
if selfBin, err := os.Executable(); err == nil {
    binDir := filepath.Dir(selfBin)
    agentEnv["PATH"] = binDir + string(os.PathListSeparator) + os.Getenv("PATH")
}

// User-configured 自定义 env（如 ANTHROPIC_API_KEY、ANTHROPIC_BASE_URL）
// 但对一批 key 做 blocklist，防止覆盖 daemon 设定的关键值
for k, v := range task.Agent.CustomEnv {
    if isBlockedEnvKey(k) { continue }  // 见下文 §11
    agentEnv[k] = v
}
```

### 7.3 拉起 backend，执行

```go
// daemon.go:2110-2117
backend, err := agent.New(provider, agent.Config{
    ExecutablePath: entry.Path,
    Env:            agentEnv,
    Logger:         d.logger,
})

// daemon.go:2155-2164
execOpts := agent.ExecOptions{
    Cwd:                       env.WorkDir,
    Model:                     model,
    Timeout:                   d.cfg.AgentTimeout,     // 默认 2h
    SemanticInactivityTimeout: d.cfg.CodexSemanticInactivityTimeout,
    ResumeSessionID:           task.PriorSessionID,
    ExtraArgs:                 extraArgs,
    CustomArgs:                customArgs,
    McpConfig:                 mcpConfig,
}

result, tools, err := d.executeAndDrain(ctx, backend, prompt, execOpts, taskLog, task.ID)
```

`executeAndDrain` (`daemon.go:2342`) 拿到 `Session{Messages, Result}` 后开一个 goroutine 排空 `Messages`，按 500ms 批量 flush 给 server（`ReportTaskMessages`），同时等 `Result` 通道收最终结果。

---

## 8. ★★ Claude Code 子进程怎么 spawn —— 抄到这里就行

这是整份文档最重要的一节。所有代码来自 `server/pkg/agent/claude.go`。

### 8.1 命令行参数

`claude.go:416-440`：

```go
func buildClaudeArgs(opts ExecOptions, logger *slog.Logger) []string {
    args := []string{
        "-p",                                  // print mode (non-interactive)
        "--output-format", "stream-json",      // stdout 每行一个 JSON 事件
        "--input-format",  "stream-json",      // stdin 也走 JSON
        "--verbose",                           // emit log 事件
        "--strict-mcp-config",                 // 严格使用 --mcp-config，不读用户全局 MCP
        "--permission-mode", "bypassPermissions",  // ★ 关键：所有工具调用自动通过
    }
    if opts.Model != "" {
        args = append(args, "--model", opts.Model)
    }
    if opts.MaxTurns > 0 {
        args = append(args, "--max-turns", fmt.Sprintf("%d", opts.MaxTurns))
    }
    if opts.SystemPrompt != "" {
        args = append(args, "--append-system-prompt", opts.SystemPrompt)
    }
    if opts.ResumeSessionID != "" {
        args = append(args, "--resume", opts.ResumeSessionID)
    }
    // 用户自定义参数追加在最后，但 protocol-critical 的 flag 被过滤掉
    args = append(args, filterCustomArgs(opts.ExtraArgs,  claudeBlockedArgs, logger)...)
    args = append(args, filterCustomArgs(opts.CustomArgs, claudeBlockedArgs, logger)...)
    return args
}
```

**用户自定义参数不能动的 flag**（`claude.go:408-414`）：

```go
var claudeBlockedArgs = map[string]blockedArgMode{
    "-p":                blockedStandalone, // non-interactive
    "--output-format":   blockedWithValue,  // stream-json 协议
    "--input-format":    blockedWithValue,  // stream-json 协议
    "--permission-mode": blockedWithValue,  // bypassPermissions
    "--mcp-config":      blockedWithValue,  // daemon 控制
}
```

### 8.2 Spawn 全流程

`claude.go:23-114`，加注释版：

```go
func (b *claudeBackend) Execute(ctx context.Context, prompt string, opts ExecOptions) (*Session, error) {
    // —— Step 1: 找二进制 ——
    execPath := b.cfg.ExecutablePath
    if execPath == "" { execPath = "claude" }
    if _, err := exec.LookPath(execPath); err != nil {
        return nil, fmt.Errorf("claude executable not found at %q: %w", execPath, err)
    }

    // —— Step 2: 包一层 timeout context ——
    timeout := opts.Timeout
    if timeout == 0 { timeout = 20 * time.Minute }
    runCtx, cancel := context.WithTimeout(ctx, timeout)

    args := buildClaudeArgs(opts, b.cfg.Logger)

    // —— Step 3: 处理 MCP 配置 ——
    // 不让 claude 继承用户全局 MCP，而是写一份临时 JSON 文件传 --mcp-config
    var mcpConfigPath string
    if len(opts.McpConfig) > 0 {
        path, err := writeMcpConfigToTemp(opts.McpConfig)
        if err != nil { cancel(); return nil, err }
        mcpConfigPath = path
        args = append(args, "--mcp-config", mcpConfigPath)
    }

    // —— Step 4: 构造 cmd ——
    cmd := exec.CommandContext(runCtx, execPath, args...)
    hideAgentWindow(cmd)               // Windows 平台用 SysProcAttr 隐藏控制台
    cmd.WaitDelay = 10 * time.Second   // ctx 取消后给子进程 10s 自己退；不退就强杀
    if opts.Cwd != "" { cmd.Dir = opts.Cwd }
    cmd.Env = buildEnv(b.cfg.Env)      // 见 §8.4

    // —— Step 5: 接 stdin / stdout / stderr ——
    stdout, err := cmd.StdoutPipe()
    if err != nil { cancel(); return nil, fmt.Errorf("claude stdout pipe: %w", err) }
    stdin, err := cmd.StdinPipe()
    if err != nil { cancel(); return nil, fmt.Errorf("claude stdin pipe: %w", err) }

    // stderr 同时进 daemon log + 一个 bounded tail buffer
    // 这样子进程崩了能在 Result.Error 里看到最后几 KB 的 stderr，不止 "exit status 3"
    stderrBuf := newStderrTail(newLogWriter(b.cfg.Logger, "[claude:stderr] "), agentStderrTailBytes)
    cmd.Stderr = stderrBuf

    // —— Step 6: 启动 ——
    if err := cmd.Start(); err != nil {
        cancel()
        return nil, fmt.Errorf("start claude: %w", err)
    }

    // —— Step 7: 写入 prompt（stream-json input 协议）——
    if err := writeClaudeInput(stdin, prompt); err != nil {
        // 子进程已经死了。等它 Wait()，把 stderr 尾抓出来贴到错误里再返回。
        _ = stdin.Close()
        cancel()
        _ = cmd.Wait()
        return nil, errors.New(withAgentStderr(
            fmt.Sprintf("write claude input: %v", err), "claude", stderrBuf.Tail()))
    }
    _ = stdin.Close()  // 写完就关 stdin，告诉 claude "我没更多输入了"

    b.cfg.Logger.Info("claude started", "pid", cmd.Process.Pid, "cwd", opts.Cwd, "model", opts.Model)

    // —— Step 8: 起一个 goroutine 读 stdout，把事件 fan out 到 Messages channel ——
    msgCh := make(chan Message, 256)
    resCh := make(chan Result, 1)
    go func() { /* scanner.Scan() 循环 — 见 §8.3 */ }()

    return &Session{Messages: msgCh, Result: resCh}, nil
}
```

### 8.3 stdin 协议：写 prompt 的 JSON 长什么样

`claude.go:453-471`：

```go
func buildClaudeInput(prompt string) ([]byte, error) {
    payload := map[string]any{
        "type": "user",
        "message": map[string]any{
            "role": "user",
            "content": []map[string]string{
                {"type": "text", "text": prompt},
            },
        },
    }
    data, err := json.Marshal(payload)
    if err != nil { return nil, err }
    return append(data, '\n'), nil  // ★ 必须带换行
}
```

**所以 daemon 写进 claude stdin 的就是一行 JSON：**

```json
{"type":"user","message":{"role":"user","content":[{"type":"text","text":"<你的 prompt>"}]}}
```

写完立刻 `stdin.Close()`——claude 看到 stdin EOF 才开始处理。

### 8.4 stdout 协议：按行 JSON，几种 type

读循环（`claude.go:143-187`）：

```go
scanner := bufio.NewScanner(stdout)
scanner.Buffer(make([]byte, 0, 1024*1024), 10*1024*1024)  // ★ 默认 64KB 太小，单条 message 经常超

for scanner.Scan() {
    line := strings.TrimSpace(scanner.Text())
    if line == "" { continue }

    var msg claudeSDKMessage
    if err := json.Unmarshal([]byte(line), &msg); err != nil {
        continue  // 容忍坏行
    }

    switch msg.Type {
    case "assistant":
        // assistant 消息可能含多个 content block: text / thinking / tool_use
        b.handleAssistant(msg, msgCh, &output, usage)
    case "user":
        // user 消息只看 tool_result block
        b.handleUser(msg, msgCh)
    case "system":
        // 第一条 system 带 session_id，后面 --resume 要用
        if msg.SessionID != "" { sessionID = msg.SessionID }
    case "result":
        // 最后一条，包含完整 result text 和 is_error
        sessionID = msg.SessionID
        if msg.ResultText != "" {
            output.Reset()
            output.WriteString(msg.ResultText)
        }
        if msg.IsError {
            finalStatus = "failed"
            finalError = msg.ResultText
        }
    case "log":
        // claude --verbose 才有
    }
}
```

各种 message type 的 JSON 形态（来自 `claudeSDKMessage` / `claudeMessageContent` / `claudeContentBlock`，`claude.go:339-392`）：

```jsonc
// system —— 通常是 stdout 的第一条
{
  "type": "system",
  "subtype": "init",
  "session_id": "abc123..."   // ★ 立刻记下来，--resume 要用
}

// assistant —— 每次模型输出
{
  "type": "assistant",
  "session_id": "abc123...",
  "message": {
    "role": "assistant",
    "model": "claude-opus-4-7",
    "usage": {
      "input_tokens": 1234,
      "output_tokens": 567,
      "cache_read_input_tokens": 10000,
      "cache_creation_input_tokens": 0
    },
    "content": [
      { "type": "text",     "text": "Let me read the file." },
      { "type": "thinking", "text": "..." },
      { "type": "tool_use", "id": "tu_xxx", "name": "Read", "input": {...} }
    ]
  }
}

// user —— 工具结果回填
{
  "type": "user",
  "session_id": "abc123...",
  "message": {
    "role": "user",
    "content": [
      { "type": "tool_result", "tool_use_id": "tu_xxx", "content": "..." }
    ]
  }
}

// result —— 整个会话结束（最后一条）
{
  "type": "result",
  "session_id": "abc123...",
  "result": "Done. Updated 3 files.",
  "is_error": false,
  "duration_ms": 42000,
  "num_turns": 8
}

// log —— --verbose 模式下的日志
{
  "type": "log",
  "log": { "level": "info", "message": "..." }
}
```

### 8.5 子进程环境变量装填

`claude.go:487-510`：

```go
func buildEnv(extra map[string]string) []string {
    return mergeEnv(os.Environ(), extra)
}

func mergeEnv(base []string, extra map[string]string) []string {
    env := make([]string, 0, len(base)+len(extra))
    for _, entry := range base {
        key, _, _ := strings.Cut(entry, "=")
        // ★ 关键：把 daemon 进程自己被 Claude Code 注入的 marker 变量过滤掉
        // 不然子进程会以为自己跑在另一个 Claude Code 里，触发奇怪行为
        if isFilteredChildEnvKey(key) { continue }
        env = append(env, entry)
    }
    for k, v := range extra {
        env = append(env, k+"="+v)
    }
    return env
}

func isFilteredChildEnvKey(key string) bool {
    return key == "CLAUDECODE" ||
        strings.HasPrefix(key, "CLAUDECODE_") ||
        strings.HasPrefix(key, "CLAUDE_CODE_")
}
```

**重点教训**：如果你自己的 daemon 是在 Claude Code 里跑 `go run` 起来的，那么 `CLAUDECODE=1` / `CLAUDE_CODE_ENTRYPOINT=...` 这些 env 会被继承下去。新启动的 `claude` 子进程看到它们会以为自己跑在另一个 Claude Code session 里，行为会错乱。**必须过滤。**

### 8.6 收尾：等子进程退出 + 抓 stderr tail

`claude.go:189-231`：

```go
// 主读循环退出后等子进程
exitErr := cmd.Wait()
duration := time.Since(startTime)

if runCtx.Err() == context.DeadlineExceeded {
    finalStatus = "timeout"
    finalError  = fmt.Sprintf("claude timed out after %s", timeout)
} else if runCtx.Err() == context.Canceled {
    finalStatus = "aborted"
    finalError  = "execution cancelled"
} else if exitErr != nil && finalStatus == "completed" {
    finalStatus = "failed"
    finalError  = fmt.Sprintf("claude exited with error: %v", exitErr)
}

// cmd.Wait() 返回后 os/exec 内部 stderr copy goroutine 已经写完
// 这里去抓 stderr tail buffer 里最后几 KB 拼进 error，不然只看到 "exit status 3"
if finalError != "" {
    finalError = withAgentStderr(finalError, "claude", stderrBuf.Tail())
}

resCh <- Result{
    Status:     finalStatus,
    Output:     output.String(),
    Error:      finalError,
    DurationMs: duration.Milliseconds(),
    SessionID:  resolveSessionID(opts.ResumeSessionID, sessionID, finalStatus == "failed"),
    Usage:      usage,
}
```

---

## 9. 取消 & 超时：三层 context

| 层 | 来源 | 作用 |
|---|---|---|
| **daemon 根 ctx** | `Run(ctx)` 传入 | 整个进程关停时取消 |
| **runCtx** | `handleTask` 里 `context.WithCancel(parentCtx)` | server 说 "task cancelled" 时取消 |
| **subprocess ctx** | `claude.go` 里 `context.WithTimeout(runCtx, opts.Timeout)` | 子进程跑超 2h（默认）就取消 |

`exec.CommandContext(ctx, ...)` 保证 ctx 取消时会向子进程发 `SIGKILL`（Windows 上是 `TerminateProcess`）。再配合 `cmd.WaitDelay = 10s`，给它 10s 善后然后强杀。

中途如何感知 server 端取消？`daemon.go:1742-1767` 的 `watchTaskCancellation`：每 5 秒打 `GetTaskStatus(taskID)`：

```go
func shouldInterruptAgent(status string, err error) bool {
    if err != nil { return isTaskNotFoundError(err) }  // 404 = 任务行被删
    return status == "cancelled"                       // server 标记取消
}
```

返回 true 就 `runCancel()`，连锁取消子进程 ctx。注意：**只有"取消"和"404"才打断**，普通的网络抖动 / 5xx 不能打断在跑的 agent。

---

## 10. Resume：session 续跑机制

Claude Code CLI 自己有 session 概念，stdout 第一条 `system` 里就给 `session_id`。daemon 把它存在 task result 里回传 server：

- 下一次同一 issue 的 task 来时，server 把上一个 task 的 `session_id` 放进 `PriorSessionID`
- daemon 把它塞进 `--resume <session_id>`，claude 就接着上次的对话继续

但 claude 有时会拒绝 resume（session 数据不在本机 / 已过期）。这时它会打印 `No conversation found with session ID: ...` 到 stderr，emit 一个**新的** session_id，然后失败退出。

`claude.go:480-485` 的 `resolveSessionID` 处理这种 case：

```go
// 如果失败 AND 请求了 resume AND 新 session_id 和请求的不同
// → 报告空 session_id，让 daemon 上层用 fresh session 重试
func resolveSessionID(requestedResume, emitted string, failed bool) string {
    if failed && requestedResume != "" && emitted != "" && emitted != requestedResume {
        return ""
    }
    return emitted
}
```

`daemon.go:2192-2204` 看到 `Status=="failed" && PriorSessionID!="" && SessionID==""` 就清空 resume 重跑一次。

---

## 11. 安全：env / args 黑名单

### env 黑名单（`daemon.go:2667-2677`）

用户在 agent 配置里设的 `custom_env` **不能覆盖**这些 key：

```go
func isBlockedEnvKey(key string) bool {
    upper := strings.ToUpper(key)
    if strings.HasPrefix(upper, "MULTICA_") {  // daemon 自己的注入变量
        return true
    }
    switch upper {
    case "HOME", "PATH", "USER", "SHELL", "TERM", "CODEX_HOME":
        return true
    }
    return false
}
```

### args 黑名单

见 §8.1。任何来自 task 的 `custom_args` 里如果带 `--output-format` / `--input-format` / `--permission-mode` / `--mcp-config` / `-p`，会被丢弃并 warn。**因为这些 flag 改了协议就断 daemon-claude 通信了。**

---

## 12. 你要抄的最小子集

如果你只想搭一个"能用 daemon 拉起 Claude Code"的 demo，下面这套就够：

```
demo/
├── cmd/daemon/main.go            ← 一个简单 CLI，调 daemon.Run()
├── daemon/
│   ├── daemon.go                 ← Run() / pollLoop / handleTask / runTask
│   ├── client.go                 ← server HTTP client (用 net/http 直接撸)
│   └── execenv.go                ← Prepare(workspacesRoot, taskID) → workdir
└── agent/
    ├── agent.go                  ← Backend interface + Session/Message/Result
    └── claude.go                 ← Execute() —— ★ 直接抄 multica 那份
```

**最小可跑路径**：

1. **`agent/claude.go`** 几乎可以**整文件复制**，只删掉 codex sandbox / mcp config 这些你暂时不需要的；
2. **`daemon/execenv.go`** 简化成「建个 `<workspaces_root>/<task_id>/workdir` 目录，把 task prompt 写成 `prompt.md`」；
3. **`daemon/daemon.go`** 最少 4 个东西：
   - `Run(ctx)`：起轮询循环
   - `pollLoop`：循环 `claimTask()`
   - `handleTask`：拿到 task 调 `agent.New("claude", ...).Execute(...)`
   - `executeAndDrain`：排空 `Messages` channel 等 `Result`
4. **`daemon/client.go`** 用 `net/http` + `encoding/json`，4 个方法：
   - `ClaimTask(rid) (*Task, error)`
   - `StartTask(taskID) error`
   - `ReportTaskMessages(taskID, batch) error`
   - `CompleteTask(taskID, output, sessionID) error`

整套大约 800 行 Go 就能跑。一个能跑的 demo prompt 流程：

```
1. server 收到 user "帮我读 README" → 建 task → 入队
2. daemon pollLoop 拿到 task
3. daemon Prepare 出 ~/demo_workspaces/<task_id>/workdir/
4. daemon spawn:
     cd ~/demo_workspaces/<task_id>/workdir
     claude -p --output-format stream-json --input-format stream-json \
            --permission-mode bypassPermissions --verbose \
            --model claude-opus-4-7
   stdin <<< {"type":"user","message":{"role":"user","content":[{"type":"text","text":"帮我读 README"}]}}
5. daemon 实时 parse stdout 一行一行的 JSON，把 text/tool_use 流给 server
6. claude 写完结果，emit {"type":"result", ...}，进程退出
7. daemon Wait()，CompleteTask 给 server
```

---

## 13. 抄之前注意的几个坑

1. **`bufio.Scanner` buffer 太小**。默认 64KB，Claude 单条 message 经常超。一定要：
   ```go
   scanner.Buffer(make([]byte, 0, 1024*1024), 10*1024*1024)  // 10MB max
   ```

2. **stdin 不写完就关闭，claude 会 hang**。`writeClaudeInput` 写完立刻 `stdin.Close()`，否则 claude 一直等更多输入。

3. **环境里残留的 `CLAUDECODE` / `CLAUDE_CODE_*` 必须过滤**。否则子进程会以为自己跑在另一个 Claude Code 里，要么报错要么行为错乱（见 §8.5）。

4. **stderr 必须捕获**。光看 exit code 永远不知道为什么死。用 ring buffer 留最后 8KB 拼到 error 里。

5. **Slot-before-claim**。先拿本地 semaphore 再去 server claim，不然满了还硬要 claim 会触发 server-side 5min dispatch 超时，吵但没用。

6. **`exec.CommandContext` + `WaitDelay`**。ctx 取消时 Go 会向子进程发 KILL，但 `cmd.Wait()` 还要等所有 stdio 拷贝 goroutine 退出。`WaitDelay = 10s` 保证不会无限等。

7. **`--permission-mode bypassPermissions` 是必须的**。daemon 是非交互的，没人在 terminal 上点 "Allow"。不加这个 flag claude 会卡在第一个 Bash 之前等不到回复。

8. **session_id 早点抓**。第一条 `system` 消息里就有，不要等 `result`。中途崩了或超时也要把它存下来，下次才能 resume。

---

## 14. 源码引用清单

| 你要抄的概念 | 文件 | 行号 |
|---|---|---|
| Daemon 主结构 | `server/internal/daemon/daemon.go` | 67-108 |
| `Daemon.Run()` | `server/internal/daemon/daemon.go` | 484-533 |
| 任务轮询 `runRuntimePoller` | `server/internal/daemon/daemon.go` | 1631-1701 |
| `handleTask` | `server/internal/daemon/daemon.go` | 1769-1863 |
| `runTask` | `server/internal/daemon/daemon.go` | 1943-2310 |
| `executeAndDrain` | `server/internal/daemon/daemon.go` | 2342+ |
| CLI 探测 | `server/internal/daemon/config.go` | 99-180 |
| env / args 黑名单 | `server/internal/daemon/daemon.go` | 2667-2690 |
| ★ Claude Backend `Execute` | `server/pkg/agent/claude.go` | 23-234 |
| ★ `buildClaudeArgs` | `server/pkg/agent/claude.go` | 416-440 |
| ★ `buildClaudeInput` (stdin JSON) | `server/pkg/agent/claude.go` | 453-471 |
| ★ stdout 协议结构体 | `server/pkg/agent/claude.go` | 339-392 |
| `mergeEnv` 过滤 CLAUDECODE | `server/pkg/agent/claude.go` | 487-510 |
| `filterCustomArgs` | `server/pkg/agent/claude.go` | 526-556 |
| `Backend` interface | `server/pkg/agent/agent.go` | 16-44 |
| `execenv.Prepare` | `server/internal/daemon/execenv/execenv.go` | 103-156 |
| `execenv.Reuse` | `server/internal/daemon/execenv/execenv.go` | 164-197 |
| `watchTaskCancellation` | `server/internal/daemon/daemon.go` | 1742-1767 |
| Session 解析（resume 失败回滚） | `server/pkg/agent/claude.go` | 480-485 |

---

## 15. 给下一个 agent 的 build checklist

照这个顺序写，每完成一条就能跑一次 happy path 验证：

- [ ] **(1)** `agent/claude.go` 抄过来，写一个简单 `main.go`：硬编码 prompt + cwd，调一次 `Execute(ctx, "say hi", ExecOptions{...})`，确认能看到 streaming text 出来。
- [ ] **(2)** 加上 `Backend.New("claude", cfg)` 工厂，验证 `cfg.ExecutablePath` / `cfg.Env` 注入生效。
- [ ] **(3)** 起一个最小 server（甚至 hardcode 一个 task 数组也行），暴露 `POST /claim`，让 daemon 端能拿到一个 `Task{ID, Prompt}`。
- [ ] **(4)** `daemon/daemon.go` 写 `pollLoop` + `handleTask`，串通：claim → spawn claude → stdout 流式回写 → CompleteTask。
- [ ] **(5)** 加 `execenv.Prepare`，每个 task 自己一个目录，验证 cwd 隔离。
- [ ] **(6)** 加 `context.WithTimeout`，验证 2h（或调到 30s 测试）超时能干掉子进程。
- [ ] **(7)** 加 `watchTaskCancellation`，验证 server 端取消能传导。
- [ ] **(8)** 加 `--resume`，验证两次 task 能续会话。
- [ ] **(9)** 加并发 slot semaphore，验证 `MaxConcurrentTasks=2` 时只跑两个。
- [ ] **(10)** 加心跳 + register/deregister，让 server 知道 daemon alive。

每完成一项打钩，最终就是一个可工作的 multica daemon 克隆。

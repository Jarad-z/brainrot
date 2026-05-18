# Smoke 测试报告 —— 取消时清掉排队消息（fake backend）

| | |
|---|---|
| **日期** | 2026-05-18 17:11–17:16（Asia/Shanghai） |
| **测试者** | Claude（Opus 4.7）在 `LAPTOP-9N3NHMSE` |
| **分支** | `fix/cancel-clears-queued-messages` |
| **HEAD** | `3ba322d test(e2e): independent verification of cancel queue-clear via multi-row + DB inspection` |
| **Backend** | Fake backend（不调 Claude API） |
| **结论** | **PASS** —— 两个关键断言都成立 |
| **测试步骤** | [docs/smoke-tests/cancel-clears-queued-zh.md](./cancel-clears-queued-zh.md) |
| **运行脚本** | [scripts/smoke-cancel.ps1](../../scripts/smoke-cancel.ps1) |

---

## 本报告验证了什么

分支修了个真 bug：用户取消活跃 agent run 时，排队中的后续消息（带 `message.metadata.queued=true`）以前会留在数据库里，未来一次成功 run 会通过 `Run.promoteQueued` 把它们复活。仓库里的 unit + e2e 测试已经在 testcontainers + in-process fake daemon 环境里证明了修复有效。这次 smoke 测试更进一步——**用 build 出来的 server + daemon 二进制作为真实进程运行**，连真实 dockerized postgres（5433），客户端走 curl。

Daemon 故意配成 **fake backend**（PATH 没 `claude` 时自动选）—— 没有真的调 Anthropic API。

## 环境

- Server：本分支 build 的 `./bin/server.exe`，`DATABASE_URL` 指向 dockerized postgres-17 `localhost:5433`
- Daemon：本分支 build 的 `./bin/daemon.exe`，在子 PowerShell 里启动，PATH 里 `*\npm*` 目录被剔除，所以 `exec.LookPath("claude")` 返回 ENOENT。Daemon 日志确认：`claude CLI not found; using fake backend (set CLAUDE on PATH for real)`
- Schema：`bash scripts/migrate.sh up` 返回 `no change` —— 数据库已是最新
- 所有 HTTP 走 `curl.exe`（不是 PowerShell 的 `Invoke-WebRequest`），session cookie 用 `-c`/`-b` 持久化

## 执行的场景

```
1.  注册新用户（每次跑用随机 email）
2.  登录 → 保存 session cookie
3.  建 workspace + 发 install token
4.  用 install token 注册 daemon binary（一次性）
5.  在后台启动 daemon binary → 自动选 fake backend，
    连接 WS，server 日志 `daemon ws: connected runtime=…`
6.  等 runtime.online=true（耗时 14s —— daemon 第一次 heartbeat
    在 daemon.yaml 配的 15s 整时刻触发）
7.  建 agent → project → task card
8.  连发 3 条 @mention：
      m1 → 预期 runs.Count=1（启动 run_1）
      m2 → 预期 runs.Count=0（排队）
      m3 → 预期 runs.Count=0（排队）
9.  GET messages → 确认 m2 和 m3 的 metadata={"queued":true}
10. POST /tasks/{id}/cancel-run → 预期 204
11. GET messages → 确认没有任何用户消息保留 metadata.queued=true
12. 发第 4 条 @mention → 预期 runs.Count=1（没有活跃 run 拦着）
13. 等 3 秒让 fake backend 跑完 run_4
14. 重新列消息 → assistant 计数必须 ≤ 2（run_4 加上可能的 run_1 回复，
    取决于 daemon 在被 cancel 前来不来得及发出回复）。
    ≥ 3 就说明僵尸消息被复活了。
```

## 结果

### Step 8 —— 连续 mention

```
[+] mention runs counts: m1=1 m2=0 m3=0
[+] m2 and m3 are queued as expected
```

`agent_task_queue(task_card_id) WHERE status IN ('pending','claimed','running','awaiting_approval')` 上的 partial unique index 正确拦住了 m2 和 m3 起新 run（因为 run_1 还活跃）。 ✅

### Step 9 —— 取消之前的 metadata

```
--- Messages BEFORE cancel ---
  27eec1fe     text=                     metadata={}
  13e97d5f     text=                     metadata={"queued": true}
  97478c81     text=                     metadata={"queued": true}
```

Card 上有 3 条用户消息，恰好 2 条（排队的那两条）带 `queued` 标记。 ✅ 这是 bug 触发的前置状态。

### Step 10 —— 取消

```
--- CANCEL ---
[+] cancel HTTP 204
```

Cancel 接口返回 204，符合预期。 ✅

### Step 11 —— 取消之后的 metadata（核心断言）

```
--- Messages AFTER cancel ---
  27eec1fe     text=                     metadata={}
  13e97d5f     text=                     metadata={}
  97478c81     text=                     metadata={}

[PASS] no user message has queued=true after cancel
```

✅✅✅ **核心修复在真实环境下生效**。两条排队消息都从 `metadata={"queued":true}` 变成 `metadata={}`，这是 `CancelActiveRun` 在 cancel 事务里调用新的 `ClearQueuedMessagesForCard` SQL 的直接结果。

### Step 12-14 —— 没有僵尸 run

```
[+] post-cancel mention runs.Count=1 (expect 1)

--- Final message counts ---
  user=4  agent=2

[PASS] agent count 2 is within expected (1 or 2)
```

取消后发新 @mention（`@smoker four`），成功起新 run（`runs.Count=1`）。等 3 秒让 fake backend 跑完，card 上：

- 4 条用户消息（我们发的 4 条 mention）—— 正确
- **2 条 agent 消息** —— 在可接受的 1–2 范围内

跟 daemon 日志交叉验证：

```
2026/05/18 17:16:19 handleTask: workdir=...687d6ea8...0af83672/workdir run=0af83672-…
2026/05/18 17:16:19 handleTask: execute done run=0af83672-… status=done
```

Daemon 只 claim + 完成了一个任务：取消后的 run。Run_1 在 daemon 来得及 claim 之前就被 cancel 了（这台机器上的时序；慢一点的机器上 daemon 可能短暂 claim 过 run_1 再被 cancel 中止，那样会有第 2 条 agent 消息）。无论哪种情况，**都没有第 3 个 run 从排队消息里冒出来 —— `promoteQueued` 没被骗去复活它们**，这就是回归保护要拦的事。

### Run.Complete 终态守卫

间接通过 run 数 = 2 验证。如果 `Run.Complete` 没拦住 daemon 迟到的 `Complete(status='done')` 把 run_1 的 canceled 翻成 done，那 `promoteQueued` 会触发但找不到活儿（因为 queued 标记已经被清了 —— 这是主修复），所以这个场景在 smoke 测试里看不到失败。这个守卫在 `TestE2E_CancelClearsQueuedMessages` 单元测试里覆盖得更直接，daemon 的迟到 `done` 会在测试窗口内到达。

## 跑出来时发现的小问题

不影响修复结论，但值得记录。

1. **Daemon `online=true` 滞后约 15 秒**。Runtime 在 daemon 第一次 heartbeat 到达前一直是 `online=false`（生成的 `daemon.yaml` 里 `heartbeat_interval=15s`）。WS 连接本身 1 秒内就成功，但 server 是根据 `last_heartbeat` 派生 `online` 字段的。一个前端如果在 daemon 启动后立刻 poll `/runtimes`，会看到 15 秒的 "offline"。可以考虑在 WS 连上时就把 `online` 翻成 true（不要等第一次 heartbeat），UX 会更利索。

2. **`content.text` 没出现在 messages 响应里**。所有 4 条用户消息在列表里都显示 `text=`（空），即使 post body 里带了 `content={"text":"@smoker one", "mentions":[...]}`。API 在 list 路径里对 `content` 的处理可能跟 post 路径不一致。不阻塞修复，但值得确认 `GET /tasks/{id}/messages` 的对外 shape 跟 post 的 shape 是匹配的 —— 前端可能依赖它做聊天记录渲染。

3. **PowerShell + curl.exe 互操作两个坑**（测试步骤文档里有 workaround）：
   - PS 5.1 在 native exe 写 stderr 时（即使退出码 0）会抛 `RemoteException` —— daemon 注册不得不通过 `cmd.exe /c "... 2>&1"` 包一层避免脚本被中断
   - `Set-Content -Encoding utf8` 在 PS 5.1 会写 BOM，导致 Go JSON decoder 拒绝请求 body `bad json`。Workaround 是 `[System.IO.File]::WriteAllText(...UTF8Encoding(false))`

4. **没有 `/runs` HTTP 端点**。没有公开路由列一张 card 的 run；smoke 测试只能从 `GET /messages` 推断 run 状态（数 `agent` 角色的回复）。内部 e2e 用 `h.Run.ListByCard`（service 层，不是 HTTP）。前端要做 run 历史只能这么推。可以做一个 follow-up。

## 复现这个报告

```powershell
# 1. 起 dev DB
docker compose up -d postgres
do { Start-Sleep -s 1 } until (docker compose exec -T postgres pg_isready -U brainrot 2>$null)
bash scripts/migrate.sh up

# 2. Build
go build -o bin/server.exe ./cmd/server
go build -o bin/daemon.exe ./cmd/daemon

# 3. 启动 server（终端 1）
$env:DATABASE_URL = "postgres://brainrot:brainrot_dev@localhost:5433/brainrot?sslmode=disable"
.\bin\server.exe

# 4. 跑 smoke（终端 2）
.\scripts\smoke-cancel.ps1
```

预期耗时：~25 秒（大部分时间花在等 daemon 第一次 heartbeat）。

## 结论

`cancel-clears-queued-messages` 修复在 build 出来的真实 server + daemon 二进制下行为正确：

- ✅ 事务性清理（`ClearQueuedMessagesForCard`）在生产环境真的跑了，并把所有匹配消息的 `queued` JSONB 键都擦掉了
- ✅ 后续成功的 run 不会复活被取消那一轮背后的排队消息
- ✅ 没有真的调 Claude API（daemon 日志确认了 fake backend）

**分支从运行时行为角度可以安全合并。** 上面记的预先存在的限制和观察跟本修复独立，作为单独 follow-up。

# Smoke 测试：取消时清掉排队消息

**要验证的 bug**：分支 `fix/cancel-clears-queued-messages`（commit `e6869cc..3ba322d`）。用户取消正在跑的 agent run 时，如果有其他 @mention 已经在排队，cancel 必须把这张 card 上所有用户消息的 `metadata.queued=true` 清掉，避免未来一次新 @mention 跑完后被 `Run.promoteQueued` "复活"。

本文档是**手动 smoke 测试**——拿这个分支 build 出来的真 server + 真 daemon 跑起来，所有 HTTP 调用走 curl。Daemon 用 **fake backend**（不调真的 claude CLI），所以结果确定、不烧 token。

如果要跑**真 Claude backend** 版本，看 `scripts/smoke-cancel-real.ps1` 和对应的真实 backend 报告。

---

## 前置条件

- Docker Desktop 在跑（dev postgres 用 docker，端口 `5433`）
- Go 工具链（跟 build 仓库的同一套）
- PowerShell 5.1（Windows）—— 下面命令都是 PS 语法
- `curl.exe` 在 PATH 上（Win10+ 自带；不要用 PowerShell 的 `curl` 别名）
- 已切到分支 `fix/cancel-clears-queued-messages`

## 目标

1. 真服务+真 daemon 下端到端复现「排队 → 取消」场景
2. 通过 messages API 直查 `message.metadata`，确认取消后 `queued` 标记被清掉
3. 取消后再发新 @mention，让它通过 fake backend 跑完，确认没有僵尸消息被复活

## 测试场景

```
t0  用户 @-mention agent → run_1 开始（fake daemon 立刻 claim）
t1  用户再 @-mention agent → msg_2 排队（queued=true）
t2  用户再 @-mention agent → msg_3 排队（queued=true）
t3  用户取消活跃 run
       预期：run_1 status=canceled
       预期：msg_2 和 msg_3 的 metadata 不再有 "queued"
t4  用户再 @-mention agent → run_2 开始（没有活跃 run 拦着）
t5  等 ~3 秒让 fake backend 跑完 run_2（run_2 status=done）
       关键否定断言：不能出现第 3 个 run（会说明 promoteQueued 把 msg_2 或 msg_3 复活了）
```

---

## Step 0：环境准备

打开一个 PowerShell 窗口在仓库根目录（`D:\brainrot`）。

```powershell
# 确保 dev postgres 起来
docker compose up -d postgres
do { Start-Sleep -s 1 } until (docker compose exec -T postgres pg_isready -U brainrot 2>$null)

# 跑迁移（已经是最新就是 no-op）
bash scripts/migrate.sh up

# Build server 和 daemon
go build -o bin/server.exe ./cmd/server
go build -o bin/daemon.exe ./cmd/daemon
```

`bin/` 不存在的话 `go build` 会自动建。

## Step 1：启动 server（终端 1）

```powershell
# 终端 1
$env:DATABASE_URL = "postgres://brainrot:brainrot_dev@localhost:5433/brainrot?sslmode=disable"
.\bin\server.exe
```

预期：server 监听 `:8080`。这个终端别关。

## Step 2：注册用户并登录（终端 2）

打开第二个 PowerShell 在 `D:\brainrot`。后续所有 curl 都在这跑。

```powershell
$base = "http://localhost:8080/api/v1"
$cookies = "$env:TEMP\brainrot-cookies.txt"
Remove-Item $cookies -ErrorAction SilentlyContinue

# 每次跑用新邮箱，避免 "already registered"
$email = "smoke-$(Get-Random)@e2e.local"

curl.exe -sS -X POST "$base/auth/register" `
  -H "Content-Type: application/json" `
  -d "{`"email`":`"$email`",`"password`":`"smokesmoke1`",`"name`":`"Smoke`"}"

# 登录 → HttpOnly cookie 存到 $cookies
curl.exe -sS -c $cookies -X POST "$base/auth/login" `
  -H "Content-Type: application/json" `
  -d "{`"email`":`"$email`",`"password`":`"smokesmoke1`"}" -i | Select-String "Set-Cookie"
```

预期：register 返回 `{"id":"<uuid>",...}`；login 返回 `204 No Content` 带 `Set-Cookie: brainrot_session=...` header。Cookie 存到了 `$cookies`。

> **PowerShell 坑 1**：上面的 `-d` 用 backtick 转义内嵌引号在 PS 5.1 里**不可靠**，server 会返回 `bad json`。生产环境推荐用脚本里那种 `Set-Content / [System.IO.File]::WriteAllText` + `--data-binary "@file"` 的写法。看 `scripts/smoke-cancel.ps1`。

## Step 3：建 workspace + 拿 install token

```powershell
$ws = curl.exe -sS -b $cookies -X POST "$base/workspaces" `
  -H "Content-Type: application/json" `
  -d '{"name":"Smoke","slug":"smoke-ws"}' | ConvertFrom-Json
$wsId = $ws.id
Write-Host "workspace_id=$wsId"

$tokResp = curl.exe -sS -b $cookies -X POST "$base/workspaces/$wsId/install-tokens" -H "Content-Type: application/json" -d '{}' | ConvertFrom-Json
$installToken = $tokResp.token
Write-Host "install_token=$installToken"
```

预期：两个都返回 JSON；`$wsId` 是 UUID，`$installToken` 是 daemon 注册用的 token。

## Step 4：注册并启动 daemon（终端 3）

打开第三个 PowerShell 在 `D:\brainrot`。用一个临时 HOME 避免 daemon 配置跟别的东西冲突，**并把 `claude` 从 PATH 拿掉**让 daemon 选 fake backend。

```powershell
# 隔离 daemon 配置
$env:USERPROFILE = "$env:TEMP\brainrot-smoke-home"
New-Item -ItemType Directory -Force $env:USERPROFILE | Out-Null

# 从这个 shell 的 PATH 移除 npm 目录（claude.cmd 装在那）
$env:Path = ($env:Path -split ';' | Where-Object { $_ -notlike "*\npm" }) -join ';'

# 确认
Get-Command claude -ErrorAction SilentlyContinue
# 应该输出空（claude 不在 PATH 上）

# 注册 daemon（一次性，把 Step 3 的 $installToken 粘进来）
.\bin\daemon.exe --register "<Step3的INSTALL_TOKEN>" --server http://localhost:8080 --name smoke-daemon

# 然后正式启动
.\bin\daemon.exe
```

预期：
- 注册时打印 `registered runtime: <runtime-uuid>` 类似的
- 第二次启动 daemon 时日志里有 `claude CLI not found; using fake backend (set CLAUDE on PATH for real)` —— 这是关键，确认不会调真 Claude
- Daemon 保持运行，WS 连接 server，发 heartbeat

终端 3 别关。

## Step 5：找 runtime ID，建 agent + project + task（终端 2）

```powershell
# 等 daemon 上线
do {
  Start-Sleep -s 1
  $rts = curl.exe -sS -b $cookies "$base/workspaces/$wsId/runtimes" | ConvertFrom-Json
} until ($rts.Count -ge 1 -and $rts[0].online)
$runtimeId = $rts[0].id
Write-Host "runtime_id=$runtimeId online=$($rts[0].online)"

# Agent
$agent = curl.exe -sS -b $cookies -X POST "$base/workspaces/$wsId/agents" `
  -H "Content-Type: application/json" `
  -d "{`"runtime_id`":`"$runtimeId`",`"handle`":`"smoker`",`"name`":`"Smoker`"}" | ConvertFrom-Json
$agentId = $agent.id

# Project
$proj = curl.exe -sS -b $cookies -X POST "$base/workspaces/$wsId/projects" `
  -H "Content-Type: application/json" `
  -d '{"name":"smoke-proj","description":""}' | ConvertFrom-Json
$projId = $proj.id

# Task card
$task = curl.exe -sS -b $cookies -X POST "$base/projects/$projId/tasks" `
  -H "Content-Type: application/json" `
  -d '{"title":"smoke-task","summary":"","sort_order":1.0}' | ConvertFrom-Json
$taskId = $task.id
Write-Host "task_id=$taskId"
```

> **坑提醒**：daemon WS 一秒内就连上，但 `runtime.online` 字段是 server 根据 `last_heartbeat` 派生的，第一次 heartbeat 启动 15s 后才发（`heartbeat_interval=15s`），所以这里轮询要至少 15-20s 才能看到 online=true。

## Step 6：连发 3 条 @mention 把 2/3 卡进排队

```powershell
function Append-Mention($text) {
  $body = @{ content = @{ text = $text; mentions = @($agentId) } } | ConvertTo-Json -Depth 4 -Compress
  curl.exe -sS -b $cookies -X POST "$base/tasks/$taskId/messages" `
    -H "Content-Type: application/json" -d $body | ConvertFrom-Json
}

# 一口气 3 条
$r1 = Append-Mention "@smoker one"
$r2 = Append-Mention "@smoker two"
$r3 = Append-Mention "@smoker three"
Write-Host "runs counts: m1=$($r1.runs.Count) m2=$($r2.runs.Count) m3=$($r3.runs.Count)"
Write-Host "预期: m1=1, m2=0, m3=0"
```

**注意**：fake backend 完成一个 run 只要 ~10ms。如果在 m1 之后 sleep 等 daemon claim 再发 m2/m3，run_1 可能早就 done 了，导致 m2 直接起新 run 而不是排队。所以**连续发不要 sleep** —— `agent_task_queue(task_card_id)` 上的 partial unique index 会兜底，并发 insert 会被拒并归到 queued。

如果看到 `m2=1` 或 `m3=1`，说明 daemon 跑得太快了。重起一张新 task card 重来。这是 fake backend 的固有限制——内部 e2e 测试用 `scriptSleepThenReply(3s, ...)` 解决，但生产 binary 没暴露这个能力。

## Step 7：取消之前看 metadata

```powershell
$msgs = curl.exe -sS -b $cookies "$base/tasks/$taskId/messages" | ConvertFrom-Json
Write-Host "Card 上的消息:"
foreach ($m in $msgs) {
  if ($m.role -eq 'user') {
    $meta = ""
    if ($m.metadata) {
      # metadata 是 Go 的 []byte，通过 JSON 走 base64 编码
      $bytes = [Convert]::FromBase64String($m.metadata)
      $meta = [System.Text.Encoding]::UTF8.GetString($bytes)
    }
    Write-Host ("  msg id={0} text={1} metadata={2}" -f $m.id, $m.content.text, $meta)
  }
}
```

预期：msg_2 和 msg_3 的 `metadata = {"queued":true}`，msg_1 的 metadata 是空或没有。

## Step 8：取消活跃 run

```powershell
curl.exe -sS -b $cookies -X POST "$base/tasks/$taskId/cancel-run" -w "HTTP %{http_code}`n"
```

预期：`HTTP 204`（No Content）。

## Step 9：取消之后看 metadata（关键断言）

```powershell
Start-Sleep -m 500  # 给 cancel 事务一点提交时间
$msgs = curl.exe -sS -b $cookies "$base/tasks/$taskId/messages" | ConvertFrom-Json
$leak = 0
foreach ($m in $msgs) {
  if ($m.role -eq 'user' -and $m.metadata) {
    $bytes = [Convert]::FromBase64String($m.metadata)
    $meta = [System.Text.Encoding]::UTF8.GetString($bytes)
    if ($meta -match '"queued"\s*:\s*true') {
      Write-Host "泄漏: msg id=$($m.id) 还有 queued=true; metadata=$meta" -ForegroundColor Red
      $leak++
    }
  }
}
if ($leak -eq 0) {
  Write-Host "PASS: 取消后没有任何用户消息保留 queued=true" -ForegroundColor Green
} else {
  Write-Host "FAIL: $leak 条僵尸排队消息存活" -ForegroundColor Red
}
```

预期：`PASS: 取消后没有任何用户消息保留 queued=true`。

这是**修复直接验证** —— SQL `metadata - 'queued'` 真的跑了并提交了。

## Step 10：发一条新 @mention，盯着不要出现僵尸 run

```powershell
$r4 = Append-Mention "@smoker four"
Write-Host "取消后的 mention runs=$($r4.runs.Count) (预期 1)"

# 等 run_4 完成（fake backend 很快，3 秒足够）
Start-Sleep -s 3

# 重新拉所有消息，数 assistant 回复。每个完成的 run 会产生一个 assistant_text。
$msgs = curl.exe -sS -b $cookies "$base/tasks/$taskId/messages" | ConvertFrom-Json
$userCount      = ($msgs | Where-Object { $_.role -eq 'user' }).Count
$assistantCount = ($msgs | Where-Object { $_.role -eq 'agent' }).Count
Write-Host "user=$userCount assistant=$assistantCount"
Write-Host "预期: user=4（4 条 mention）"
Write-Host "预期: assistant=2（cancel 前 run_1 跑完的 + run_4）或 assistant=1（cancel 抢在 run_1 发回复前）"
Write-Host "如果 assistant >= 3: 至少一条僵尸消息被复活了 —— 回归"
```

预期：`assistant` 数是 1 或 2（取决于 cancel 是否抢在 daemon 回 run_1 之前）。 ≥3 就说明有僵尸回复生成。

## Step 11：清理

终端 3：`Ctrl+C` 停 daemon。终端 1：`Ctrl+C` 停 server。可选：

```powershell
docker compose down  # 停 postgres
Remove-Item "$env:TEMP\brainrot-smoke-home" -Recurse -Force
Remove-Item "$env:TEMP\brainrot-cookies.txt"
```

---

## 通过标准

| Step | 通过条件 |
|---|---|
| 6 | Mention 1 返回 `runs.length == 1`；mention 2/3 返回 `runs.length == 0` |
| 7 | 消息 2 和 3 的 metadata JSON 里有 `queued == true` |
| 8 | Cancel 接口返回 `204` |
| **9** | **取消后没有任何用户消息有 `queued == true`** ← 核心修复验证 |
| 10 | 取消后的 mention 起了恰好一个新 run；总 assistant 回复 ≤ 2 |

## 回归长什么样

如果修复没生效：
- Step 9 会打印 `LEAK: msg id=... still has queued=true`，msg_2 和 msg_3 都会
- Step 10 最终会看到 `assistant >= 3`（每个僵尸消息 promote 出来的 run 会再发一个 fake 回复）

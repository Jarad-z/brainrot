# Smoke Test: Cancel Clears Queued Messages

**Bug being verified:** Branch `fix/cancel-clears-queued-messages` (commits `e6869cc..3ba322d`). When a user cancels an active agent run while another @mention is queued behind it, the cancel must clear the `metadata.queued=true` flag on every user message on the card, so a future fresh @mention's successful run does not resurrect them via `Run.promoteQueued`.

This document is the **manual smoke test** — exercises the fix against a real server + real daemon binary (built from this branch), with all HTTP traffic going through curl. The daemon uses the **fake backend** (no real `claude` CLI invocation) so the test is deterministic and free.

---

## Prerequisites

- Docker Desktop running (for the dev postgres container on port `5433`).
- Go toolchain (the same one that builds the repo).
- PowerShell 5.1 (Windows) — the scripts below use PowerShell syntax.
- `curl.exe` on PATH (built into Windows 10+; do NOT use the PowerShell `curl` alias).
- The `fix/cancel-clears-queued-messages` branch checked out.

## Goals

1. Reproduce the queue-then-cancel scenario end-to-end against a live server/daemon.
2. Inspect `message.metadata` via the messages API to confirm the `queued` flag is cleared after cancel.
3. Trigger a fresh @mention after cancel, let it complete (via fake backend), and confirm no zombie message is resurrected.

## Test scenario

```
t0  user @-mentions agent → run_1 starts (fake daemon picks it up immediately)
t1  user @-mentions agent again → msg_2 queued (queued=true)
t2  user @-mentions agent again → msg_3 queued (queued=true)
t3  user cancels active run on the card
       expected: run_1 status=canceled
       expected: msg_2 and msg_3 metadata no longer have "queued"
t4  user @-mentions agent again → run_2 starts (no active run blocking it)
t5  wait ~3 seconds for run_2 to complete via fake backend (run_2 status=done)
       NEGATIVE CHECK: do NOT see a third run (would mean promoteQueued resurrected msg_2 or msg_3)
```

---

## Step 0: Environment setup

Open a PowerShell window in the repo root (`D:\brainrot`).

```powershell
# Ensure dev postgres is up
docker compose up -d postgres
# Wait for it
do { Start-Sleep -s 1 } until (docker compose exec -T postgres pg_isready -U brainrot 2>$null)

# Apply migrations (no-op if already current)
bash scripts/migrate.sh up

# Build server and daemon
go build -o bin/server.exe ./cmd/server
go build -o bin/daemon.exe ./cmd/daemon
```

If `bin/` doesn't exist, `go build` creates it.

## Step 1: Start the server (Terminal 1)

```powershell
# In Terminal 1
$env:DATABASE_URL = "postgres://brainrot:brainrot_dev@localhost:5433/brainrot?sslmode=disable"
.\bin\server.exe
```

Expected: server listens on `:8080`. Leave this terminal running.

## Step 2: Register a user and login (Terminal 2)

Open a second PowerShell window in `D:\brainrot`. All subsequent curl calls happen here.

```powershell
$base = "http://localhost:8080/api/v1"
$cookies = "$env:TEMP\brainrot-cookies.txt"
Remove-Item $cookies -ErrorAction SilentlyContinue

# Use a fresh email each run to avoid "already registered" errors
$email = "smoke-$(Get-Random)@e2e.local"

curl.exe -sS -X POST "$base/auth/register" `
  -H "Content-Type: application/json" `
  -d "{`"email`":`"$email`",`"password`":`"smokesmoke1`",`"name`":`"Smoke`"}"

# Login → sets HttpOnly cookie into $cookies
curl.exe -sS -c $cookies -X POST "$base/auth/login" `
  -H "Content-Type: application/json" `
  -d "{`"email`":`"$email`",`"password`":`"smokesmoke1`"}" -i | Select-String "Set-Cookie"
```

Expected: register returns `{"id":"<uuid>",...}`; login returns `204 No Content` with a `Set-Cookie: brainrot_session=...` header. Cookie persisted in `$cookies`.

## Step 3: Create workspace + install token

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

Expected: both return JSON; `$wsId` is a UUID, `$installToken` is the daemon registration token.

## Step 4: Register and start the daemon (Terminal 3)

Open a third PowerShell window in `D:\brainrot`. Use a temp HOME so the daemon config doesn't collide with anything else, and **scrub `claude` from PATH** so the daemon picks the fake backend.

```powershell
# Isolate daemon config
$env:USERPROFILE = "$env:TEMP\brainrot-smoke-home"
New-Item -ItemType Directory -Force $env:USERPROFILE | Out-Null

# Remove the npm dir that ships claude.cmd from PATH for THIS shell only
$env:Path = ($env:Path -split ';' | Where-Object { $_ -notlike "*\npm" }) -join ';'

# Sanity check
Get-Command claude -ErrorAction SilentlyContinue
# Should print nothing (claude no longer on PATH)

# Register the daemon ONE TIME (paste $installToken from Step 3)
.\bin\daemon.exe --register "<INSTALL_TOKEN_FROM_STEP_3>" --server http://localhost:8080 --name smoke-daemon

# Then start it for real
.\bin\daemon.exe
```

Expected:
- The registration call prints something like `registered runtime: <runtime-uuid>`.
- The second invocation logs `claude CLI not found; using fake backend (set CLAUDE on PATH for real)` — this is the critical line confirming we will not call real Claude.
- Daemon stays running, connects to server via WS, sends heartbeats.

Leave this terminal running.

## Step 5: Find the runtime ID, create agent + project + task (Terminal 2)

```powershell
# Wait until the daemon appears online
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
Write-Host "agent_id=$agentId"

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

Expected: every call returns a JSON object with an `id` field.

## Step 6: Stack 3 queued messages behind run_1

```powershell
function Append-Mention($text) {
  $body = @{ content = @{ text = $text; mentions = @($agentId) } } | ConvertTo-Json -Depth 4 -Compress
  curl.exe -sS -b $cookies -X POST "$base/tasks/$taskId/messages" `
    -H "Content-Type: application/json" -d $body | ConvertFrom-Json
}

# Mention 1 → starts run_1
$r1 = Append-Mention "@smoker one"
Write-Host "mention 1 runs=$($r1.runs.Count) (expect 1)"

# Brief pause so the daemon claims run_1 before mentions 2/3 arrive
Start-Sleep -m 800

# Mention 2 → queued
$r2 = Append-Mention "@smoker two"
Write-Host "mention 2 runs=$($r2.runs.Count) (expect 0 = queued)"

# Mention 3 → queued
$r3 = Append-Mention "@smoker three"
Write-Host "mention 3 runs=$($r3.runs.Count) (expect 0 = queued)"
```

Expected: first mention's response has `runs.length == 1`; second and third have `runs.length == 0` (queued behind active run).

**Note**: the fake backend completes a run in ~10ms (system event + assistant_text + done). The 800ms pause gives the daemon a window to claim run_1 but the run will still be "done" by mention-2 time, which means... wait, that's a problem. Let me re-check.

Actually with the fake backend completing in milliseconds, by the time we issue mention-2 the daemon may have already completed run_1, which would let mention-2 start its own fresh run instead of queueing. To deterministically test queueing, we need run_1 to be in-flight when mentions 2 and 3 arrive.

**The fake backend in `cmd/daemon/main.go:53-56` emits its events instantly with no delay.** So in production the fake-completion takes ~10ms. To reliably stack queued messages we must use the same daemon binary but inject a delay — which the production binary doesn't support.

**Workaround for the smoke test:** issue mentions 2 and 3 with NO delay after mention 1 (back to back). The unique index on `agent_task_queue(task_card_id)` for active statuses serializes them: even if the daemon races to complete run_1, the index will reject the concurrent insert from mention 2/3 and they get queued.

Adjust step 6 to drop the `Start-Sleep` between mention 1 and mention 2:

```powershell
# Revised step 6 (no sleep between mentions)
$r1 = Append-Mention "@smoker one"
$r2 = Append-Mention "@smoker two"
$r3 = Append-Mention "@smoker three"
Write-Host "runs counts: m1=$($r1.runs.Count) m2=$($r2.runs.Count) m3=$($r3.runs.Count)"
Write-Host "expected: m1=1, m2=0, m3=0 (if any of m2/m3 == 1, fake backend finished too fast — retry)"
```

If you see `m2=1` or `m3=1`, the daemon already finished run_1 before your second curl landed. Re-run with a fresh task card. This is a real limitation of testing against the fake backend — the e2e harness solves it with `scriptSleepThenReply(3s, ...)` which the production binary doesn't expose.

## Step 7: Inspect message metadata BEFORE cancel

```powershell
$msgs = curl.exe -sS -b $cookies "$base/tasks/$taskId/messages" | ConvertFrom-Json
Write-Host "Messages on card:"
foreach ($m in $msgs) {
  if ($m.role -eq 'user') {
    $meta = ""
    if ($m.metadata) {
      # metadata comes back as base64-encoded JSON bytes via Go's []byte JSON convention
      $bytes = [Convert]::FromBase64String($m.metadata)
      $meta = [System.Text.Encoding]::UTF8.GetString($bytes)
    }
    Write-Host ("  msg id={0} text={1} metadata={2}" -f $m.id, $m.content.text, $meta)
  }
}
```

Expected: messages 2 and 3 have `metadata = {"queued":true}`. Message 1 has empty/no metadata.

## Step 8: Cancel the active run

```powershell
curl.exe -sS -b $cookies -X POST "$base/tasks/$taskId/cancel-run" -w "HTTP %{http_code}`n"
```

Expected: `HTTP 204` (No Content).

## Step 9: Inspect message metadata AFTER cancel (THE KEY ASSERTION)

```powershell
Start-Sleep -m 500  # let the cancel transaction commit
$msgs = curl.exe -sS -b $cookies "$base/tasks/$taskId/messages" | ConvertFrom-Json
$leak = 0
foreach ($m in $msgs) {
  if ($m.role -eq 'user' -and $m.metadata) {
    $bytes = [Convert]::FromBase64String($m.metadata)
    $meta = [System.Text.Encoding]::UTF8.GetString($bytes)
    if ($meta -match '"queued"\s*:\s*true') {
      Write-Host "LEAK: msg id=$($m.id) still has queued=true; metadata=$meta" -ForegroundColor Red
      $leak++
    }
  }
}
if ($leak -eq 0) {
  Write-Host "PASS: no user message has queued=true after cancel" -ForegroundColor Green
} else {
  Write-Host "FAIL: $leak zombie queued message(s) survived cancel" -ForegroundColor Red
}
```

Expected: `PASS: no user message has queued=true after cancel`.

This is the **direct fix verification** — the SQL `metadata - 'queued'` actually ran and committed.

## Step 10: Fire a fresh @mention, watch for zombie runs

```powershell
$r4 = Append-Mention "@smoker four"
Write-Host "post-cancel mention runs=$($r4.runs.Count) (expect 1)"

# Wait for run_4 to complete (fake backend is fast, but give it 3s)
Start-Sleep -s 3

# Re-fetch all messages and count assistant replies. Each completed run
# produces one assistant_text → one assistant-role message.
$msgs = curl.exe -sS -b $cookies "$base/tasks/$taskId/messages" | ConvertFrom-Json
$userCount      = ($msgs | Where-Object { $_.role -eq 'user' }).Count
$assistantCount = ($msgs | Where-Object { $_.role -eq 'agent' }).Count
Write-Host "user=$userCount assistant=$assistantCount"
Write-Host "expected: user=4 (mentions 1-4)"
Write-Host "expected: assistant=2 (run_1 completed before cancel + run_4 post-cancel; cancel kills daemon mid-flight)"
Write-Host "      OR: assistant=1 (cancel hit before daemon could deliver run_1 reply; then only run_4 replies)"
Write-Host "If assistant >= 3: at least one zombie message was resurrected — REGRESSION"
```

Expected: `assistant` count is 1 or 2 (depending on whether the cancel raced ahead of the daemon's reply for run_1). Anything ≥3 means a zombie reply got generated.

## Step 11: Cleanup

In Terminal 3: `Ctrl+C` to stop daemon. In Terminal 1: `Ctrl+C` to stop server. Optional:

```powershell
docker compose down  # stop postgres
Remove-Item "$env:TEMP\brainrot-smoke-home" -Recurse -Force
Remove-Item "$env:TEMP\brainrot-cookies.txt"
```

---

## What good looks like

| Step | Pass criteria |
|---|---|
| 6 | Mention 1 returns `runs.length == 1`; mentions 2/3 return `runs.length == 0` |
| 7 | Messages 2 and 3 have `metadata.queued == true` in their JSON |
| 8 | Cancel call returns `204` |
| **9** | **Zero user messages have `queued == true` after cancel** ← core fix verification |
| 10 | Post-cancel mention creates exactly one new run; total assistant replies ≤ 2 |

## What regression looks like

If the fix had not landed:
- Step 9 would print `LEAK: msg id=... still has queued=true` for messages 2 and 3.
- Step 10 would eventually show `assistant >= 3` (each zombie message's promoted run emits a fake reply).

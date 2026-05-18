# Smoke test for cancel-clears-queued-messages fix — REAL Claude backend.
#
# WARNING: this script causes the daemon to spawn the real claude CLI, which
# uses your logged-in Claude Code identity (via the ~/.claude.json that
# daemon copies into each run's isolated home). It will consume tokens from
# your account quota. Expected usage: ~4 short prompts.
#
# Differences from smoke-cancel.ps1:
#   - PATH is NOT scrubbed; claude CLI must be present so daemon selects the
#     real claude backend.
#   - Daemon log must show "claude" path discovery (no "fake backend" line).
#   - Wait windows for run completion are much longer (real claude takes
#     seconds, not ~10ms like fake).
#   - The agent-count upper bound assertion is relaxed: each run can produce
#     multiple agent messages (multi-turn / tool-use / partial). The real
#     regression signal is whether a THIRD run row appears, which we can no
#     longer observe via HTTP (no /runs endpoint), so we infer it from the
#     final state: was a brand-new run claimed and processed by the daemon
#     AFTER the cancel+post-cancel-mention run was already done? We use the
#     daemon log's handleTask lines as the canonical signal.

$ErrorActionPreference = "Stop"
$base = "http://localhost:8080/api/v1"
$cookies = "$env:TEMP\brainrot-cookies.txt"
$bodyFile = "$env:TEMP\smoke-body.json"
Remove-Item $cookies -ErrorAction SilentlyContinue

function Write-NoBom([string]$path, [string]$content) {
  [System.IO.File]::WriteAllText($path, $content, [System.Text.UTF8Encoding]::new($false))
}

function Post-Json($url, $obj) {
  Write-NoBom $bodyFile ($obj | ConvertTo-Json -Compress -Depth 10)
  return curl.exe -sS -b $cookies -X POST $url -H "Content-Type: application/json" --data-binary "@$bodyFile"
}

function Get-Json($url) {
  return curl.exe -sS -b $cookies $url
}

# Pre-flight: confirm claude is on PATH for THIS shell, so the daemon child
# process will inherit it and select the real backend.
$claudeCmd = Get-Command claude -ErrorAction SilentlyContinue
if (-not $claudeCmd) {
  throw "claude CLI not on PATH — this script needs the real backend. Run scripts/smoke-cancel.ps1 for the fake-backend variant."
}
Write-Host "[pre] claude CLI found at: $($claudeCmd.Source)"

# 1. Register + login
$email = "smoke-real-$(Get-Random)@e2e.local"
Write-NoBom $bodyFile (@{ email = $email; password = "smokesmoke1"; name = "SmokeReal" } | ConvertTo-Json -Compress)
curl.exe -sS -X POST "$base/auth/register" -H "Content-Type: application/json" --data-binary "@$bodyFile" | Out-Null
Write-NoBom $bodyFile (@{ email = $email; password = "smokesmoke1" } | ConvertTo-Json -Compress)
curl.exe -sS -c $cookies -X POST "$base/auth/login" -H "Content-Type: application/json" --data-binary "@$bodyFile" | Out-Null
Write-Host "[+] logged in as $email"

# 2. Workspace + install token
$ws = Post-Json "$base/workspaces" @{ name = "SmokeReal"; slug = "smoke-real-$(Get-Random)" } | ConvertFrom-Json
$wsId = $ws.id
Write-Host "[+] workspace=$wsId"

$tok = Post-Json "$base/workspaces/$wsId/install-tokens" @{} | ConvertFrom-Json
$installToken = $tok.token
Write-Host "[+] install_token=$installToken"

# 3. Start daemon (REAL backend). Do NOT scrub claude from PATH.
$daemonHome = "$env:TEMP\brainrot-smoke-real-home"
Remove-Item $daemonHome -Recurse -Force -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Force $daemonHome | Out-Null

$env:USERPROFILE_BACKUP = $env:USERPROFILE
$env:USERPROFILE = $daemonHome

$regOut = & cmd.exe /c ".\bin\daemon.exe --register $installToken --server http://localhost:8080 --name smoke-real-daemon 2>&1"
$regOut | ForEach-Object { Write-Host $_ }
if ($LASTEXITCODE -ne 0) { throw "daemon register failed (exit=$LASTEXITCODE)" }
Write-Host "[+] daemon registered"

# IMPORTANT: copy the user's ~/.claude.json into the daemon's isolated home
# so the claude subprocess can find auth credentials. The daemon's
# seedIsolatedHome() reads ~/.claude.json from os.UserHomeDir() == USERPROFILE,
# which is currently the smoke-test temp dir — so without this copy the claude
# subprocess will fail to auth.
$realClaudeJson = Join-Path $env:USERPROFILE_BACKUP ".claude.json"
$realClaudeDir = Join-Path $env:USERPROFILE_BACKUP ".claude"
if (Test-Path $realClaudeJson) {
  Copy-Item $realClaudeJson (Join-Path $daemonHome ".claude.json") -Force
  Write-Host "[+] copied ~/.claude.json into daemon home"
}
if (Test-Path $realClaudeDir) {
  Copy-Item $realClaudeDir (Join-Path $daemonHome ".claude") -Recurse -Force
  Write-Host "[+] copied ~/.claude into daemon home"
}

$daemonLog = "$env:TEMP\smoke-real-daemon.log"
$daemonErr = "$env:TEMP\smoke-real-daemon.err"
$daemonProc = Start-Process -FilePath ".\bin\daemon.exe" `
  -RedirectStandardOutput $daemonLog `
  -RedirectStandardError $daemonErr `
  -PassThru -WindowStyle Hidden
Write-Host "[+] daemon pid=$($daemonProc.Id) log=$daemonErr"

$env:USERPROFILE = $env:USERPROFILE_BACKUP

# 4. Wait for daemon online
$runtimeId = $null
for ($i = 0; $i -lt 60; $i++) {
  Start-Sleep -m 500
  $rts = Get-Json "$base/workspaces/$wsId/runtimes" | ConvertFrom-Json
  if ($rts -and -not ($rts -is [array])) { $rts = @($rts) }
  if ($rts.Count -ge 1 -and $rts[0].online) {
    $runtimeId = $rts[0].id
    Write-Host "  [+] runtime online after $($i * 500)ms"
    break
  }
}
if (-not $runtimeId) {
  Write-Host "DAEMON LOG:"
  Get-Content $daemonErr
  throw "daemon never came online"
}

# Confirm REAL backend was selected (no 'fake backend' line in daemon log)
Start-Sleep -s 1
$dlog = Get-Content $daemonErr -Raw -ErrorAction SilentlyContinue
if ($dlog -match "using fake backend") {
  throw "daemon picked fake backend — claude not visible to the daemon process. Check PATH."
}
Write-Host "[+] daemon selected REAL claude backend"

# 5. Create agent, project, task
$ag = Post-Json "$base/workspaces/$wsId/agents" @{ runtime_id = $runtimeId; handle = "smoker"; name = "Smoker" } | ConvertFrom-Json
$agentId = $ag.id
$proj = Post-Json "$base/workspaces/$wsId/projects" @{ name = "smoke-proj"; description = "" } | ConvertFrom-Json
$projId = $proj.id
$task = Post-Json "$base/projects/$projId/tasks" @{ title = "smoke-task"; summary = ""; sort_order = 1.0 } | ConvertFrom-Json
$taskId = $task.id
Write-Host "[+] agent=$agentId  project=$projId  task=$taskId"

# 6. Stack 3 mentions back-to-back. With the REAL backend each run takes
#    several seconds, so by the time mention 2 hits, run_1 is still claimed
#    or running — queueing should reliably happen.
function Mention($text) {
  return Post-Json "$base/tasks/$taskId/messages" @{ content = @{ text = $text; mentions = @($agentId) } } | ConvertFrom-Json
}

$m1 = Mention "@smoker one"
$m2 = Mention "@smoker two"
$m3 = Mention "@smoker three"
Write-Host "[+] mention runs counts: m1=$($m1.runs.Count) m2=$($m2.runs.Count) m3=$($m3.runs.Count)"

if ($m1.runs.Count -ne 1) { throw "m1 should have started a run" }
if ($m2.runs.Count -ne 0 -or $m3.runs.Count -ne 0) {
  throw "m2/m3 should be queued (counts: m2=$($m2.runs.Count) m3=$($m3.runs.Count))"
}
Write-Host "[+] m2 and m3 are queued as expected"

# 7. Inspect metadata BEFORE cancel
function Parse-Metadata([string]$b64) {
  if (-not $b64) { return "" }
  return [System.Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($b64))
}

$msgs = Get-Json "$base/tasks/$taskId/messages" | ConvertFrom-Json
Write-Host "`n--- Messages BEFORE cancel ---"
foreach ($m in $msgs) {
  if ($m.role -eq 'user') {
    $meta = Parse-Metadata $m.metadata
    Write-Host ("  {0,-12} text={1,-22} metadata={2}" -f $m.id.Substring(0,8), $m.content.text, $meta)
  }
}

# 8. Cancel (do this while run_1 is still in-flight; with real claude that
#    window is many seconds wide so timing is comfortable).
Write-Host "`n--- CANCEL ---"
$cancelStatus = curl.exe -sS -b $cookies -X POST "$base/tasks/$taskId/cancel-run" -w "%{http_code}" -o NUL
Write-Host "[+] cancel HTTP $cancelStatus"
if ($cancelStatus -ne "204") { throw "cancel returned non-204" }

# 9. THE KEY ASSERTION: no user message has metadata.queued=true after cancel
Start-Sleep -m 500
$msgs = Get-Json "$base/tasks/$taskId/messages" | ConvertFrom-Json
Write-Host "`n--- Messages AFTER cancel ---"
$leak = 0
foreach ($m in $msgs) {
  if ($m.role -eq 'user') {
    $meta = Parse-Metadata $m.metadata
    Write-Host ("  {0,-12} text={1,-22} metadata={2}" -f $m.id.Substring(0,8), $m.content.text, $meta)
    if ($meta -match '"queued"\s*:\s*true') { $leak++ }
  }
}

if ($leak -eq 0) {
  Write-Host "`n[PASS] no user message has queued=true after cancel" -ForegroundColor Green
} else {
  Write-Host "`n[FAIL] $leak zombie queued message(s) survived cancel" -ForegroundColor Red
}

# 10. Fresh @mention → should start a new run
$m4 = Mention "@smoker four"
Write-Host "`n[+] post-cancel mention runs.Count=$($m4.runs.Count) (expect 1)"
if ($m4.runs.Count -ne 1) { throw "post-cancel mention should start a fresh run" }

# 11. Wait for run_4 to complete. Real claude is slow — give 60s. Poll the
#     daemon log for the 'completing' line matching the new run.
$m4RunId = $m4.runs[0].RunID
Write-Host "[+] waiting for run_4 ($($m4RunId.Substring(0,8))) to complete..."
$done = $false
for ($i = 0; $i -lt 60; $i++) {
  Start-Sleep -s 1
  $dlog2 = Get-Content $daemonErr -Raw -ErrorAction SilentlyContinue
  if ($dlog2 -match "completing run=$m4RunId\s+status=done") {
    Write-Host "  [+] run_4 done after $($i + 1)s"
    $done = $true
    break
  }
}
if (-not $done) {
  Write-Host "  [!] timed out waiting for run_4; daemon log tail:"
  Get-Content $daemonErr -ErrorAction SilentlyContinue | Select-Object -Last 20
}

# 12. The decisive zombie check: parse the daemon log for ALL `handleTask`
#     entries (one per claimed run). If we see >2 distinct run IDs, a zombie
#     was promoted.
Start-Sleep -s 3  # extra window in case zombie tries to fire
$dlogFinal = Get-Content $daemonErr -ErrorAction SilentlyContinue
$runsClaimed = @{}
foreach ($line in $dlogFinal) {
  if ($line -match "handleTask: workdir=.*run=([0-9a-f-]{36})") {
    $runsClaimed[$matches[1]] = $true
  }
}
$claimedCount = $runsClaimed.Count
Write-Host "`n--- Daemon claimed $claimedCount distinct run(s) ---"
foreach ($r in $runsClaimed.Keys) { Write-Host "  - $r" }

if ($claimedCount -le 2) {
  Write-Host "`n[PASS] daemon claimed $claimedCount runs (expected: 1 or 2 — run_1 possibly + run_4)" -ForegroundColor Green
} else {
  Write-Host "`n[FAIL] daemon claimed $claimedCount runs — at least one zombie was resurrected" -ForegroundColor Red
}

# 13. Print the agent message texts so you can eyeball what real claude said
$msgs = Get-Json "$base/tasks/$taskId/messages" | ConvertFrom-Json
$userCount  = ($msgs | Where-Object { $_.role -eq 'user' }).Count
$agentCount = ($msgs | Where-Object { $_.role -eq 'agent' }).Count
Write-Host "`n--- Final message counts ---"
Write-Host "  user=$userCount  agent=$agentCount"

Write-Host "`n--- Agent replies (real claude output) ---"
foreach ($m in $msgs) {
  if ($m.role -eq 'agent') {
    $content = $m.content | ConvertTo-Json -Compress -Depth 6
    $runShort = ""
    if ($m.task_run_id) { $runShort = $m.task_run_id.Substring(0, 8) }
    $contentShort = $content.Substring(0, [Math]::Min(200, $content.Length))
    Write-Host ("  {0}  run={1}  content={2}" -f $m.id.Substring(0, 8), $runShort, $contentShort)
  }
}

# Cleanup
Write-Host "`n[*] stopping daemon pid=$($daemonProc.Id)..."
Stop-Process -Id $daemonProc.Id -Force -ErrorAction SilentlyContinue

Write-Host "`nDone. Server is still running — kill it manually when finished."

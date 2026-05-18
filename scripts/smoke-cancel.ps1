# Smoke test for cancel-clears-queued-messages fix.
# Assumes server is already running on :8080.
# Daemon will be started by this script in a child process.

$ErrorActionPreference = "Stop"
$base = "http://localhost:8080/api/v1"
$cookies = "$env:TEMP\brainrot-cookies.txt"
$bodyFile = "$env:TEMP\smoke-body.json"
Remove-Item $cookies -ErrorAction SilentlyContinue

function Write-NoBom([string]$path, [string]$content) {
  [System.IO.File]::WriteAllText($path, $content, [System.Text.UTF8Encoding]::new($false))
}

function Post-Json($url, $obj, $extraArgs = @()) {
  Write-NoBom $bodyFile ($obj | ConvertTo-Json -Compress -Depth 10)
  $args = @("-sS", "-b", $cookies, "-X", "POST", $url, "-H", "Content-Type: application/json", "--data-binary", "@$bodyFile") + $extraArgs
  return & curl.exe @args
}

function Get-Json($url) {
  return curl.exe -sS -b $cookies $url
}

# 1. Register + login
$email = "smoke-$(Get-Random)@e2e.local"
Write-NoBom $bodyFile (@{ email = $email; password = "smokesmoke1"; name = "Smoke" } | ConvertTo-Json -Compress)
curl.exe -sS -X POST "$base/auth/register" -H "Content-Type: application/json" --data-binary "@$bodyFile" | Out-Null
Write-NoBom $bodyFile (@{ email = $email; password = "smokesmoke1" } | ConvertTo-Json -Compress)
curl.exe -sS -c $cookies -X POST "$base/auth/login" -H "Content-Type: application/json" --data-binary "@$bodyFile" | Out-Null
Write-Host "[+] logged in as $email"

# 2. Workspace + install token
$ws = Post-Json "$base/workspaces" @{ name = "Smoke"; slug = "smoke-$(Get-Random)" } | ConvertFrom-Json
$wsId = $ws.id
Write-Host "[+] workspace=$wsId"

$tok = Post-Json "$base/workspaces/$wsId/install-tokens" @{} | ConvertFrom-Json
$installToken = $tok.token
Write-Host "[+] install_token=$installToken"

# 3. Start daemon (fake backend) in a child process. Strip claude from PATH so
#    the daemon picks the fake backend automatically.
$daemonHome = "$env:TEMP\brainrot-smoke-home"
Remove-Item $daemonHome -Recurse -Force -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Force $daemonHome | Out-Null
$scrubbed = ($env:Path -split ';' | Where-Object { $_ -notlike "*\npm*" -and $_ -notlike "*\AppData\Roaming\npm" }) -join ';'

# Register the daemon (writes ~/.brainrot/daemon.yaml)
$env:USERPROFILE_BACKUP = $env:USERPROFILE
$env:USERPROFILE = $daemonHome
$env:Path_BACKUP = $env:Path
$env:Path = $scrubbed

# Run daemon registration via cmd.exe so PS doesn't wrap stderr as RemoteException
$regOut = & cmd.exe /c ".\bin\daemon.exe --register $installToken --server http://localhost:8080 --name smoke-daemon 2>&1"
$regOut | ForEach-Object { Write-Host $_ }
if ($LASTEXITCODE -ne 0) { throw "daemon register failed (exit=$LASTEXITCODE)" }
Write-Host "[+] daemon registered"

# Start daemon in background. We DO NOT use Start-Process because we need to
# pass the modified PATH and USERPROFILE; Start-Process inherits the parent
# env, which is fine, but we also want to capture stdout/stderr to files.
$daemonLog = "$env:TEMP\smoke-daemon.log"
$daemonProc = Start-Process -FilePath ".\bin\daemon.exe" `
  -RedirectStandardOutput $daemonLog `
  -RedirectStandardError "$env:TEMP\smoke-daemon.err" `
  -PassThru -WindowStyle Hidden
Write-Host "[+] daemon pid=$($daemonProc.Id), log=$daemonLog"

# Restore env for the rest of the script (server-side curl calls don't care)
$env:USERPROFILE = $env:USERPROFILE_BACKUP
$env:Path = $env:Path_BACKUP

# 4. Wait for daemon to appear online. Note: daemon's first heartbeat is 15s
#    after startup (heartbeat_interval=15s in daemon.yaml), so the runtime's
#    `online` flag — which the server derives from last_heartbeat — won't flip
#    to true until ~15-20s. We poll for up to 30s.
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
  Get-Content $daemonLog
  Get-Content "$env:TEMP\smoke-daemon.err"
  throw "daemon never came online"
}
Write-Host "[+] runtime=$runtimeId online=true"

# Confirm fake backend was selected
Start-Sleep -s 1
$dlog = Get-Content $daemonLog -Raw
if ($dlog -match "using fake backend") {
  Write-Host "[+] daemon is using FAKE backend (no real claude)"
} else {
  Write-Host "[!] WARNING: daemon log does not mention fake backend:" -ForegroundColor Yellow
  Write-Host $dlog
}

# 5. Create agent, project, task
$ag = Post-Json "$base/workspaces/$wsId/agents" @{ runtime_id = $runtimeId; handle = "smoker"; name = "Smoker" } | ConvertFrom-Json
$agentId = $ag.id
Write-Host "[+] agent=$agentId"

$proj = Post-Json "$base/workspaces/$wsId/projects" @{ name = "smoke-proj"; description = "" } | ConvertFrom-Json
$projId = $proj.id
Write-Host "[+] project=$projId"

$task = Post-Json "$base/projects/$projId/tasks" @{ title = "smoke-task"; summary = ""; sort_order = 1.0 } | ConvertFrom-Json
$taskId = $task.id
Write-Host "[+] task=$taskId"

# 6. Stack 3 messages: m1 starts run_1; m2 and m3 should be queued
function Mention($text) {
  return Post-Json "$base/tasks/$taskId/messages" @{ content = @{ text = $text; mentions = @($agentId) } } | ConvertFrom-Json
}

$m1 = Mention "@smoker one"
$m2 = Mention "@smoker two"
$m3 = Mention "@smoker three"
Write-Host "[+] mention runs counts: m1=$($m1.runs.Count) m2=$($m2.runs.Count) m3=$($m3.runs.Count)"

if ($m1.runs.Count -ne 1) { throw "m1 should have started a run; runs.Count=$($m1.runs.Count)" }
if ($m2.runs.Count -ne 0 -or $m3.runs.Count -ne 0) {
  Write-Host "[!] WARNING: m2 or m3 didn't queue (fake backend finished run_1 too fast). Retry the script." -ForegroundColor Yellow
  Write-Host "    m2.runs=$($m2.runs.Count) m3.runs=$($m3.runs.Count)"
  Write-Host "    This is a race; not a bug in the fix. Aborting to keep results clean."
  throw "queue race"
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
    Write-Host ("  {0,-12} text={1,-20} metadata={2}" -f $m.id.Substring(0,8), $m.content.text, $meta)
  }
}

# 8. Cancel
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
    Write-Host ("  {0,-12} text={1,-20} metadata={2}" -f $m.id.Substring(0,8), $m.content.text, $meta)
    if ($meta -match '"queued"\s*:\s*true') { $leak++ }
  }
}

if ($leak -eq 0) {
  Write-Host "`n[PASS] no user message has queued=true after cancel" -ForegroundColor Green
} else {
  Write-Host "`n[FAIL] $leak zombie queued message(s) survived cancel" -ForegroundColor Red
}

# 10. Fire a fresh @mention; assert no zombie runs appear
$m4 = Mention "@smoker four"
Write-Host "`n[+] post-cancel mention runs.Count=$($m4.runs.Count) (expect 1)"
if ($m4.runs.Count -ne 1) { throw "post-cancel mention should start a fresh run" }

Start-Sleep -s 3

$msgs = Get-Json "$base/tasks/$taskId/messages" | ConvertFrom-Json
$userCount = ($msgs | Where-Object { $_.role -eq 'user' }).Count
$agentCount = ($msgs | Where-Object { $_.role -eq 'agent' }).Count
Write-Host "`n--- Final message counts ---"
Write-Host "  user=$userCount  agent=$agentCount"
Write-Host "  expected: user=4 (4 mentions), agent <= 2 (run_1 maybe + run_4)"

if ($agentCount -ge 3) {
  Write-Host "`n[FAIL] $agentCount agent messages — zombie was resurrected" -ForegroundColor Red
} else {
  Write-Host "`n[PASS] agent count $agentCount is within expected (1 or 2)" -ForegroundColor Green
}

# Cleanup: kill daemon
Write-Host "`n[*] stopping daemon pid=$($daemonProc.Id)..."
Stop-Process -Id $daemonProc.Id -Force -ErrorAction SilentlyContinue

Write-Host "`nDone. Server is still running — kill it manually when finished."

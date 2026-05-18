# One-shot migration for per-(card, agent) workdir layout.
#
# Before:  <root>\<cardShort>\<runShort>\workdir
# After:   <root>\<cardShort>\<agentShort>\workdir
#
# Strategy: delete the entire WorkdirRoot. New layout rebuilds lazily; stale
# session jsonl files were never findable via --resume from a different run
# anyway. Optionally NULL out agent_task_queue.session_id.
param(
    [Parameter(Mandatory=$true)] [string]$WorkdirRoot,
    [string]$PsqlConnString
)

if (-not (Test-Path $WorkdirRoot)) {
    Write-Host "no workdir root at $WorkdirRoot, nothing to migrate"
    exit 0
}

Write-Host "removing $WorkdirRoot (per-run workdir layout)..."
Remove-Item -Recurse -Force $WorkdirRoot
Write-Host "done. daemon will rebuild on next run with new layout."

if ($PsqlConnString) {
    Write-Host "nulling out stale session_id values in agent_task_queue..."
    & psql $PsqlConnString -c "UPDATE agent_task_queue SET session_id = NULL WHERE session_id IS NOT NULL;"
}

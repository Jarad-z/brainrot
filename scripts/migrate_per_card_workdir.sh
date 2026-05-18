#!/usr/bin/env bash
# One-shot migration for per-(card, agent) workdir layout change.
#
# Before:  <root>/<cardShort>/<runShort>/workdir
# After:   <root>/<cardShort>/<agentShort>/workdir
#
# Strategy: delete the entire WorkdirRoot. The new layout will rebuild lazily,
# and all existing session jsonl files are useless anyway (they live under the
# old per-run HOME and were never findable via --resume from a different run).
#
# Optionally, also NULL out agent_task_queue.session_id so the first run on each
# (card, agent) doesn't spend a futile --resume attempt against a stale ID.
set -euo pipefail

WORKDIR_ROOT="${1:-}"
if [ -z "$WORKDIR_ROOT" ]; then
    echo "usage: $0 <WORKDIR_ROOT> [psql-conn-string-for-session-id-cleanup]"
    exit 1
fi

if [ ! -d "$WORKDIR_ROOT" ]; then
    echo "no workdir root at $WORKDIR_ROOT, nothing to migrate"
    exit 0
fi

echo "removing $WORKDIR_ROOT (per-run workdir layout)..."
rm -rf "$WORKDIR_ROOT"
echo "done. daemon will rebuild on next run with new layout."

if [ -n "${2:-}" ]; then
    echo "nulling out stale session_id values in agent_task_queue..."
    psql "$2" -c "UPDATE agent_task_queue SET session_id = NULL WHERE session_id IS NOT NULL;"
    echo "done."
fi

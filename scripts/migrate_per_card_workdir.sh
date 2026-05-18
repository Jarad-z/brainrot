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
# What happens if you upgrade the daemon WITHOUT running this:
#   - GC still works (walks 2 levels), so old run dirs eventually age out.
#   - New per-(card, agent) dirs accumulate ALONGSIDE the old <run> dirs under
#     each cardShort/, so disk usage roughly doubles until GC cleans the old
#     ones. Not catastrophic but messy. Running this script avoids that.
#
# Optionally, also NULL out agent_task_queue.session_id so the first run on each
# (card, agent) doesn't spend a futile --resume attempt against a stale ID.
set -euo pipefail

WORKDIR_ROOT="${1:-}"
if [ -z "$WORKDIR_ROOT" ]; then
    echo "usage: $0 <WORKDIR_ROOT> [--yes] [psql-conn-string]"
    echo ""
    echo "  --yes                 skip the destructive-action confirmation prompt"
    echo "  psql-conn-string      if set, NULL out stale agent_task_queue.session_id"
    exit 1
fi

# Optional --yes flag for unattended runs (e.g. CI / deploy automation).
ASSUME_YES=0
PSQL=""
shift || true
while [ $# -gt 0 ]; do
    case "$1" in
        --yes|-y) ASSUME_YES=1 ;;
        *)        PSQL="$1" ;;
    esac
    shift
done

if [ ! -d "$WORKDIR_ROOT" ]; then
    echo "no workdir root at $WORKDIR_ROOT, nothing to migrate"
    exit 0
fi

echo "ABOUT TO REMOVE: $WORKDIR_ROOT"
echo "this is irreversible — all daemon-side workdir state will be deleted."
if [ "$ASSUME_YES" != "1" ]; then
    printf "type YES to proceed: "
    read -r confirm
    if [ "$confirm" != "YES" ]; then
        echo "aborted."
        exit 1
    fi
fi

echo "removing $WORKDIR_ROOT (per-run workdir layout)..."
rm -rf "$WORKDIR_ROOT"
echo "done. daemon will rebuild on next run with new layout."

if [ -n "$PSQL" ]; then
    echo "nulling out stale session_id values in agent_task_queue..."
    psql "$PSQL" -c "UPDATE agent_task_queue SET session_id = NULL WHERE session_id IS NOT NULL;"
    echo "done."
fi

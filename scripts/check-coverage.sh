#!/usr/bin/env bash
# scripts/check-coverage.sh
set -euo pipefail

THRESHOLD_SERVICE="${THRESHOLD_SERVICE:-85}"
THRESHOLD_STREAM="${THRESHOLD_STREAM:-100}"

go test -tags=integration -coverpkg=./internal/service/...,./internal/daemon/backend/claude/... \
  -coverprofile=cov.out ./...

svc=$(go tool cover -func=cov.out | grep "internal/service/" | awk '{sub("%","",$3); s+=$3; n++} END{ if (n==0) print 0; else print s/n }')
stream=$(go tool cover -func=cov.out | grep "internal/daemon/backend/claude/stream.go" | awk '{sub("%","",$3); s+=$3; n++} END{ if (n==0) print 0; else print s/n }')

echo "service coverage: ${svc}%"
echo "stream coverage: ${stream}%"

awk -v v="$svc" -v t="$THRESHOLD_SERVICE" 'BEGIN { exit (v+0 < t+0) ? 1 : 0 }' \
  || { echo "service coverage below threshold ${THRESHOLD_SERVICE}%"; exit 1; }

awk -v v="$stream" -v t="$THRESHOLD_STREAM" 'BEGIN { exit (v+0 < t+0) ? 1 : 0 }' \
  || { echo "stream parser coverage below threshold ${THRESHOLD_STREAM}%"; exit 1; }

echo "coverage thresholds met"

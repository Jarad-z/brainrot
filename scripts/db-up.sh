#!/usr/bin/env bash
set -euo pipefail
docker compose up -d postgres
echo "waiting for postgres healthy..."
until docker compose exec -T postgres pg_isready -U brainrot >/dev/null 2>&1; do
  sleep 1
done
echo "postgres ready at localhost:5432"

#!/usr/bin/env bash
set -euo pipefail
DB_URL="${DATABASE_URL:-postgres://brainrot:brainrot_dev@localhost:5433/brainrot?sslmode=disable}"
ACTION="${1:-up}"
shift || true
go run -tags 'postgres' github.com/golang-migrate/migrate/v4/cmd/migrate \
  -path ./migrations \
  -database "$DB_URL" \
  "$ACTION" "$@"
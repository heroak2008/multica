#!/usr/bin/env bash
set -euo pipefail

ENV_FILE="${1:-.env}"

if [ ! -f "$ENV_FILE" ]; then
  echo "Missing env file: $ENV_FILE"
  echo "Create .env from .env.example."
  exit 1
fi

set -a
# shellcheck disable=SC1090
. "$ENV_FILE"
set +a

DB_NAME="${DB_NAME:-multica}"
DB_USER="${DB_USER:-gaussdb}"
DB_PASSWORD="${DB_PASSWORD:-multica}"

export PGPASSWORD="$DB_PASSWORD"

echo "==> Ensuring shared openGauss container is running on localhost:5432..."
docker compose up -d postgres

echo "==> Waiting for openGauss to be ready..."
until docker compose exec -T postgres gs_isready -U "$DB_USER" -d postgres > /dev/null 2>&1; do
  sleep 1
done

echo "==> Ensuring database '$DB_NAME' exists..."
db_exists="$(docker compose exec -T postgres \
  gsql -U "$DB_USER" -d postgres -Atqc "SELECT 1 FROM pg_database WHERE datname = '$DB_NAME'")"

if [ "$db_exists" != "1" ]; then
  docker compose exec -T postgres \
    gsql -U "$DB_USER" -d postgres -v ON_ERROR_STOP=1 \
    -c "CREATE DATABASE \"$DB_NAME\"" \
    > /dev/null
fi

echo "✓ openGauss ready. Application database: $DB_NAME"

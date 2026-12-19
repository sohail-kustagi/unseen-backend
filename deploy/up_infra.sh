#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
MIGRATION_FILE="${REPO_ROOT}/migrations/0001_init_schemas.up.sql"

NETWORK_NAME="unseen-net"
PG_VOLUME="unseen-pgdata"
REDIS_VOLUME="unseen-redisdata"
PG_CONTAINER="unseen-postgres"
REDIS_CONTAINER="unseen-redis"

echo "[infra] Ensuring Docker network and volumes exist..."
docker network inspect "${NETWORK_NAME}" >/dev/null 2>&1 || docker network create "${NETWORK_NAME}" >/dev/null
docker volume inspect "${PG_VOLUME}" >/dev/null 2>&1 || docker volume create "${PG_VOLUME}" >/dev/null
docker volume inspect "${REDIS_VOLUME}" >/dev/null 2>&1 || docker volume create "${REDIS_VOLUME}" >/dev/null

if docker ps --format '{{.Names}}' | grep -qx "${PG_CONTAINER}"; then
  echo "[infra] ${PG_CONTAINER} already running."
elif docker ps -a --format '{{.Names}}' | grep -qx "${PG_CONTAINER}"; then
  echo "[infra] Starting existing ${PG_CONTAINER}..."
  docker start "${PG_CONTAINER}" >/dev/null
else
  echo "[infra] Launching ${PG_CONTAINER} (pgvector/pgvector:pg16)..."
  docker run -d \
    --name "${PG_CONTAINER}" \
    --network "${NETWORK_NAME}" \
    -e POSTGRES_USER=postgres \
    -e POSTGRES_PASSWORD=unseen_admin_dev \
    -e POSTGRES_DB=unseen_talent \
    -p 127.0.0.1:5432:5432 \
    -v "${PG_VOLUME}:/var/lib/postgresql/data" \
    --restart unless-stopped \
    pgvector/pgvector:pg16 >/dev/null
fi

if docker ps --format '{{.Names}}' | grep -qx "${REDIS_CONTAINER}"; then
  echo "[infra] ${REDIS_CONTAINER} already running."
elif docker ps -a --format '{{.Names}}' | grep -qx "${REDIS_CONTAINER}"; then
  echo "[infra] Starting existing ${REDIS_CONTAINER}..."
  docker start "${REDIS_CONTAINER}" >/dev/null
else
  echo "[infra] Launching ${REDIS_CONTAINER} (redis:7-alpine)..."
  docker run -d \
    --name "${REDIS_CONTAINER}" \
    --network "${NETWORK_NAME}" \
    -p 127.0.0.1:6379:6379 \
    -v "${REDIS_VOLUME}:/data" \
    --restart unless-stopped \
    redis:7-alpine redis-server --appendonly yes >/dev/null
fi

echo "[infra] Waiting for PostgreSQL readiness..."
READY=0
for i in $(seq 1 30); do
  if docker exec "${PG_CONTAINER}" pg_isready -U postgres -d unseen_talent >/dev/null 2>&1; then
    READY=1
    break
  fi
  sleep 1
done

if [ "${READY}" -ne 1 ]; then
  echo "[infra] ERROR: PostgreSQL did not become ready within 30s." >&2
  exit 1
fi

echo "[infra] Waiting for Redis readiness..."
docker exec "${REDIS_CONTAINER}" redis-cli ping >/dev/null

echo "[infra] Applying idempotent schema migration: ${MIGRATION_FILE}"
docker exec -i "${PG_CONTAINER}" psql -v ON_ERROR_STOP=1 -U postgres -d unseen_talent < "${MIGRATION_FILE}" >/dev/null

echo "[infra] Verification summary:"
docker exec "${PG_CONTAINER}" psql -U postgres -d unseen_talent -c "\dn"
docker exec "${PG_CONTAINER}" psql -U postgres -d unseen_talent -c "\dt blind_assessment.*"
echo "[infra] Done. Postgres (127.0.0.1:5432) and Redis (127.0.0.1:6379) are ready."

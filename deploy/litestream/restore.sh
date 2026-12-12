#!/usr/bin/env bash
set -euo pipefail

DB_PATH="${DB_PATH:-/opt/yw-attendance-engine/data/yudao.db}"
CFG_PATH="${CFG_PATH:-/opt/yw-attendance-engine/deploy/litestream/litestream.yml}"
ENV_FILE="${ENV_FILE:-/opt/yw-attendance-engine/.env}"

if [[ -f "${ENV_FILE}" ]]; then
  set -a
  # shellcheck disable=SC1090
  source "${ENV_FILE}"
  set +a
fi

echo "[restore] Stopping services before restore..."
systemctl stop litestream.service 2>/dev/null || true
systemctl stop yw-attendance.service 2>/dev/null || true

TS="$(date +%Y%m%d%H%M%S)"
for ext in "" "-wal" "-shm"; do
  if [[ -f "${DB_PATH}${ext}" ]]; then
    mv "${DB_PATH}${ext}" "${DB_PATH}${ext}.bak.${TS}"
    echo "[restore] Backed up ${DB_PATH}${ext} -> ${DB_PATH}${ext}.bak.${TS}"
  fi
done

mkdir -p "$(dirname "${DB_PATH}")"
echo "[restore] Restoring ${DB_PATH} from Cloudflare R2 via Litestream..."
litestream restore -config "${CFG_PATH}" -if-replica-exists -o "${DB_PATH}" "${DB_PATH}"

if [[ ! -f "${DB_PATH}" ]]; then
  echo "[restore] ERROR: Restore did not produce ${DB_PATH}" >&2
  exit 1
fi

if command -v sqlite3 >/dev/null 2>&1; then
  echo "[restore] Verifying SQLite integrity..."
  sqlite3 "${DB_PATH}" "PRAGMA integrity_check;"
fi

echo "[restore] Starting services..."
systemctl start yw-attendance.service
systemctl start litestream.service
echo "[restore] Done."

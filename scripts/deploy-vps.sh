#!/usr/bin/env bash
# Deploy Avandab to VPS using local cross-compilation.
# NEVER run 'go build' on the VPS (prevents OOM/swap exhaustion on 1GB instances).
set -euo pipefail

TARGET_HOST="${1:-avandab}"
REMOTE_DIR="/home/bhshrivastav/avandab"

# Trap to ensure local scratch files are cleaned up on exit
trap 'rm -f bin/server bin/server.gz' EXIT

echo "==> [1/6] Running pre-deploy checks locally..."
go vet ./...

echo "==> [2/6] Cross-compiling binary locally (Linux amd64)..."
# Stamp the git SHA so ?v= cache-busting marks real deploys, not restarts.
VERSION="$(git rev-parse --short HEAD)"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w -X main.Version=${VERSION}" -o bin/server ./cmd/server
echo "==> [3/6] Transferring binary to ${TARGET_HOST} with rsync..."
# --timeout=120: a stalled transfer must die loudly, never hang silently
# (a silent 10min rsync stall bit us on 2026-09-12; run unbuffered, not piped).
# Remove a stale server.new first: a rollback rehearsal can leave it as a
# symlink into bin/releases/, which rsync will not replace, and the chmod
# after the transfer then fails on a dangling link.
ssh "${TARGET_HOST}" "rm -f ${REMOTE_DIR}/bin/server.new"
rsync -avzP --timeout=120 bin/server "${TARGET_HOST}:${REMOTE_DIR}/bin/server.new"
ssh "${TARGET_HOST}" "chmod +x ${REMOTE_DIR}/bin/server.new"

echo "==> [4/6] Syncing templates and static assets to ${TARGET_HOST}..."
tar -czf - internal/templates internal/static | ssh "${TARGET_HOST}" "tar -xzf - -C ${REMOTE_DIR}"
# tar sync never deletes: drop files removed from the repo (router.js +
# datastar.js deleted 2026-09-12; SW precache breaks if stale files linger).
# Material-symbols font stack removed same day (never rendered anything).
ssh "${TARGET_HOST}" "rm -f ${REMOTE_DIR}/internal/static/js/router.js ${REMOTE_DIR}/internal/static/js/datastar.js ${REMOTE_DIR}/internal/static/css/material-symbols.css ${REMOTE_DIR}/internal/static/css/material-icons.css ${REMOTE_DIR}/internal/static/fonts/material-symbols-outlined.woff2 ${REMOTE_DIR}/internal/static/fonts/material-icons.woff2"

echo "==> [5/6] Backing up the database and swapping the binary..."
# Migrations run at startup, so a failed one leaves the service down
# (2026-12-22: migration 191 could not apply and avandab.com served 502).
# Take a DB backup and keep the previous binary before swapping.
ssh "${TARGET_HOST}" "cd ${REMOTE_DIR} && if command -v sqlite3 >/dev/null && [ -f transport.db ]; then sqlite3 transport.db \".backup transport.db.pre-deploy-\$(date +%Y%m%d-%H%M%S)\"; fi; cp -f bin/server bin/server.prev 2>/dev/null || true"
ssh "${TARGET_HOST}" "sudo systemctl stop avandab && mv -f ${REMOTE_DIR}/bin/server.new ${REMOTE_DIR}/bin/server && sudo systemctl start avandab"

echo "==> [6/6] Verifying health status..."
# Startup runs the migration chain; a slow migration is not a failure, so
# wait up to two minutes before deciding.
if ssh "${TARGET_HOST}" '
for i in $(seq 1 120); do
  if curl -sf http://localhost:8080/health > /dev/null; then
    echo "Health check passed!"
    exit 0
  fi
  sleep 1
done
echo "Health check timed out!" >&2
exit 1
'; then
  echo "==> Deploy complete! Service active and health check passed."
else
  echo "!! Health check failed - rolling back to the previous binary..." >&2
  ssh "${TARGET_HOST}" "sudo systemctl stop avandab && mv -f ${REMOTE_DIR}/bin/server.prev ${REMOTE_DIR}/bin/server && sudo systemctl start avandab && systemctl is-active avandab" >&2 || true
  echo "!! Rolled back. If the database was mid-migration, restore the newest ${REMOTE_DIR}/transport.db.pre-deploy-* backup before trusting it." >&2
  exit 1
fi

#!/usr/bin/env bash
# WALtch MySQL end-to-end test against MinIO (S3-compatible) storage.
#
# Requires the test stack from tests/docker-compose.yml to be running.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WALTCH="$ROOT/waltch"
RUN_DIR="$ROOT/tests/run/mysql-s3"

mkdir -p "$RUN_DIR"
cd "$RUN_DIR"

export STORAGE_BUCKET=waltch
export AWS_ACCESS_KEY_ID=minioadmin
export AWS_SECRET_ACCESS_KEY=minioadmin
export AWS_REGION=us-east-1
export STORAGE_ENDPOINT=http://127.0.0.1:9000

cat > config.yaml <<YAML
storage:
  type: s3
  bucket: \${STORAGE_BUCKET}
  region: \${AWS_REGION}
  endpoint: \${STORAGE_ENDPOINT}
  access_key: \${AWS_ACCESS_KEY_ID}
  secret_key: \${AWS_SECRET_ACCESS_KEY}
  use_path_style: true
databases:
  - type: mysql
    name: prod-mysql
    host: 127.0.0.1
    port: 3306
    user: backup_user
    password: backuppass
    backup:
      full_interval: 24h
      incremental: false
      retention_days: 14
      retention_min_full: 2
logging:
  level: info
  json: false
YAML

echo "==> [1/3] Running full backup to S3"
BACKUP_OUT=$($WALTCH backup --config config.yaml --instance prod-mysql)
echo "$BACKUP_OUT"
BACKUP_ID=$(echo "$BACKUP_OUT" | sed -n 's/.*backup_id=\([^ ]*\).*/\1/p')
if [ -z "$BACKUP_ID" ]; then
  echo "FAIL: no backup_id parsed" >&2
  exit 1
fi

echo "==> [2/3] Listing backups"
$WALTCH list --config config.yaml

echo "==> [3/3] Verifying backup $BACKUP_ID"
$WALTCH verify --config config.yaml --instance prod-mysql --backup-id "$BACKUP_ID"

echo "PASS: MySQL S3 E2E produced and verified backup $BACKUP_ID"

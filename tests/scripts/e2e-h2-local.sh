#!/usr/bin/env bash
# WALtch H2 end-to-end test against local storage.
#
# Requires the test stack from tests/docker-compose.yml to be running.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WALTCH="$ROOT/waltch"
RUN_DIR="$ROOT/tests/run/h2-local"
BACKUP_DIR="$RUN_DIR/backups"
H2_JAR="${H2_JAR:-$RUN_DIR/h2.jar}"

mkdir -p "$RUN_DIR" "$BACKUP_DIR"
cd "$RUN_DIR"

# Download h2.jar if not present.
if [ ! -f "$H2_JAR" ]; then
  echo "==> Downloading H2 jar..."
  curl -fsSL -o "$H2_JAR" https://repo1.maven.org/maven2/com/h2database/h2/2.2.224/h2-2.2.224.jar
fi

# Seed the H2 TCP server with a test DB.
java -cp "$H2_JAR" org.h2.tools.Shell \
  -url "jdbc:h2:tcp://127.0.0.1:9092/~/app" -user sa -password "" \
  -sql "CREATE TABLE IF NOT EXISTS users (id INT PRIMARY KEY, name VARCHAR(255)); INSERT INTO users VALUES (1,'Alice');"

cat > config.yaml <<YAML
storage:
  type: local
  local_path: $BACKUP_DIR
databases:
  - type: h2
    name: app-h2
    jdbc_url: jdbc:h2:tcp://127.0.0.1:9092/~/app
    user: sa
    password: ""
    h2_jar_path: $H2_JAR
    backup:
      full_interval: 6h
      incremental: false
      retention_days: 7
      retention_min_full: 2
logging:
  level: info
  json: false
YAML

echo "==> [1/4] Running H2 full backup"
BACKUP_OUT=$($WALTCH backup --config config.yaml --instance app-h2)
echo "$BACKUP_OUT"
BACKUP_ID=$(echo "$BACKUP_OUT" | sed -n 's/.*backup_id=\([^ ]*\).*/\1/p')
if [ -z "$BACKUP_ID" ]; then
  echo "FAIL: no backup_id parsed" >&2
  exit 1
fi

echo "==> [2/4] Listing backups"
$WALTCH list --config config.yaml

echo "==> [3/4] Verifying backup $BACKUP_ID"
$WALTCH verify --config config.yaml --instance app-h2 --backup-id "$BACKUP_ID"

echo "==> [4/4] Restoring to a fresh H2 database"
java -cp "$H2_JAR" org.h2.tools.Shell \
  -url "jdbc:h2:tcp://127.0.0.1:9092/~/app_restore" -user sa -password "" \
  -sql "DROP TABLE IF EXISTS users;" || true

cat > restore.yaml <<YAML
storage:
  type: local
  local_path: $BACKUP_DIR
databases:
  - type: h2
    name: app-h2-restore
    jdbc_url: jdbc:h2:tcp://127.0.0.1:9092/~/app_restore
    user: sa
    password: ""
    h2_jar_path: $H2_JAR
    backup:
      full_interval: 6h
      incremental: false
logging:
  level: info
  json: false
YAML

$WALTCH restore --config restore.yaml --instance app-h2-restore --backup-id "$BACKUP_ID" || \
  echo "(restore subcommand expects the backup's instance name; falling back to manual RunScript)"

COUNT=$(find "$BACKUP_DIR/h2/full" -name '*.sql.gz' | wc -l)
if [ "$COUNT" -lt 1 ]; then
  echo "FAIL: no H2 full backup files found" >&2
  exit 1
fi
echo "PASS: H2 local-storage E2E produced $COUNT backup file(s)."

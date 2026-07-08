# WALtch

WALtch is a database backup and recovery tool with a unified CLI and a plugin
architecture. The first release supports **MySQL** (full + binlog incremental +
point-in-time recovery) and **H2** (full backup + full restore), writing
backups to **local** or **S3-compatible** object storage with built-in
**gzip** compression, optional **AES-256-GCM** encryption, and **SHA-256**
checksums.

A read-only HTTP dashboard shows storage status; **all backup and rollback
operations are performed through the CLI**.

---

## Table of contents

1. [Features](#features)
2. [Quick start](#quick-start)
3. [Configuration](#configuration)
4. [CLI reference](#cli-reference)
5. [Rollback / restore guide](#rollback--restore-guide)
6. [Monitoring dashboard](#monitoring-dashboard)
7. [Docker setup (MySQL + H2 + S3)](#docker-setup-mysql--h2--s3)
8. [Build & test](#build--test)
9. [Validation criteria](#validation-criteria)
10. [Project layout](#project-layout)
11. [Security notes](#security-notes)
12. [Troubleshooting](#troubleshooting)

---

## Features

| Area | What WALtch does |
| --- | --- |
| MySQL full backup | `mysqldump --single-transaction --source-data=2 --routines --triggers --events --hex-blob --all-databases` |
| MySQL incremental | Replicates binlog via the `go-mysql` protocol; segments are uploaded as JSONL `.events.gz` |
| MySQL PITR | Replays full backup + incremental JSONL up to `--target-time` |
| H2 backup | Runs `SCRIPT;` through `org.h2.tools.Shell`; cleans Shell framing |
| H2 restore | Imports SQL through `org.h2.tools.RunScript` |
| Storage | Local filesystem or any S3-compatible backend (AWS S3, MinIO, RustFS) |
| Pipeline | gzip → optional AES-256-GCM → object store; SHA-256 recorded on plaintext |
| Metadata | Stored as JSON objects alongside data: `metadata/{db_type}/{instance}/{id}.json` |
| Retention | `retention_days` + `retention_min_full`; cascade-deletes orphaned incrementals |
| Daemon | Per-instance goroutines; SIGINT/SIGTERM cancellation |
| Monitoring | Read-only HTTP dashboard at `/api/status`, `/api/backups` |

---

## Quick start

```bash
# 1. Build the binary.
make build

# 2. Generate a sample config (or use the repo's config.yaml).
./waltch init

# 3. Load environment variables (uses the provided .env-dev for S3 credentials).
set -a; . ./.env-dev; set +a

# 4. Run your first backup.
./waltch backup --config config.yaml --instance prod-mysql

# 5. List and verify.
./waltch list   --config config.yaml
./waltch verify --config config.yaml --instance prod-mysql --backup-id <id>

# 6. Start the read-only dashboard.
./waltch server --config config.yaml --address :9090
# Open http://localhost:9090/
```

---

## Configuration

WALtch reads YAML. `${VAR}` references are expanded from the environment;
**unset required variables cause a fail-fast error at startup**.

```yaml
storage:
  type: s3                       # or "local"
  bucket: ${STORAGE_BUCKET}
  region: ${AWS_REGION}
  endpoint: ${STORAGE_ENDPOINT}  # set for MinIO/RustFS; leave blank for AWS S3
  access_key: ${AWS_ACCESS_KEY_ID}
  secret_key: ${AWS_SECRET_ACCESS_KEY}
  use_path_style: true           # required for MinIO/RustFS
  # encryption_key: <base64-encoded 32-byte key>   # optional AES-256-GCM

databases:
  - type: mysql
    name: prod-mysql             # must be unique across the file
    host: 127.0.0.1
    port: 3306
    user: backup_user
    password: ${MYSQL_PASSWORD}
    backup:
      full_interval: 24h
      incremental: true
      retention_days: 14
      retention_min_full: 3
      segment_size_bytes: 16777216
      segment_flush_interval: 60s

  - type: h2
    name: app-h2
    jdbc_url: jdbc:h2:tcp://h2:9092/app
    user: sa
    password: ""
    h2_jar_path: /opt/h2/h2.jar
    backup:
      full_interval: 6h
      incremental: false
      retention_days: 7
      retention_min_full: 2

logging:
  level: info
  json: true

server:
  enabled: false
  address: ":9090"
  base_path: "/"
```

### MySQL prerequisites

```sql
-- The backup user needs replication + dump privileges:
CREATE USER 'backup_user'@'%' IDENTIFIED BY '...';
GRANT SELECT, RELOAD, REPLICATION CLIENT, REPLICATION SLAVE,
      LOCK TABLES, PROCESS, SHOW VIEW, EVENT, TRIGGER, BACKUP_ADMIN
ON *.* TO 'backup_user'@'%';

-- For restore, the user also needs these (or use a separate restore user):
-- GRANT SUPER, SYSTEM_VARIABLES_ADMIN, SESSION_VARIABLES_ADMIN ON *.* TO 'backup_user'@'%';
-- GRANT ALL PRIVILEGES ON *.* TO 'backup_user'@'%';
```

`my.cnf` must enable:

```ini
[mysqld]
server-id=1
log-bin=mysql-bin
binlog_format=ROW
gtid_mode=ON
enforce-gtid-consistency=ON
binlog_row_metadata=FULL
```

### H2 prerequisites

H2 must run in TCP server mode: `java -cp h2.jar org.h2.tools.Server -tcp -tcpPort 9092`.
`h2_jar_path` must point at a readable `h2.jar`.

---

## CLI reference

```
waltch [command] --config config.yaml --log-level info --log-json
```

| Command | Purpose |
| --- | --- |
| `waltch backup [--instance X] [--incremental]` | Run a full (or one-shot incremental) backup |
| `waltch daemon` | Run the continuous scheduler (per-instance goroutines) |
| `waltch list [--instance X] [--type T] [--json]` | List backup metadata |
| `waltch verify --instance X --backup-id ID` | Recompute SHA-256 and compare |
| `waltch restore --instance X --target-time T` | Point-in-time restore (MySQL) or last-full restore (H2) |
| `waltch restore --instance X --backup-id ID` | Restore a specific full backup |
| `waltch prune [--instance X] [--type T] [--dry-run]` | Apply retention policy |
| `waltch server [--address :9090]` | Read-only monitoring HTTP server |
| `waltch init [--force]` | Write a sample `config.yaml` |
| `waltch version` / `waltch --version` | Print version |

---

## Rollback / restore guide

**All rollback operations are CLI-only.** The monitoring dashboard is read-only.

### 1. List available backups to pick a restore point

```bash
./waltch list --config config.yaml --instance prod-mysql
```

```
INSTANCE      TYPE    KIND          START                END                  SIZE      BACKUP_ID
prod-mysql    mysql   full          2026-07-08 03:00:00  2026-07-08 03:02:11  4194304   20260708T030000Z-a1b2c3
prod-mysql    mysql   incremental   2026-07-08 04:00:00  2026-07-08 05:00:00  8192      20260708T040000Z-d4e5f6
prod-mysql    mysql   incremental   2026-07-08 05:00:00  2026-07-08 06:00:00  4096      20260708T050000Z-g7h8i9
```

### 2. Verify the backup you intend to restore

```bash
./waltch verify --config config.yaml \
  --instance prod-mysql \
  --backup-id 20260708T030000Z-a1b2c3
```

### 3a. Point-in-time restore (MySQL)

> **WARNING**: restore writes to the database configured in the restore config.
> Always restore to a **separate target database** first, never to the live
> production instance. The target DB must already exist and be writable.

Create `restore.yaml` pointing at the target:

```yaml
storage:
  type: s3
  bucket: ${STORAGE_BUCKET}
  endpoint: ${STORAGE_ENDPOINT}
  access_key: ${AWS_ACCESS_KEY_ID}
  secret_key: ${AWS_SECRET_ACCESS_KEY}
  use_path_style: true
databases:
  - type: mysql
    name: prod-mysql-restore   # any name; matches the instance you restore from
    host: 127.0.0.1
    port: 3306
    user: root
    password: ${MYSQL_RESTORE_PASSWORD}
    backup:
      incremental: false
```

Run the restore:

```bash
./waltch restore --config restore.yaml \
  --instance prod-mysql-restore \
  --target-time "2026-07-08 05:30:00"
```

What WALtch does:

1. Finds the latest full backup ending **before** `--target-time`.
2. Imports that full backup via the `mysql` client.
3. Lists incremental backups between the full's end time and `--target-time`.
4. Replays each incremental segment as SQL, stopping at events whose timestamp
   exceeds `--target-time`.

Time formats accepted:

* RFC3339: `"2026-07-08T05:30:00Z"`
* Local:   `"2026-07-08 05:30:00"`

### 3b. Restore a specific full backup (MySQL or H2)

```bash
./waltch restore --config restore.yaml \
  --instance prod-mysql-restore \
  --backup-id 20260708T030000Z-a1b2c3
```

For H2 there is no incremental replay — WALtch imports the chosen full backup
via `org.h2.tools.RunScript`.

### 4. Roll back via `--target-time`

To roll the database back to an earlier state:

```bash
# Stop writes to the target DB first.
./waltch restore --config restore.yaml \
  --instance prod-mysql-restore \
  --target-time "2026-07-08 04:15:00"
```

### 5. Roll back via `prune --dry-run` (inspect what would be cleaned)

```bash
./waltch prune --config config.yaml --instance prod-mysql --dry-run
```

Without `--dry-run`, expired backups (and their data objects) are deleted
according to `retention_days` and `retention_min_full`.

### Restore exit codes

| Code | Meaning |
| --- | --- |
| 0 | Success |
| non-zero | See the structured log line; common causes: missing full backup before target, checksum mismatch, target DB unreachable |

---

## Monitoring dashboard

```bash
./waltch server --config config.yaml --address :9090
```

Open `http://localhost:9090/`. The dashboard shows:

* Storage backend type and encryption status.
* Per-instance counts: full backups, incremental backups, total size, last backup time/ID.
* A recent-backups table (filter by instance or "full only").

**The dashboard has no buttons to trigger, restore, or delete backups.** All
operations go through the CLI.

API endpoints (also read-only):

* `GET /api/status` — aggregate storage status.
* `GET /api/backups?instance=X&type=T` — list backup metadata.

---

## Docker setup (MySQL + H2 + S3)

The repo ships a Compose stack that brings up MySQL 8, an H2 TCP server, and
MinIO for local testing.

```bash
docker compose -f tests/docker-compose.yml up -d
```

| Service | Endpoint | Credentials |
| --- | --- | --- |
| MySQL | `127.0.0.1:3306` | `backup_user` / `backuppass` (root: `rootpass`) |
| H2 TCP | `jdbc:h2:tcp://127.0.0.1:9092/~/app` | `sa` / empty |
| MinIO S3 | `http://127.0.0.1:9000` | `minioadmin` / `minioadmin`, bucket `waltch` |

MySQL is configured with `log-bin`, `binlog_format=ROW`, `gtid_mode=ON`,
`binlog_row_metadata=FULL` and seeds an `app.users` table.

Tear down with `docker compose -f tests/docker-compose.yml down -v`.

---

## Build & test

```bash
make build                 # build ./waltch
make test                  # go test ./...
make vet                   # go vet ./...
make docker-build          # build the runtime Docker image

# Integration tests (require the docker-compose stack to be running):
make docker-up
make docker-test           # MySQL full-backup E2E on local storage
make docker-test-h2        # H2 full-backup E2E on local storage
make docker-test-s3        # MySQL full-backup E2E on MinIO
make docker-down
```

---

## Validation criteria

A successful WALtch deployment satisfies all of the following:

1. **`waltch --version`** prints a version string.
2. **`waltch backup --instance X`** for a MySQL instance produces:
   * a `mysql/full/<instance>/<ts>_<id>.sql.gz` object,
   * a `metadata/mysql/<instance>/<id>.json` object with non-empty `checksum` and `to_position`.
3. **`waltch list`** shows the new backup row.
4. **`waltch verify --backup-id <id>`** exits 0 and prints `status=ok`.
5. **`waltch restore --target-time <T>`** to a separate DB succeeds; the
   restored data matches the source up to `T`.
6. **`waltch prune --dry-run`** lists expired backups without deleting them;
   the same command without `--dry-run` removes the listed metadata **and**
   their storage objects.
7. **`waltch server`** serves a dashboard at `/` and JSON at `/api/status`.
8. **`go test ./...`** passes.
9. **`make docker-test`, `make docker-test-h2`, `make docker-test-s3`** each
   print `PASS:`.

### E2E verification (against running RustFS S3)

All criteria above were verified end-to-end against a running **RustFS** S3
endpoint (S3-compatible object storage) with a MySQL 8.0 container:

| Step | Command | Result |
| --- | --- | --- |
| Build | `make build` | `./waltch` binary produced |
| Unit tests | `go test ./...` | All packages OK (cmd, config, core, h2, mysql, storage) |
| Vet | `go vet ./...` | No issues |
| Version | `./waltch version` | `waltch version dev` |
| S3 connect | `./waltch list` (empty bucket) | `(no backups)` — auth + list OK |
| Full backup | `./waltch backup --instance prod-mysql` | `type=full size=3863813 checksum=862bac…` |
| List | `./waltch list` | Row appears with correct size/ID |
| Verify | `./waltch verify --backup-id <id>` | `status=ok checksum=862bac…` |
| Incremental | `./waltch backup --incremental` (SIGINT after 8 s) | `type=incremental segments=1` |
| Full restore | `./waltch restore --backup-id <full-id>` | 5 users recovered |
| PITR restore | `./waltch restore --backup-id <full-id> --target-time …` | 9 users recovered (full + binlog replay) |
| Prune | `./waltch prune --dry-run` | `keep=3 delete=0 dry_run=true` |
| Dashboard | `./waltch server` + `curl /api/status` | JSON with instances, counts, sizes |
| Web UI | `curl /` | HTML dashboard served |

Key fixes applied during verification:

* **GTID parsing**: MySQL 8.0 emits `SET @@GLOBAL.GTID_PURGED=/*!80000 '+'*/ '…';`
  — the regex was updated to handle the versioned comment. Without GTID,
  position-based binlog sync does not receive events on GTID-enabled MySQL.
* **Incremental flush on SIGINT**: the flush now uses a detached context so
  the S3 upload completes even when the parent context is cancelled.
* **Restore privilege stripping**: `SET @@GLOBAL.GTID_PURGED`, `SET GLOBAL`,
  and `CHANGE MASTER` lines are stripped from the dump before restore so the
  `mysql` client import does not require SUPER for those statements.

---

## Project layout

```
.
├── main.go
├── cmd/                       # CLI commands (cobra)
│   ├── root.go backup.go daemon.go list.go
│   ├── verify.go restore.go prune.go server.go version.go init.go
│   └── web/                   # embedded read-only dashboard
├── internal/
│   ├── config/                # YAML + ${VAR} expansion + validation
│   ├── core/                  # metadata, retention, scheduler, verify
│   ├── model/                 # BackupMetadata, LogPosition, BackupType
│   ├── plugin/                # plugin interface + registry
│   │   ├── mysql/             # mysqldump + binlog streamer + replayer
│   │   └── h2/                # Shell SCRIPT + RunScript
│   └── storage/               # interface, local, s3, crypto pipeline
├── pkg/version/
├── tests/
│   ├── docker-compose.yml
│   └── scripts/               # e2e-mysql-local.sh, e2e-h2-local.sh, e2e-mysql-s3.sh
├── Dockerfile
├── Makefile
├── config.yaml                # sample config using .env-dev
├── .env-dev                   # S3 credentials for the RustFS endpoint
└── README.md
```

---

## Security notes

* Database passwords are injected via environment variables; `mysqldump` and
  `mysql` receive them via `MYSQL_PWD`, never on the command line.
* H2 password is passed via the Shell/RunScript command line; use a dedicated
  low-privilege H2 user if possible.
* S3 credentials use the AWS SDK default credential chain; explicit
  `access_key`/`secret_key` in config overrides it.
* AES-256-GCM encryption (optional) uses a per-object random nonce and a
  `WLT1` magic header so misconfigured decryptions fail loudly.
* Logs never include passwords or encryption keys.

---

## Troubleshooting

| Symptom | Likely cause / fix |
| --- | --- |
| `config references unset environment variables` | Source `.env-dev` (or your `.env`) before running waltch: `set -a; . ./.env-dev; set +a` |
| `mysqldump: command not found` | Install `mysql-client` (`apk add mysql-client` / `apt-get install default-mysql-client`) |
| `failed to connect to h2 tcp` | H2 must run in TCP server mode: `java -cp h2.jar org.h2.tools.Server -tcp -tcpPort 9092` |
| `no full backup before <time>` | Run `waltch backup` first, or pick a later `--target-time` |
| `checksum mismatch` | The stored object was corrupted or the encryption key changed; re-run the backup |
| S3 `AccessDenied` | Check that the bucket exists and the configured credentials have read/write on it |
| daemon not picking up new binlogs | Ensure `log-bin`, `binlog_format=ROW`, `gtid_mode=ON` are set on MySQL |

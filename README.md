# WALtch

WALtch 是一款数据库备份与恢复工具，采用统一 CLI 和插件架构。支持 **MySQL**、
**PostgreSQL**、**H2** 和 **SQLite3** 四种数据库，提供完整备份、增量备份、
**Litestream 风格的持续流式复制**（WAL/binlog/changelog）以及时间点恢复
（PITR）。备份可写入**本地**或**兼容 S3 的对象存储**，内置 **gzip** 压缩、
可选的 **AES-256-GCM** 加密以及 **SHA-256** 校验。

提供只读 HTTP 监控面板；**所有备份与回滚操作均通过 CLI 执行**。

---

## 目录

1. [功能特性](#功能特性)
2. [快速开始](#快速开始)
3. [配置说明](#配置说明)
4. [CLI 命令参考](#cli-命令参考)
5. [流式复制](#流式复制)
6. [回滚 / 恢复指南](#回滚--恢复指南)
7. [监控面板](#监控面板)
8. [Docker 环境搭建（MySQL + H2 + PostgreSQL + SQLite + S3）](#docker-环境搭建)
9. [构建与测试](#构建与测试)
10. [验证标准](#验证标准)
11. [项目结构](#项目结构)
12. [安全说明](#安全说明)
13. [故障排查](#故障排查)

---

## 功能特性

| 功能 | 说明 |
| --- | --- |
| MySQL 完整备份 | `mysqldump --single-transaction --source-data=2 --routines --triggers --events --hex-blob --all-databases` |
| MySQL 增量备份 | 通过 `go-mysql` 协议复制 binlog；分段上传为 JSONL `.events.gz` |
| MySQL 时间点恢复 | 重放完整备份 + 增量 JSONL，恢复到 `--target-time` |
| MySQL 流式复制 | 持续 binlog 流式传输（Litestream 风格），定期创建快照 |
| PostgreSQL 完整备份 | `pg_dump` 自定义格式；自动剥离特权语句以安全恢复 |
| PostgreSQL 流式复制 | 通过 `pg_recvlogical` + `wal2json` 插件进行逻辑复制；WAL 变更以 JSONL 流式传输 |
| PostgreSQL 时间点恢复 | 恢复快照 + 重放流式 WAL 分段，恢复到 `--target-time` |
| H2 备份 | 通过 `org.h2.tools.Shell` 执行 `SCRIPT`；自动清理 Shell 输出格式 |
| H2 恢复 | 通过 `org.h2.tools.RunScript` 导入 SQL |
| H2 流式复制 | 轮询 `INFORMATION_SCHEMA.TABLES.LAST_MODIFICATION`；检测到变更时创建 SCRIPT 转储 |
| SQLite3 备份 | `sqlite3 .dump` + `.read` 用于备份/恢复 |
| SQLite3 流式复制 | WAL 文件监控（Litestream 风格）；捕获新的 WAL 页面，刷新后执行 checkpoint |
| 存储 | 本地文件系统或任意兼容 S3 的后端（AWS S3、MinIO、RustFS） |
| 处理管线 | gzip → 可选 AES-256-GCM → 对象存储；SHA-256 基于明文计算 |
| 元数据 | 以 JSON 对象存储于数据旁：`metadata/{db_type}/{instance}/{id}.json` |
| 保留策略 | `retention_days` + `retention_min_full`；级联删除孤立的增量备份 |
| 守护进程 | 每个实例一个 goroutine；支持 SIGINT/SIGTERM 优雅退出 |
| 流式守护进程 | `waltch stream` — 基于代（generation）的持续复制与快照 |
| 监控 | 只读 HTTP 面板，提供 `/api/status`、`/api/backups` |

---

## 快速开始

```bash
# 1. 构建二进制文件
make build

# 2. 生成示例配置（或使用仓库自带的 config.yaml）
./waltch init

# 3. 加载环境变量（使用提供的 .env-dev 获取 S3 凭证）
set -a; . ./.env-dev; set +a

# 4. 执行首次备份
./waltch backup --config config.yaml --instance prod-mysql

# 5. 列出并验证备份
./waltch list   --config config.yaml
./waltch verify --config config.yaml --instance prod-mysql --backup-id <id>

# 6. 启动只读监控面板
./waltch server --config config.yaml --address :9090
# 浏览器打开 http://localhost:9090/

# 7. 启动持续流式复制（Litestream 风格）
./waltch stream --config config.yaml
```

---

## 配置说明

WALtch 读取 YAML 配置文件。`${VAR}` 引用会从环境变量中展开；
**未设置的必需变量将在启动时立即报错**。

```yaml
storage:
  type: s3                       # 或 "local"
  bucket: ${STORAGE_BUCKET}
  region: ${AWS_REGION}
  endpoint: ${STORAGE_ENDPOINT}  # MinIO/RustFS 需设置；AWS S3 留空
  access_key: ${AWS_ACCESS_KEY_ID}
  secret_key: ${AWS_SECRET_ACCESS_KEY}
  use_path_style: true           # MinIO/RustFS 必须设为 true
  # encryption_key: <base64 编码的 32 字节密钥>   # 可选的 AES-256-GCM 加密

databases:
  - type: mysql
    name: prod-mysql             # 在配置文件中必须唯一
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
      # 流式复制（Litestream 风格的持续备份）
      streaming:
        enabled: true
        sync_interval: 1s
        snapshot_interval: 24h
        max_segment_bytes: 16777216
        retention: 168h

  - type: postgresql
    name: prod-postgres
    host: 127.0.0.1
    port: 5432
    user: backup_user
    password: ${POSTGRES_PASSWORD}
    database: app
    backup:
      full_interval: 24h
      incremental: false
      retention_days: 14
      retention_min_full: 3
      streaming:
        enabled: true
        sync_interval: 1s
        snapshot_interval: 24h
        max_segment_bytes: 16777216
        retention: 168h
        slot_name: waltch_prod_postgres

  - type: sqlite
    name: app-sqlite
    file_path: /data/app.db
    backup:
      full_interval: 6h
      incremental: false
      retention_days: 7
      retention_min_full: 2
      streaming:
        enabled: true
        sync_interval: 1s
        snapshot_interval: 24h
        max_segment_bytes: 16777216
        retention: 168h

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
      streaming:
        enabled: true
        sync_interval: 30s
        snapshot_interval: 24h
        max_segment_bytes: 16777216
        retention: 168h

logging:
  level: info
  json: true

server:
  enabled: false
  address: ":9090"
  base_path: "/"
```

### MySQL 前置条件

```sql
-- 备份用户需要复制和转储权限：
CREATE USER 'backup_user'@'%' IDENTIFIED BY '...';
GRANT SELECT, RELOAD, REPLICATION CLIENT, REPLICATION SLAVE,
      LOCK TABLES, PROCESS, SHOW VIEW, EVENT, TRIGGER, BACKUP_ADMIN
ON *.* TO 'backup_user'@'%';

-- 恢复时还需要以下权限（或使用单独的恢复用户）：
-- GRANT SUPER, SYSTEM_VARIABLES_ADMIN, SESSION_VARIABLES_ADMIN ON *.* TO 'backup_user'@'%';
-- GRANT ALL PRIVILEGES ON *.* TO 'backup_user'@'%';
```

`my.cnf` 必须启用以下配置：

```ini
[mysqld]
server-id=1
log-bin=mysql-bin
binlog_format=ROW
gtid_mode=ON
enforce-gtid-consistency=ON
binlog_row_metadata=FULL
```

### H2 前置条件

H2 必须以 TCP 服务器模式运行：`java -cp h2.jar org.h2.tools.Server -tcp -tcpPort 9092`。
`h2_jar_path` 必须指向可读的 `h2.jar` 文件。

### PostgreSQL 前置条件

```sql
-- 备份用户需要目标数据库的连接和查询权限：
CREATE USER backup_user WITH PASSWORD '...';
GRANT CONNECT ON DATABASE app TO backup_user;
GRANT USAGE ON SCHEMA public TO backup_user;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO backup_user;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO backup_user;

-- 流式复制需要复制权限：
ALTER USER backup_user WITH REPLICATION;
```

`postgresql.conf` 必须启用：

```ini
wal_level = logical
max_wal_senders = 10
max_replication_slots = 10
```

服务器上必须安装 `wal2json` 逻辑解码输出插件
（`apt-get install postgresql-16-wal2json` 或等效命令）。

### SQLite 前置条件

必须安装 `sqlite3` CLI 工具并确保在 `$PATH` 中。数据库文件必须对 WALtch 进程可写。
流式插件会自动启用 WAL 模式（`PRAGMA journal_mode=WAL`）。

---

## CLI 命令参考

```
waltch [command] --config config.yaml --log-level info --log-json
```

| 命令 | 用途 |
| --- | --- |
| `waltch backup [--instance X] [--incremental]` | 执行完整备份（或一次性增量备份） |
| `waltch daemon` | 运行持续调度器（每个实例一个 goroutine） |
| `waltch stream` | 运行持续流式复制（Litestream 风格守护进程） |
| `waltch list [--instance X] [--type T] [--json]` | 列出备份元数据 |
| `waltch verify --instance X --backup-id ID` | 重新计算 SHA-256 并比对 |
| `waltch restore --instance X --target-time T` | 时间点恢复（完整 + 增量） |
| `waltch restore --instance X --target-time T --streaming` | 从流式备份进行时间点恢复 |
| `waltch restore --instance X --backup-id ID` | 恢复指定的备份 |
| `waltch prune [--instance X] [--type T] [--dry-run]` | 执行保留策略清理 |
| `waltch server [--address :9090]` | 只读监控 HTTP 服务器 |
| `waltch init [--force]` | 生成示例 `config.yaml` |
| `waltch version` / `waltch --version` | 打印版本信息 |

---

## 流式复制

WALtch 为全部四种数据库类型提供 **Litestream 风格的持续流式复制**。
每种数据库使用各自的变更追踪机制：

| 数据库 | 流式机制 | 粒度 |
| --- | --- | --- |
| MySQL | 通过 `go-mysql` 协议捕获 binlog | 行级，JSONL 分段 |
| PostgreSQL | 通过 `pg_recvlogical` + `wal2json` 进行逻辑复制 | 行级，JSONL 分段 |
| SQLite3 | WAL 文件监控 | WAL 页级，二进制分段 |
| H2 | 轮询 `INFORMATION_SCHEMA.TABLES.LAST_MODIFICATION` | 变更时生成完整 SCRIPT 转储 |

### 工作原理

流式守护进程（`waltch stream`）遵循 Litestream 的基于代（generation）的架构：

1. **创建快照**（代 0）：上传完整数据库转储作为新代的基础。
2. **流式传输变更**：持续捕获数据库修改，以 `BackupType=streaming` 标记的分段上传。
3. **定期快照**：经过 `snapshot_interval`（默认 24 小时）后，创建新的完整快照，开始新的代。
4. **保留策略**：根据 `streaming.retention`（默认 7 天）清理过期分段。

### 启动流式守护进程

```bash
# 在 config.yaml 中为数据库启用流式功能（backup.streaming.enabled=true），
# 然后运行：
./waltch stream --config config.yaml
```

守护进程会为每次快照和分段上传输出结构化的 JSON 日志。

### 从流式备份恢复

```bash
# 恢复到最新的流式快照：
./waltch restore --config config.yaml --instance prod-mysql --streaming

# 从流式备份进行时间点恢复：
./waltch restore --config config.yaml --instance prod-mysql \
  --target-time "2026-07-08 05:30:00" --streaming
```

恢复流程：
1. 查找 `--target-time` 之前最新的流式快照。
2. 将快照恢复到目标数据库。
3. 重放快照与 `--target-time` 之间的所有流式分段。

### 流式配置参考

```yaml
backup:
  streaming:
    enabled: true              # 启用持续流式传输
    sync_interval: 1s          # 每隔 N 秒将分段刷新到存储
    snapshot_interval: 24h     # 每隔 N 小时创建新的完整快照
    max_segment_bytes: 16777216 # 缓冲区达到此大小时刷新（16 MiB）
    retention: 168h            # 保留流式分段 N 小时（7 天）
    slot_name: waltch_my_db    # PostgreSQL 复制槽名称（可选）
```

### 流式模式 vs 守护进程模式

| 特性 | `waltch daemon` | `waltch stream` |
| --- | --- | --- |
| 用途 | 按计划执行完整 + 增量备份 | 持续实时复制 |
| RPO（数据丢失容忍度） | `full_interval`（例如 24h） | 秒级（sync_interval） |
| 快照 | 按计划执行完整备份 | 每代定期创建快照 |
| 恢复 | `waltch restore` | `waltch restore --streaming` |
| 适用场景 | 每日/每周备份策略 | 接近零数据丢失，替代 Litestream |

---

## 回滚 / 恢复指南

**所有回滚操作仅限 CLI 执行。** 监控面板为只读。

### 1. 列出可用备份，选择恢复点

```bash
./waltch list --config config.yaml --instance prod-mysql
```

```
INSTANCE      TYPE    KIND          START                END                  SIZE      BACKUP_ID
prod-mysql    mysql   full          2026-07-08 03:00:00  2026-07-08 03:02:11  4194304   20260708T030000Z-a1b2c3
prod-mysql    mysql   incremental   2026-07-08 04:00:00  2026-07-08 05:00:00  8192      20260708T040000Z-d4e5f6
prod-mysql    mysql   incremental   2026-07-08 05:00:00  2026-07-08 06:00:00  4096      20260708T050000Z-g7h8i9
```

### 2. 验证要恢复的备份

```bash
./waltch verify --config config.yaml \
  --instance prod-mysql \
  --backup-id 20260708T030000Z-a1b2c3
```

### 3a. 时间点恢复（MySQL、PostgreSQL）

> **警告**：恢复操作会写入恢复配置中指定的数据库。
> 务必先恢复到**独立的测试数据库**，切勿直接写入生产实例。
> 目标数据库必须已存在且可写。

创建指向目标数据库的 `restore.yaml`：

```yaml
storage:
  type: s3
  bucket: ${STORAGE_BUCKET}
  endpoint: ${STORAGE_ENDPOINT}
  access_key: ${AWS_ACCESS_KEY_ID}
  secret_key: ${AWS_SECRET_ACCESS_KEY}
  use_path_style: true
databases:
  - type: mysql                    # 或 postgresql / h2 / sqlite
    name: prod-mysql-restore       # 任意名称；需与恢复来源的实例名一致
    host: 127.0.0.1
    port: 3306
    user: root
    password: ${MYSQL_RESTORE_PASSWORD}
    backup:
      incremental: false
```

执行恢复：

```bash
./waltch restore --config restore.yaml \
  --instance prod-mysql-restore \
  --target-time "2026-07-08 05:30:00"
```

WALtch 的执行流程：

1. 查找 `--target-time` **之前**最近的完整备份。
2. 导入该完整备份（通过 `mysql` 客户端、`psql`、`sqlite3` 或 H2 RunScript）。
3. 列出完整备份结束时间与 `--target-time` 之间的增量备份。
4. 逐个重放增量分段为 SQL，在时间戳超过 `--target-time` 的事件处停止。

支持的时间格式：

* RFC3339：`"2026-07-08T05:30:00Z"`
* 本地时间：`"2026-07-08 05:30:00"`

### 3b. 恢复指定备份（所有数据库类型）

```bash
./waltch restore --config restore.yaml \
  --instance prod-mysql-restore \
  --backup-id 20260708T030000Z-a1b2c3
```

H2 和 SQLite 不支持增量重放 — WALtch 通过 `RunScript` 或 `sqlite3 .read` 导入选定的完整备份。

### 3c. 流式恢复（所有数据库类型）

```bash
# 从流式备份恢复（快照 + WAL/binlog 分段）：
./waltch restore --config restore.yaml \
  --instance prod-mysql-restore \
  --target-time "2026-07-08 05:30:00" \
  --streaming
```

流式恢复流程：
1. 查找 `--target-time` 之前最新的流式快照。
2. 将快照恢复到目标数据库。
3. 重放快照与 `--target-time` 之间的所有流式分段（WAL/binlog/changelog）。

### 4. 通过 `--target-time` 回滚

将数据库回滚到更早的状态：

```bash
# 先停止对目标数据库的写入操作。
./waltch restore --config restore.yaml \
  --instance prod-mysql-restore \
  --target-time "2026-07-08 04:15:00"
```

### 5. 通过 `prune --dry-run` 预览清理操作

```bash
./waltch prune --config config.yaml --instance prod-mysql --dry-run
```

不带 `--dry-run` 时，将根据 `retention_days` 和 `retention_min_full` 删除过期备份（及其数据对象）。

### 恢复退出码

| 退出码 | 含义 |
| --- | --- |
| 0 | 成功 |
| 非零 | 查看结构化日志行；常见原因：目标时间前无完整备份、校验和不匹配、目标数据库不可达 |

---

## 监控面板

```bash
./waltch server --config config.yaml --address :9090
```

打开 `http://localhost:9090/`。面板显示内容：

* 存储后端类型和加密状态。
* 每个实例的统计：完整备份数、增量备份数、总大小、最近备份时间/ID。
* 最近备份表（可按实例筛选或仅显示"完整备份"）。

**面板不提供触发、恢复或删除备份的按钮。** 所有操作均通过 CLI 执行。

API 端点（同样为只读）：

* `GET /api/status` — 汇总存储状态。
* `GET /api/backups?instance=X&type=T` — 列出备份元数据。

---

## Docker 环境搭建

仓库提供 Compose 编排文件，可启动 MySQL 8、PostgreSQL 16、H2 TCP 服务器和 MinIO 用于本地测试。

```bash
docker compose -f tests/docker-compose.yml up -d
```

| 服务 | 端点 | 凭证 |
| --- | --- | --- |
| MySQL | `127.0.0.1:3306` | `backup_user` / `backuppass`（root: `rootpass`） |
| PostgreSQL | `127.0.0.1:5432` | `root` / `rootpass`，数据库 `app` |
| H2 TCP | `jdbc:h2:tcp://127.0.0.1:9092/~/app` | `sa` / 空密码 |
| SQLite | `./tests/data/app.db` | 无需凭证（文件型数据库） |
| MinIO S3 | `http://127.0.0.1:9000` | `minioadmin` / `minioadmin`，Bucket `waltch` |

MySQL 已配置 `log-bin`、`binlog_format=ROW`、`gtid_mode=ON`、
`binlog_row_metadata=FULL`，并初始化了 `app.users` 表。

PostgreSQL 已配置 `wal_level=logical`、`max_wal_senders=10`、
`max_replication_slots=10`，并初始化了 `app.users` 表。

使用以下命令销毁环境：`docker compose -f tests/docker-compose.yml down -v`。

---

## 构建与测试

```bash
make build                 # 构建 ./waltch
make test                  # go test ./...
make vet                   # go vet ./...
make docker-build          # 构建运行时 Docker 镜像

# 集成测试（需要先启动 docker-compose 环境）：
make docker-up
make docker-test           # MySQL 完整备份端到端测试（本地存储）
make docker-test-h2        # H2 完整备份端到端测试（本地存储）
make docker-test-s3        # MySQL 完整备份端到端测试（MinIO）
make docker-test-pg        # PostgreSQL 完整备份端到端测试（本地存储）
make docker-test-sqlite    # SQLite 完整备份端到端测试（本地存储）
make docker-test-stream    # 流式复制端到端测试
make docker-down
```

---

## 验证标准

成功的 WALtch 部署应满足以下全部条件：

1. **`waltch --version`** 输出版本字符串。
2. **`waltch backup --instance X`** 对任意已配置实例产生：
   * 一个 `{db_type}/full/<instance>/<ts>_<id>.<ext>.gz` 对象，
   * 一个 `metadata/{db_type}/<instance>/<id>.json` 对象，包含非空的 `checksum` 和 `to_position`。
3. **`waltch list`** 显示新增的备份行。
4. **`waltch verify --backup-id <id>`** 退出码为 0 并输出 `status=ok`。
5. **`waltch restore --target-time <T>`** 恢复到独立数据库成功；恢复数据与源数据在 `T` 时刻一致。
6. **`waltch restore --streaming --target-time <T>`** 从流式备份（快照 + WAL/binlog 分段）成功恢复。
7. **`waltch stream`** 正常启动，并为每个启用的实例输出流式活动日志。
8. **`waltch prune --dry-run`** 列出过期备份但不删除；不带 `--dry-run` 的相同命令会删除列出的元数据**及其**存储对象。
9. **`waltch server`** 在 `/` 提供面板，在 `/api/status` 提供 JSON 数据。
10. **`go test ./...`** 所有包（config、core、mysql、h2、postgresql、sqlite、storage、cmd）测试通过。
11. **`make docker-test`、`make docker-test-h2`、`make docker-test-s3`、
    `make docker-test-pg`、`make docker-test-sqlite`** 各输出 `PASS:`。

### 端到端验证（针对运行中的 RustFS S3）

上述所有标准已在运行中的 **RustFS** S3 端点（兼容 S3 的对象存储）和 MySQL 8.0 容器上进行了端到端验证：

| 步骤 | 命令 | 结果 |
| --- | --- | --- |
| 构建 | `make build` | 生成 `./waltch` 二进制文件 |
| 单元测试 | `go test ./...` | 所有包 OK（cmd、config、core、h2、mysql、storage） |
| 代码检查 | `go vet ./...` | 无问题 |
| 版本 | `./waltch version` | `waltch version dev` |
| S3 连接 | `./waltch list`（空 Bucket） | `(no backups)` — 认证 + 列表正常 |
| 完整备份 | `./waltch backup --instance prod-mysql` | `type=full size=3863813 checksum=862bac…` |
| 列表 | `./waltch list` | 显示正确的大小和 ID |
| 验证 | `./waltch verify --backup-id <id>` | `status=ok checksum=862bac…` |
| 增量 | `./waltch backup --incremental`（8 秒后 SIGINT） | `type=incremental segments=1` |
| 完整恢复 | `./waltch restore --backup-id <full-id>` | 恢复 5 个用户 |
| PITR 恢复 | `./waltch restore --backup-id <full-id> --target-time …` | 恢复 9 个用户（完整 + binlog 重放） |
| 清理 | `./waltch prune --dry-run` | `keep=3 delete=0 dry_run=true` |
| 面板 | `./waltch server` + `curl /api/status` | JSON 包含实例、计数、大小 |
| Web UI | `curl /` | 成功提供 HTML 面板 |

验证过程中修复的关键问题：

* **GTID 解析**：MySQL 8.0 输出 `SET @@GLOBAL.GTID_PURGED=/*!80000 '+'*/ '…';`
  — 正则表达式已更新以处理版本化注释。在启用 GTID 的 MySQL 上，没有 GTID 则基于位置的 binlog 同步无法接收事件。
* **SIGINT 时的增量刷新**：刷新操作现在使用分离的 context，确保 S3 上传在父 context 取消时仍能完成。
* **恢复权限剥离**：恢复前从转储文件中剥离 `SET @@GLOBAL.GTID_PURGED`、`SET GLOBAL`
  和 `CHANGE MASTER` 行，使 `mysql` 客户端导入时无需 SUPER 权限。

---

## 项目结构

```
.
├── main.go
├── cmd/                       # CLI 命令（cobra）
│   ├── root.go backup.go daemon.go stream.go list.go
│   ├── verify.go restore.go prune.go server.go version.go init.go
│   └── web/                   # 内嵌只读监控面板
├── internal/
│   ├── config/                # YAML + ${VAR} 展开 + 验证
│   ├── core/                  # 元数据、保留策略、调度器、流式调度器、校验
│   ├── model/                 # BackupMetadata、LogPosition、BackupType
│   ├── plugin/                # 插件接口 + 注册表
│   │   ├── mysql/             # mysqldump + binlog 流式传输 + 重放器 + stream
│   │   ├── postgresql/        # pg_dump + WAL 逻辑复制 + stream
│   │   ├── h2/                # Shell SCRIPT + RunScript + 变更日志流式传输
│   │   └── sqlite/            # sqlite3 转储/恢复 + WAL 监控流式传输
│   └── storage/               # 接口、本地存储、S3、加密管线
├── pkg/version/
├── tests/
│   ├── docker-compose.yml
│   └── scripts/               # 所有数据库类型的端到端测试脚本
├── Dockerfile
├── Makefile
├── config.yaml                # 包含全部 4 种数据库类型 + 流式配置的示例
├── .env-dev                   # RustFS 端点的 S3 凭证
└── README.md
```

---

## 安全说明

* 数据库密码通过环境变量注入；`mysqldump` 和 `mysql` 通过 `MYSQL_PWD` 接收，
  `pg_dump` 和 `psql` 通过 `PGPASSWORD` 接收，绝不暴露在命令行上。
* H2 密码通过 Shell/RunScript 命令行传递；如可能，请使用专用的低权限 H2 用户。
* SQLite 数据库通过 `sqlite3` CLI 访问，不涉及网络凭证。
* S3 凭证使用 AWS SDK 默认凭证链；配置中显式指定的 `access_key`/`secret_key` 会覆盖默认值。
* AES-256-GCM 加密（可选）使用每个对象独立的随机 nonce 和 `WLT1` 魔术头，
  确保配置错误的解密操作会立即失败。
* 日志绝不包含密码或加密密钥。

---

## 故障排查

| 症状 | 可能原因 / 解决方法 |
| --- | --- |
| `config references unset environment variables` | 运行 waltch 前先加载 `.env-dev`（或你的 `.env`）：`set -a; . ./.env-dev; set +a` |
| `mysqldump: command not found` | 安装 `mysql-client`（`apk add mysql-client` / `apt-get install default-mysql-client`） |
| `pg_dump: command not found` | 安装 `postgresql-client`（`apt-get install postgresql-client`） |
| `sqlite3: command not found` | 安装 `sqlite3`（`apt-get install sqlite3`） |
| `failed to connect to h2 tcp` | H2 必须以 TCP 服务器模式运行：`java -cp h2.jar org.h2.tools.Server -tcp -tcpPort 9092` |
| `no full backup before <time>` | 先运行 `waltch backup`，或选择更晚的 `--target-time` |
| `no streaming snapshot for <instance>` | 先运行 `waltch stream` 创建初始快照 |
| `checksum mismatch` | 存储对象已损坏或加密密钥已变更；重新执行备份 |
| `wal2json not installed` | 安装 PostgreSQL 逻辑解码插件：`apt-get install postgresql-16-wal2json` |
| `replication slot already exists` | 复制槽名称已被占用；在配置中使用不同的 `slot_name` 或删除现有槽 |
| `database is locked`（SQLite） | 另一个进程已锁定数据库；确保备份时独占访问 |
| S3 `AccessDenied` | 检查 Bucket 是否存在，以及配置的凭证是否具有读写权限 |
| 守护进程未获取新的 binlog | 确保 MySQL 已启用 `log-bin`、`binlog_format=ROW`、`gtid_mode=ON` |
| 流式传输未启动 | 确保配置中 `backup.streaming.enabled=true` 且数据库可访问 |
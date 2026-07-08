# WALtch 从 0 到 1 开发设计方案

设计并开发一个与 WALtch 目标一致的数据库备份工具。它不是现有源码的逐行复刻说明，而是完整的产品、功能、架构、技术栈、数据模型、开发路线和验收方案。

## 1. 项目目标

WALtch 是一个数据库备份与恢复工具，目标是用统一的 CLI 和插件架构支持多种数据库，把备份数据可靠地写入本地或 S3 兼容对象存储，并提供可验证、可清理、可恢复的备份链。

第一阶段支持：

- MySQL 全量备份。
- MySQL binlog 增量备份。
- MySQL 时间点恢复。
- H2 全量备份。
- H2 恢复到指定时间之前最近一次全量备份。
- 本地文件存储。
- S3 兼容对象存储。
- 备份元数据管理。
- SHA-256 校验。
- gzip 压缩。
- 可选 AES-256-GCM 加密。
- 命令行一次性备份、列表、校验、恢复、清理。
- daemon 模式持续调度备份。

不在第一阶段实现：

- Web UI。
- 多租户权限系统。
- 远程 Agent 管理平台。
- 跨节点高可用调度。
- 备份文件级增量去重。
- PostgreSQL、SQLite、MongoDB 等更多数据库。
- 企业级审计、告警、报表。

## 2. 核心用户场景

### 2.1 一次性全量备份

用户有一个数据库实例，希望立即生成一次可恢复的完整备份。

命令示例：

```bash
waltch backup --config config.yaml --instance prod-mysql
```

系统行为：

1. 读取配置。
2. 找到目标实例。
3. 创建对应数据库插件。
4. 执行全量备份。
5. 将备份内容写入存储后端。
6. 写入备份元数据。
7. 输出备份 ID、大小、校验和。

### 2.2 持续备份

用户希望工具作为守护进程运行，自动周期性全量备份，并在 MySQL 上持续采集 binlog。

命令示例：

```bash
waltch daemon --config config.yaml
```

系统行为：

1. 每个数据库实例启动一个独立任务。
2. 先检查是否已有可用全量备份。
3. 若没有或已超过全量间隔，执行全量备份。
4. MySQL 若开启增量，启动 binlog 监听。
5. H2 或不支持增量的数据库，按固定间隔执行全量备份。
6. 定期执行保留策略清理。

### 2.3 列出备份

用户希望查看某个实例已有备份。

```bash
waltch list --config config.yaml --instance prod-mysql
```

输出应包含：

- 实例名。
- 数据库类型。
- 备份类型。
- 开始时间。
- 结束时间。
- 原始大小。
- 备份 ID。

### 2.4 校验备份

用户希望确认备份文件没有损坏。

```bash
waltch verify --config config.yaml --backup-id <backup-id>
```

系统行为：

1. 查找备份元数据。
2. 下载相关备份对象。
3. 解密、解压。
4. 重新计算原始数据 SHA-256。
5. 与元数据中的 checksum 比对。

### 2.5 时间点恢复

用户希望把数据库恢复到指定时间点。

```bash
waltch restore \
  --config restore.yaml \
  --instance prod-mysql \
  --target-time "2026-06-16 12:00:00"
```

MySQL 恢复逻辑：

1. 找到目标时间之前最近一次全量备份。
2. 导入全量备份。
3. 找到全量备份之后、目标时间之前的增量备份。
4. 按顺序重放 binlog 事件。
5. 在事件时间超过目标时间时停止。

H2 恢复逻辑：

1. 找到目标时间之前最近一次全量备份。
2. 导入该全量 SQL。
3. 不进行增量重放。

### 2.6 清理旧备份

用户希望按保留策略删除过期备份。

```bash
waltch prune --config config.yaml --instance prod-mysql --dry-run
```

保留规则：

- 按天数保留最近 N 天备份。
- 至少保留最近 M 个全量备份。
- 删除全量备份时，也要删除不再依附于保留全量的增量备份。

## 3. 功能设计

### 3.1 CLI 命令

根命令：

```bash
waltch [command] --config config.yaml --log-level info --log-json
```

子命令：

| 命令 | 功能 |
| :--- | :--- |
| `backup` | 对一个或所有实例执行一次全量备份 |
| `daemon` | 启动持续备份调度器 |
| `list` | 列出备份记录 |
| `verify` | 校验备份内容完整性 |
| `restore` | 恢复到指定时间点 |
| `prune` | 按保留策略清理过期备份 |
| `version` 或 `--version` | 输出版本信息 |

全局参数：

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `--config` | `config.yaml` | 配置文件路径 |
| `--log-level` | `info` | 日志级别 |
| `--log-json` | `true` | 是否输出 JSON 日志 |

### 3.2 配置文件

配置使用 YAML。

示例：

```yaml
storage:
  type: s3
  bucket: ${STORAGE_BUCKET}
  region: ${AWS_REGION}
  endpoint: ${STORAGE_ENDPOINT}
  encryption_key: ${WALTCH_ENCRYPTION_KEY}

databases:
  - type: mysql
    name: prod-mysql
    host: mysql
    port: 3306
    user: backup_user
    password: ${MYSQL_PASSWORD}
    backup:
      full_interval: 24h
      incremental: true
      retention_days: 14
      retention_min_full: 3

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
```

配置要求：

- 支持 `${ENV_NAME}` 环境变量展开。
- 未展开的必填环境变量应在启动时 fail fast。
- 数据库 `name` 必须唯一。
- 存储类型必须是 `local` 或 `s3`。
- 加密密钥若配置，必须是 Base64 编码的 32 字节值。

### 3.3 MySQL 功能

MySQL 全量备份：

- 使用 `mysqldump`。
- 使用一致性快照参数，避免长时间锁表。
- 导出 routines、triggers、events。
- 记录 binlog 坐标或 GTID，用于增量起点。
- 输出原始 SQL 流，由存储层压缩加密。

建议 `mysqldump` 参数：

```text
--single-transaction
--source-data=2
--set-gtid-purged=ON
--routines
--triggers
--events
--hex-blob
--default-character-set=utf8mb4
--all-databases
```

MySQL 增量备份：

- 使用 MySQL replication protocol 读取 binlog。
- 需要 MySQL 开启 `log-bin`。
- 推荐 `binlog_format=ROW`。
- 推荐 `binlog_row_metadata=FULL`，方便恢复时拿到列名。
- 事件以 JSON Lines 存储。
- 按大小或时间分片上传。

MySQL 恢复：

- 全量备份用 `mysql` 客户端导入。
- 增量备份转换为 SQL 语句重放。
- DDL 直接重放原始 query。
- 行事件转换为 `INSERT`、`UPDATE`、`DELETE`。
- 事务事件要尽量保留事务边界。

### 3.4 H2 功能

H2 只做全量备份和全量恢复。

备份方式：

- H2 必须以 TCP Server 模式运行。
- 使用 `java -cp h2.jar org.h2.tools.Shell` 执行 `SCRIPT;`。
- 把 Shell 输出清理成 SQL 脚本。
- 上传 SQL 脚本。

恢复方式：

- 下载 SQL 脚本。
- 使用 `org.h2.tools.RunScript` 导入目标 H2 数据库。

原因：

- 在 TCP Server 模式下，H2 的 `Script -script <file>` 会在服务端写文件，不适合客户端备份工具。
- 通过 Shell 输出可以在客户端拿到 SQL 内容。

### 3.5 存储功能

存储后端必须提供：

- 上传对象。
- 下载对象。
- 按前缀列举对象。
- 删除对象。
- 查询对象元信息。

本地存储：

- 用于开发、测试、小规模部署。
- 路径从 `storage.local_path` 开始。
- 逻辑对象路径映射为本地相对路径。

S3 存储：

- 兼容 AWS S3、MinIO、RustFS 等。
- 使用 AWS SDK 默认凭据链。
- 配置 endpoint 时启用 path-style。
- 对象路径与本地逻辑路径一致。

统一处理：

- 上传时先计算原始内容 SHA-256。
- 再 gzip 压缩。
- 再可选 AES-256-GCM 加密。
- 下载时逆序处理。

## 4. 架构设计

### 4.1 总体架构

```text
┌──────────────────────────────────────────┐
│                  CLI                     │
│ backup / daemon / list / verify / restore│
└───────────────────┬──────────────────────┘
                    │
                    ▼
┌──────────────────────────────────────────┐
│              Config Loader               │
│ YAML + env expansion + validation         │
└───────────────────┬──────────────────────┘
                    │
                    ▼
┌──────────────────────────────────────────┐
│                  Core                    │
│ Scheduler / Metadata / Retention         │
└─────────────┬────────────────┬───────────┘
              │                │
              ▼                ▼
┌──────────────────────┐ ┌──────────────────────┐
│ Database Plugin Layer│ │    Storage Layer      │
│ MySQL / H2           │ │ Local / S3            │
└──────────┬───────────┘ └──────────┬───────────┘
           │                        │
           ▼                        ▼
┌──────────────────────┐ ┌──────────────────────┐
│ MySQL / H2 Database  │ │ Object Store / FS     │
└──────────────────────┘ └──────────────────────┘
```

### 4.2 分层职责

CLI 层：

- 解析命令和参数。
- 初始化日志。
- 调用配置加载。
- 构造存储和任务。
- 输出用户可读结果。

配置层：

- 读取 YAML。
- 展开环境变量。
- 设置默认值。
- 做启动前校验。

Core 层：

- 调度多个实例。
- 管理备份元数据。
- 执行保留策略。
- 为 restore 查询备份链。

插件层：

- 屏蔽不同数据库差异。
- 每种数据库实现统一接口。
- 插件负责数据库连接、导出、增量采集、导入恢复。

存储层：

- 屏蔽本地文件和 S3 差异。
- 负责压缩、加密、对象读写。
- 让插件只处理原始备份内容。

### 4.3 并发模型

daemon 模式：

- 每个数据库实例一个 goroutine。
- 每个实例内部串行执行自己的备份链，避免同实例并发备份。
- MySQL 增量任务是长运行任务。
- 增量任务失败后使用指数退避重试。
- 进程收到 SIGINT/SIGTERM 后取消 context，等待任务退出。

并发边界：

- 不同实例可以并行。
- 同一实例全量备份和增量备份不能并行写同一条元数据链。
- 元数据保存应是幂等或可重复执行。

## 5. 技术栈设计

### 5.1 语言

选择 Go。

原因：

- 适合单二进制 CLI。
- 并发模型简单。
- 标准库对文件、压缩、加密、进程、信号处理支持完整。
- AWS SDK、MySQL driver、binlog replication 库成熟。

### 5.2 CLI 框架

使用 `spf13/cobra`。

原因：

- 子命令组织清晰。
- flag 支持成熟。
- 版本输出、帮助输出方便。

### 5.3 配置框架

使用 `spf13/viper` 或标准 YAML parser。

建议：

- 若希望简单可控，用 `go.yaml.in/yaml/v3` 直接解析。
- 若希望兼容更多配置来源，用 Viper。

无论选择哪种，都要自己实现 `${VAR}` 展开和未展开校验。

### 5.4 日志

使用标准库 `log/slog`。

要求：

- 支持 JSON 和 text 两种格式。
- 支持 debug/info/warn/error。
- 日志字段包含 instance、database type、backup id、path、duration、error。

### 5.5 MySQL

依赖：

- `github.com/go-sql-driver/mysql`：普通 SQL。
- `github.com/go-mysql-org/go-mysql/replication`：binlog。
- 外部命令 `mysqldump`。
- 外部命令 `mysql`。

### 5.6 H2

依赖：

- 外部命令 `java`。
- `h2.jar`。

不需要在 Go 内直接使用 JDBC。

### 5.7 S3

使用 AWS SDK for Go v2。

要求：

- 支持 endpoint override。
- 支持 path-style。
- 支持 AWS 默认凭据链。
- 支持分页列举。

### 5.8 加密与压缩

压缩：

- `compress/gzip`。

加密：

- `crypto/aes`。
- `crypto/cipher` 的 GCM。
- `crypto/rand` 生成 nonce。

哈希：

- `crypto/sha256`。

## 6. 核心接口设计

### 6.1 数据库插件接口

```go
type DatabasePlugin interface {
    Name() string
    SupportedVersions() []VersionRange
    DetectVersion(ctx context.Context, cfg PluginConfig) (string, error)
    FullBackup(ctx context.Context, cfg PluginConfig, storage Storage) (BackupMetadata, error)
    IncrementalBackup(ctx context.Context, cfg PluginConfig, from LogPosition, storage Storage) (BackupMetadata, error)
    Restore(ctx context.Context, cfg PluginConfig, storage Storage, targetTime time.Time) error
}
```

设计原则：

- Core 不知道数据库细节。
- 插件不直接知道配置文件格式，只接收已转换的 `PluginConfig`。
- 插件不关心存储后端类型，只依赖 `Storage` 接口。

### 6.2 存储接口

```go
type Storage interface {
    Upload(ctx context.Context, path string, r io.Reader, meta UploadMeta) error
    Download(ctx context.Context, path string) (io.ReadCloser, error)
    List(ctx context.Context, prefix string) ([]ObjectInfo, error)
    Delete(ctx context.Context, path string) error
    Stat(ctx context.Context, path string) (ObjectInfo, error)
}
```

### 6.3 元数据管理接口

```go
type MetadataStore interface {
    Save(ctx context.Context, meta BackupMetadata) error
    Get(ctx context.Context, dbType, instance, backupID string) (BackupMetadata, error)
    List(ctx context.Context, dbType, instance string) ([]BackupMetadata, error)
    Delete(ctx context.Context, meta BackupMetadata) error
    LatestFullBefore(ctx context.Context, dbType, instance string, target time.Time) (BackupMetadata, error)
    IncrementalsBetween(ctx context.Context, dbType, instance string, from, to time.Time) ([]BackupMetadata, error)
}
```

## 7. 数据模型设计

### 7.1 日志位置

```go
type LogPosition struct {
    File   string `json:"file,omitempty"`
    Offset uint32 `json:"offset,omitempty"`
    GTID   string `json:"gtid,omitempty"`
}
```

说明：

- MySQL 支持 file/offset 和 GTID。
- 若 GTID 非空，优先使用 GTID。
- H2 不使用该字段。

### 7.2 备份元数据

```go
type BackupMetadata struct {
    ID              string      `json:"id"`
    InstanceName    string      `json:"instance_name"`
    DatabaseType    string      `json:"database_type"`
    DatabaseVersion string      `json:"database_version"`
    BackupType      BackupType  `json:"backup_type"`
    StartTime       time.Time   `json:"start_time"`
    EndTime         time.Time   `json:"end_time"`
    FromPosition    LogPosition `json:"from_position"`
    ToPosition      LogPosition `json:"to_position"`
    StoragePaths    []string    `json:"storage_paths"`
    Size            int64       `json:"size"`
    Encrypted       bool        `json:"encrypted"`
    Checksum        string      `json:"checksum"`
}
```

### 7.3 对象路径规范

元数据：

```text
metadata/{db_type}/{instance}/{backup_id}.json
```

MySQL 全量：

```text
mysql/full/{instance}/{timestamp}_{backup_id}.sql.gz
```

MySQL 增量：

```text
mysql/binlog/{instance}/{timestamp}_{backup_id}_{segment_index}.events.gz
```

H2 全量：

```text
h2/full/{instance}/{timestamp}_{backup_id}.sql.gz
```

时间戳使用 UTC：

```text
YYYYMMDDTHHMMSSZ
```

### 7.4 MySQL 增量事件格式

使用 JSON Lines，每行一个事件。

```json
{
  "ts": 1783843200,
  "type": "WriteRowsEventV2",
  "log": "mysql-bin.000003",
  "pos": 1234,
  "tmap": {
    "id": 88,
    "schema": "app",
    "table": "users",
    "col_count": 3,
    "col_types": "base64-or-byte-array",
    "col_names": ["id", "name", "email"]
  },
  "rows": {
    "table_id": 88,
    "rows": [["1", "'Alice'", "'a@example.com'"]]
  }
}
```

实际 Go 结构中 `col_types` 可以直接用 `[]byte` JSON 编码。

## 8. 关键流程设计

### 8.1 全量备份流程

```text
CLI/Daemon
  └─ load config
  └─ build storage
  └─ build plugin
  └─ plugin.FullBackup()
       └─ database export stream
       └─ calculate checksum
       └─ extract position if supported
       └─ storage.Upload()
            └─ gzip
            └─ optional AES-GCM
            └─ write object
  └─ metadata.Save()
```

### 8.2 MySQL 增量备份流程

```text
Full backup metadata ToPosition
  └─ BinlogSyncer.StartSync / StartSyncGTID
  └─ receive binlog events
  └─ convert event to JSON record
  └─ append to segment buffer
  └─ flush by size or time
  └─ upload segment
  └─ update ToPosition
  └─ save incremental metadata on graceful stop or segment cycle
```

建议增强：

- 每次 flush 后可以保存或更新增量元数据，降低 daemon 意外退出时的元数据丢失风险。
- `StoragePaths` 应记录分片路径，避免恢复时靠对象名扫描。

### 8.3 恢复流程

```text
restore command
  └─ parse target time
  └─ metadata.LatestFullBefore()
  └─ plugin restores full backup
  └─ metadata.IncrementalsBetween()
  └─ plugin replays incrementals
  └─ stop at target time
```

### 8.4 保留策略流程

```text
list all metadata
  └─ sort full backups by EndTime desc
  └─ keep latest retention_min_full full backups
  └─ keep full backups newer than retention_days cutoff
  └─ compute incremental ranges attached to kept full backups
  └─ delete unkept data objects
  └─ delete unkept metadata objects
```

## 9. 错误处理与可靠性设计

通用原则：

- 所有错误用 `%w` 包装，保留根因。
- 外部命令 stderr 要带入错误。
- 备份上传失败时不能保存成功元数据。
- 元数据保存失败时要返回或至少明确记录错误，避免假成功。
- restore 默认不应覆盖生产库，文档和测试中应使用独立目标库。

超时：

- 建立 S3 client 时使用短超时。
- 数据库连接检查使用短超时。
- 长备份任务使用 command context，可被取消。

重试：

- daemon 中 MySQL 增量断开后指数退避重连。
- 单次 CLI 命令默认不做无限重试。

幂等：

- 删除对象时对象不存在应视为成功。
- `prune --dry-run` 不能实际删除。
- restore 导入目标库前是否清库应由用户明确控制，第一版可不自动清库。

## 10. 安全设计

凭据：

- 数据库密码支持环境变量注入。
- MySQL 外部命令不要在参数里传密码，使用 `MYSQL_PWD` 或 stdin。
- H2 Shell/RunScript 密码通过 stdin 传入。
- S3 access key 不写入 YAML，使用 AWS SDK 默认凭据链。

加密：

- 使用 AES-256-GCM。
- 每个对象随机 nonce。
- 文件头包含 magic、版本和 nonce。
- 加密前先 gzip。

日志：

- 不记录数据库密码。
- 不记录加密密钥。
- endpoint、bucket、instance、path 可以记录。

## 11. 测试设计

### 11.1 单元测试

必须覆盖：

- 配置环境变量展开和校验。
- 本地存储上传、下载、列举、删除。
- 加密 round trip。
- 错误密钥解密失败。
- 元数据保存、读取、列表排序。
- 保留策略选择逻辑。
- MySQL SQL 字面量格式化。
- MySQL row event 到 SQL 的转换。
- H2 Shell 输出清理。

### 11.2 集成测试

MySQL：

- Docker 启动 MySQL 8。
- 开启 binlog、ROW 格式、GTID。
- 创建测试表和数据。
- 执行全量备份。
- 校验生成对象和元数据。
- 修改数据。
- 运行 daemon 生成增量。
- 恢复到新库。
- 比对关键表数据。

H2：

- Docker 启动 H2 TCP Server。
- 创建表和数据。
- 执行全量备份。
- 恢复到新 H2 数据库。
- 比对行数和关键字段。

S3：

- 使用 MinIO 或 RustFS。
- 跑同样的 MySQL 全量备份测试。
- 验证对象路径和元数据路径。

### 11.3 验收命令

```bash
make build
go test ./...
make docker-test
make docker-test-h2
make docker-test-s3
```

## 12. 开发里程碑

### M1：CLI 和配置骨架

交付：

- `waltch --version`。
- `backup/list/verify/restore/prune/daemon` 子命令骨架。
- YAML 配置加载。
- 环境变量展开。
- 日志初始化。

验收：

- 无数据库依赖时也能加载测试配置并输出清晰错误。

### M2：存储和元数据

交付：

- 本地存储。
- gzip 压缩。
- AES-GCM 加密。
- S3 存储。
- 元数据 Save/Get/List/Delete。

验收：

- 单元测试覆盖存储 round trip。
- 本地和 S3 都能保存并读回元数据。

### M3：MySQL 全量备份

交付：

- MySQL 版本检测。
- `mysqldump` 全量导出。
- binlog 坐标解析。
- backup/list/verify 跑通。

验收：

- Docker MySQL 下生成 `mysql/full/...` 和 `metadata/mysql/...`。

### M4：H2 全量备份与恢复

交付：

- H2 版本检测。
- H2 `SCRIPT;` 备份。
- H2 `RunScript` 恢复。

验收：

- H2 E2E 可以备份并恢复到新数据库。

### M5：MySQL 增量备份

交付：

- BinlogSyncer。
- JSONL 事件分片。
- 增量元数据。
- daemon 中的持续采集和重连。

验收：

- 修改数据后生成 `mysql/binlog/...events.gz`。
- 元数据包含 from/to position 和分片路径。

### M6：MySQL 时间点恢复

交付：

- 全量导入。
- 增量事件重放。
- 目标时间停止。
- schema cache。

验收：

- 在测试库插入、更新、删除后，可恢复到指定时间点并通过数据断言。

### M7：保留策略和工程化

交付：

- prune。
- daemon 中自动 prune。
- Dockerfile。
- Makefile。
- README。
- 完整 E2E 脚本。

验收：

- dry-run 不删除对象。
- 非 dry-run 删除过期元数据和对象。

## 13. 项目文件规划

推荐文件结构：

```text
.
├── main.go
├── cmd/
│   ├── root.go
│   ├── config.go
│   ├── backup.go
│   ├── daemon.go
│   ├── list.go
│   └── restore.go
├── internal/
│   ├── config/
│   │   └── config.go
│   ├── core/
│   │   ├── metadata.go
│   │   ├── retention.go
│   │   └── scheduler.go
│   ├── plugin/
│   │   ├── interface.go
│   │   ├── mysql/
│   │   └── h2/
│   └── storage/
│       ├── local.go
│       ├── s3.go
│       └── crypto.go
├── pkg/version/
│   └── version.go
├── tests/
│   ├── config/
│   ├── scripts/
│   ├── testdata/
│   └── docker-compose.yml
├── Dockerfile
├── Makefile
└── README.md
```

## 14. 关键设计取舍

### 14.1 为什么用插件架构

数据库备份方式差异很大：

- MySQL 有 mysqldump 和 binlog。
- H2 更适合用 SQL 脚本。
- 未来 PostgreSQL 可能用 pg_dump 和 WAL。

插件接口让 Core 只处理调度、元数据和存储，不被数据库细节污染。

### 14.2 为什么存储层负责压缩和加密

这样插件可以统一输出原始备份流：

- MySQL 插件输出 SQL 或事件 JSONL。
- H2 插件输出 SQL。
- Core 和插件不用重复实现 gzip、加密、下载解密。

### 14.3 为什么元数据和数据分开存储

好处：

- 列表和恢复链查询不需要扫描大备份文件。
- 删除策略可以先读小 JSON 元数据。
- 备份对象可以独立校验和迁移。

### 14.4 为什么第一版用外部命令

MySQL 和 H2 官方工具已经覆盖复杂导出导入逻辑。第一版使用外部命令能降低实现风险。

代价：

- 运行环境必须安装 `mysqldump`、`mysql`、`java`。
- 错误处理要捕获 stderr。
- 跨平台路径和进程行为需要测试。

## 15. 风险与改进方向

第一版风险：

- 超大备份如果存储层全量缓冲到内存，会造成内存压力。
- MySQL 增量恢复从 row event 反推 SQL，复杂类型和边界场景需要大量测试。
- GTID 处理要确保记录的是可继续同步的完整集合。
- DDL 与 row event 混合重放存在顺序和事务边界风险。
- H2 恢复只能恢复到最近全量备份，不能精确 PITR。

后续改进：

- 存储层改为真正流式 gzip/encrypt/upload。
- 增量元数据实时 checkpoint。
- verify 严格重算 checksum。
- 增加 `restore --dry-run` 和恢复前检查。
- 增加 `backup --type full|incremental`。
- 增加 Prometheus metrics。
- 增加结构化审计日志。
- 支持 PostgreSQL。

## 16. 最小可用版本定义

MVP 必须满足：

- 能通过配置连接 MySQL。
- 能执行一次 MySQL 全量备份。
- 能把备份写入本地存储。
- 能写入元数据。
- 能列出备份。
- 能校验备份。
- 能恢复到一个新的 MySQL 实例或数据库。

完整第一版必须满足：

- MySQL 全量、增量、时间点恢复。
- H2 全量、恢复。
- local 和 S3 存储。
- gzip、可选 AES-GCM。
- daemon 调度。
- prune 保留策略。
- Docker E2E 测试。

## 17. Agent 开发提示

从零开发时不要一开始实现所有数据库。推荐先做一条最短闭环：

```text
配置 -> 本地存储 -> 元数据 -> MySQL 全量备份 -> list -> verify -> restore
```

闭环跑通后，再加入：

```text
H2 -> S3 -> daemon -> MySQL 增量 -> prune
```

每增加一个能力，都要补对应测试。不要把数据库插件、存储后端和 CLI 输出耦合在一起；只要接口边界保持稳定，后续扩展会简单很多。

// Package mysql implements the MySQL backup/restore plugin using mysqldump,
// the mysql client, and the go-mysql binlog replication library.
package mysql

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"waltch/internal/config"
	"waltch/internal/model"
	"waltch/internal/plugin"
	"waltch/internal/storage"
)

// Plugin is the MySQL plugin.
type Plugin struct{}

// New constructs a Plugin.
func New() plugin.Plugin { return &Plugin{} }

// Type returns "mysql".
func (p *Plugin) Type() string { return "mysql" }

// SupportsIncremental reports true.
func (p *Plugin) SupportsIncremental() bool { return true }

// SupportsStreaming reports true; MySQL streams binlog changes continuously.
func (p *Plugin) SupportsStreaming() bool { return true }

// DetectVersion connects to MySQL and returns its version.
func (p *Plugin) DetectVersion(ctx context.Context, cfg config.Database) (string, error) {
	db, err := openDB(ctx, cfg, 5*time.Second)
	if err != nil {
		return "", err
	}
	defer db.Close()
	var version string
	if err := db.QueryRowContext(ctx, "SELECT VERSION()").Scan(&version); err != nil {
		return "", fmt.Errorf("query version: %w", err)
	}
	return version, nil
}

// FullBackup runs mysqldump, uploads it, and returns metadata.
func (p *Plugin) FullBackup(ctx context.Context, pctx plugin.PluginContext) (model.BackupMetadata, error) {
	start := time.Now().UTC()
	cfg := pctx.Config
	backupID := newBackupID()
	ts := start.Format("20060102T150405Z")
	objectPath := fmt.Sprintf("mysql/full/%s/%s_%s.sql.gz", cfg.Name, ts, backupID)

	// Run mysqldump to a buffer.
	dump, position, err := runMysqldump(ctx, cfg)
	if err != nil {
		return model.BackupMetadata{}, err
	}

	uploadMeta := storage.UploadMeta{Compress: true, Encrypt: pctx.Encryption}
	objInfo, err := pctx.Storage.Upload(ctx, objectPath, bytes.NewReader(dump), uploadMeta)
	if err != nil {
		return model.BackupMetadata{}, fmt.Errorf("upload full backup: %w", err)
	}

	version, _ := p.DetectVersion(ctx, cfg)
	meta := model.BackupMetadata{
		ID:              backupID,
		InstanceName:    cfg.Name,
		DatabaseType:    p.Type(),
		DatabaseVersion: version,
		BackupType:      model.BackupTypeFull,
		StartTime:       start,
		EndTime:         time.Now().UTC(),
		FromPosition:    model.LogPosition{},
		ToPosition:      position,
		StoragePaths:    []string{objectPath},
		Size:            objInfo.Size,
		Encrypted:       objInfo.Encrypted,
		Checksum:        objInfo.Checksum,
	}
	if err := pctx.Metadata.Save(ctx, meta); err != nil {
		_ = pctx.Storage.Delete(ctx, objectPath)
		return model.BackupMetadata{}, fmt.Errorf("save metadata: %w", err)
	}
	return meta, nil
}

// IncrementalBackup streams binlog events until stopAt, flushing segments to storage.
func (p *Plugin) IncrementalBackup(ctx context.Context, pctx plugin.PluginContext, from model.LogPosition, stopAt time.Time) (model.BackupMetadata, error) {
	if !pctx.Config.Backup.Incremental {
		return model.BackupMetadata{}, plugin.ErrNotSupported
	}
	start := time.Now().UTC()
	streamer := newBinlogStreamer(pctx.Config, pctx.Storage, pctx.Encryption, pctx.Config.Backup.SegmentSizeBytes)
	segPaths, lastPos, err := streamer.Run(ctx, from, stopAt, pctx.Config.Backup.SegmentFlushInterval.Std())
	if err != nil {
		return model.BackupMetadata{}, err
	}
	version, _ := p.DetectVersion(ctx, pctx.Config)
	meta := model.BackupMetadata{
		ID:              newBackupID(),
		InstanceName:    pctx.Config.Name,
		DatabaseType:    p.Type(),
		DatabaseVersion: version,
		BackupType:      model.BackupTypeIncremental,
		StartTime:       start,
		EndTime:         time.Now().UTC(),
		FromPosition:    from,
		ToPosition:      lastPos,
		StoragePaths:    segPaths,
		Encrypted:       pctx.Encryption,
	}
	// Use a detached context for the metadata save so it completes even
	// when the parent context was cancelled (e.g. SIGINT during streaming).
	saveCtx, saveCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer saveCancel()
	if err := pctx.Metadata.Save(saveCtx, meta); err != nil {
		return model.BackupMetadata{}, fmt.Errorf("save incremental metadata: %w", err)
	}
	return meta, nil
}

// RestoreFromFull imports a full backup into the target MySQL via the mysql client.
func (p *Plugin) RestoreFromFull(ctx context.Context, pctx plugin.PluginContext, meta model.BackupMetadata) error {
	if len(meta.StoragePaths) == 0 {
		return fmt.Errorf("full backup %s has no storage paths", meta.ID)
	}
	r, err := pctx.Storage.Download(ctx, meta.StoragePaths[0])
	if err != nil {
		return fmt.Errorf("download full backup: %w", err)
	}
	defer r.Close()
	sqlBytes, err := io.ReadAll(r)
	if err != nil {
		return fmt.Errorf("read full backup: %w", err)
	}
	// Strip GTID_PURGED and CHANGE MASTER statements that require SUPER privilege.
	sqlBytes = stripPrivilegedStatements(sqlBytes)
	if err := runMysql(ctx, pctx.Config, sqlBytes); err != nil {
		return fmt.Errorf("import full backup: %w", err)
	}
	return nil
}

// stripPrivilegedStatements removes SET @@GLOBAL / SET GLOBAL and CHANGE MASTER
// lines from a mysqldump so the restore can run without SUPER privileges.
var gtidPurgedLineRe = regexp.MustCompile(`(?m)^SET\s+@@GLOBAL\.GTID_PURGED=.*;\s*$`)
var changeMasterLineRe = regexp.MustCompile(`(?m)^--\s*CHANGE MASTER.*$`)
var setGlobalLineRe = regexp.MustCompile(`(?m)^[*/!0-9a-zA-Z ]*SET\s+GLOBAL\s+.*;\s*$`)

func stripPrivilegedStatements(data []byte) []byte {
	data = gtidPurgedLineRe.ReplaceAll(data, []byte("-- GTID_PURGED stripped for restore"))
	data = changeMasterLineRe.ReplaceAll(data, []byte("-- CHANGE MASTER stripped"))
	data = setGlobalLineRe.ReplaceAll(data, []byte("-- SET GLOBAL stripped"))
	return data
}

// RestoreIncremental replays incremental backups up to stopAt.
func (p *Plugin) RestoreIncremental(ctx context.Context, pctx plugin.PluginContext, incrementals []model.BackupMetadata, stopAt time.Time) error {
	replayer := newReplayer(pctx.Config)
	for _, inc := range incrementals {
		if err := replayer.Replay(ctx, pctx.Storage, inc, stopAt); err != nil {
			return fmt.Errorf("replay %s: %w", inc.ID, err)
		}
	}
	return nil
}

// runMysqldump executes mysqldump with consistent-snapshot parameters.
// Returns the dump bytes and the recorded binlog position.
func runMysqldump(ctx context.Context, cfg config.Database) ([]byte, model.LogPosition, error) {
	args := []string{
		"--single-transaction",
		"--source-data=2",
		"--routines",
		"--triggers",
		"--events",
		"--hex-blob",
		"--default-character-set=utf8mb4",
		"--all-databases",
		"-h", cfg.Host,
		"-P", strconv.Itoa(cfg.Port),
		"-u", cfg.User,
	}
	cmd := exec.CommandContext(ctx, "mysqldump", args...)
	cmd.Env = append(cmd.Env, "MYSQL_PWD="+cfg.Password)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, model.LogPosition{}, fmt.Errorf("mysqldump failed: %w; stderr: %s", err, stderr.String())
	}
	dump := stdout.Bytes()
	position := parseBinlogPosition(dump)
	return dump, position, nil
}

// runMysql imports SQL into MySQL via the mysql client.
func runMysql(ctx context.Context, cfg config.Database, sql []byte) error {
	args := []string{
		"-h", cfg.Host,
		"-P", strconv.Itoa(cfg.Port),
		"-u", cfg.User,
	}
	cmd := exec.CommandContext(ctx, "mysql", args...)
	cmd.Env = append(cmd.Env, "MYSQL_PWD="+cfg.Password)
	cmd.Stdin = bytes.NewReader(sql)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("mysql failed: %w; stderr: %s", err, stderr.String())
	}
	return nil
}

// parseBinlogPosition extracts the CHANGE MASTER ... MASTER_LOG_FILE/MASTER_LOG_POS
// or GTID_PURGED coordinates from a mysqldump with --source-data=2.
var (
	binlogFileRe = regexp.MustCompile(`MASTER_LOG_FILE='([^']+)'`)
	binlogPosRe  = regexp.MustCompile(`MASTER_LOG_POS=(\d+)`)
	gtidPurgedRe = regexp.MustCompile(`SET @@GLOBAL\.GTID_PURGED=.*?'([^']+)'\s*;`)
)

func parseBinlogPosition(dump []byte) model.LogPosition {
	pos := model.LogPosition{}
	head := dump
	if len(head) > 64*1024 {
		head = head[:64*1024]
	}
	if m := binlogFileRe.FindSubmatch(head); len(m) == 2 {
		pos.File = string(m[1])
	}
	if m := binlogPosRe.FindSubmatch(head); len(m) == 2 {
		v, _ := strconv.ParseUint(string(m[1]), 10, 32)
		pos.Offset = uint32(v)
	}
	if m := gtidPurgedRe.FindSubmatch(head); len(m) == 2 {
		pos.GTID = string(m[1])
	}
	return pos
}

// newBackupID returns a sortable, unique ID.
func newBackupID() string {
	return time.Now().UTC().Format("20060102T150405Z") + "-" + randHex(6)
}

// openDB opens a *sql.DB for MySQL.
func openDB(ctx context.Context, cfg config.Database, timeout time.Duration) (*sqlDB, error) {
	dsn := buildDSN(cfg, timeout)
	db, err := openMySQL(dsn)
	if err != nil {
		return nil, fmt.Errorf("open mysql: %w", err)
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping mysql: %w", err)
	}
	return &sqlDB{DB: db}, nil
}

// buildDSN constructs a Go MySQL DSN.
func buildDSN(cfg config.Database, timeout time.Duration) string {
	dsn := fmt.Sprintf("%s:%s@tcp(%s:%d)/?timeout=%s&parseTime=true&interpolateParams=true",
		cfg.User, cfg.Password, cfg.Host, cfg.Port, timeout)
	return dsn
}

// stringLiteral quotes a SQL string literal.
func stringLiteral(v string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(v, "\\", "\\\\"), "'", "''") + "'"
}

// eventRecord is the JSONL representation of a binlog row/transaction event.
type eventRecord struct {
	TS   int64  `json:"ts"`
	Type string `json:"type"`
	Log  string `json:"log,omitempty"`
	Pos  uint32 `json:"pos,omitempty"`
	GTID string `json:"gtid,omitempty"`
	DDL  string `json:"ddl,omitempty"`
	Tbl  string `json:"tbl,omitempty"`
	Schema string `json:"schema,omitempty"`
	Rows [][]string `json:"rows,omitempty"`
}

// Package sqlite implements the SQLite3 database backup/restore plugin using
// sqlite3 CLI with .dump for backups and .read for restores.
package sqlite

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"waltch/internal/config"
	"waltch/internal/model"
	"waltch/internal/plugin"
	"waltch/internal/storage"
)

// Plugin is the SQLite plugin.
type Plugin struct{}

// New constructs a Plugin.
func New() plugin.Plugin { return &Plugin{} }

// Type returns "sqlite".
func (p *Plugin) Type() string { return "sqlite" }

// SupportsIncremental reports false.
func (p *Plugin) SupportsIncremental() bool { return false }

// SupportsStreaming reports true; SQLite streams WAL changes via Litestream-style
// WAL file monitoring.
func (p *Plugin) SupportsStreaming() bool { return true }

// StreamChanges starts continuous WAL streaming and blocks until ctx is cancelled.
// Segments are flushed to storage periodically and metadata is saved per segment.
func (p *Plugin) StreamChanges(ctx context.Context, pctx plugin.PluginContext, from model.LogPosition) error {
	generation := newGenerationID()
	streamer := newWalStreamer(pctx, generation)
	return streamer.Run(ctx, from)
}

// RestoreStreaming downloads the snapshot first, then replays WAL segments
// by writing them to the -wal file and checkpointing, stopping at stopAt.
func (p *Plugin) RestoreStreaming(ctx context.Context, pctx plugin.PluginContext, segments []model.BackupMetadata, stopAt time.Time) error {
	replayer := newWalReplayer(pctx.Config)
	for _, seg := range segments {
		if len(seg.StoragePaths) == 0 {
			continue
		}
		path := seg.StoragePaths[0]
		if isSnapshotPath(path) {
			if err := restoreSnapshot(ctx, pctx.Storage, path, pctx.Config.FilePath); err != nil {
				return fmt.Errorf("restore snapshot %s: %w", seg.ID, err)
			}
			if _, err := runSqlite3(ctx, pctx.Config, "PRAGMA journal_mode=WAL;"); err != nil {
				return fmt.Errorf("enable WAL mode after snapshot: %w", err)
			}
			continue
		}
		if err := replayer.Replay(ctx, pctx.Storage, seg, stopAt); err != nil {
			return fmt.Errorf("replay %s: %w", seg.ID, err)
		}
	}
	return nil
}

// CreateSnapshot uses sqlite3 .backup to create a consistent binary snapshot
// and uploads it as the base for a new streaming generation.
func (p *Plugin) CreateSnapshot(ctx context.Context, pctx plugin.PluginContext) (model.BackupMetadata, error) {
	start := time.Now().UTC()
	cfg := pctx.Config
	generation := newGenerationID()
	backupID := newBackupID()
	ts := start.Format("20060102T150405Z")
	objectPath := fmt.Sprintf("sqlite/stream/%s/%s/snapshot_%s_%s.db.gz", cfg.Name, generation, ts, backupID)

	tmpFile, err := os.CreateTemp("", "waltch-sqlite-snapshot-*.db")
	if err != nil {
		return model.BackupMetadata{}, fmt.Errorf("create temp snapshot file: %w", err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	if err := runSqliteBackup(ctx, cfg, tmpPath); err != nil {
		return model.BackupMetadata{}, err
	}

	f, err := os.Open(tmpPath)
	if err != nil {
		return model.BackupMetadata{}, fmt.Errorf("open snapshot file: %w", err)
	}
	defer f.Close()

	uploadMeta := storage.UploadMeta{Compress: true, Encrypt: pctx.Encryption}
	objInfo, err := pctx.Storage.Upload(ctx, objectPath, f, uploadMeta)
	if err != nil {
		return model.BackupMetadata{}, fmt.Errorf("upload sqlite snapshot: %w", err)
	}

	// Record the current WAL file size as the streaming start position.
	walFile := walPath(cfg)
	walOffset := walFileSize(cfg)

	version, _ := p.DetectVersion(ctx, cfg)
	meta := model.BackupMetadata{
		ID:              backupID,
		InstanceName:    cfg.Name,
		DatabaseType:    p.Type(),
		DatabaseVersion: version,
		BackupType:      model.BackupTypeStreaming,
		StartTime:       start,
		EndTime:         time.Now().UTC(),
		ToPosition:      model.LogPosition{File: walFile, Offset: uint32(walOffset)},
		StoragePaths:    []string{objectPath},
		Size:            objInfo.Size,
		Encrypted:       objInfo.Encrypted,
		Checksum:        objInfo.Checksum,
		Generation:      generation,
		Note:            "streaming snapshot",
	}
	if err := pctx.Metadata.Save(ctx, meta); err != nil {
		_ = pctx.Storage.Delete(ctx, objectPath)
		return model.BackupMetadata{}, fmt.Errorf("save snapshot metadata: %w", err)
	}
	return meta, nil
}

// DetectVersion connects to SQLite and returns the version string.
func (p *Plugin) DetectVersion(ctx context.Context, cfg config.Database) (string, error) {
	out, err := runSqlite3(ctx, cfg, "SELECT sqlite_version();")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// FullBackup runs .dump and uploads the SQL dump.
func (p *Plugin) FullBackup(ctx context.Context, pctx plugin.PluginContext) (model.BackupMetadata, error) {
	start := time.Now().UTC()
	cfg := pctx.Config
	backupID := newBackupID()
	ts := start.Format("20060102T150405Z")
	objectPath := fmt.Sprintf("sqlite/full/%s/%s_%s.sql.gz", cfg.Name, ts, backupID)

	dump, err := runSqliteDump(ctx, cfg)
	if err != nil {
		return model.BackupMetadata{}, err
	}

	uploadMeta := storage.UploadMeta{Compress: true, Encrypt: pctx.Encryption}
	objInfo, err := pctx.Storage.Upload(ctx, objectPath, bytes.NewReader([]byte(dump)), uploadMeta)
	if err != nil {
		return model.BackupMetadata{}, fmt.Errorf("upload sqlite backup: %w", err)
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

// IncrementalBackup is not supported for SQLite.
func (p *Plugin) IncrementalBackup(ctx context.Context, pctx plugin.PluginContext, from model.LogPosition, stopAt time.Time) (model.BackupMetadata, error) {
	return model.BackupMetadata{}, plugin.ErrNotSupported
}

// RestoreFromFull downloads the SQL dump and imports it via .read.
func (p *Plugin) RestoreFromFull(ctx context.Context, pctx plugin.PluginContext, meta model.BackupMetadata) error {
	if len(meta.StoragePaths) == 0 {
		return fmt.Errorf("sqlite backup %s has no storage paths", meta.ID)
	}
	r, err := pctx.Storage.Download(ctx, meta.StoragePaths[0])
	if err != nil {
		return fmt.Errorf("download sqlite backup: %w", err)
	}
	defer r.Close()
	sqlBytes, err := io.ReadAll(r)
	if err != nil {
		return fmt.Errorf("read sqlite backup: %w", err)
	}
	sqlBytes = cleanSqliteDump(sqlBytes)
	if err := runSqliteRead(ctx, pctx.Config, sqlBytes); err != nil {
		return fmt.Errorf("import sqlite backup: %w", err)
	}
	return nil
}

// RestoreIncremental is not supported for SQLite.
func (p *Plugin) RestoreIncremental(ctx context.Context, pctx plugin.PluginContext, incrementals []model.BackupMetadata, stopAt time.Time) error {
	return plugin.ErrNotSupported
}

// runSqlite3 executes a single SQL statement via sqlite3 CLI.
func runSqlite3(ctx context.Context, cfg config.Database, sql string) (string, error) {
	args := []string{cfg.FilePath, sql}
	cmd := exec.CommandContext(ctx, "sqlite3", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("sqlite3 failed: %w; stderr: %s", err, stderr.String())
	}
	return stdout.String(), nil
}

// runSqliteDump runs .dump command to create a SQL dump.
func runSqliteDump(ctx context.Context, cfg config.Database) (string, error) {
	args := []string{cfg.FilePath, ".dump"}
	cmd := exec.CommandContext(ctx, "sqlite3", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("sqlite3 .dump failed: %w; stderr: %s", err, stderr.String())
	}
	return stdout.String(), nil
}

// runSqliteBackup uses the sqlite3 .backup command to create a consistent
// binary snapshot of the database at targetPath.
func runSqliteBackup(ctx context.Context, cfg config.Database, targetPath string) error {
	args := []string{cfg.FilePath, ".backup", targetPath}
	cmd := exec.CommandContext(ctx, "sqlite3", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("sqlite3 .backup failed: %w; stderr: %s", err, stderr.String())
	}
	return nil
}

// runSqliteRead executes a SQL script via sqlite3 .read command.
func runSqliteRead(ctx context.Context, cfg config.Database, sql []byte) error {
	tmpFile, err := writeTempFile(sql)
	if err != nil {
		return err
	}
	defer cleanupTempFile(tmpFile)
	args := []string{cfg.FilePath, ".read", tmpFile}
	cmd := exec.CommandContext(ctx, "sqlite3", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("sqlite3 .read failed: %w; stderr: %s", err, stderr.String())
	}
	return nil
}

// cleanSqliteDump removes PRAGMA statements that may cause issues during restore.
var sqlitePragmaRe = regexp.MustCompile(`(?m)^PRAGMA\s+.*;\s*\n`)

func cleanSqliteDump(data []byte) []byte {
	return sqlitePragmaRe.ReplaceAll(data, []byte("-- pragma stripped for restore\n"))
}

// newBackupID generates a random 6-character hex string.
func newBackupID() string {
	b := make([]byte, 3)
	if _, err := rand.Read(b); err != nil {
		return "000000"
	}
	return fmt.Sprintf("%x", b)
}

// writeTempFile writes data to a temporary file and returns its path.
func writeTempFile(data []byte) (string, error) {
	f, err := os.CreateTemp("", "waltch-sqlite-*.sql")
	if err != nil {
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return f.Name(), nil
}

// cleanupTempFile removes a temporary file, ignoring errors.
func cleanupTempFile(path string) {
	_ = os.Remove(path)
}
// Package postgresql implements the PostgreSQL database backup/restore plugin using
// pg_dump for full backups and psql for restores.
package postgresql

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

// Plugin is the PostgreSQL plugin.
type Plugin struct{}

// New constructs a Plugin.
func New() plugin.Plugin { return &Plugin{} }

// Type returns "postgresql".
func (p *Plugin) Type() string { return "postgresql" }

// SupportsIncremental reports false.
func (p *Plugin) SupportsIncremental() bool { return false }

// SupportsStreaming reports true; PostgreSQL streams WAL changes via pg_recvlogical.
func (p *Plugin) SupportsStreaming() bool { return true }

// StreamChanges starts continuous WAL streaming and blocks until ctx is cancelled.
// Segments are flushed to storage periodically and metadata is saved per segment.
func (p *Plugin) StreamChanges(ctx context.Context, pctx plugin.PluginContext, from model.LogPosition) error {
	generation := newGenerationID()
	streamer := newWalStreamer(pctx, generation)
	return streamer.Run(ctx, from)
}

// RestoreStreaming downloads streaming segments and replays them via psql,
// stopping at stopAt.
func (p *Plugin) RestoreStreaming(ctx context.Context, pctx plugin.PluginContext, segments []model.BackupMetadata, stopAt time.Time) error {
	replayer := newWalReplayer(pctx.Config)
	for _, seg := range segments {
		if err := replayer.Replay(ctx, pctx.Storage, seg, stopAt); err != nil {
			return fmt.Errorf("replay %s: %w", seg.ID, err)
		}
	}
	return nil
}

// CreateSnapshot runs pg_dump and marks the result as a streaming snapshot
// with a new Generation ID (similar to Litestream generations).
func (p *Plugin) CreateSnapshot(ctx context.Context, pctx plugin.PluginContext) (model.BackupMetadata, error) {
	start := time.Now().UTC()
	cfg := pctx.Config
	generation := newGenerationID()
	backupID := newBackupID()
	ts := start.Format("20060102T150405Z")
	objectPath := fmt.Sprintf("postgresql/stream/%s/%s/snapshot_%s_%s.sql.gz", cfg.Name, generation, ts, backupID)

	dump, err := runPgDump(ctx, cfg)
	if err != nil {
		return model.BackupMetadata{}, err
	}

	uploadMeta := storage.UploadMeta{Compress: true, Encrypt: pctx.Encryption}
	objInfo, err := pctx.Storage.Upload(ctx, objectPath, bytes.NewReader([]byte(dump)), uploadMeta)
	if err != nil {
		return model.BackupMetadata{}, fmt.Errorf("upload postgresql snapshot: %w", err)
	}

	// Record the current WAL LSN so streaming can resume from this point.
	lsn, _ := runPsql(ctx, cfg, "SELECT pg_current_wal_lsn();")
	lsn = strings.TrimSpace(lsn)

	version, _ := p.DetectVersion(ctx, cfg)
	meta := model.BackupMetadata{
		ID:              backupID,
		InstanceName:    cfg.Name,
		DatabaseType:    p.Type(),
		DatabaseVersion: version,
		BackupType:      model.BackupTypeStreaming,
		StartTime:       start,
		EndTime:         time.Now().UTC(),
		ToPosition:      model.LogPosition{LSN: lsn},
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

// DetectVersion connects to PostgreSQL and returns the version string.
func (p *Plugin) DetectVersion(ctx context.Context, cfg config.Database) (string, error) {
	out, err := runPsql(ctx, cfg, "SELECT version();")
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) > 0 {
		return lines[0], nil
	}
	return "", nil
}

// FullBackup runs pg_dump and uploads the SQL dump.
func (p *Plugin) FullBackup(ctx context.Context, pctx plugin.PluginContext) (model.BackupMetadata, error) {
	start := time.Now().UTC()
	cfg := pctx.Config
	backupID := newBackupID()
	ts := start.Format("20060102T150405Z")
	objectPath := fmt.Sprintf("postgresql/full/%s/%s_%s.sql.gz", cfg.Name, ts, backupID)

	dump, err := runPgDump(ctx, cfg)
	if err != nil {
		return model.BackupMetadata{}, err
	}

	uploadMeta := storage.UploadMeta{Compress: true, Encrypt: pctx.Encryption}
	objInfo, err := pctx.Storage.Upload(ctx, objectPath, bytes.NewReader([]byte(dump)), uploadMeta)
	if err != nil {
		return model.BackupMetadata{}, fmt.Errorf("upload postgresql backup: %w", err)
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

// IncrementalBackup is not supported for PostgreSQL.
func (p *Plugin) IncrementalBackup(ctx context.Context, pctx plugin.PluginContext, from model.LogPosition, stopAt time.Time) (model.BackupMetadata, error) {
	return model.BackupMetadata{}, plugin.ErrNotSupported
}

// RestoreFromFull downloads the SQL dump and imports it via psql.
func (p *Plugin) RestoreFromFull(ctx context.Context, pctx plugin.PluginContext, meta model.BackupMetadata) error {
	if len(meta.StoragePaths) == 0 {
		return fmt.Errorf("postgresql backup %s has no storage paths", meta.ID)
	}
	r, err := pctx.Storage.Download(ctx, meta.StoragePaths[0])
	if err != nil {
		return fmt.Errorf("download postgresql backup: %w", err)
	}
	defer r.Close()
	sqlBytes, err := io.ReadAll(r)
	if err != nil {
		return fmt.Errorf("read postgresql backup: %w", err)
	}
	sqlBytes = stripPrivilegedStatements(sqlBytes)
	if err := runPsqlScript(ctx, pctx.Config, sqlBytes); err != nil {
		return fmt.Errorf("import postgresql backup: %w", err)
	}
	return nil
}

// RestoreIncremental is not supported for PostgreSQL.
func (p *Plugin) RestoreIncremental(ctx context.Context, pctx plugin.PluginContext, incrementals []model.BackupMetadata, stopAt time.Time) error {
	return plugin.ErrNotSupported
}

// runPgDump executes pg_dump to create a plain-text SQL dump.
func runPgDump(ctx context.Context, cfg config.Database) (string, error) {
	args := []string{
		"-h", cfg.Host,
		"-p", fmt.Sprintf("%d", cfg.Port),
		"-U", cfg.User,
		"-d", cfg.Database,
		"-F", "p",
		"-v",
		"--no-owner",
		"--no-privileges",
	}
	cmd := exec.CommandContext(ctx, "pg_dump", args...)
	cmd.Env = append(os.Environ(), "PGPASSWORD="+cfg.Password)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("pg_dump failed: %w; stderr: %s", err, stderr.String())
	}
	return stdout.String(), nil
}

// runPsql executes a single SQL statement via psql.
func runPsql(ctx context.Context, cfg config.Database, sql string) (string, error) {
	args := []string{
		"-h", cfg.Host,
		"-p", fmt.Sprintf("%d", cfg.Port),
		"-U", cfg.User,
		"-d", cfg.Database,
		"-t",
		"-c", sql,
	}
	cmd := exec.CommandContext(ctx, "psql", args...)
	cmd.Env = append(os.Environ(), "PGPASSWORD="+cfg.Password)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("psql failed: %w; stderr: %s", err, stderr.String())
	}
	return stdout.String(), nil
}

// runPsqlScript executes a SQL script file via psql.
func runPsqlScript(ctx context.Context, cfg config.Database, sql []byte) error {
	tmpFile, err := writeTempFile(sql)
	if err != nil {
		return err
	}
	defer cleanupTempFile(tmpFile)
	args := []string{
		"-h", cfg.Host,
		"-p", fmt.Sprintf("%d", cfg.Port),
		"-U", cfg.User,
		"-d", cfg.Database,
		"-f", tmpFile,
	}
	cmd := exec.CommandContext(ctx, "psql", args...)
	cmd.Env = append(os.Environ(), "PGPASSWORD="+cfg.Password)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("psql script failed: %w; stderr: %s", err, stderr.String())
	}
	return nil
}

// stripPrivilegedStatements removes SET statements that require superuser privileges.
var pgPrivilegedRe = regexp.MustCompile(`(?m)^SET\s+(SESSION_REPLICATION_ROLE|role|search_path|client_min_messages|row_security).*;\s*\n`)

func stripPrivilegedStatements(data []byte) []byte {
	return pgPrivilegedRe.ReplaceAll(data, []byte("-- stripped for restore\n"))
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
	f, err := os.CreateTemp("", "waltch-pg-*.sql")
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

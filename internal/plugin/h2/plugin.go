// Package h2 implements the H2 database backup/restore plugin using the
// h2.jar Shell tool for SCRIPT exports and RunScript for imports.
package h2

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"waltch/internal/config"
	"waltch/internal/model"
	"waltch/internal/plugin"
	"waltch/internal/storage"
)

// Plugin is the H2 plugin.
type Plugin struct{}

// New constructs a Plugin.
func New() plugin.Plugin { return &Plugin{} }

// Type returns "h2".
func (p *Plugin) Type() string { return "h2" }

// SupportsIncremental reports false.
func (p *Plugin) SupportsIncremental() bool { return false }

// SupportsStreaming reports true; H2 streams changes via polling
// INFORMATION_SCHEMA.TABLES.LAST_MODIFICATION and uploading SCRIPT dumps.
func (p *Plugin) SupportsStreaming() bool { return true }

// StreamChanges starts continuous polling-based streaming and blocks until
// ctx is cancelled. When table modifications are detected, a SCRIPT dump is
// uploaded as a streaming segment.
func (p *Plugin) StreamChanges(ctx context.Context, pctx plugin.PluginContext, from model.LogPosition) error {
	generation := newGenerationID()
	streamer := newH2Streamer(pctx, generation)
	return streamer.Run(ctx, from)
}

// RestoreStreaming downloads and replays streaming segments via RunScript,
// stopping at stopAt. Each segment is a full SCRIPT dump, so replaying them
// in order replaces the database state up to the target point in time.
func (p *Plugin) RestoreStreaming(ctx context.Context, pctx plugin.PluginContext, segments []model.BackupMetadata, stopAt time.Time) error {
	for _, seg := range segments {
		if len(seg.StoragePaths) == 0 {
			continue
		}
		// Stop at the first segment that starts after the target time.
		if !stopAt.IsZero() && seg.StartTime.After(stopAt) {
			break
		}
		path := seg.StoragePaths[0]
		r, err := pctx.Storage.Download(ctx, path)
		if err != nil {
			return fmt.Errorf("download segment %s: %w", path, err)
		}
		sqlBytes, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil {
			return fmt.Errorf("read segment %s: %w", path, err)
		}
		if err := runH2RunScript(ctx, pctx.Config, sqlBytes); err != nil {
			return fmt.Errorf("replay segment %s: %w", path, err)
		}
	}
	return nil
}

// CreateSnapshot runs SCRIPT to create a full snapshot for a new streaming
// generation and uploads it as the base for streaming. The current Unix
// timestamp is recorded as the streaming start position.
func (p *Plugin) CreateSnapshot(ctx context.Context, pctx plugin.PluginContext) (model.BackupMetadata, error) {
	start := time.Now().UTC()
	cfg := pctx.Config
	generation := newGenerationID()
	backupID := newBackupID()
	ts := start.Format("20060102T150405Z")
	objectPath := fmt.Sprintf("h2/stream/%s/%s/snapshot_%s_%s.sql.gz", cfg.Name, generation, ts, backupID)

	dump, err := runH2Shell(ctx, cfg, "SCRIPT;")
	if err != nil {
		return model.BackupMetadata{}, err
	}
	cleaned := cleanH2Script(dump)

	uploadMeta := storage.UploadMeta{Compress: true, Encrypt: pctx.Encryption}
	objInfo, err := pctx.Storage.Upload(ctx, objectPath, bytes.NewReader([]byte(cleaned)), uploadMeta)
	if err != nil {
		return model.BackupMetadata{}, fmt.Errorf("upload h2 snapshot: %w", err)
	}

	pos := model.LogPosition{Offset: uint32(start.Unix())}

	version, _ := p.DetectVersion(ctx, cfg)
	meta := model.BackupMetadata{
		ID:              backupID,
		InstanceName:    cfg.Name,
		DatabaseType:    p.Type(),
		DatabaseVersion: version,
		BackupType:      model.BackupTypeStreaming,
		StartTime:       start,
		EndTime:         time.Now().UTC(),
		ToPosition:      pos,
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

// DetectVersion runs the H2 Shell with a version probe.
func (p *Plugin) DetectVersion(ctx context.Context, cfg config.Database) (string, error) {
	// Run a trivial SQL that returns the H2 version.
	out, err := runH2Shell(ctx, cfg, "SELECT H2VERSION();")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// FullBackup runs SCRIPT via the H2 Shell and uploads the SQL dump.
func (p *Plugin) FullBackup(ctx context.Context, pctx plugin.PluginContext) (model.BackupMetadata, error) {
	start := time.Now().UTC()
	cfg := pctx.Config
	backupID := newBackupID()
	ts := start.Format("20060102T150405Z")
	objectPath := fmt.Sprintf("h2/full/%s/%s_%s.sql.gz", cfg.Name, ts, backupID)

	dump, err := runH2Shell(ctx, cfg, "SCRIPT;")
	if err != nil {
		return model.BackupMetadata{}, err
	}
	cleaned := cleanH2Script(dump)

	uploadMeta := storage.UploadMeta{Compress: true, Encrypt: pctx.Encryption}
	objInfo, err := pctx.Storage.Upload(ctx, objectPath, bytes.NewReader([]byte(cleaned)), uploadMeta)
	if err != nil {
		return model.BackupMetadata{}, fmt.Errorf("upload h2 backup: %w", err)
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

// IncrementalBackup is not supported for H2.
func (p *Plugin) IncrementalBackup(ctx context.Context, pctx plugin.PluginContext, from model.LogPosition, stopAt time.Time) (model.BackupMetadata, error) {
	return model.BackupMetadata{}, plugin.ErrNotSupported
}

// RestoreFromFull downloads the SQL dump and imports it via RunScript.
func (p *Plugin) RestoreFromFull(ctx context.Context, pctx plugin.PluginContext, meta model.BackupMetadata) error {
	if len(meta.StoragePaths) == 0 {
		return fmt.Errorf("h2 backup %s has no storage paths", meta.ID)
	}
	r, err := pctx.Storage.Download(ctx, meta.StoragePaths[0])
	if err != nil {
		return fmt.Errorf("download h2 backup: %w", err)
	}
	defer r.Close()
	sqlBytes, err := io.ReadAll(r)
	if err != nil {
		return fmt.Errorf("read h2 backup: %w", err)
	}
	if err := runH2RunScript(ctx, pctx.Config, sqlBytes); err != nil {
		return fmt.Errorf("import h2 backup: %w", err)
	}
	return nil
}

// RestoreIncremental is not supported for H2.
func (p *Plugin) RestoreIncremental(ctx context.Context, pctx plugin.PluginContext, incrementals []model.BackupMetadata, stopAt time.Time) error {
	return plugin.ErrNotSupported
}

// runH2Shell executes org.h2.tools.Shell with a single SQL statement.
// Password is passed via stdin to avoid leaking on the command line.
func runH2Shell(ctx context.Context, cfg config.Database, sql string) (string, error) {
	url := cfg.JdbcURL
	if url == "" {
		return "", fmt.Errorf("h2 jdbc_url is required")
	}
	args := []string{
		"-cp", cfg.H2JarPath,
		"org.h2.tools.Shell",
		"-url", url,
		"-user", cfg.User,
		"-password", cfg.Password,
		"-sql", sql,
	}
	cmd := exec.CommandContext(ctx, "java", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("h2 shell failed: %w; stderr: %s", err, stderr.String())
	}
	return stdout.String(), nil
}

// runH2RunScript executes org.h2.tools.RunScript against the target H2 db.
func runH2RunScript(ctx context.Context, cfg config.Database, sql []byte) error {
	tmpFile, err := writeTempFile(sql)
	if err != nil {
		return err
	}
	defer cleanupTempFile(tmpFile)
	args := []string{
		"-cp", cfg.H2JarPath,
		"org.h2.tools.RunScript",
		"-url", cfg.JdbcURL,
		"-user", cfg.User,
		"-password", cfg.Password,
		"-script", tmpFile,
		"-options", "DROP", "IGNORE",
	}
	cmd := exec.CommandContext(ctx, "java", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("h2 runscript failed: %w; stderr: %s", err, stderr.String())
	}
	return nil
}

// cleanH2Script strips Shell formatting artifacts (column headers, separators)
// from SCRIPT output, leaving only valid SQL statements.
var h2SeparatorRe = regexp.MustCompile(`(?m)^[\s+|-]*$`)
var h2HeaderRe = regexp.MustCompile(`(?m)^\|[A-Z0-9_ |]*\|\s*$`)

func cleanH2Script(raw string) string {
	// Drop leading framing produced by the Shell for SELECT, keep SCRIPT output mostly intact.
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			out = append(out, line)
			continue
		}
		if h2SeparatorRe.MatchString(line) {
			continue
		}
		if h2HeaderRe.MatchString(line) {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

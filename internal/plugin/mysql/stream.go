package mysql

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"

	"waltch/internal/model"
	"waltch/internal/plugin"
	"waltch/internal/storage"
)

// newGenerationID returns a random 16-character hex string, similar to
// Litestream generation IDs.
func newGenerationID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "0000000000000000"
	}
	return hex.EncodeToString(b)
}

// CreateSnapshot runs mysqldump to create a full snapshot for a new streaming
// generation. The snapshot is uploaded under the streaming path namespace and
// its metadata records the binlog position so streaming can resume from there.
func (p *Plugin) CreateSnapshot(ctx context.Context, pctx plugin.PluginContext) (model.BackupMetadata, error) {
	start := time.Now().UTC()
	cfg := pctx.Config
	generation := newGenerationID()
	backupID := newBackupID()
	ts := start.Format("20060102T150405Z")
	objectPath := fmt.Sprintf("mysql/stream/%s/%s/snapshot_%s_%s.sql.gz", cfg.Name, generation, ts, backupID)

	dump, position, err := runMysqldump(ctx, cfg)
	if err != nil {
		return model.BackupMetadata{}, err
	}

	uploadMeta := storage.UploadMeta{Compress: true, Encrypt: pctx.Encryption}
	objInfo, err := pctx.Storage.Upload(ctx, objectPath, bytes.NewReader(dump), uploadMeta)
	if err != nil {
		return model.BackupMetadata{}, fmt.Errorf("upload streaming snapshot: %w", err)
	}

	version, _ := p.DetectVersion(ctx, cfg)
	meta := model.BackupMetadata{
		ID:              backupID,
		InstanceName:    cfg.Name,
		DatabaseType:    p.Type(),
		DatabaseVersion: version,
		BackupType:      model.BackupTypeStreaming,
		StartTime:       start,
		EndTime:         time.Now().UTC(),
		ToPosition:      position,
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

// StreamChanges streams binlog events continuously until ctx is cancelled.
// Segments are flushed to storage at size or time boundaries using the
// streaming policy's MaxSegmentBytes and SyncInterval. A new generation ID
// is assigned to this streaming session.
func (p *Plugin) StreamChanges(ctx context.Context, pctx plugin.PluginContext, from model.LogPosition) error {
	generation := newGenerationID()
	start := time.Now().UTC()
	streamer := newBinlogStreamer(pctx.Config, pctx.Storage, pctx.Encryption, pctx.Config.Backup.Streaming.MaxSegmentBytes)
	segPaths, lastPos, err := streamer.Run(ctx, from, time.Time{}, pctx.Config.Backup.Streaming.SyncInterval.Std())
	if err != nil {
		return err
	}
	// Save a single metadata record for the streaming session using a detached
	// context so it completes even when the parent context was cancelled.
	meta := model.BackupMetadata{
		ID:              newBackupID(),
		InstanceName:    pctx.Config.Name,
		DatabaseType:    p.Type(),
		BackupType:      model.BackupTypeStreaming,
		StartTime:       start,
		EndTime:         time.Now().UTC(),
		FromPosition:    from,
		ToPosition:      lastPos,
		StoragePaths:    segPaths,
		Encrypted:       pctx.Encryption,
		Generation:      generation,
		Note:            "streaming session",
	}
	saveCtx, saveCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer saveCancel()
	if err := pctx.Metadata.Save(saveCtx, meta); err != nil {
		return fmt.Errorf("save streaming metadata: %w", err)
	}
	return nil
}

// RestoreStreaming replays streaming segments up to stopAt using the binlog replayer.
func (p *Plugin) RestoreStreaming(ctx context.Context, pctx plugin.PluginContext, segments []model.BackupMetadata, stopAt time.Time) error {
	replayer := newReplayer(pctx.Config)
	for _, seg := range segments {
		if err := replayer.Replay(ctx, pctx.Storage, seg, stopAt); err != nil {
			return fmt.Errorf("replay %s: %w", seg.ID, err)
		}
	}
	return nil
}

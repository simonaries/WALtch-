package core

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"waltch/internal/config"
	"waltch/internal/model"
	"waltch/internal/plugin"
	"waltch/internal/storage"
)

// StreamScheduler runs continuous streaming replication for all configured
// databases that have streaming enabled. It is similar to the Litestream daemon:
// for each database it creates periodic snapshots and streams change segments
// in between.
type StreamScheduler struct {
	cfg     *config.Config
	storage storage.Storage
	mds     *MetadataStore
	plugins *plugin.Registry
	log     *slog.Logger
}

// NewStreamScheduler constructs a StreamScheduler.
func NewStreamScheduler(cfg *config.Config, s storage.Storage, mds *MetadataStore, plugins *plugin.Registry, log *slog.Logger) *StreamScheduler {
	if log == nil {
		log = slog.Default()
	}
	return &StreamScheduler{cfg: cfg, storage: s, mds: mds, plugins: plugins, log: log}
}

// Run blocks until ctx is cancelled, running a streaming goroutine per database.
func (ss *StreamScheduler) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	errCh := make(chan error, len(ss.cfg.Databases))

	for i := range ss.cfg.Databases {
		db := ss.cfg.Databases[i]
		if !db.Backup.Streaming.Enabled {
			continue
		}
		p, err := ss.plugins.New(db.Type)
		if err != nil {
			return fmt.Errorf("plugin for %s: %w", db.Name, err)
		}
		if !p.SupportsStreaming() {
			ss.log.WarnContext(ctx, "streaming not supported by plugin, skipping",
				"instance", db.Name, "db_type", db.Type)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := ss.runStream(ctx, db, p); err != nil && ctx.Err() == nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	var firstErr error
	for err := range errCh {
		if firstErr == nil {
			firstErr = err
		}
		ss.log.ErrorContext(ctx, "stream scheduler instance error", "error", err)
	}
	return firstErr
}

// runStream manages the snapshot + streaming lifecycle for a single database.
// It creates an initial snapshot, then streams changes until the snapshot interval
// elapses, at which point it creates a new snapshot and starts a new generation.
func (ss *StreamScheduler) runStream(ctx context.Context, db config.Database, p plugin.Plugin) error {
	log := ss.log.With("instance", db.Name, "db_type", db.Type, "mode", "streaming")

	snapshotInterval := db.Backup.Streaming.SnapshotInterval.Std()
	if snapshotInterval <= 0 {
		snapshotInterval = 24 * time.Hour
	}

	for {
		// Create a new snapshot (starts a new generation).
		log.InfoContext(ctx, "creating streaming snapshot")
		pctx := plugin.PluginContext{
			Config:     db,
			Storage:    ss.storage,
			Metadata:   ss.mds,
			Encryption: ss.storage.Encrypted(),
		}
		snapMeta, err := p.CreateSnapshot(ctx, pctx)
		if err != nil {
			return fmt.Errorf("create snapshot for %s: %w", db.Name, err)
		}
		log.InfoContext(ctx, "snapshot created",
			"backup_id", snapMeta.ID,
			"generation", snapMeta.Generation,
			"size", snapMeta.Size)

		// Run retention after snapshot.
		if err := ss.runRetention(ctx, db); err != nil {
			log.WarnContext(ctx, "retention after snapshot failed", "error", err)
		}

		// Stream changes until the next snapshot is due.
		streamCtx, streamCancel := context.WithTimeout(ctx, snapshotInterval)
		log.InfoContext(ctx, "streaming changes until next snapshot",
			"stop_at", time.Now().UTC().Add(snapshotInterval).Format(time.RFC3339),
			"generation", snapMeta.Generation)

		streamErr := p.StreamChanges(streamCtx, pctx, snapMeta.ToPosition)
		streamCancel()

		if streamErr != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "streaming ended with error", "error", streamErr)
		} else if ctx.Err() != nil {
			log.InfoContext(ctx, "streaming stopped by context cancellation")
			return nil
		} else {
			log.InfoContext(ctx, "snapshot interval reached, creating new snapshot")
		}
	}
}

// runRetention executes the prune policy for the instance.
func (ss *StreamScheduler) runRetention(ctx context.Context, db config.Database) error {
	all, err := ss.mds.List(ctx, db.Type, db.Name)
	if err != nil {
		return err
	}
	policy := RetentionPolicy{
		RetentionDays:    db.Backup.RetentionDays,
		RetentionMinFull: db.Backup.RetentionMinFull,
	}
	plan := policy.Plan(all, time.Now().UTC())
	pruner := NewPruner(ss.storage, ss.mds, ss.log)
	return pruner.Execute(ctx, plan, false)
}

// ListStreamingSegments returns all streaming backup segments for an instance,
// sorted by StartTime ascending.
func (m *MetadataStore) ListStreamingSegments(ctx context.Context, dbType, instance string) ([]model.BackupMetadata, error) {
	all, err := m.List(ctx, dbType, instance)
	if err != nil {
		return nil, err
	}
	var out []model.BackupMetadata
	for _, b := range all {
		if b.BackupType == model.BackupTypeStreaming {
			out = append(out, b)
		}
	}
	return out, nil
}

// LatestStreamingSnapshot returns the most recent streaming snapshot for an instance.
func (m *MetadataStore) LatestStreamingSnapshot(ctx context.Context, dbType, instance string) (model.BackupMetadata, error) {
	all, err := m.List(ctx, dbType, instance)
	if err != nil {
		return model.BackupMetadata{}, err
	}
	var best *model.BackupMetadata
	for i := range all {
		b := &all[i]
		if b.BackupType != model.BackupTypeStreaming {
			continue
		}
		// Snapshots are identified by having a single storage path ending in snapshot
		if len(b.StoragePaths) == 0 {
			continue
		}
		if best == nil || b.EndTime.After(best.EndTime) {
			best = b
		}
	}
	if best == nil {
		return model.BackupMetadata{}, fmt.Errorf("no streaming snapshot for %s/%s", dbType, instance)
	}
	return *best, nil
}

// StreamingSegmentsBetween returns streaming segments between (from, to].
func (m *MetadataStore) StreamingSegmentsBetween(ctx context.Context, dbType, instance string, from, to time.Time) ([]model.BackupMetadata, error) {
	all, err := m.List(ctx, dbType, instance)
	if err != nil {
		return nil, err
	}
	var out []model.BackupMetadata
	for i := range all {
		b := &all[i]
		if b.BackupType != model.BackupTypeStreaming {
			continue
		}
		if b.StartTime.IsZero() {
			continue
		}
		end := b.EndTime
		if end.IsZero() {
			end = b.StartTime
		}
		// Skip snapshots - they are restored separately
		if len(b.StoragePaths) > 0 && containsSnapshot(b.StoragePaths[0]) {
			continue
		}
		if b.StartTime.After(from) && !end.After(to) {
			out = append(out, *b)
		}
	}
	return out, nil
}

// containsSnapshot checks if a storage path is a snapshot file.
func containsSnapshot(path string) bool {
	// Snapshot paths contain "snapshot_" in the filename
	for i := 0; i < len(path)-9; i++ {
		if path[i:i+9] == "snapshot_" {
			return true
		}
	}
	return false
}

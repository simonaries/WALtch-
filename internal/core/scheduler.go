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

// Scheduler runs per-instance backup loops under a daemon.
type Scheduler struct {
	cfg     *config.Config
	storage storage.Storage
	mds     *MetadataStore
	plugins *plugin.Registry
	log     *slog.Logger
}

// NewScheduler constructs a Scheduler.
func NewScheduler(cfg *config.Config, s storage.Storage, mds *MetadataStore, plugins *plugin.Registry, log *slog.Logger) *Scheduler {
	if log == nil {
		log = slog.Default()
	}
	return &Scheduler{cfg: cfg, storage: s, mds: mds, plugins: plugins, log: log}
}

// Run blocks until ctx is cancelled, running per-instance goroutines.
func (s *Scheduler) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	errCh := make(chan error, len(s.cfg.Databases))

	for i := range s.cfg.Databases {
		db := s.cfg.Databases[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.runInstance(ctx, db); err != nil && ctx.Err() == nil {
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
		s.log.ErrorContext(ctx, "scheduler instance error", "error", err)
	}
	return firstErr
}

// runInstance runs the full + incremental loop for a single database.
func (s *Scheduler) runInstance(ctx context.Context, db config.Database) error {
	p, err := s.plugins.New(db.Type)
	if err != nil {
		return fmt.Errorf("plugin for %s: %w", db.Name, err)
	}
	fullInterval := db.Backup.FullInterval.Std()
	if fullInterval <= 0 {
		fullInterval = 24 * time.Hour
	}
	log := s.log.With("instance", db.Name, "db_type", db.Type)

	for {
		log.InfoContext(ctx, "scheduling next backup cycle")
		nextFullAt, lastFull, err := s.planNextFull(ctx, db, p, fullInterval)
		if err != nil {
			log.WarnContext(ctx, "planning next full failed", "error", err)
		}

		// If due, run a full backup immediately.
		if err == nil && (nextFullAt.IsZero() || time.Now().UTC().After(nextFullAt)) {
			log.InfoContext(ctx, "running full backup")
			pctx := plugin.PluginContext{Config: db, Storage: s.storage, Metadata: s.mds, Encryption: s.storage.Encrypted()}
			meta, err := p.FullBackup(ctx, pctx)
			if err != nil {
				log.ErrorContext(ctx, "full backup failed", "error", err)
			} else {
				log.InfoContext(ctx, "full backup complete", "backup_id", meta.ID, "size", meta.Size)
				lastFull = meta
				if err := s.runRetention(ctx, db); err != nil {
					log.WarnContext(ctx, "retention after full failed", "error", err)
				}
			}
		}

		// If the plugin supports incremental and we have a full backup, run the
		// incremental loop until the next full is due.
		if p.SupportsIncremental() && db.Backup.Incremental && lastFull.ID != "" {
			stopAt := time.Now().UTC().Add(fullInterval)
			if !nextFullAt.IsZero() && nextFullAt.Before(stopAt) {
				stopAt = nextFullAt
			}
			log.InfoContext(ctx, "running incremental until", "stop_at", stopAt.Format(time.RFC3339))
			pctx := plugin.PluginContext{Config: db, Storage: s.storage, Metadata: s.mds, Encryption: s.storage.Encrypted()}
			incMeta, err := p.IncrementalBackup(ctx, pctx, lastFull.ToPosition, stopAt)
			if err != nil && ctx.Err() == nil {
				log.WarnContext(ctx, "incremental backup ended", "error", err)
			} else if err == nil {
				log.InfoContext(ctx, "incremental backup complete", "backup_id", incMeta.ID, "segments", len(incMeta.StoragePaths))
			}
		}

		// Sleep until next full or context cancel, whichever first.
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(sleepUntilNextFull(nextFullAt, fullInterval)):
		}
	}
}

// planNextFull returns the time at which the next full backup should run, and
// the most recent full backup metadata (zero value if none).
func (s *Scheduler) planNextFull(ctx context.Context, db config.Database, p plugin.Plugin, fullInterval time.Duration) (time.Time, model.BackupMetadata, error) {
	all, err := s.mds.List(ctx, db.Type, db.Name)
	if err != nil {
		return time.Time{}, model.BackupMetadata{}, err
	}
	var latest model.BackupMetadata
	for _, m := range all {
		if m.BackupType == model.BackupTypeFull {
			if latest.ID == "" || m.EndTime.After(latest.EndTime) {
				latest = m
			}
		}
	}
	if latest.ID == "" {
		return time.Time{}, model.BackupMetadata{}, nil
	}
	return latest.EndTime.Add(fullInterval), latest, nil
}

// sleepUntilNextFull returns the duration to sleep before re-evaluating the loop.
func sleepUntilNextFull(nextFullAt time.Time, fullInterval time.Duration) time.Duration {
	if nextFullAt.IsZero() {
		return 30 * time.Second
	}
	d := time.Until(nextFullAt)
	if d < 30*time.Second {
		return 30 * time.Second
	}
	if d > fullInterval {
		return fullInterval
	}
	return d
}

// runRetention executes the prune policy for the instance.
func (s *Scheduler) runRetention(ctx context.Context, db config.Database) error {
	all, err := s.mds.List(ctx, db.Type, db.Name)
	if err != nil {
		return err
	}
	policy := RetentionPolicy{
		RetentionDays:    db.Backup.RetentionDays,
		RetentionMinFull: db.Backup.RetentionMinFull,
	}
	plan := policy.Plan(all, time.Now().UTC())
	pruner := NewPruner(s.storage, s.mds, s.log)
	return pruner.Execute(ctx, plan, false)
}

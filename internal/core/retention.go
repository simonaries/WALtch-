package core

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"waltch/internal/model"
	"waltch/internal/storage"
)

// RetentionPolicy decides which backups to keep and which to delete.
type RetentionPolicy struct {
	RetentionDays    int
	RetentionMinFull int
}

// Plan contains the planned keep/delete sets for a prune operation.
type Plan struct {
	Keep      []model.BackupMetadata
	Delete    []model.BackupMetadata
	Orphaned  []string // storage paths with no metadata
}

// Plan computes the keep/delete sets from a list of metadata.
func (p RetentionPolicy) Plan(all []model.BackupMetadata, now time.Time) Plan {
	cutoff := now.AddDate(0, 0, -p.RetentionDays)

	full := make([]model.BackupMetadata, 0)
	incremental := make([]model.BackupMetadata, 0)
	for _, b := range all {
		if b.BackupType == model.BackupTypeFull {
			full = append(full, b)
		} else {
			incremental = append(incremental, b)
		}
	}
	sort.Slice(full, func(i, j int) bool { return full[i].EndTime.After(full[j].EndTime) })

	keepFull := make(map[string]struct{})
	keepSet := make(map[string]struct{})
	for i, b := range full {
		if i < p.RetentionMinFull {
			keepFull[b.ID] = struct{}{}
			keepSet[b.ID] = struct{}{}
			continue
		}
		if !b.EndTime.Before(cutoff) {
			keepFull[b.ID] = struct{}{}
			keepSet[b.ID] = struct{}{}
		}
	}

	// Keep incrementals that belong to a kept full backup (start after a kept full's end).
	// We pair each incremental with the most recent full that ended before its start.
	for _, inc := range incremental {
		var parent *model.BackupMetadata
		for i := range full {
			f := &full[i]
			if _, ok := keepFull[f.ID]; !ok {
				continue
			}
			if f.EndTime.IsZero() {
				continue
			}
			if !inc.StartTime.After(f.EndTime) {
				continue
			}
			if parent == nil || f.EndTime.After(parent.EndTime) {
				parent = f
			}
		}
		if parent != nil {
			// Keep incrementals until the next kept full starts.
			nextFullStart := time.Time{}
			for i := range full {
				f := &full[i]
				if _, ok := keepFull[f.ID]; !ok {
					continue
				}
				if f.StartTime.After(parent.EndTime) {
					if nextFullStart.IsZero() || f.StartTime.Before(nextFullStart) {
						nextFullStart = f.StartTime
					}
				}
			}
			if nextFullStart.IsZero() || inc.StartTime.Before(nextFullStart) {
				keepSet[inc.ID] = struct{}{}
			}
		}
	}

	var keep, del []model.BackupMetadata
	for _, b := range all {
		if _, ok := keepSet[b.ID]; ok {
			keep = append(keep, b)
		} else {
			del = append(del, b)
		}
	}
	return Plan{Keep: keep, Delete: del}
}

// Pruner executes prune plans against storage and metadata.
type Pruner struct {
	storage  storage.Storage
	metadata *MetadataStore
	log      *slog.Logger
}

// NewPruner constructs a Pruner.
func NewPruner(s storage.Storage, md *MetadataStore, log *slog.Logger) *Pruner {
	if log == nil {
		log = slog.Default()
	}
	return &Pruner{storage: s, metadata: md, log: log}
}

// Execute applies a plan. If dryRun is true, no objects are deleted.
func (p *Pruner) Execute(ctx context.Context, plan Plan, dryRun bool) error {
	for _, b := range plan.Delete {
		for _, path := range b.StoragePaths {
			if dryRun {
				p.log.InfoContext(ctx, "prune dry-run: would delete object", "path", path, "backup_id", b.ID)
				continue
			}
			if err := p.storage.Delete(ctx, path); err != nil {
				p.log.WarnContext(ctx, "prune: failed to delete object", "path", path, "error", err)
			}
		}
		if dryRun {
			p.log.InfoContext(ctx, "prune dry-run: would delete metadata", "backup_id", b.ID, "instance", b.InstanceName)
			continue
		}
		if err := p.metadata.Delete(ctx, b); err != nil {
			return fmt.Errorf("delete metadata %s: %w", b.ID, err)
		}
		p.log.InfoContext(ctx, "prune: deleted backup", "backup_id", b.ID, "instance", b.InstanceName)
	}
	for _, path := range plan.Orphaned {
		if dryRun {
			p.log.InfoContext(ctx, "prune dry-run: would delete orphaned object", "path", path)
			continue
		}
		if err := p.storage.Delete(ctx, path); err != nil {
			p.log.WarnContext(ctx, "prune: failed to delete orphaned object", "path", path, "error", err)
		}
	}
	return nil
}

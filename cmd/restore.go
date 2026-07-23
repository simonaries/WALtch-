package cmd

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"waltch/internal/config"
	"waltch/internal/model"
	"waltch/internal/plugin"
)

func newRestoreCommand(gf *globalFlags) *cobra.Command {
	var instance string
	var targetTime string
	var backupID string
	var streamingMode bool
	cmd := &cobra.Command{
		Use:   "restore",
		Short: "Restore an instance to a target time (PITR) or from streaming backups",
		Long: `Restore a database to a target point in time.

Standard restore (default):
  1. Finds the latest full backup ending before --target-time.
  2. Imports the full backup.
  3. Replays incremental backups ending before --target-time, stopping at --target-time.

Streaming restore (--streaming):
  1. Finds the latest streaming snapshot ending before --target-time.
  2. Restores the snapshot.
  3. Replays streaming segments (WAL/binlog/changelog) up to --target-time.

The target database must already exist and be writable; WALtch does not
create or drop databases automatically.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := withSignalCancellation()
			defer cancel()
			app, err := buildApp(ctx, gf)
			if err != nil {
				return err
			}
			return runRestore(ctx, app, instance, targetTime, backupID, streamingMode)
		},
	}
	cmd.Flags().StringVar(&instance, "instance", "", "instance name (required)")
	cmd.Flags().StringVar(&targetTime, "target-time", "", "target time, RFC3339 or 'YYYY-MM-DD HH:MM:SS' (required for PITR)")
	cmd.Flags().StringVar(&backupID, "backup-id", "", "specific full backup id to restore (skips PITR lookup)")
	cmd.Flags().BoolVar(&streamingMode, "streaming", false, "restore from streaming backups instead of full+incremental")
	return cmd
}

func runRestore(ctx context.Context, app *appContext, instance, targetTimeStr, backupID string, streamingMode bool) error {
	if instance == "" {
		return fmt.Errorf("--instance is required")
	}
	db := app.cfg.FindDatabase(instance)
	if db == nil {
		return fmt.Errorf("instance %q not found in config", instance)
	}
	p, err := app.plugins.New(db.Type)
	if err != nil {
		return fmt.Errorf("plugin for %s: %w", db.Name, err)
	}

	var target time.Time
	if targetTimeStr != "" {
		target, err = parseTime(targetTimeStr)
		if err != nil {
			return err
		}
	}
	if targetTimeStr == "" && backupID == "" {
		return fmt.Errorf("either --target-time or --backup-id is required")
	}

	pctx := plugin.PluginContext{
		Config:     *db,
		Storage:    app.storage,
		Metadata:   app.mds,
		Encryption: app.storage.Encrypted(),
	}

	// Streaming restore path
	if streamingMode {
		return runStreamingRestore(ctx, app, p, pctx, *db, target, backupID)
	}

	// Standard restore path
	var fullMeta model.BackupMetadata
	if backupID != "" {
		fullMeta, err = app.mds.Get(ctx, db.Type, db.Name, backupID)
		if err != nil {
			return fmt.Errorf("load backup %s: %w", backupID, err)
		}
	} else {
		fullMeta, err = app.mds.LatestFullBefore(ctx, db.Type, db.Name, target)
		if err != nil {
			return err
		}
	}
	app.log.InfoContext(ctx, "restoring from full backup", "backup_id", fullMeta.ID, "instance", db.Name)

	if err := p.RestoreFromFull(ctx, pctx, fullMeta); err != nil {
		return fmt.Errorf("restore full: %w", err)
	}

	if !p.SupportsIncremental() || targetTimeStr == "" {
		fmt.Printf("instance=%s restored_to=%s full_backup_id=%s\n", db.Name, fullMeta.EndTime.Format(time.RFC3339), fullMeta.ID)
		return nil
	}

	incMetas, err := app.mds.IncrementalsBetween(ctx, db.Type, db.Name, fullMeta.EndTime, target)
	if err != nil {
		return fmt.Errorf("list incrementals: %w", err)
	}
	app.log.InfoContext(ctx, "replaying incremental backups", "count", len(incMetas))
	if err := p.RestoreIncremental(ctx, pctx, incMetas, target); err != nil {
		return fmt.Errorf("replay incrementals: %w", err)
	}
	fmt.Printf("instance=%s restored_to=%s full_backup_id=%s incrementals=%d\n", db.Name, target.Format(time.RFC3339), fullMeta.ID, len(incMetas))
	return nil
}

// runStreamingRestore restores from streaming snapshots and segments.
func runStreamingRestore(ctx context.Context, app *appContext, p plugin.Plugin, pctx plugin.PluginContext, db config.Database, target time.Time, backupID string) error {
	if !p.SupportsStreaming() {
		return fmt.Errorf("streaming restore not supported for database type %q", db.Type)
	}

	// Find the streaming snapshot to restore from
	var snapMeta model.BackupMetadata
	var err error
	if backupID != "" {
		snapMeta, err = app.mds.Get(ctx, db.Type, db.Name, backupID)
		if err != nil {
			return fmt.Errorf("load streaming backup %s: %w", backupID, err)
		}
	} else {
		snapMeta, err = app.mds.LatestStreamingSnapshot(ctx, db.Type, db.Name)
		if err != nil {
			return fmt.Errorf("no streaming snapshot found for %s: %w", db.Name, err)
		}
	}

	app.log.InfoContext(ctx, "restoring from streaming snapshot",
		"backup_id", snapMeta.ID,
		"generation", snapMeta.Generation,
		"instance", db.Name)

	// Restore the snapshot via RestoreFromFull (snapshots are full dumps)
	if err := p.RestoreFromFull(ctx, pctx, snapMeta); err != nil {
		return fmt.Errorf("restore streaming snapshot: %w", err)
	}

	if target.IsZero() {
		fmt.Printf("instance=%s restored_to=%s snapshot_id=%s generation=%s\n",
			db.Name, snapMeta.EndTime.Format(time.RFC3339), snapMeta.ID, snapMeta.Generation)
		return nil
	}

	// Find and replay streaming segments after the snapshot up to target time
	segments, err := app.mds.StreamingSegmentsBetween(ctx, db.Type, db.Name, snapMeta.EndTime, target)
	if err != nil {
		return fmt.Errorf("list streaming segments: %w", err)
	}
	app.log.InfoContext(ctx, "replaying streaming segments", "count", len(segments), "generation", snapMeta.Generation)
	if err := p.RestoreStreaming(ctx, pctx, segments, target); err != nil {
		return fmt.Errorf("replay streaming segments: %w", err)
	}
	fmt.Printf("instance=%s restored_to=%s snapshot_id=%s generation=%s segments=%d\n",
		db.Name, target.Format(time.RFC3339), snapMeta.ID, snapMeta.Generation, len(segments))
	return nil
}

// parseTime parses a target time in RFC3339 or 'YYYY-MM-DD HH:MM:SS' format.
func parseTime(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.Local); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("invalid time %q (use RFC3339 or 'YYYY-MM-DD HH:MM:SS')", s)
}

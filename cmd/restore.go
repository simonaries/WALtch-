package cmd

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"waltch/internal/model"
	"waltch/internal/plugin"
)

func newRestoreCommand(gf *globalFlags) *cobra.Command {
	var instance string
	var targetTime string
	var backupID string
	cmd := &cobra.Command{
		Use:   "restore",
		Short: "Restore an instance to a target time (PITR for MySQL, last full for H2)",
		Long: `Restore a database to a target point in time.

For MySQL:
  1. Finds the latest full backup ending before --target-time.
  2. Imports the full backup.
  3. Replays incremental backups ending before --target-time, stopping at --target-time.

For H2:
  1. Finds the latest full backup ending before --target-time.
  2. Imports it via RunScript (no incremental replay).

The target database must already exist and be writable; WALtch does not
create or drop databases automatically.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := withSignalCancellation()
			defer cancel()
			app, err := buildApp(ctx, gf)
			if err != nil {
				return err
			}
			return runRestore(ctx, app, instance, targetTime, backupID)
		},
	}
	cmd.Flags().StringVar(&instance, "instance", "", "instance name (required)")
	cmd.Flags().StringVar(&targetTime, "target-time", "", "target time, RFC3339 or 'YYYY-MM-DD HH:MM:SS' (required for PITR)")
	cmd.Flags().StringVar(&backupID, "backup-id", "", "specific full backup id to restore (skips PITR lookup)")
	return cmd
}

func runRestore(ctx context.Context, app *appContext, instance, targetTimeStr, backupID string) error {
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

	pctx := plugin.PluginContext{
		Config:     *db,
		Storage:    app.storage,
		Metadata:   app.mds,
		Encryption: app.storage.Encrypted(),
	}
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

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

func newBackupCommand(gf *globalFlags) *cobra.Command {
	var instance string
	var onlyIncremental bool
	cmd := &cobra.Command{
		Use:   "backup",
		Short: "Run a full backup for one or all instances",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := withSignalCancellation()
			defer cancel()
			app, err := buildApp(ctx, gf)
			if err != nil {
				return err
			}
			return runBackup(ctx, app, instance, onlyIncremental)
		},
	}
	cmd.Flags().StringVar(&instance, "instance", "", "target instance name (default: all)")
	cmd.Flags().BoolVar(&onlyIncremental, "incremental", false, "run an incremental backup (MySQL only)")
	return cmd
}

func runBackup(ctx context.Context, app *appContext, instance string, incrementalOnly bool) error {
	targets := app.cfg.Databases
	if instance != "" {
		db := app.cfg.FindDatabase(instance)
		if db == nil {
			return fmt.Errorf("instance %q not found in config", instance)
		}
		targets = []config.Database{*db}
	}

	for _, db := range targets {
		p, err := app.plugins.New(db.Type)
		if err != nil {
			return fmt.Errorf("plugin for %s: %w", db.Name, err)
		}
		pctx := plugin.PluginContext{
			Config:     db,
			Storage:    app.storage,
			Metadata:   app.mds,
			Encryption: app.storage.Encrypted(),
		}
		if incrementalOnly {
			if !p.SupportsIncremental() {
				app.log.WarnContext(ctx, "incremental not supported; skipping", "instance", db.Name)
				continue
			}
			last, err := latestFull(ctx, app, db)
			if err != nil {
				return fmt.Errorf("need full backup before incremental for %s: %w", db.Name, err)
			}
			meta, err := p.IncrementalBackup(ctx, pctx, last.ToPosition, time.Time{})
			if err != nil {
				return fmt.Errorf("incremental backup %s: %w", db.Name, err)
			}
			fmt.Printf("instance=%s type=incremental backup_id=%s segments=%d\n", db.Name, meta.ID, len(meta.StoragePaths))
			continue
		}
		meta, err := p.FullBackup(ctx, pctx)
		if err != nil {
			return fmt.Errorf("full backup %s: %w", db.Name, err)
		}
		fmt.Printf("instance=%s type=full backup_id=%s size=%d checksum=%s\n", db.Name, meta.ID, meta.Size, meta.Checksum)
	}
	return nil
}

// latestFull returns the most recent full backup for an instance.
func latestFull(ctx context.Context, app *appContext, db config.Database) (model.BackupMetadata, error) {
	return app.mds.LatestFullBefore(ctx, db.Type, db.Name, farFuture())
}

// farFuture returns a time far in the future, used as an upper bound when querying backups.
func farFuture() time.Time {
	return time.Now().UTC().AddDate(100, 0, 0)
}


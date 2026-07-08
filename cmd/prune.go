package cmd

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"waltch/internal/config"
	"waltch/internal/core"
	"waltch/internal/model"
)

func newPruneCommand(gf *globalFlags) *cobra.Command {
	var instance string
	var dbType string
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Apply the retention policy and delete expired backups",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := withSignalCancellation()
			defer cancel()
			app, err := buildApp(ctx, gf)
			if err != nil {
				return err
			}
			return runPrune(ctx, app, dbType, instance, dryRun)
		},
	}
	cmd.Flags().StringVar(&instance, "instance", "", "instance name (default: all)")
	cmd.Flags().StringVar(&dbType, "type", "", "database type (default: all)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would be deleted without deleting")
	return cmd
}

func runPrune(ctx context.Context, app *appContext, dbType, instance string, dryRun bool) error {
	all, err := app.mds.List(ctx, dbType, instance)
	if err != nil {
		return err
	}
	byInstance := groupByInstance(all)
	totalDelete := 0
	for key, metas := range byInstance {
		db := lookupDB(app, key.dbType, key.instance)
		if db == nil {
			app.log.WarnContext(ctx, "no config for instance; using defaults", "instance", key.instance, "db_type", key.dbType)
			db = defaultPolicyDB(key.dbType, key.instance)
		}
		policy := core.RetentionPolicy{
			RetentionDays:    db.Backup.RetentionDays,
			RetentionMinFull: db.Backup.RetentionMinFull,
		}
		plan := policy.Plan(metas, time.Now().UTC())
		app.log.InfoContext(ctx, "prune plan", "instance", key.instance, "keep", len(plan.Keep), "delete", len(plan.Delete), "dry_run", dryRun)
		for _, m := range plan.Delete {
			fmt.Printf("would_delete=true instance=%s backup_id=%s type=%s paths=%d\n",
				m.InstanceName, m.ID, m.BackupType, len(m.StoragePaths))
		}
		pruner := core.NewPruner(app.storage, app.mds, app.log)
		if err := pruner.Execute(ctx, plan, dryRun); err != nil {
			return fmt.Errorf("prune %s/%s: %w", key.dbType, key.instance, err)
		}
		totalDelete += len(plan.Delete)
	}
	fmt.Printf("prune complete deleted=%d dry_run=%t\n", totalDelete, dryRun)
	return nil
}

type instKey struct {
	dbType   string
	instance string
}

func groupByInstance(all []model.BackupMetadata) map[instKey][]model.BackupMetadata {
	out := map[instKey][]model.BackupMetadata{}
	for _, m := range all {
		k := instKey{dbType: m.DatabaseType, instance: m.InstanceName}
		out[k] = append(out[k], m)
	}
	return out
}

func lookupDB(app *appContext, dbType, instance string) *config.Database {
	for i := range app.cfg.Databases {
		db := &app.cfg.Databases[i]
		if db.Name == instance && db.Type == dbType {
			return db
		}
	}
	return nil
}

func defaultPolicyDB(dbType, instance string) *config.Database {
	return &config.Database{
		Type: dbType,
		Name: instance,
		Backup: config.BackupPolicy{
			RetentionDays:    14,
			RetentionMinFull: 3,
		},
	}
}

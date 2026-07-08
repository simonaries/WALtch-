package cmd

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"waltch/internal/core"
	"waltch/internal/model"
)

func newVerifyCommand(gf *globalFlags) *cobra.Command {
	var backupID string
	var instance string
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Verify backup integrity by recomputing checksums",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := withSignalCancellation()
			defer cancel()
			app, err := buildApp(ctx, gf)
			if err != nil {
				return err
			}
			return runVerify(ctx, app, instance, backupID)
		},
	}
	cmd.Flags().StringVar(&backupID, "backup-id", "", "backup id to verify (required)")
	cmd.Flags().StringVar(&instance, "instance", "", "instance name (required)")
	return cmd
}

func runVerify(ctx context.Context, app *appContext, instance, backupID string) error {
	if backupID == "" {
		return fmt.Errorf("--backup-id is required")
	}
	if instance == "" {
		return fmt.Errorf("--instance is required")
	}
	var meta model.BackupMetadata
	var found bool
	for _, dbType := range app.plugins.Types() {
		m, err := app.mds.Get(ctx, dbType, instance, backupID)
		if err == nil {
			meta = m
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("backup %s for instance %s not found", backupID, instance)
	}
	if err := core.Verify(ctx, app.storage, meta, app.log); err != nil {
		return err
	}
	fmt.Printf("backup_id=%s status=ok checksum=%s\n", meta.ID, meta.Checksum)
	return nil
}

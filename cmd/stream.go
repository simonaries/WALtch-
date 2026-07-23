package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"waltch/internal/core"
)

func newStreamCommand(gf *globalFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "stream",
		Short: "Run continuous streaming replication (Litestream-style)",
		Long: `Run continuous streaming replication for all databases with streaming enabled.

For each database with backup.streaming.enabled=true, this command:
  1. Creates an initial full snapshot (starting a new generation).
  2. Continuously streams database changes (WAL/binlog/changelog) to storage.
  3. Periodically creates new snapshots based on snapshot_interval.
  4. Applies retention policies to clean old segments.

This is similar to Litestream's replication daemon, but supports MySQL
(via binlog), PostgreSQL (via logical replication), SQLite (via WAL
monitoring), and H2 (via periodic SCRIPT dumps).

The command blocks until interrupted (SIGINT/SIGTERM).`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := withSignalCancellation()
			defer cancel()
			app, err := buildApp(ctx, gf)
			if err != nil {
				return err
			}

			// Count enabled streaming instances
			enabled := 0
			for _, db := range app.cfg.Databases {
				if db.Backup.Streaming.Enabled {
					enabled++
				}
			}
			if enabled == 0 {
				return fmt.Errorf("no databases have streaming enabled (set backup.streaming.enabled=true)")
			}

			app.log.InfoContext(ctx, "starting stream daemon",
				"streaming_instances", enabled,
				"total_instances", len(app.cfg.Databases))

			sched := core.NewStreamScheduler(app.cfg, app.storage, app.mds, app.plugins, app.log)
			return sched.Run(ctx)
		},
	}
	return cmd
}

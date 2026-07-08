package cmd

import (
	"github.com/spf13/cobra"

	"waltch/internal/core"
)

func newDaemonCommand(gf *globalFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Run the continuous backup scheduler",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := withSignalCancellation()
			defer cancel()
			app, err := buildApp(ctx, gf)
			if err != nil {
				return err
			}
			sched := core.NewScheduler(app.cfg, app.storage, app.mds, app.plugins, app.log)
			app.log.InfoContext(ctx, "starting daemon", "instances", len(app.cfg.Databases))
			return sched.Run(ctx)
		},
	}
	return cmd
}

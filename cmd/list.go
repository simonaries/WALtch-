package cmd

import (
	"context"
	"fmt"
	"os"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"waltch/internal/model"
)

func newListCommand(gf *globalFlags) *cobra.Command {
	var instance string
	var dbType string
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List backup records",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := withSignalCancellation()
			defer cancel()
			app, err := buildApp(ctx, gf)
			if err != nil {
				return err
			}
			return runList(ctx, app, dbType, instance, jsonOut)
		},
	}
	cmd.Flags().StringVar(&instance, "instance", "", "filter by instance name")
	cmd.Flags().StringVar(&dbType, "type", "", "filter by database type (mysql|h2)")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "emit JSON")
	return cmd
}

func runList(ctx context.Context, app *appContext, dbType, instance string, jsonOut bool) error {
	all, err := app.mds.List(ctx, dbType, instance)
	if err != nil {
		return err
	}
	if jsonOut {
		return printJSONList(all)
	}
	if len(all) == 0 {
		fmt.Println("(no backups)")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "INSTANCE\tTYPE\tKIND\tSTART\tEND\tSIZE\tBACKUP_ID")
	for _, m := range all {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%d\t%s\n",
			m.InstanceName,
			m.DatabaseType,
			m.BackupType,
			m.StartTime.Format("2006-01-02 15:04:05"),
			m.EndTime.Format("2006-01-02 15:04:05"),
			m.Size,
			m.ID,
		)
	}
	return w.Flush()
}

func printJSONList(all []model.BackupMetadata) error {
	out, err := jsonMarshalIndent(all)
	if err != nil {
		return err
	}
	fmt.Println(string(out))
	return nil
}

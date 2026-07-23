// Package cmd implements the WALtch CLI.
package cmd

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"waltch/internal/config"
	"waltch/internal/core"
	"waltch/internal/plugin"
	h2plugin "waltch/internal/plugin/h2"
	mysqlplugin "waltch/internal/plugin/mysql"
	pgplugin "waltch/internal/plugin/postgresql"
	sqliteplugin "waltch/internal/plugin/sqlite"
	"waltch/internal/storage"
	"waltch/pkg/version"
)

// globalFlags holds the persistent flags shared by all subcommands.
type globalFlags struct {
	configPath string
	logLevel   string
	logJSON    bool
}

// NewRootCommand assembles the WALtch CLI.
func NewRootCommand() *cobra.Command {
	gf := &globalFlags{}

	root := &cobra.Command{
		Use:   "waltch",
		Short: "WALtch is a database backup and recovery tool",
		Long: "WALtch performs full and incremental backups of MySQL, H2, PostgreSQL,\n" +
			"and SQLite databases and stores them on local or S3-compatible object storage.",
		SilenceUsage: true,
		Version:      version.Version,
	}
	root.PersistentFlags().StringVar(&gf.configPath, "config", "config.yaml", "config file path")
	root.PersistentFlags().StringVar(&gf.logLevel, "log-level", "info", "log level (debug|info|warn|error)")
	root.PersistentFlags().BoolVar(&gf.logJSON, "log-json", true, "emit JSON logs")

	root.SetVersionTemplate(version.String() + "\n")

	root.AddCommand(
		newBackupCommand(gf),
		newDaemonCommand(gf),
		newStreamCommand(gf),
		newListCommand(gf),
		newVerifyCommand(gf),
		newRestoreCommand(gf),
		newPruneCommand(gf),
		newServerCommand(gf),
		newVersionCommand(),
		newInitCommand(),
	)
	return root
}

// initContext loads config, builds storage, metadata store and plugin registry.
type appContext struct {
	cfg     *config.Config
	storage storage.Storage
	mds     *core.MetadataStore
	plugins *plugin.Registry
	log     *slog.Logger
}

// buildApp loads config and constructs storage, metadata store and plugin registry.
func buildApp(ctx context.Context, gf *globalFlags) (*appContext, error) {
	cfg, err := config.Load(gf.configPath)
	if err != nil {
		return nil, err
	}
	log := buildLogger(cfg, gf)

	s, err := storage.New(ctx, cfg.Storage)
	if err != nil {
		return nil, fmt.Errorf("build storage: %w", err)
	}
	mds := core.NewMetadataStore(s)

	reg := plugin.NewRegistry()
	reg.Register("mysql", mysqlplugin.New)
	reg.Register("h2", h2plugin.New)
	reg.Register("postgresql", pgplugin.New)
	reg.Register("sqlite", sqliteplugin.New)

	return &appContext{cfg: cfg, storage: s, mds: mds, plugins: reg, log: log}, nil
}

// buildLogger constructs an slog.Logger from config + flags.
func buildLogger(cfg *config.Config, gf *globalFlags) *slog.Logger {
	level := slog.LevelInfo
	switch strings.ToLower(gf.logLevel) {
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	case "info":
		level = slog.LevelInfo
	}
	if cfg.Logging.Level != "" {
		switch strings.ToLower(cfg.Logging.Level) {
		case "debug":
			level = slog.LevelDebug
		case "warn", "warning":
			level = slog.LevelWarn
		case "error":
			level = slog.LevelError
		}
	}
	opts := &slog.HandlerOptions{Level: level}
	var handler slog.Handler
	if gf.logJSON {
		handler = slog.NewJSONHandler(os.Stdout, opts)
	} else {
		handler = slog.NewTextHandler(os.Stdout, opts)
	}
	return slog.New(handler)
}

// withSignalCancellation returns a context cancelled on SIGINT/SIGTERM.
func withSignalCancellation() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-ch
		cancel()
	}()
	return ctx, cancel
}

// writeStr writes s to w.
func writeStr(w io.Writer, s string) { _, _ = io.WriteString(w, s) }

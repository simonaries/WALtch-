package cmd

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

//go:embed web
var webFS embed.FS

func newServerCommand(gf *globalFlags) *cobra.Command {
	var addr string
	var basePath string
	cmd := &cobra.Command{
		Use:   "server",
		Short: "Run the read-only monitoring HTTP server (storage status only)",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := withSignalCancellation()
			defer cancel()
			app, err := buildApp(ctx, gf)
			if err != nil {
				return err
			}
			return runServer(ctx, app, addr, basePath)
		},
	}
	cmd.Flags().StringVar(&addr, "address", ":9090", "listen address")
	cmd.Flags().StringVar(&basePath, "base-path", "/", "URL base path")
	return cmd
}

func runServer(ctx context.Context, app *appContext, addr, basePath string) error {
	mux := http.NewServeMux()
	apiPath := strings.TrimRight(basePath, "/") + "/api/"
	mux.HandleFunc(apiPath+"status", func(w http.ResponseWriter, r *http.Request) {
		statusHandler(ctx, app, w, r)
	})
	mux.HandleFunc(apiPath+"backups", func(w http.ResponseWriter, r *http.Request) {
		backupsHandler(ctx, app, w, r)
	})

	// Serve embedded frontend at base path.
	webRoot, err := fs.Sub(webFS, "web")
	if err != nil {
		return fmt.Errorf("embed web: %w", err)
	}
	fileServer := http.FileServer(http.FS(webRoot))
	mux.Handle(basePath, http.StripPrefix(strings.TrimRight(basePath, "/"), fileServer))
	mux.Handle(basePath+"*", http.StripPrefix(strings.TrimRight(basePath, "/"), fileServer))

	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	app.log.InfoContext(ctx, "monitoring server starting", "address", addr, "base_path", basePath, "note", "read-only storage status")
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

type statusResponse struct {
	StorageType    string         `json:"storage_type"`
	Encrypted      bool           `json:"encrypted"`
	Instances      []instanceInfo `json:"instances"`
	GeneratedAt    time.Time      `json:"generated_at"`
	TotalBackups   int            `json:"total_backups"`
	TotalSizeBytes int64          `json:"total_size_bytes"`
}

type instanceInfo struct {
	Name           string `json:"name"`
	Type           string `json:"type"`
	FullBackups    int    `json:"full_backups"`
	Incrementals   int    `json:"incrementals"`
	LastBackupAt   string `json:"last_backup_at"`
	LastBackupID   string `json:"last_backup_id"`
	TotalSizeBytes int64  `json:"total_size_bytes"`
}

func statusHandler(ctx context.Context, app *appContext, w http.ResponseWriter, r *http.Request) {
	all, err := app.mds.List(ctx, "", "")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	resp := statusResponse{
		StorageType: app.cfg.Storage.Type,
		Encrypted:   app.storage.Encrypted(),
		GeneratedAt: time.Now().UTC(),
	}
	byInst := map[string]*instanceInfo{}
	order := []string{}
	for _, m := range all {
		key := m.DatabaseType + "/" + m.InstanceName
		info, ok := byInst[key]
		if !ok {
			info = &instanceInfo{Name: m.InstanceName, Type: m.DatabaseType}
			byInst[key] = info
			order = append(order, key)
		}
		if m.BackupType == "full" {
			info.FullBackups++
		} else {
			info.Incrementals++
		}
		info.TotalSizeBytes += m.Size
		if m.EndTime.IsZero() {
			continue
		}
		if info.LastBackupAt == "" || m.EndTime.Format(time.RFC3339) > info.LastBackupAt {
			info.LastBackupAt = m.EndTime.Format(time.RFC3339)
			info.LastBackupID = m.ID
		}
	}
	for _, k := range order {
		resp.Instances = append(resp.Instances, *byInst[k])
		resp.TotalBackups++
		resp.TotalSizeBytes += byInst[k].TotalSizeBytes
	}
	writeJSON(w, http.StatusOK, resp)
}

func backupsHandler(ctx context.Context, app *appContext, w http.ResponseWriter, r *http.Request) {
	instance := r.URL.Query().Get("instance")
	dbType := r.URL.Query().Get("type")
	all, err := app.mds.List(ctx, dbType, instance)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, all)
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, err error) {
	slog.Default().Error("http error", "error", err)
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

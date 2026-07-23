// Package plugin defines the database plugin interface and registry.
package plugin

import (
	"context"
	"errors"
	"fmt"
	"time"

	"waltch/internal/config"
	"waltch/internal/model"
	"waltch/internal/storage"
)

// PluginContext holds everything a plugin needs to perform a backup/restore.
type PluginContext struct {
	Config     config.Database
	Storage    storage.Storage
	Metadata   MetadataWriter
	Encryption bool
}

// MetadataWriter is the subset of MetadataStore that plugins use.
type MetadataWriter interface {
	Save(ctx context.Context, meta model.BackupMetadata) error
}

// Plugin is the unified database plugin interface.
type Plugin interface {
	// Type returns the database type identifier (e.g. "mysql", "h2").
	Type() string
	// DetectVersion connects to the database and returns its version string.
	DetectVersion(ctx context.Context, cfg config.Database) (string, error)
	// FullBackup performs a full backup, uploads it, and returns metadata.
	FullBackup(ctx context.Context, pctx PluginContext) (model.BackupMetadata, error)
	// IncrementalBackup performs an incremental backup starting at from.
	// Plugins that do not support incremental must return ErrNotSupported.
	IncrementalBackup(ctx context.Context, pctx PluginContext, from model.LogPosition, stopAt time.Time) (model.BackupMetadata, error)
	// RestoreFromFull restores a full backup to the target database.
	RestoreFromFull(ctx context.Context, pctx PluginContext, meta model.BackupMetadata) error
	// RestoreIncremental replays incremental backups up to stopAt.
	// Plugins that do not support incremental must return ErrNotSupported.
	RestoreIncremental(ctx context.Context, pctx PluginContext, incrementals []model.BackupMetadata, stopAt time.Time) error
	// SupportsIncremental reports whether incremental backup is supported.
	SupportsIncremental() bool
	// StreamChanges starts continuous change streaming (like Litestream's WAL replication).
	// It blocks until ctx is cancelled, flushing change segments to storage periodically.
	// Plugins that do not support streaming must return ErrNotSupported.
	StreamChanges(ctx context.Context, pctx PluginContext, from model.LogPosition) error
	// SupportsStreaming reports whether continuous streaming is supported.
	SupportsStreaming() bool
	// RestoreStreaming replays streaming segments to recover to a target point in time.
	// Plugins that do not support streaming must return ErrNotSupported.
	RestoreStreaming(ctx context.Context, pctx PluginContext, segments []model.BackupMetadata, stopAt time.Time) error
	// CreateSnapshot creates a full snapshot for a new streaming generation.
	CreateSnapshot(ctx context.Context, pctx PluginContext) (model.BackupMetadata, error)
}

// StreamContext holds streaming-specific state.
type StreamContext struct {
	PluginContext
	Generation   string // generation ID (similar to Litestream generations)
	LastPosition model.LogPosition
}

// ErrNotSupported indicates an operation is not supported by the plugin.
var ErrNotSupported = errors.New("operation not supported")

// Registry maps database types to plugin factories.
type Registry struct {
	factories map[string]func() Plugin
}

// NewRegistry creates an empty registry.
func NewRegistry() *Registry {
	return &Registry{factories: map[string]func() Plugin{}}
}

// Register registers a plugin factory for a database type.
func (r *Registry) Register(dbType string, factory func() Plugin) {
	r.factories[dbType] = factory
}

// New instantiates a plugin for the given database type.
func (r *Registry) New(dbType string) (Plugin, error) {
	factory, ok := r.factories[dbType]
	if !ok {
		return nil, fmt.Errorf("no plugin registered for database type %q", dbType)
	}
	return factory(), nil
}

// Types returns the registered database types.
func (r *Registry) Types() []string {
	out := make([]string, 0, len(r.factories))
	for k := range r.factories {
		out = append(out, k)
	}
	return out
}

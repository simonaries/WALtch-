// Package core implements metadata management, retention policy and scheduling.
package core

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"waltch/internal/model"
	"waltch/internal/storage"
)

// MetadataStore persists backup metadata as JSON objects in the storage backend.
type MetadataStore struct {
	storage storage.Storage
}

// NewMetadataStore constructs a MetadataStore backed by s.
func NewMetadataStore(s storage.Storage) *MetadataStore {
	return &MetadataStore{storage: s}
}

// metadataPath returns the storage path for a metadata object.
func metadataPath(dbType, instance, backupID string) string {
	return fmt.Sprintf("metadata/%s/%s/%s.json", dbType, instance, backupID)
}

// metadataPrefix returns the storage prefix for all metadata of an instance.
func metadataPrefix(dbType, instance string) string {
	return fmt.Sprintf("metadata/%s/%s/", dbType, instance)
}

// Save writes a metadata record.
func (m *MetadataStore) Save(ctx context.Context, meta model.BackupMetadata) error {
	if meta.ID == "" {
		return fmt.Errorf("metadata id is empty")
	}
	path := metadataPath(meta.DatabaseType, meta.InstanceName, meta.ID)
	payload, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal metadata: %w", err)
	}
	if _, err := m.storage.Upload(ctx, path, strings.NewReader(string(payload)), storage.UploadMeta{
		Compress:   false,
		Encrypt:    false,
		ContentType: "application/json",
	}); err != nil {
		return fmt.Errorf("upload metadata: %w", err)
	}
	return nil
}

// Get retrieves a metadata record.
func (m *MetadataStore) Get(ctx context.Context, dbType, instance, backupID string) (model.BackupMetadata, error) {
	path := metadataPath(dbType, instance, backupID)
	r, err := m.storage.Download(ctx, path)
	if err != nil {
		return model.BackupMetadata{}, fmt.Errorf("download metadata: %w", err)
	}
	defer r.Close()
	var meta model.BackupMetadata
	if err := json.NewDecoder(r).Decode(&meta); err != nil {
		return model.BackupMetadata{}, fmt.Errorf("decode metadata: %w", err)
	}
	return meta, nil
}

// List returns all metadata records for an instance, sorted by StartTime ascending.
// If dbType is empty, all database types are listed.
func (m *MetadataStore) List(ctx context.Context, dbType, instance string) ([]model.BackupMetadata, error) {
	prefix := "metadata/"
	if dbType != "" {
		if instance == "" {
			prefix = fmt.Sprintf("metadata/%s/", dbType)
		} else {
			prefix = metadataPrefix(dbType, instance)
		}
	}
	objs, err := m.storage.List(ctx, prefix)
	if err != nil {
		return nil, fmt.Errorf("list metadata: %w", err)
	}
	var out []model.BackupMetadata
	for _, obj := range objs {
		if !strings.HasSuffix(obj.Path, ".json") {
			continue
		}
		r, err := m.storage.Download(ctx, obj.Path)
		if err != nil {
			continue
		}
		var meta model.BackupMetadata
		if err := json.NewDecoder(r).Decode(&meta); err != nil {
			r.Close()
			continue
		}
		r.Close()
		out = append(out, meta)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].StartTime.Before(out[j].StartTime)
	})
	return out, nil
}

// Delete removes a metadata record (and is idempotent).
func (m *MetadataStore) Delete(ctx context.Context, meta model.BackupMetadata) error {
	path := metadataPath(meta.DatabaseType, meta.InstanceName, meta.ID)
	if err := m.storage.Delete(ctx, path); err != nil {
		return fmt.Errorf("delete metadata: %w", err)
	}
	return nil
}

// LatestFullBefore returns the most recent full backup ending before or at target.
func (m *MetadataStore) LatestFullBefore(ctx context.Context, dbType, instance string, target time.Time) (model.BackupMetadata, error) {
	all, err := m.List(ctx, dbType, instance)
	if err != nil {
		return model.BackupMetadata{}, err
	}
	var best *model.BackupMetadata
	for i := range all {
		b := &all[i]
		if b.BackupType != model.BackupTypeFull {
			continue
		}
		if b.EndTime.IsZero() {
			continue
		}
		if b.EndTime.After(target) {
			continue
		}
		if best == nil || b.EndTime.After(best.EndTime) {
			best = b
		}
	}
	if best == nil {
		return model.BackupMetadata{}, fmt.Errorf("no full backup before %s for %s/%s", target.Format(time.RFC3339), dbType, instance)
	}
	return *best, nil
}

// IncrementalsBetween returns incremental backups between (from, to].
func (m *MetadataStore) IncrementalsBetween(ctx context.Context, dbType, instance string, from, to time.Time) ([]model.BackupMetadata, error) {
	all, err := m.List(ctx, dbType, instance)
	if err != nil {
		return nil, err
	}
	var out []model.BackupMetadata
	for i := range all {
		b := &all[i]
		if b.BackupType != model.BackupTypeIncremental {
			continue
		}
		if b.StartTime.IsZero() {
			continue
		}
		// Incremental is in range if its start > from and end <= to.
		start := b.StartTime
		end := b.EndTime
		if end.IsZero() {
			end = start
		}
		if start.After(from) && !end.After(to) {
			out = append(out, *b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartTime.Before(out[j].StartTime) })
	return out, nil
}

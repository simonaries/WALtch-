package core

import (
	"context"
	"testing"
	"time"

	"waltch/internal/model"
	"waltch/internal/storage"
)

func newTestStore(t *testing.T) (*MetadataStore, storage.Storage) {
	t.Helper()
	s, err := storage.NewLocalStorage(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewLocalStorage: %v", err)
	}
	return NewMetadataStore(s), s
}

func TestMetadataStore_SaveGetList(t *testing.T) {
	ctx := context.Background()
	mds, _ := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	m1 := model.BackupMetadata{
		ID:           "b1",
		InstanceName: "prod",
		DatabaseType: "mysql",
		BackupType:   model.BackupTypeFull,
		StartTime:    now,
		EndTime:      now.Add(time.Minute),
		Size:         100,
	}
	m2 := model.BackupMetadata{
		ID:           "b2",
		InstanceName: "prod",
		DatabaseType: "mysql",
		BackupType:   model.BackupTypeIncremental,
		StartTime:    now.Add(2 * time.Minute),
		EndTime:      now.Add(3 * time.Minute),
	}
	if err := mds.Save(ctx, m1); err != nil {
		t.Fatalf("Save m1: %v", err)
	}
	if err := mds.Save(ctx, m2); err != nil {
		t.Fatalf("Save m2: %v", err)
	}
	got, err := mds.Get(ctx, "mysql", "prod", "b1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID != "b1" {
		t.Errorf("got ID %q, want b1", got.ID)
	}
	list, err := mds.List(ctx, "mysql", "prod")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("List len = %d, want 2", len(list))
	}
	if list[0].ID != "b1" {
		t.Errorf("expected ascending order, first = %q", list[0].ID)
	}
}

func TestMetadataStore_LatestFullBefore(t *testing.T) {
	ctx := context.Background()
	mds, _ := newTestStore(t)
	base := time.Now().UTC()
	metas := []model.BackupMetadata{
		{ID: "f1", InstanceName: "i", DatabaseType: "mysql", BackupType: model.BackupTypeFull, StartTime: base, EndTime: base.Add(1 * time.Minute)},
		{ID: "f2", InstanceName: "i", DatabaseType: "mysql", BackupType: model.BackupTypeFull, StartTime: base.Add(2 * time.Minute), EndTime: base.Add(3 * time.Minute)},
		{ID: "inc1", InstanceName: "i", DatabaseType: "mysql", BackupType: model.BackupTypeIncremental, StartTime: base.Add(4 * time.Minute), EndTime: base.Add(5 * time.Minute)},
	}
	for _, m := range metas {
		if err := mds.Save(ctx, m); err != nil {
			t.Fatalf("Save: %v", err)
		}
	}
	latest, err := mds.LatestFullBefore(ctx, "mysql", "i", base.Add(10*time.Minute))
	if err != nil {
		t.Fatalf("LatestFullBefore: %v", err)
	}
	if latest.ID != "f2" {
		t.Errorf("LatestFullBefore = %q, want f2", latest.ID)
	}
	// Target before any full backup.
	if _, err := mds.LatestFullBefore(ctx, "mysql", "i", base.Add(-1*time.Hour)); err == nil {
		t.Errorf("expected error when no full backup exists before target")
	}
}

func TestMetadataStore_IncrementalsBetween(t *testing.T) {
	ctx := context.Background()
	mds, _ := newTestStore(t)
	base := time.Now().UTC()
	metas := []model.BackupMetadata{
		{ID: "f1", InstanceName: "i", DatabaseType: "mysql", BackupType: model.BackupTypeFull, StartTime: base, EndTime: base.Add(1 * time.Minute)},
		{ID: "inc1", InstanceName: "i", DatabaseType: "mysql", BackupType: model.BackupTypeIncremental, StartTime: base.Add(2 * time.Minute), EndTime: base.Add(3 * time.Minute)},
		{ID: "inc2", InstanceName: "i", DatabaseType: "mysql", BackupType: model.BackupTypeIncremental, StartTime: base.Add(4 * time.Minute), EndTime: base.Add(5 * time.Minute)},
		{ID: "inc3", InstanceName: "i", DatabaseType: "mysql", BackupType: model.BackupTypeIncremental, StartTime: base.Add(6 * time.Minute), EndTime: base.Add(7 * time.Minute)},
	}
	for _, m := range metas {
		_ = mds.Save(ctx, m)
	}
	incs, err := mds.IncrementalsBetween(ctx, "mysql", "i", base.Add(1*time.Minute), base.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("IncrementalsBetween: %v", err)
	}
	if len(incs) != 2 {
		t.Errorf("got %d incrementals, want 2", len(incs))
	}
}

func TestMetadataStore_DeleteIsIdempotent(t *testing.T) {
	ctx := context.Background()
	mds, _ := newTestStore(t)
	m := model.BackupMetadata{ID: "x", InstanceName: "i", DatabaseType: "mysql", BackupType: model.BackupTypeFull}
	_ = mds.Save(ctx, m)
	if err := mds.Delete(ctx, m); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := mds.Delete(ctx, m); err != nil {
		t.Errorf("second delete should be idempotent, got %v", err)
	}
}

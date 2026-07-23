package core

import (
	"context"
	"testing"
	"time"

	"waltch/internal/config"
	"waltch/internal/model"
	"waltch/internal/plugin"
)

func TestListStreamingSegments(t *testing.T) {
	ctx := context.Background()
	mds, _ := newTestStore(t)
	base := time.Now().UTC()
	metas := []model.BackupMetadata{
		{ID: "f1", InstanceName: "i", DatabaseType: "mysql", BackupType: model.BackupTypeFull, StartTime: base, EndTime: base.Add(time.Minute)},
		{ID: "s1", InstanceName: "i", DatabaseType: "mysql", BackupType: model.BackupTypeStreaming, StartTime: base.Add(time.Minute), EndTime: base.Add(2 * time.Minute)},
		{ID: "inc1", InstanceName: "i", DatabaseType: "mysql", BackupType: model.BackupTypeIncremental, StartTime: base.Add(2 * time.Minute), EndTime: base.Add(3 * time.Minute)},
		{ID: "s2", InstanceName: "i", DatabaseType: "mysql", BackupType: model.BackupTypeStreaming, StartTime: base.Add(3 * time.Minute), EndTime: base.Add(4 * time.Minute)},
	}
	for _, m := range metas {
		if err := mds.Save(ctx, m); err != nil {
			t.Fatalf("Save %s: %v", m.ID, err)
		}
	}
	got, err := mds.ListStreamingSegments(ctx, "mysql", "i")
	if err != nil {
		t.Fatalf("ListStreamingSegments: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d segments, want 2", len(got))
	}
	for _, m := range got {
		if m.BackupType != model.BackupTypeStreaming {
			t.Errorf("got non-streaming segment %q (type %s)", m.ID, m.BackupType)
		}
	}
	if got[0].ID != "s1" || got[1].ID != "s2" {
		t.Errorf("order = [%s, %s], want [s1, s2]", got[0].ID, got[1].ID)
	}
}

func TestListStreamingSegments_Empty(t *testing.T) {
	ctx := context.Background()
	mds, _ := newTestStore(t)
	got, err := mds.ListStreamingSegments(ctx, "mysql", "i")
	if err != nil {
		t.Fatalf("ListStreamingSegments: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("got %d segments, want 0", len(got))
	}
}

func TestLatestStreamingSnapshot(t *testing.T) {
	ctx := context.Background()
	mds, _ := newTestStore(t)
	base := time.Now().UTC()
	snap1 := model.BackupMetadata{
		ID:           "snap1",
		InstanceName: "i",
		DatabaseType: "mysql",
		BackupType:   model.BackupTypeStreaming,
		StartTime:    base,
		EndTime:      base.Add(time.Minute),
		StoragePaths: []string{"mysql/stream/i/gen1/snapshot_a.sql.gz"},
	}
	snap2 := model.BackupMetadata{
		ID:           "snap2",
		InstanceName: "i",
		DatabaseType: "mysql",
		BackupType:   model.BackupTypeStreaming,
		StartTime:    base.Add(2 * time.Minute),
		EndTime:      base.Add(3 * time.Minute),
		StoragePaths: []string{"mysql/stream/i/gen2/snapshot_b.sql.gz"},
	}
	// segment with no storage path is not a candidate
	seg := model.BackupMetadata{
		ID:           "seg1",
		InstanceName: "i",
		DatabaseType: "mysql",
		BackupType:   model.BackupTypeStreaming,
		StartTime:    base.Add(4 * time.Minute),
		EndTime:      base.Add(5 * time.Minute),
	}
	for _, m := range []model.BackupMetadata{snap1, snap2, seg} {
		if err := mds.Save(ctx, m); err != nil {
			t.Fatalf("Save %s: %v", m.ID, err)
		}
	}
	got, err := mds.LatestStreamingSnapshot(ctx, "mysql", "i")
	if err != nil {
		t.Fatalf("LatestStreamingSnapshot: %v", err)
	}
	if got.ID != "snap2" {
		t.Errorf("got %q, want snap2", got.ID)
	}
}

func TestLatestStreamingSnapshot_None(t *testing.T) {
	ctx := context.Background()
	mds, _ := newTestStore(t)
	if _, err := mds.LatestStreamingSnapshot(ctx, "mysql", "i"); err == nil {
		t.Errorf("expected error when no streaming snapshot exists")
	}
}

func TestStreamingSegmentsBetween(t *testing.T) {
	ctx := context.Background()
	mds, _ := newTestStore(t)
	base := time.Now().UTC()
	// snapshot inside the time range but excluded by path detection
	snap := model.BackupMetadata{
		ID:           "snap1",
		InstanceName: "i",
		DatabaseType: "mysql",
		BackupType:   model.BackupTypeStreaming,
		StartTime:    base.Add(90 * time.Second),
		EndTime:      base.Add(100 * time.Second),
		StoragePaths: []string{"mysql/stream/i/gen1/snapshot_a.sql.gz"},
	}
	seg1 := model.BackupMetadata{
		ID:           "seg1",
		InstanceName: "i",
		DatabaseType: "mysql",
		BackupType:   model.BackupTypeStreaming,
		StartTime:    base.Add(2 * time.Minute),
		EndTime:      base.Add(3 * time.Minute),
		StoragePaths: []string{"mysql/stream/i/gen1/seg_0.wal.gz"},
	}
	seg2 := model.BackupMetadata{
		ID:           "seg2",
		InstanceName: "i",
		DatabaseType: "mysql",
		BackupType:   model.BackupTypeStreaming,
		StartTime:    base.Add(4 * time.Minute),
		EndTime:      base.Add(5 * time.Minute),
		StoragePaths: []string{"mysql/stream/i/gen1/seg_1.wal.gz"},
	}
	seg3 := model.BackupMetadata{
		ID:           "seg3",
		InstanceName: "i",
		DatabaseType: "mysql",
		BackupType:   model.BackupTypeStreaming,
		StartTime:    base.Add(6 * time.Minute),
		EndTime:      base.Add(7 * time.Minute),
		StoragePaths: []string{"mysql/stream/i/gen1/seg_2.wal.gz"},
	}
	for _, m := range []model.BackupMetadata{snap, seg1, seg2, seg3} {
		if err := mds.Save(ctx, m); err != nil {
			t.Fatalf("Save %s: %v", m.ID, err)
		}
	}
	// Range (base+1min, base+5min]: snap is in range by time but excluded by path;
	// seg1 and seg2 are in range; seg3 ends after base+5min.
	got, err := mds.StreamingSegmentsBetween(ctx, "mysql", "i", base.Add(time.Minute), base.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("StreamingSegmentsBetween: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d segments, want 2", len(got))
	}
	if got[0].ID != "seg1" || got[1].ID != "seg2" {
		t.Errorf("got [%s, %s], want [seg1, seg2]", got[0].ID, got[1].ID)
	}
}

func TestContainsSnapshot(t *testing.T) {
	tests := []struct {
		name string
		path string
		want bool
	}{
		{"snapshot in path", "mysql/stream/i/gen1/snapshot_abc.sql.gz", true},
		{"snapshot at start", "snapshot_x", true},
		{"wal segment", "mysql/stream/i/gen1/seg_0.wal.gz", false},
		{"plain path", "backups/test.sql.gz", false},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := containsSnapshot(tt.path); got != tt.want {
				t.Errorf("containsSnapshot(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

// fakeNoStreamPlugin is a Plugin whose SupportsStreaming reports false, so the
// stream scheduler skips it.
type fakeNoStreamPlugin struct{}

func (fakeNoStreamPlugin) Type() string { return "mysql" }
func (fakeNoStreamPlugin) DetectVersion(context.Context, config.Database) (string, error) {
	return "", nil
}
func (fakeNoStreamPlugin) FullBackup(context.Context, plugin.PluginContext) (model.BackupMetadata, error) {
	return model.BackupMetadata{}, plugin.ErrNotSupported
}
func (fakeNoStreamPlugin) IncrementalBackup(context.Context, plugin.PluginContext, model.LogPosition, time.Time) (model.BackupMetadata, error) {
	return model.BackupMetadata{}, plugin.ErrNotSupported
}
func (fakeNoStreamPlugin) RestoreFromFull(context.Context, plugin.PluginContext, model.BackupMetadata) error {
	return plugin.ErrNotSupported
}
func (fakeNoStreamPlugin) RestoreIncremental(context.Context, plugin.PluginContext, []model.BackupMetadata, time.Time) error {
	return plugin.ErrNotSupported
}
func (fakeNoStreamPlugin) SupportsIncremental() bool { return false }
func (fakeNoStreamPlugin) StreamChanges(context.Context, plugin.PluginContext, model.LogPosition) error {
	return plugin.ErrNotSupported
}
func (fakeNoStreamPlugin) SupportsStreaming() bool { return false }
func (fakeNoStreamPlugin) RestoreStreaming(context.Context, plugin.PluginContext, []model.BackupMetadata, time.Time) error {
	return plugin.ErrNotSupported
}
func (fakeNoStreamPlugin) CreateSnapshot(context.Context, plugin.PluginContext) (model.BackupMetadata, error) {
	return model.BackupMetadata{}, plugin.ErrNotSupported
}

func TestStreamScheduler_Run_SkipsDisabled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	mds, s := newTestStore(t)
	plugins := plugin.NewRegistry()
	cfg := &config.Config{
		Databases: []config.Database{
			{
				Type: "mysql",
				Name: "db1",
				Host: "localhost",
				Port: 3306,
				User: "root",
				// Streaming.Enabled defaults to false
			},
		},
	}
	ss := NewStreamScheduler(cfg, s, mds, plugins, nil)
	if err := ss.Run(ctx); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestStreamScheduler_Run_SkipsUnsupportedStreaming(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	mds, s := newTestStore(t)
	plugins := plugin.NewRegistry()
	plugins.Register("mysql", func() plugin.Plugin { return fakeNoStreamPlugin{} })
	cfg := &config.Config{
		Databases: []config.Database{
			{
				Type: "mysql",
				Name: "db1",
				Host: "localhost",
				Port: 3306,
				User: "root",
				Backup: config.BackupPolicy{
					Streaming: config.StreamingPolicy{Enabled: true},
				},
			},
		},
	}
	ss := NewStreamScheduler(cfg, s, mds, plugins, nil)
	if err := ss.Run(ctx); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

package core

import (
	"testing"
	"time"

	"waltch/internal/model"
)

func mkMeta(id string, kind model.BackupType, end time.Time) model.BackupMetadata {
	return model.BackupMetadata{
		ID:         id,
		BackupType: kind,
		StartTime:  end.Add(-1 * time.Minute),
		EndTime:    end,
	}
}

func TestRetention_KeepsMinimumFulls(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	full1 := mkMeta("f1", model.BackupTypeFull, now.AddDate(0, 0, -30))
	full2 := mkMeta("f2", model.BackupTypeFull, now.AddDate(0, 0, -20))
	full3 := mkMeta("f3", model.BackupTypeFull, now.AddDate(0, 0, -10))
	full4 := mkMeta("f4", model.BackupTypeFull, now.AddDate(0, 0, -1))
	all := []model.BackupMetadata{full1, full2, full3, full4}

	policy := RetentionPolicy{RetentionDays: 7, RetentionMinFull: 2}
	plan := policy.Plan(all, now)
	kept := map[string]bool{}
	for _, m := range plan.Keep {
		kept[m.ID] = true
	}
	// The two most recent fulls (f4, f3) must be kept regardless of retention_days.
	if !kept["f4"] {
		t.Errorf("f4 should be kept (most recent)")
	}
	if !kept["f3"] {
		t.Errorf("f3 should be kept (second most recent)")
	}
	if kept["f1"] {
		t.Errorf("f1 should be pruned (older than retention_days and not in min-full)")
	}
}

func TestRetention_KeepsWithinDays(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	fullRecent := mkMeta("recent", model.BackupTypeFull, now.AddDate(0, 0, -2))
	fullOld := mkMeta("old", model.BackupTypeFull, now.AddDate(0, 0, -20))
	all := []model.BackupMetadata{fullRecent, fullOld}

	policy := RetentionPolicy{RetentionDays: 7, RetentionMinFull: 1}
	plan := policy.Plan(all, now)
	kept := map[string]bool{}
	for _, m := range plan.Keep {
		kept[m.ID] = true
	}
	if !kept["recent"] {
		t.Errorf("recent should be kept")
	}
	if kept["old"] {
		t.Errorf("old should be pruned (older than retention_days)")
	}
}

func TestRetention_KeepsIncrementalsForKeptFull(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	full := mkMeta("full", model.BackupTypeFull, now.AddDate(0, 0, -1))
	inc := model.BackupMetadata{
		ID:         "inc",
		BackupType: model.BackupTypeIncremental,
		StartTime:  full.EndTime.Add(1 * time.Minute),
		EndTime:    full.EndTime.Add(2 * time.Minute),
	}
	all := []model.BackupMetadata{full, inc}
	policy := RetentionPolicy{RetentionDays: 7, RetentionMinFull: 1}
	plan := policy.Plan(all, now)
	kept := map[string]bool{}
	for _, m := range plan.Keep {
		kept[m.ID] = true
	}
	if !kept["inc"] {
		t.Errorf("incremental attached to kept full should be kept")
	}
}

func TestRetention_PrunesIncrementalsWithNoFull(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	// Old full that will be pruned (outside retention_days, and only 1 min-full kept = newer one).
	oldFull := mkMeta("oldfull", model.BackupTypeFull, now.AddDate(0, 0, -30))
	newFull := mkMeta("newfull", model.BackupTypeFull, now.AddDate(0, 0, -1))
	inc := model.BackupMetadata{
		ID:         "inc",
		BackupType: model.BackupTypeIncremental,
		StartTime:  oldFull.EndTime.Add(1 * time.Minute),
		EndTime:    oldFull.EndTime.Add(2 * time.Minute),
	}
	all := []model.BackupMetadata{oldFull, newFull, inc}
	policy := RetentionPolicy{RetentionDays: 7, RetentionMinFull: 1}
	plan := policy.Plan(all, now)
	kept := map[string]bool{}
	for _, m := range plan.Keep {
		kept[m.ID] = true
	}
	if kept["oldfull"] {
		t.Errorf("oldfull should be pruned")
	}
	if kept["inc"] {
		t.Errorf("inc attached to pruned full should be pruned")
	}
	if !kept["newfull"] {
		t.Errorf("newfull should be kept")
	}
}

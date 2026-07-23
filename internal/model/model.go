// Package model holds domain types shared across packages.
package model

import (
	"time"
)

// BackupType enumerates backup kinds.
type BackupType string

const (
	BackupTypeFull         BackupType = "full"
	BackupTypeIncremental  BackupType = "incremental"
	BackupTypeStreaming    BackupType = "streaming"
)

// LogPosition records a database replication coordinate.
type LogPosition struct {
	File   string `json:"file,omitempty"`
	Offset uint32 `json:"offset,omitempty"`
	GTID   string `json:"gtid,omitempty"`
	LSN    string `json:"lsn,omitempty"`
}

// BackupMetadata describes a single backup.
type BackupMetadata struct {
	ID              string      `json:"id"`
	InstanceName    string      `json:"instance_name"`
	DatabaseType    string      `json:"database_type"`
	DatabaseVersion string      `json:"database_version"`
	BackupType      BackupType  `json:"backup_type"`
	StartTime       time.Time   `json:"start_time"`
	EndTime         time.Time   `json:"end_time"`
	FromPosition    LogPosition `json:"from_position"`
	ToPosition      LogPosition `json:"to_position"`
	StoragePaths    []string    `json:"storage_paths"`
	Size            int64       `json:"size"`
	Encrypted       bool        `json:"encrypted"`
	Checksum        string      `json:"checksum"`
	Status          string      `json:"status,omitempty"`
	Note            string      `json:"note,omitempty"`
	Generation      string      `json:"generation,omitempty"`
}

// IsFull reports whether this is a full backup.
func (m BackupMetadata) IsFull() bool { return m.BackupType == BackupTypeFull }

// IsStreaming reports whether this is a streaming backup.
func (m BackupMetadata) IsStreaming() bool { return m.BackupType == BackupTypeStreaming }

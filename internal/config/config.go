// Package config loads, expands and validates WALtch configuration.
package config

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the top-level configuration object.
type Config struct {
	Storage   StorageConfig  `yaml:"storage"`
	Databases []Database     `yaml:"databases"`
	Logging   LoggingConfig  `yaml:"logging"`
	Server    *ServerConfig  `yaml:"server,omitempty"`
}

// StorageConfig configures the storage backend.
type StorageConfig struct {
	Type           string `yaml:"type"`
	Bucket         string `yaml:"bucket"`
	Region         string `yaml:"region"`
	Endpoint       string `yaml:"endpoint"`
	AccessKey      string `yaml:"access_key"`
	SecretKey      string `yaml:"secret_key"`
	LocalPath      string `yaml:"local_path"`
	EncryptionKey  string `yaml:"encryption_key"`
	UsePathStyle   bool   `yaml:"use_path_style"`
	ForcePathStyle bool   `yaml:"force_path_style"` // alias kept for compatibility
}

// Database describes a single database instance managed by WALtch.
type Database struct {
	Type       string         `yaml:"type"`
	Name       string         `yaml:"name"`
	Host       string         `yaml:"host"`
	Port       int            `yaml:"port"`
	User       string         `yaml:"user"`
	Password   string         `yaml:"password"`
	Database   string         `yaml:"database"`
	JdbcURL    string         `yaml:"jdbc_url"`
	H2JarPath  string         `yaml:"h2_jar_path"`
	FilePath   string         `yaml:"file_path"`
	Backup     BackupPolicy   `yaml:"backup"`
	Properties map[string]any `yaml:",inline"`
}

// BackupPolicy configures backup cadence and retention for an instance.
type BackupPolicy struct {
	FullInterval      Duration `yaml:"full_interval"`
	Incremental       bool     `yaml:"incremental"`
	RetentionDays     int      `yaml:"retention_days"`
	RetentionMinFull  int      `yaml:"retention_min_full"`
	SegmentSizeBytes  int64    `yaml:"segment_size_bytes"`
	SegmentFlushInterval Duration `yaml:"segment_flush_interval"`
	Streaming         StreamingPolicy `yaml:"streaming"`
}

// StreamingPolicy configures continuous streaming replication.
type StreamingPolicy struct {
	Enabled          bool     `yaml:"enabled"`
	SyncInterval     Duration `yaml:"sync_interval"`      // How often to flush segments to storage (default: 1s)
	SnapshotInterval Duration `yaml:"snapshot_interval"`  // How often to create new full snapshots (default: 24h)
	MaxSegmentBytes  int64    `yaml:"max_segment_bytes"`  // Max segment size before flushing (default: 16MB)
	Retention        Duration `yaml:"retention"`           // How long to retain streaming segments (default: 168h = 7 days)
	SlotName         string   `yaml:"slot_name"`           // PostgreSQL replication slot name (default: waltch_<name>)
}

// LoggingConfig configures logging output.
type LoggingConfig struct {
	Level   string `yaml:"level"`
	JSON    bool   `yaml:"json"`
}

// ServerConfig configures the optional monitoring HTTP server.
type ServerConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Address  string `yaml:"address"`
	BasePath string `yaml:"base_path"`
}

// Duration is a YAML-serializable time.Duration.
type Duration time.Duration

// UnmarshalYAML implements yaml.Unmarshaler.
func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err != nil {
		return err
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	*d = Duration(parsed)
	return nil
}

// MarshalYAML implements yaml.Marshaler.
func (d Duration) MarshalYAML() (interface{}, error) {
	return time.Duration(d).String(), nil
}

// Std returns the standard time.Duration.
func (d Duration) Std() time.Duration {
	return time.Duration(d)
}

var envVarPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// expandEnv expands ${VAR} references. If a referenced variable is not set,
// the literal ${VAR} is preserved and the variable name is returned in missing
// so the caller can fail fast on required-but-missing variables.
func expandEnv(s string) (string, []string) {
	var missing []string
	expanded := envVarPattern.ReplaceAllStringFunc(s, func(match string) string {
		name := match[2 : len(match)-1]
		val, ok := os.LookupEnv(name)
		if !ok {
			missing = append(missing, name)
			return match
		}
		return val
	})
	return expanded, missing
}

// expandNode walks a yaml.Node tree and expands ${VAR} in scalar string values.
func expandNode(node *yaml.Node) []string {
	var missing []string
	switch node.Kind {
	case yaml.DocumentNode, yaml.SequenceNode, yaml.MappingNode:
		for _, child := range node.Content {
			missing = append(missing, expandNode(child)...)
		}
	case yaml.ScalarNode:
		if node.Tag == "!!str" {
			expanded, m := expandEnv(node.Value)
			node.Value = expanded
			missing = append(missing, m...)
		}
	case yaml.AliasNode:
		missing = append(missing, expandNode(node.Alias)...)
	}
	return missing
}

// Load reads and validates the configuration file at path. Environment variables
// referenced via ${VAR} are expanded. Missing required variables cause an error.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}

	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}

	doc := &root
	if doc.Kind == 0 || len(doc.Content) == 0 {
		return nil, fmt.Errorf("config %s is empty", path)
	}
	missing := expandNode(doc.Content[0])
	if len(missing) > 0 {
		unique := map[string]struct{}{}
		for _, m := range missing {
			unique[m] = struct{}{}
		}
		var list []string
		for m := range unique {
			list = append(list, m)
		}
		return nil, fmt.Errorf("config %s references unset environment variables: %s", path, strings.Join(list, ", "))
	}

	var cfg Config
	if err := doc.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("decode config %s: %w", path, err)
	}

	applyDefaults(&cfg)
	if err := Validate(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func applyDefaults(cfg *Config) {
	if cfg.Logging.Level == "" {
		cfg.Logging.Level = "info"
	}
	if cfg.Storage.Type == "" {
		cfg.Storage.Type = "local"
	}
	if cfg.Storage.Type == "s3" {
		// AWS SDK picks up credentials via default chain; explicit values override.
	}
	for i := range cfg.Databases {
		db := &cfg.Databases[i]
		if db.Backup.FullInterval == 0 {
			db.Backup.FullInterval = Duration(24 * time.Hour)
		}
		if db.Backup.RetentionMinFull == 0 {
			db.Backup.RetentionMinFull = 3
		}
		if db.Backup.RetentionDays == 0 {
			db.Backup.RetentionDays = 14
		}
		if db.Backup.SegmentSizeBytes == 0 {
			db.Backup.SegmentSizeBytes = 16 * 1024 * 1024
		}
		if db.Backup.SegmentFlushInterval == 0 {
			db.Backup.SegmentFlushInterval = Duration(60 * time.Second)
		}
		if db.Backup.Streaming.SyncInterval == 0 {
			db.Backup.Streaming.SyncInterval = Duration(1 * time.Second)
		}
		if db.Backup.Streaming.SnapshotInterval == 0 {
			db.Backup.Streaming.SnapshotInterval = Duration(24 * time.Hour)
		}
		if db.Backup.Streaming.MaxSegmentBytes == 0 {
			db.Backup.Streaming.MaxSegmentBytes = 16 * 1024 * 1024
		}
		if db.Backup.Streaming.Retention == 0 {
			db.Backup.Streaming.Retention = Duration(168 * time.Hour)
		}
	}
	if cfg.Server != nil {
		if cfg.Server.Address == "" {
			cfg.Server.Address = ":9090"
		}
		if cfg.Server.BasePath == "" {
			cfg.Server.BasePath = "/"
		}
	}
}

// Validate performs fail-fast validation of the configuration.
func Validate(cfg *Config) error {
	switch cfg.Storage.Type {
	case "local":
		if cfg.Storage.LocalPath == "" {
			return fmt.Errorf("storage.local_path is required when storage.type=local")
		}
	case "s3":
		if cfg.Storage.Bucket == "" {
			return fmt.Errorf("storage.bucket is required when storage.type=s3")
		}
	default:
		return fmt.Errorf("unsupported storage.type %q (must be local or s3)", cfg.Storage.Type)
	}

	if cfg.Storage.EncryptionKey != "" {
		// Must decode to exactly 32 bytes (AES-256).
		decoded, err := base64Decode(cfg.Storage.EncryptionKey)
		if err != nil {
			return fmt.Errorf("storage.encryption_key is not valid base64: %w", err)
		}
		if len(decoded) != 32 {
			return fmt.Errorf("storage.encryption_key must decode to 32 bytes, got %d", len(decoded))
		}
	}

	if len(cfg.Databases) == 0 {
		return fmt.Errorf("at least one database must be configured")
	}

	names := make(map[string]struct{}, len(cfg.Databases))
	for i, db := range cfg.Databases {
		if db.Name == "" {
			return fmt.Errorf("databases[%d].name is required", i)
		}
		if _, exists := names[db.Name]; exists {
			return fmt.Errorf("duplicate database name %q", db.Name)
		}
		names[db.Name] = struct{}{}

		switch strings.ToLower(db.Type) {
		case "mysql":
			if db.Host == "" {
				return fmt.Errorf("database %q: host is required for mysql", db.Name)
			}
			if db.Port == 0 {
				return fmt.Errorf("database %q: port is required for mysql", db.Name)
			}
			if db.User == "" {
				return fmt.Errorf("database %q: user is required for mysql", db.Name)
			}
		case "h2":
			if db.JdbcURL == "" {
				return fmt.Errorf("database %q: jdbc_url is required for h2", db.Name)
			}
			if db.H2JarPath == "" {
				return fmt.Errorf("database %q: h2_jar_path is required for h2", db.Name)
			}
		case "postgresql":
			if db.Host == "" {
				return fmt.Errorf("database %q: host is required for postgresql", db.Name)
			}
			if db.Port == 0 {
				return fmt.Errorf("database %q: port is required for postgresql", db.Name)
			}
			if db.User == "" {
				return fmt.Errorf("database %q: user is required for postgresql", db.Name)
			}
			if db.Database == "" {
				return fmt.Errorf("database %q: database is required for postgresql", db.Name)
			}
		case "sqlite":
			if db.FilePath == "" {
				return fmt.Errorf("database %q: file_path is required for sqlite", db.Name)
			}
		default:
			return fmt.Errorf("database %q: unsupported type %q", db.Name, db.Type)
		}
	}
	return nil
}

// FindDatabase returns the database configuration for the given instance name.
// Returns nil if not found.
func (c *Config) FindDatabase(name string) *Database {
	for i := range c.Databases {
		if c.Databases[i].Name == name {
			return &c.Databases[i]
		}
	}
	return nil
}

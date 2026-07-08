package cmd

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

const sampleConfig = `# WALtch configuration file.
# Variables referenced as \${VAR} are expanded from the environment.

storage:
  type: local
  local_path: ./backups
  # Uncomment to enable AES-256-GCM encryption (base64-encoded 32-byte key).
  # encryption_key: \${WALTCH_ENCRYPTION_KEY}

# storage:
#   type: s3
#   bucket: \${STORAGE_BUCKET}
#   region: \${AWS_REGION}
#   endpoint: \${STORAGE_ENDPOINT}
#   access_key: \${AWS_ACCESS_KEY_ID}
#   secret_key: \${AWS_SECRET_ACCESS_KEY}
#   use_path_style: true

databases:
  - type: mysql
    name: prod-mysql
    host: mysql
    port: 3306
    user: backup_user
    password: \${MYSQL_PASSWORD}
    backup:
      full_interval: 24h
      incremental: true
      retention_days: 14
      retention_min_full: 3
      segment_size_bytes: 16777216
      segment_flush_interval: 60s

  - type: h2
    name: app-h2
    jdbc_url: jdbc:h2:tcp://h2:9092/app
    user: sa
    password: ""
    h2_jar_path: /opt/h2/h2.jar
    backup:
      full_interval: 6h
      incremental: false
      retention_days: 7
      retention_min_full: 2

logging:
  level: info
  json: true

server:
  enabled: false
  address: ":9090"
  base_path: "/"
`

func newInitCommand() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Write a sample config.yaml to the current directory",
		RunE: func(cmd *cobra.Command, args []string) error {
			path := "config.yaml"
			if !force {
				if _, err := os.Stat(path); err == nil {
					return fmt.Errorf("%s already exists; pass --force to overwrite", path)
				}
			}
			if err := os.WriteFile(path, []byte(sampleConfig), 0o644); err != nil {
				return err
			}
			fmt.Println("wrote", path)
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "overwrite an existing config.yaml")
	return cmd
}

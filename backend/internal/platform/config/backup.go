package config

import (
	"fmt"
	"math"
	"strings"

	"chaimir/pkg/logging"
)

type BackupConfig struct {
	Postgres               PrivilegedPostgresConfig
	ObjectStorage          ObjectStorageClientConfig
	Logging                logging.Settings
	NodeID                 int64
	CommandOutputMaxBytes  int64
	TimeoutSeconds         int
	ShutdownTimeoutSeconds int
}

// LoadBackup reads only the dependencies of the standalone backup task.
func LoadBackup() (*BackupConfig, error) {
	var errs []string
	env := requiredEnv{&errs}
	cfg := &BackupConfig{
		Postgres:               loadPrivilegedPostgres(env),
		ObjectStorage:          loadObjectStorageClient(env),
		Logging:                loadLogging(&errs),
		NodeID:                 env.int64("CRON_SNOWFLAKE_NODE_ID"),
		CommandOutputMaxBytes:  env.int64("ADMIN_BACKUP_COMMAND_OUTPUT_MAX_BYTES"),
		TimeoutSeconds:         env.integer("ADMIN_BACKUP_TIMEOUT_SECONDS"),
		ShutdownTimeoutSeconds: env.integer("ADMIN_BACKUP_SHUTDOWN_TIMEOUT_SECONDS"),
	}
	if cfg.CommandOutputMaxBytes <= 0 {
		errs = append(errs, "ADMIN_BACKUP_COMMAND_OUTPUT_MAX_BYTES 必须大于 0")
	}
	if cfg.ShutdownTimeoutSeconds < 3 || cfg.TimeoutSeconds <= cfg.ShutdownTimeoutSeconds || cfg.TimeoutSeconds > math.MaxInt32 {
		errs = append(errs, "ADMIN_BACKUP_TIMEOUT_SECONDS 必须大于 ADMIN_BACKUP_SHUTDOWN_TIMEOUT_SECONDS 且不超过 2147483647，收尾预算必须至少为 3 秒")
	}
	if cfg.NodeID < 0 || cfg.NodeID > 1023 {
		errs = append(errs, "CRON_SNOWFLAKE_NODE_ID 必须在 0 到 1023 之间,且不得与后端服务副本节点号冲突")
	}
	if len(errs) != 0 {
		return nil, fmt.Errorf("备份配置加载失败:\n  - %s", strings.Join(errs, "\n  - "))
	}
	return cfg, nil
}

// LoadMaterialMaintenance reads only the database and object store connection settings.
func LoadMaterialMaintenance() (PrivilegedPostgresConfig, ObjectStorageClientConfig, error) {
	var errs []string
	env := requiredEnv{&errs}
	pg, objects := loadPrivilegedPostgres(env), loadObjectStorageClient(env)
	if len(errs) != 0 {
		return pg, objects, fmt.Errorf("材料维护配置无效: %s", strings.Join(errs, ", "))
	}
	return pg, objects, nil
}

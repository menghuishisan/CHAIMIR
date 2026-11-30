package config

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"chaimir/pkg/logging"
)

type IdentityKeys struct {
	EncryptionKey string
	HMACKey       string
}

type seedSettings struct {
	Deploy                        DeployConfig
	Postgres                      PostgresConfig
	ObjectStorage                 ObjectStorageClientConfig
	CourseCoverStageRetentionDays int
	Sandbox                       SandboxConfig
	IdentityKeys                  IdentityKeys
	Logging                       logging.Settings
}

type InitializationConfig struct {
	seedSettings
	Bootstrap        BootstrapConfig
	MigrationTimeout time.Duration
	GrantTimeout     time.Duration
	NodeID           int64
}

type AcceptanceSeedConfig struct {
	seedSettings
	AppEnv        string
	AdminPassword string
}

func LoadInitialization() (*InitializationConfig, error) {
	var errs []string
	env := requiredEnv{&errs}
	cfg := &InitializationConfig{
		seedSettings: loadSeedSettings(env),
		NodeID:       loadSnowflakeNode(env),
	}
	if cfg.Deploy.IsSchool() {
		cfg.IdentityKeys = loadIdentityKeys(env)
	}
	cfg.Bootstrap = loadBootstrap(env, cfg.Deploy)
	cfg.MigrationTimeout = loadInitializationTimeout(env, "PG_MIGRATION_TIMEOUT_SECONDS")
	cfg.GrantTimeout = loadInitializationTimeout(env, "PG_GRANT_TIMEOUT_SECONDS")
	loadSandboxProbeDefaults(env, &cfg.Sandbox)
	// Validate the deployment's executable adapter catalog before any database change.
	loadSimAdapters(env, cfg.Sandbox)
	if len(errs) != 0 {
		return nil, fmt.Errorf("初始化配置加载失败:\n  - %s", strings.Join(errs, "\n  - "))
	}
	return cfg, nil
}

func loadInitializationTimeout(env requiredEnv, name string) time.Duration {
	seconds := env.integer(name)
	if seconds <= 0 || int64(seconds) > math.MaxInt64/int64(time.Second) {
		*env.errs = append(*env.errs, name+" 必须为有效的正数秒数")
		return 0
	}
	return time.Duration(seconds) * time.Second
}

func LoadAcceptanceSeed() (*AcceptanceSeedConfig, error) {
	var errs []string
	env := requiredEnv{&errs}
	cfg := &AcceptanceSeedConfig{
		seedSettings:  loadSeedSettings(env),
		AppEnv:        env.text("APP_ENV"),
		AdminPassword: os.Getenv("BOOTSTRAP_ADMIN_PASSWORD"),
	}
	cfg.IdentityKeys = loadIdentityKeys(env)
	if len(errs) != 0 {
		return nil, fmt.Errorf("验收种子配置加载失败:\n  - %s", strings.Join(errs, "\n  - "))
	}
	return cfg, nil
}

func loadSeedSettings(env requiredEnv) seedSettings {
	cfg := seedSettings{
		Deploy:                        loadDeploy(env),
		Postgres:                      loadPostgres(env),
		ObjectStorage:                 loadObjectStorageClient(env),
		CourseCoverStageRetentionDays: loadBucketRetention(env),
		Logging:                       loadLogging(env.errs),
	}
	loadImageProofs(env, &cfg.Sandbox)
	return cfg
}

func loadDeploy(env requiredEnv) DeployConfig {
	cfg := DeployConfig{Mode: strings.ToLower(strings.TrimSpace(env.text("DEPLOY_MODE")))}
	if raw := strings.TrimSpace(os.Getenv("SCHOOL_TENANT_ID")); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			*env.errs = append(*env.errs, fmt.Sprintf("环境变量 SCHOOL_TENANT_ID 需为 int64,实际=%q", raw))
		}
		cfg.SchoolTenantID = id
	}
	if !cfg.IsSaaS() && !cfg.IsSchool() {
		*env.errs = append(*env.errs, "DEPLOY_MODE 必须为 saas 或 school")
	}
	if cfg.IsSchool() && cfg.SchoolTenantID <= 0 {
		*env.errs = append(*env.errs, "DEPLOY_MODE=school 时 SCHOOL_TENANT_ID 必须为正整数")
	}
	return cfg
}

func loadBootstrap(env requiredEnv, deploy DeployConfig) BootstrapConfig {
	if deploy.IsSaaS() {
		return BootstrapConfig{
			PlatformAdminUser:     os.Getenv("BOOTSTRAP_PLATFORM_ADMIN_USERNAME"),
			PlatformAdminName:     os.Getenv("BOOTSTRAP_PLATFORM_ADMIN_NAME"),
			PlatformAdminPassword: os.Getenv("BOOTSTRAP_PLATFORM_ADMIN_PASSWORD"),
		}
	}
	var schoolType int16
	if raw := strings.TrimSpace(os.Getenv("BOOTSTRAP_SCHOOL_TYPE")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 16)
		if err != nil {
			*env.errs = append(*env.errs, fmt.Sprintf("环境变量 BOOTSTRAP_SCHOOL_TYPE 需为 int16,实际=%q", raw))
		}
		schoolType = int16(n)
	}
	return BootstrapConfig{
		SchoolTenantCode: os.Getenv("BOOTSTRAP_SCHOOL_TENANT_CODE"),
		SchoolName:       os.Getenv("BOOTSTRAP_SCHOOL_NAME"),
		SchoolType:       schoolType,
		AdminPhone:       os.Getenv("BOOTSTRAP_ADMIN_PHONE"),
		AdminName:        os.Getenv("BOOTSTRAP_ADMIN_NAME"),
		AdminPassword:    os.Getenv("BOOTSTRAP_ADMIN_PASSWORD"),
	}
}

func loadIdentityKeys(env requiredEnv) IdentityKeys {
	return IdentityKeys{EncryptionKey: env.text("APP_ENCRYPTION_KEY"), HMACKey: env.text("APP_HMAC_KEY")}
}

func loadBucketRetention(env requiredEnv) int {
	days := env.integer("UPLOAD_COURSE_COVER_STAGE_RETENTION_DAYS")
	if days <= 0 {
		*env.errs = append(*env.errs, "UPLOAD_COURSE_COVER_STAGE_RETENTION_DAYS 必须大于 0")
	}
	return days
}

func loadSnowflakeNode(env requiredEnv) int64 {
	nodeID := env.int64("SNOWFLAKE_NODE_ID")
	if nodeID < 0 || nodeID > 1023 {
		*env.errs = append(*env.errs, "SNOWFLAKE_NODE_ID 必须在 0 到 1023 之间,且同一部署内每个后端副本必须唯一")
	}
	return nodeID
}

func loadImageProofs(env requiredEnv, cfg *SandboxConfig) {
	cfg.ImageRegistry = env.text("IMAGE_REGISTRY")
	cfg.PlatformImageAttestations = readPlatformImageAttestations("PLATFORM_IMAGE_ATTESTATIONS_JSON", env.errs)
}

func loadSandboxProbeDefaults(env requiredEnv, cfg *SandboxConfig) {
	positiveInt32 := func(key string) int32 {
		n := env.int64(key)
		if n <= 0 || n > math.MaxInt32 {
			*env.errs = append(*env.errs, key+" 必须在 1 到 2147483647 之间")
			return 0
		}
		return int32(n)
	}
	cfg.ProbeDefaultPeriodSeconds = positiveInt32("SANDBOX_PROBE_DEFAULT_PERIOD_SECONDS")
	cfg.ProbeDefaultFailureThreshold = positiveInt32("SANDBOX_PROBE_DEFAULT_FAILURE_THRESHOLD")
}

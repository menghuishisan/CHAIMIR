// migrate main 是部署期迁移、应用角色授权和初始化 seed 的唯一命令入口。
package main

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"chaimir/db/migrations"
	"chaimir/internal/modules/identity"
	"chaimir/internal/modules/sim"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/storage"
	"chaimir/pkg/logging"
	"chaimir/pkg/snowflake"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

const appRoleName = "chaimir_app"

const prepareMaintenanceRoleSQL = `DO $$
DECLARE
  maintenance_role text := current_setting('chaimir.migration.maintenance_role');
  relation record;
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = maintenance_role) THEN
    EXECUTE format('CREATE ROLE %I NOLOGIN BYPASSRLS', maintenance_role);
  ELSE
    EXECUTE format('ALTER ROLE %I NOLOGIN BYPASSRLS', maintenance_role);
  END IF;

  EXECUTE format('GRANT CONNECT ON DATABASE %I TO %I', current_database(), maintenance_role);
  EXECUTE format('GRANT USAGE ON SCHEMA public TO %I', maintenance_role);
  EXECUTE format('REVOKE ALL PRIVILEGES ON ALL TABLES IN SCHEMA public FROM %I', maintenance_role);
  FOR relation IN
    SELECT c.oid::regclass AS name, string_agg(format('%I', a.attname), ', ' ORDER BY a.attnum) AS columns
    FROM pg_class c
    JOIN pg_namespace n ON n.oid = c.relnamespace
    JOIN pg_attribute a ON a.attrelid = c.oid
    WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
      AND a.attnum > 0 AND NOT a.attisdropped AND a.attacl IS NOT NULL
    GROUP BY c.oid
  LOOP
    EXECUTE format('REVOKE ALL PRIVILEGES (%s) ON TABLE %s FROM %I', relation.columns, relation.name, maintenance_role);
  END LOOP;
  EXECUTE format('GRANT %I TO %I', maintenance_role, session_user);
END $$;`

// main 分发数据库迁移、初始化和受控验收数据子命令。
func main() {
	if len(os.Args) == 2 && os.Args[1] == "--selftest" {
		if _, err := fmt.Fprintln(os.Stdout, "迁移命令自检通过"); err != nil {
			logging.ErrorContext(context.Background(), "write binary selftest result", err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		logging.ErrorContext(context.Background(), "migrate command failed", err)
		os.Exit(1)
	}
}

// run 负责加载配置并按子命令执行部署期编排。
func run() error {
	if len(os.Args) != 2 {
		return fmt.Errorf("用法: migrate [migrate-and-seed|seed-acceptance]")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	switch os.Args[1] {
	case "migrate-and-seed":
		cfg, err := config.LoadInitialization()
		if err != nil {
			return err
		}
		logging.Setup(cfg.Logging)
		if err := migrateAndGrant(ctx, cfg.Postgres, cfg.MigrationTimeout, cfg.GrantTimeout); err != nil {
			return err
		}
		return seed(ctx, cfg)
	case "seed-acceptance":
		cfg, err := config.LoadAcceptanceSeed()
		if err != nil {
			return err
		}
		logging.Setup(cfg.Logging)
		return seedAcceptance(ctx, cfg)
	default:
		return fmt.Errorf("未知子命令: %s", os.Args[1])
	}
}

// migrateAndGrant 执行数据库 schema migration,随后幂等授权应用角色。
func migrateAndGrant(ctx context.Context, pg config.PostgresConfig, migrationTimeout, grantTimeout time.Duration) error {
	if err := runMigrations(ctx, pg, migrationTimeout); err != nil {
		return err
	}
	if err := grantApplicationRole(ctx, pg, grantTimeout); err != nil {
		return err
	}
	if err := grantMaintenanceRoles(ctx, pg, grantTimeout); err != nil {
		return err
	}
	slog.Info("database migration and role grant completed")
	return nil
}

// grantMaintenanceRoles 创建不可登录的模块维护角色,并把跨租户权限限制在各模块自有表。
func grantMaintenanceRoles(ctx context.Context, pg config.PostgresConfig, timeout time.Duration) (resultErr error) {
	sqlDB, err := db.OpenPrivilegedSQL(pg.PrivilegedPostgresConfig)
	if err != nil {
		return fmt.Errorf("打开模块维护角色授权连接失败: %w", err)
	}
	defer closeSQLDatabase(sqlDB, "关闭模块维护角色授权连接失败", &resultErr)
	grantCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tx, err := sqlDB.BeginTx(grantCtx, nil)
	if err != nil {
		return fmt.Errorf("开始模块维护角色授权事务失败: %w", err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			resultErr = errors.Join(resultErr, fmt.Errorf("回滚模块维护角色授权事务失败: %w", rollbackErr))
		}
	}()
	for _, policy := range db.MaintenancePolicies() {
		if _, err := tx.ExecContext(grantCtx, "SELECT set_config('chaimir.migration.maintenance_role', $1, true)", policy.Role); err != nil {
			return fmt.Errorf("设置模块维护角色 %s 授权参数失败: %w", policy.Module, err)
		}
		if _, err := tx.ExecContext(grantCtx, prepareMaintenanceRoleSQL); err != nil {
			return fmt.Errorf("准备模块维护角色 %s 失败: %w", policy.Module, err)
		}
		for _, grant := range policy.Grants {
			tables := make([]string, len(grant.Tables))
			for i, table := range grant.Tables {
				tables[i] = pgx.Identifier{"public", table}.Sanitize()
			}
			stmt := fmt.Sprintf("GRANT %s ON TABLE %s TO %s", grant.Operations, strings.Join(tables, ", "), pgx.Identifier{policy.Role}.Sanitize())
			if _, err := tx.ExecContext(grantCtx, stmt); err != nil {
				return fmt.Errorf("授予模块维护角色 %s 对 %s 的 %s 权限失败: %w", policy.Module, strings.Join(grant.Tables, ", "), grant.Operations, err)
			}
		}
		for _, grant := range policy.ColumnGrants {
			for _, operation := range []struct {
				name    string
				columns []string
			}{{"SELECT", grant.Select}, {"UPDATE", grant.Update}} {
				if len(operation.columns) == 0 {
					continue
				}
				columns := make([]string, len(operation.columns))
				for i, column := range operation.columns {
					columns[i] = pgx.Identifier{column}.Sanitize()
				}
				stmt := fmt.Sprintf("GRANT %s (%s) ON TABLE %s TO %s", operation.name, strings.Join(columns, ", "), pgx.Identifier{"public", grant.Table}.Sanitize(), pgx.Identifier{policy.Role}.Sanitize())
				if _, err := tx.ExecContext(grantCtx, stmt); err != nil {
					return fmt.Errorf("授予模块维护角色 %s 对 %s 的列 %s 权限失败: %w", policy.Module, grant.Table, operation.name, err)
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交模块维护角色授权事务失败: %w", err)
	}
	return resultErr
}

// closeSQLDatabase 关闭部署期数据库连接，并把关闭错误合并到原始返回错误中。
func closeSQLDatabase(sqlDB *sql.DB, message string, resultErr *error) {
	if err := sqlDB.Close(); err != nil {
		*resultErr = errors.Join(*resultErr, fmt.Errorf("%s: %w", message, err))
	}
}

// runMigrations 等待 PostgreSQL 就绪后使用 golang-migrate 执行嵌入的版本化 SQL。
func runMigrations(ctx context.Context, pg config.PostgresConfig, timeout time.Duration) (resultErr error) {
	if err := db.WaitForPostgres(ctx, pg.PrivilegedPostgresConfig); err != nil {
		return fmt.Errorf("等待迁移数据库就绪失败: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	defer func() {
		if err := ctx.Err(); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("数据库迁移已取消: %w", err))
		}
	}()
	source, err := iofs.New(migrations.FS, ".")
	if err != nil {
		return fmt.Errorf("创建迁移源失败: %w", err)
	}
	defer func() { resultErr = errors.Join(resultErr, source.Close()) }()
	sqlDB, err := db.OpenPrivilegedSQL(pg.PrivilegedPostgresConfig)
	if err != nil {
		return fmt.Errorf("打开迁移数据库连接失败: %w", err)
	}
	defer closeSQLDatabase(sqlDB, "关闭迁移数据库连接失败", &resultErr)
	sqlDB.SetMaxIdleConns(0)
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("建立迁移会话失败: %w", err)
	}
	var migrationConn *pgconn.PgConn
	defer func() {
		if err := conn.Close(); err != nil && !errors.Is(err, sql.ErrConnDone) {
			resultErr = errors.Join(resultErr, fmt.Errorf("关闭迁移会话失败: %w", err))
		}
		if migrationConn != nil {
			// pgx may still be sending PostgreSQL's out-of-band cancellation request.
			timer := time.NewTimer(2 * time.Second)
			defer timer.Stop()
			select {
			case <-migrationConn.CleanupDone():
			case <-timer.C:
				resultErr = errors.Join(resultErr, errors.New("等待迁移会话清理超时"))
			}
		}
	}()
	var transport net.Conn
	if err := conn.Raw(func(raw any) error {
		pgConn, ok := raw.(*stdlib.Conn)
		if !ok {
			return fmt.Errorf("迁移会话必须使用 pgx 驱动")
		}
		migrationConn = pgConn.Conn().PgConn()
		transport = migrationConn.Conn()
		if secured, ok := transport.(*tls.Conn); ok {
			transport = secured.NetConn()
		}
		return nil
	}); err != nil {
		return fmt.Errorf("取得迁移会话失败: %w", err)
	}
	// The driver uses background contexts, even for version-table setup. Abort the
	// exclusive socket before sql.Conn.Close can wait on an in-flight lock request.
	interrupt := func() { _ = transport.Close() }
	stopInterrupt := context.AfterFunc(ctx, interrupt)
	defer func() {
		if stopInterrupt() && errors.Is(resultErr, migrate.ErrLockTimeout) {
			interrupt()
		}
	}()
	lockTimeout := fmt.Sprintf("SET lock_timeout = '%dms'", migrate.DefaultLockTimeout.Milliseconds())
	if _, err := conn.ExecContext(ctx, lockTimeout); err != nil {
		return fmt.Errorf("设置迁移锁等待预算失败: %w", err)
	}
	driver, err := postgres.WithConnection(ctx, conn, &postgres.Config{})
	if err != nil {
		return fmt.Errorf("创建迁移 driver 失败: %w", err)
	}
	m, err := migrate.NewWithInstance("iofs", source, "postgres", driver)
	if err != nil {
		return fmt.Errorf("创建迁移器失败: %w", err)
	}
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("执行数据库迁移失败: %w", err)
	}
	return nil
}

// grantApplicationRole 幂等创建固定应用角色并授予 public schema 最小表权限。
func grantApplicationRole(ctx context.Context, pg config.PostgresConfig, timeout time.Duration) (resultErr error) {
	if strings.TrimSpace(pg.User) != appRoleName {
		return fmt.Errorf("PG_USER 必须为固定应用角色 %s,实际=%s", appRoleName, pg.User)
	}
	sqlDB, err := db.OpenPrivilegedSQL(pg.PrivilegedPostgresConfig)
	if err != nil {
		return fmt.Errorf("打开授权数据库连接失败: %w", err)
	}
	defer closeSQLDatabase(sqlDB, "关闭授权数据库连接失败", &resultErr)
	grantCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tx, err := sqlDB.BeginTx(grantCtx, nil)
	if err != nil {
		return fmt.Errorf("开始应用角色授权事务失败: %w", err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			resultErr = errors.Join(resultErr, rollbackErr)
		}
	}()
	if _, err := tx.ExecContext(grantCtx, `DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'chaimir_app') THEN
    CREATE ROLE chaimir_app LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
  ELSE
    ALTER ROLE chaimir_app LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
  END IF;
END $$;`); err != nil {
		return fmt.Errorf("创建应用角色失败: %w", err)
	}
	if _, err := tx.ExecContext(grantCtx, `DO $$
DECLARE app_oid oid := 'chaimir_app'::regrole;
BEGIN
  IF EXISTS (SELECT 1 FROM pg_auth_members WHERE member = app_oid) THEN
    RAISE EXCEPTION 'chaimir_app must not be a member of another role';
  END IF;
  IF EXISTS (
    SELECT 1 FROM pg_shdepend
    WHERE refclassid = 'pg_authid'::regclass AND refobjid = app_oid AND deptype = 'o'
      AND (dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
           OR (classid = 'pg_database'::regclass AND objid = (SELECT oid FROM pg_database WHERE datname = current_database())))
  ) THEN
    RAISE EXCEPTION 'chaimir_app must not own database objects';
  END IF;
  IF has_schema_privilege('chaimir_app', 'public', 'CREATE') THEN
    RAISE EXCEPTION 'chaimir_app must not have CREATE on schema public';
  END IF;
END $$;`); err != nil {
		return fmt.Errorf("应用数据库角色不满足隔离要求: %w", err)
	}
	passwordLiteral, err := quoteRolePasswordLiteral(grantCtx, tx, pg.Password)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(grantCtx, "ALTER ROLE chaimir_app WITH PASSWORD "+passwordLiteral); err != nil {
		return fmt.Errorf("更新应用角色密码失败: %w", err)
	}
	statements := []string{
		"GRANT CONNECT ON DATABASE " + pgx.Identifier{pg.Database}.Sanitize() + " TO chaimir_app",
		"GRANT USAGE ON SCHEMA public TO chaimir_app",
		"GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO chaimir_app",
		"GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO chaimir_app",
		"ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE SELECT, INSERT, UPDATE, DELETE ON TABLES FROM chaimir_app",
		"REVOKE ALL ON TABLE platform_admin, platform_auth_session, tenant_application, tenant_provision_outbox, schema_migrations FROM chaimir_app, PUBLIC",
		"REVOKE INSERT, DELETE ON tenant FROM chaimir_app, PUBLIC",
		"ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO chaimir_app",
	}
	for _, stmt := range statements {
		if _, err := tx.ExecContext(grantCtx, stmt); err != nil {
			return fmt.Errorf("执行授权语句失败: %w", err)
		}
	}
	return tx.Commit()
}

// quoteRolePasswordLiteral 使用 PostgreSQL 自身的字面量转义规则生成角色密码片段。
func quoteRolePasswordLiteral(ctx context.Context, tx *sql.Tx, password string) (string, error) {
	var literal string
	if err := tx.QueryRowContext(ctx, "SELECT quote_literal($1)", password).Scan(&literal); err != nil {
		return "", fmt.Errorf("转义应用角色密码失败: %w", err)
	}
	if strings.TrimSpace(literal) == "" {
		return "", fmt.Errorf("转义应用角色密码结果为空")
	}
	return literal, nil
}

// seed 执行依赖业务规则的初始化动作,不在 cmd 中复制模块业务逻辑。
// 两件事:①把平台内置仿真包标准库入库(平台交付物,与租户无关);②建首个管理员/学校租户。
func seed(ctx context.Context, cfg *config.InitializationConfig) error {
	database, err := db.New(ctx, cfg.Postgres)
	if err != nil {
		return err
	}
	defer database.Close()
	return database.WithMaintenanceNode(ctx, config.MigrationNodeID, time.Duration(cfg.Postgres.StartupTimeoutSeconds)*time.Second, func(ctx context.Context) error {
		return seedCatalogAndIdentity(ctx, cfg, database)
	})
}

func seedCatalogAndIdentity(ctx context.Context, cfg *config.InitializationConfig, database *db.DB) error {
	objectStore, err := storage.New(ctx, cfg.ObjectStorage)
	if err != nil {
		return err
	}
	if err := objectStore.EnsureBuckets(ctx, cfg.TemporaryUploadRetentionDays); err != nil {
		return err
	}
	ids, err := snowflake.NewNode(config.MigrationNodeID)
	if err != nil {
		return err
	}
	if err := seedBuiltinSimPackages(ctx, database, ids); err != nil {
		return err
	}
	if err := seedPlatformCatalog(ctx, database, cfg.Sandbox); err != nil {
		return err
	}
	store, err := identity.NewStore(database)
	if err != nil {
		return err
	}
	return identity.Bootstrap(ctx, store, ids, cfg.Deploy, cfg.IdentityKeys, cfg.Bootstrap)
}

// seedBuiltinSimPackages 调用 M4 模块入口同步内置仿真包标准库。
// 内置包的协议声明来自前端 sim-sdk 并由 sim 模块 go:embed 校验入库,cmd 只负责编排,
// 不在此复制 SQL 或协议解析(工程目录设计 §2.0:部署期命令可装配模块入口,不承载业务逻辑)。
func seedBuiltinSimPackages(ctx context.Context, database *db.DB, ids snowflake.Generator) error {
	result, err := sim.SyncBuiltinPackages(ctx, sim.NewStore(database), ids)
	if err != nil {
		return err
	}
	slog.Info("builtin simulation packages synced",
		slog.Int("upserted", result.Upserted),
		slog.Int("archived", len(result.Archived)))
	return nil
}

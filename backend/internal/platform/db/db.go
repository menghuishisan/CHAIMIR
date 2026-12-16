// db 封装 PostgreSQL 连接池、租户事务和受控特权事务入口。
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"chaimir/internal/platform/config"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/intx"
	"chaimir/internal/platform/storeerr"
	"chaimir/pkg/logging"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

// DB 封装应用池和独立特权池。
type DB struct {
	app  *pgxpool.Pool
	priv *pgxpool.Pool
}

// TxFunc 是在事务内执行的函数签名。
type TxFunc func(ctx context.Context, tx pgx.Tx) error

// New 创建独立的应用池和特权池，并在启动阶段检查连通性。
func New(ctx context.Context, cfg config.PostgresConfig) (*DB, error) {
	if !hasPrivilegedCredentials(cfg.PrivilegedPostgresConfig) || strings.TrimSpace(cfg.PrivUser) == strings.TrimSpace(cfg.User) {
		return nil, fmt.Errorf("必须提供独立的 PostgreSQL 特权角色及密码")
	}
	appConfig, err := readyPoolConfig(ctx, cfg.PrivilegedPostgresConfig, cfg.User, cfg.Password, cfg.AppMaxConns, cfg.AppMinConns)
	if err != nil {
		return nil, fmt.Errorf("检查 app 数据库连接失败: %w", err)
	}
	privConfig, err := readyPoolConfig(ctx, cfg.PrivilegedPostgresConfig, cfg.PrivUser, cfg.PrivPassword, cfg.PrivMaxConns, cfg.PrivMinConns)
	if err != nil {
		return nil, fmt.Errorf("检查 priv 数据库连接失败: %w", err)
	}
	app, err := pgxpool.NewWithConfig(ctx, appConfig)
	if err != nil {
		return nil, fmt.Errorf("创建 app 连接池失败: %w", err)
	}
	priv, err := pgxpool.NewWithConfig(ctx, privConfig)
	if err != nil {
		app.Close()
		return nil, fmt.Errorf("创建 priv 连接池失败: %w", err)
	}
	return &DB{app: app, priv: priv}, nil
}

// NewMaintenance 创建独立运维命令使用的单连接维护池，不创建租户连接池。
func NewMaintenance(ctx context.Context, cfg config.PrivilegedPostgresConfig) (*DB, error) {
	pc, err := maintenancePoolConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		return nil, fmt.Errorf("创建运维连接池失败: %w", err)
	}
	return &DB{priv: pool}, nil
}

// WaitForPostgres 使用单连接执行有界就绪等待,避免迁移启动阶段占用应用连接预算。
func WaitForPostgres(ctx context.Context, cfg config.PrivilegedPostgresConfig) error {
	_, err := maintenancePoolConfig(ctx, cfg)
	return err
}

// OpenPrivilegedSQL 为迁移和授权工具创建按需连接的标准库句柄，调用方负责关闭。
func OpenPrivilegedSQL(cfg config.PrivilegedPostgresConfig) (*sql.DB, error) {
	if !hasPrivilegedCredentials(cfg) {
		return nil, fmt.Errorf("必须提供 PostgreSQL 特权角色及密码")
	}
	conn, err := pgx.ParseConfig(postgresURL(cfg, cfg.PrivUser, cfg.PrivPassword).String())
	if err != nil {
		return nil, err
	}
	return stdlib.OpenDB(*conn), nil
}

func maintenancePoolConfig(ctx context.Context, cfg config.PrivilegedPostgresConfig) (*pgxpool.Config, error) {
	if !hasPrivilegedCredentials(cfg) {
		return nil, fmt.Errorf("必须提供 PostgreSQL 特权角色及密码")
	}
	return readyPoolConfig(ctx, cfg, cfg.PrivUser, cfg.PrivPassword, 1, 0)
}

func hasPrivilegedCredentials(cfg config.PrivilegedPostgresConfig) bool {
	return strings.TrimSpace(cfg.PrivUser) != "" && strings.TrimSpace(cfg.PrivPassword) != ""
}

// IsUniqueViolation 统一识别 PostgreSQL 唯一约束冲突,供 repo 实现窄重试或业务错误映射。
func IsUniqueViolation(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == "23505"
}

// IsForeignKeyViolation identifies PostgreSQL referential-integrity failures for domain error mapping.
func IsForeignKeyViolation(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == "23503"
}

// Close 关闭所有已创建的连接池。
func (d *DB) Close() {
	if d == nil {
		return
	}
	if d.priv != nil {
		d.priv.Close()
	}
	if d.app != nil {
		d.app.Close()
	}
}

// WithMaintenanceNode reserves a process's Snowflake node in this database for the entire job.
// A dedicated session keeps the lock out of the pool. Losing it cancels the job.
func (d *DB) WithMaintenanceNode(ctx context.Context, nodeID int32, startupTimeout time.Duration, run func(context.Context) error) (resultErr error) {
	acquireCtx, stop := context.WithTimeout(ctx, startupTimeout)
	defer stop()
	conn, err := pgx.ConnectConfig(acquireCtx, d.priv.Config().ConnConfig)
	if err != nil {
		return fmt.Errorf("连接运维节点锁失败: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), startupTimeout)
		defer cancel()
		resultErr = errors.Join(resultErr, conn.Close(closeCtx))
	}()
	var acquired bool
	if err := conn.QueryRow(acquireCtx, "SELECT pg_try_advisory_lock(hashtext('chaimir.snowflake.maintenance'), $1::integer)", nodeID).Scan(&acquired); err != nil {
		return fmt.Errorf("获取运维节点锁失败: %w", err)
	}
	if !acquired {
		return fmt.Errorf("运维节点 %d 已有任务运行", nodeID)
	}
	stop()
	taskCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	watchCtx, stopWatch := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		// No LISTEN is registered on this session. A read ends on disconnect or cancellation.
		_, err := conn.WaitForNotification(watchCtx)
		if err != nil && watchCtx.Err() == nil {
			cancel(fmt.Errorf("运维节点锁连接中断: %w", err))
		}
	}()
	defer func() {
		stopWatch()
		<-done
		resultErr = errors.Join(resultErr, context.Cause(taskCtx))
	}()
	return run(taskCtx)
}

// Ping 检查 app 池连通性。
func (d *DB) Ping(ctx context.Context) error {
	if d == nil || d.app == nil {
		return fmt.Errorf("app 连接池未初始化")
	}
	return d.app.Ping(ctx)
}

// WithTenantTxID 用显式租户 ID 注入 RLS 会话变量后执行事务。
func (d *DB) WithTenantTxID(ctx context.Context, tenantID int64, fn TxFunc) error {
	if tenantID <= 0 {
		return fmt.Errorf("tenant_id 必须大于 0")
	}
	return d.withAppTx(ctx, tenantID, pgx.ReadWrite, fn)
}

func (d *DB) withAppTx(ctx context.Context, tenantID int64, mode pgx.TxAccessMode, fn TxFunc) error {
	if d == nil || fn == nil {
		return fmt.Errorf("应用事务参数不完整")
	}
	current := &transactionContext{database: d, tenantID: tenantID, readOnly: mode == pgx.ReadOnly}
	err := runTx(ctx, d.app, pgx.TxOptions{AccessMode: mode}, func(ctx context.Context, tx pgx.Tx) error {
		if tenantID > 0 {
			if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", ids.Format(tenantID)); err != nil {
				return fmt.Errorf("注入 app.tenant_id 失败: %w", err)
			}
		}
		current.tx = tx
		return fn(context.WithValue(ctx, transactionContextKey{}, current), tx)
	})
	if err == nil && len(current.notifications) > 0 {
		notifyTenantCommit(ctx, tenantID, current.notifications)
	}
	return err
}

// WithPlatformTx 以模块角色执行已获授权的平台操作，并允许同事务写入共享审计。
func (d *DB) WithPlatformTx(ctx context.Context, module string, fn TxFunc) error {
	return d.withRoleTx(ctx, module, true, fn)
}

// WithPrivilegedModuleTx 以数据库维护角色强制模块表边界后执行跨租户事务。
func (d *DB) WithPrivilegedModuleTx(ctx context.Context, module string, fn TxFunc) error {
	return d.withRoleTx(ctx, module, false, fn)
}

func (d *DB) withRoleTx(ctx context.Context, module string, platform bool, fn TxFunc) error {
	if d == nil {
		return fmt.Errorf("数据库未初始化")
	}
	if ctx == nil || fn == nil {
		return fmt.Errorf("特权事务参数不完整")
	}
	role, ok := maintenanceRole(module)
	if !ok {
		return fmt.Errorf("模块维护特权事务拒绝未知模块: %q", strings.TrimSpace(module))
	}
	if d.priv == nil {
		return fmt.Errorf("未配置特权连接(PG_PRIV_USER),无法执行模块维护任务")
	}
	return runTx(ctx, d.priv, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
			return fmt.Errorf("切换模块维护角色失败: %w", err)
		}
		// 维护操作遮蔽外层事务，只有平台操作允许显式借用。
		var current *transactionContext
		if platform {
			current = &transactionContext{database: d, tx: tx}
		}
		return fn(context.WithValue(ctx, transactionContextKey{}, current), tx)
	})
}

func readyPoolConfig(ctx context.Context, cfg config.PrivilegedPostgresConfig, user, password string, maxConns, minConns int) (*pgxpool.Config, error) {
	pc, err := buildPoolConfig(cfg, user, password, maxConns, minConns)
	if err != nil {
		return nil, fmt.Errorf("解析连接配置失败: %w", err)
	}
	startupCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.StartupTimeoutSeconds)*time.Second)
	defer cancel()
	// 池的预热连接不受 Ping 截止时间约束，失败时 Close 仍会等待预热结束。
	if err := waitUntilReady(startupCtx, time.Duration(cfg.StartupRetryIntervalMilliseconds)*time.Millisecond, func(ctx context.Context) error {
		conn, err := pgx.ConnectConfig(ctx, pc.ConnConfig)
		if err != nil {
			return err
		}
		return errors.Join(conn.Ping(ctx), conn.Close(ctx))
	}); err != nil {
		return nil, fmt.Errorf("连通性检查失败: %w", err)
	}
	return pc, nil
}

// waitUntilReady 重试依赖探测直到成功或调用方配置的启动时限结束。
func waitUntilReady(ctx context.Context, retryInterval time.Duration, check func(context.Context) error) error {
	if retryInterval <= 0 {
		return fmt.Errorf("数据库启动重试间隔必须大于 0")
	}
	if check == nil {
		return fmt.Errorf("数据库就绪检查函数不能为空")
	}
	var lastErr error
	for ctx.Err() == nil {
		err := check(ctx)
		ctxErr := ctx.Err()
		if err == nil && ctxErr == nil {
			return nil
		}
		if err != nil && (lastErr == nil || ctxErr == nil || !errors.Is(err, ctxErr)) {
			// 启动截止触发的取消错误不覆盖此前独立探测错误,便于排查实际连接失败。
			lastErr = err
		}
		if ctxErr != nil {
			break
		}

		timer := time.NewTimer(retryInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	return fmt.Errorf("等待 PostgreSQL 就绪失败: %w", errors.Join(lastErr, ctx.Err()))
}

func postgresURL(cfg config.PrivilegedPostgresConfig, user, password string) *url.URL {
	return &url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(user, password),
		Host:     net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)),
		Path:     cfg.Database,
		RawQuery: url.Values{"sslmode": {cfg.SSLMode}}.Encode(),
	}
}

func buildPoolConfig(cfg config.PrivilegedPostgresConfig, user, password string, maxConns, minConns int) (*pgxpool.Config, error) {
	maxValue, maxOK := intx.Int32(maxConns)
	minValue, minOK := intx.Int32(minConns)
	if !maxOK || !minOK || minValue < 0 || maxValue <= 0 || minValue > maxValue {
		return nil, fmt.Errorf("数据库连接池配置超出 int32 范围或无效")
	}
	pc, err := pgxpool.ParseConfig(postgresURL(cfg, user, password).String())
	if err != nil {
		return nil, err
	}
	pc.MaxConns = maxValue
	pc.MinConns = minValue
	return pc, nil
}

// runTx 统一开启、提交和回滚事务,并保留完整错误链。
func runTx(ctx context.Context, pool *pgxpool.Pool, options pgx.TxOptions, fn TxFunc) (resultErr error) {
	if ctx == nil {
		return fmt.Errorf("事务上下文不能为空")
	}
	if pool == nil {
		return fmt.Errorf("数据库连接池未初始化")
	}
	if fn == nil {
		return fmt.Errorf("事务函数不能为空")
	}
	tx, err := pool.BeginTx(ctx, options)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}
	// 回调可能被上层恢复或退出 goroutine，仍须归还连接；保留原有 panic。
	defer func() {
		if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			if resultErr == nil {
				logging.ErrorContext(ctx, "transaction exit rollback failed", err)
			} else {
				resultErr = errors.Join(resultErr, fmt.Errorf("回滚失败: %w", err))
			}
		}
	}()

	if err := fn(ctx, tx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("提交事务前已取消: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		// Commit may lose its acknowledgement after the server has committed.
		if !errors.Is(err, pgx.ErrTxCommitRollback) {
			return fmt.Errorf("提交事务失败: %w: %w", storeerr.ErrCommitOutcomeUnknown, err)
		}
		return fmt.Errorf("提交事务失败: %w", err)
	}
	return nil
}

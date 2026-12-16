// db read_tx 仅为显式只读契约复用同租户应用事务,避免持锁时再次租借连接。
package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type transactionContextKey struct{}

type transactionContext struct {
	database      *DB
	tenantID      int64
	tx            pgx.Tx
	readOnly      bool
	notifications []func(context.Context) error
}

func currentTx(ctx context.Context) *transactionContext {
	current, _ := ctx.Value(transactionContextKey{}).(*transactionContext)
	return current
}

// WithTenantReadTxID 复用同租户应用事务，独立读取由数据库约束只读。
func (d *DB) WithTenantReadTxID(ctx context.Context, tenantID int64, fn TxFunc) error {
	if tenantID <= 0 {
		return fmt.Errorf("tenant_id 必须大于 0")
	}
	return d.readTx(ctx, tenantID, fn)
}

// WithAppReadTx 读取全局目录，不向读取方传递外层维护或平台角色。
func (d *DB) WithAppReadTx(ctx context.Context, fn TxFunc) error {
	return d.readTx(ctx, 0, fn)
}

func (d *DB) readTx(ctx context.Context, tenantID int64, fn TxFunc) error {
	if ctx == nil || d == nil || fn == nil {
		return fmt.Errorf("只读事务参数不完整")
	}
	if current := currentTx(ctx); current != nil {
		if current.database != d || (tenantID > 0 && current.tenantID > 0 && current.tenantID != tenantID) {
			return fmt.Errorf("只读事务不可跨数据库或租户复用")
		}
		if current.tenantID > 0 || (tenantID == 0 && current.readOnly) {
			return fn(ctx, current.tx)
		}
	}
	return d.withAppTx(ctx, tenantID, pgx.ReadOnly, fn)
}

// WithTenantTxIfPresent 只在调用方已开启同数据库、同租户事务时执行 fn。
func (d *DB) WithTenantTxIfPresent(ctx context.Context, tenantID int64, fn TxFunc) (bool, error) {
	if tenantID <= 0 {
		return false, fmt.Errorf("tenant_id 必须大于 0")
	}
	return d.joinTx(ctx, tenantID, fn)
}

// WithPlatformTxIfPresent 只在调用方已开启同数据库平台事务时执行 fn。
func (d *DB) WithPlatformTxIfPresent(ctx context.Context, fn TxFunc) (bool, error) {
	return d.joinTx(ctx, 0, fn)
}

func (d *DB) joinTx(ctx context.Context, tenantID int64, fn TxFunc) (bool, error) {
	if d == nil || ctx == nil || fn == nil {
		return false, fmt.Errorf("事务复用参数不完整")
	}
	current := currentTx(ctx)
	if current == nil {
		return false, nil
	}
	if current.database != d || current.tenantID != tenantID || (tenantID == 0 && current.readOnly) {
		return false, fmt.Errorf("事务不可跨数据库、租户或角色复用")
	}
	return true, fn(ctx, current.tx)
}

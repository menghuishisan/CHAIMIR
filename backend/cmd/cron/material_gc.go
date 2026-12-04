package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"

	"chaimir/internal/platform/config"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/storage"
	"github.com/jackc/pgx/v5"
)

func runMaterialGC(ctx context.Context, tenantID int64, apply bool) error {
	pg, objectConfig, err := config.LoadMaterialMaintenance()
	if err != nil {
		return err
	}
	database, err := db.OpenPrivilegedSQL(pg)
	if err != nil {
		return err
	}
	defer database.Close()
	options := sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	if apply {
		// Observe commits that finish while acquiring the maintenance fence.
		options = sql.TxOptions{Isolation: sql.LevelReadCommitted}
	}
	tx, err := database.BeginTx(ctx, &options)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if apply {
		if err := lockMaterialMaintenance(ctx, tx); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL row_security = off"); err != nil {
		return err
	}
	var ready bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM public.tenant WHERE id=$1)
        AND EXISTS (SELECT FROM public.schema_migrations WHERE NOT dirty)
        AND 'public.sandbox_composition'::regclass IS NOT NULL AND 'public.content_item'::regclass IS NOT NULL`, tenantID).Scan(&ready); err != nil {
		return err
	}
	if !ready {
		return fmt.Errorf("学校不存在或数据库初始化不完整")
	}
	objects, err := storage.New(ctx, objectConfig)
	if err != nil {
		return err
	}
	prefix, err := storage.ObjectKey(tenantID, "sandbox", storage.PublicMaterialResource)
	if err != nil {
		return err
	}
	prefix += "/"
	bucket := objects.BucketAttach()
	candidates := make(map[string]int64)
	if err := objects.WalkObjects(ctx, bucket, prefix, func(_ context.Context, obj storage.ObjectInfo) error {
		ref := storage.ObjectRef{Bucket: obj.Bucket, Key: obj.Key}
		if storage.PublicMaterialDigest(ref, tenantID, bucket) != "" {
			candidates[obj.Key] = obj.Size
		}
		return nil
	}); err != nil {
		return err
	}
	inspected := len(candidates)
	if inspected != 0 {
		if err := retainMaterialReferences(ctx, tx, prefix, candidates); err != nil {
			return err
		}
	}
	for _, key := range slices.Sorted(maps.Keys(candidates)) {
		if apply {
			if err := objects.Delete(ctx, bucket, key); err != nil {
				return err
			}
		}
		slog.Info("public material", "key", key, "bytes", candidates[key], "deleted", apply)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	slog.Info("public material inspection complete", "tenant", tenantID, "inspected", inspected, "unreferenced", len(candidates), "apply", apply)
	return nil
}

// Keep the operator's connection fence in place until all storage requests have completed.
func lockMaterialMaintenance(ctx context.Context, tx *sql.Tx) error {
	var limit int
	if err := tx.QueryRowContext(ctx, `SELECT datconnlimit FROM pg_catalog.pg_database WHERE datname=current_database() FOR SHARE NOWAIT`).Scan(&limit); err != nil {
		return err
	}
	if limit != 0 {
		return fmt.Errorf("执行回收要求目标库 CONNECTION LIMIT 0，且所有业务和备份作业已停止")
	}
	var idle bool
	if err := tx.QueryRowContext(ctx, `SELECT NOT pg_is_in_recovery()
        AND NOT EXISTS (SELECT FROM pg_catalog.pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid() AND backend_type IS DISTINCT FROM 'autovacuum worker')
        AND NOT EXISTS (SELECT FROM pg_catalog.pg_prepared_xacts WHERE database=current_database())`).Scan(&idle); err != nil {
		return err
	}
	if !idle {
		return fmt.Errorf("回收要求独占目标主库，其他连接或待决事务仍存在")
	}
	return nil
}

// Inspect persisted rows, including nested JSON and raw keys, without fetching other schools' data into the process.
func retainMaterialReferences(ctx context.Context, tx *sql.Tx, prefix string, candidates map[string]int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT c.relname FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='public' AND c.relkind IN ('r','p') AND NOT c.relispartition ORDER BY c.relname`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			return err
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	pattern := `(?:^|[^0-9])(` + regexp.QuoteMeta(prefix) + `[0-9A-Fa-f]{64}/archive\.(?:zip|tar))`
	for _, table := range tables {
		query := `SELECT DISTINCT (regexp_matches(to_jsonb(t)::text, $1, 'g'))[1] FROM ` + pgx.Identifier{"public", table}.Sanitize() + ` AS t`
		if table == "content_item" {
			query += ` WHERE t.deleted_at IS NULL OR t.status <> 1 OR t.usage_count <> 0 OR EXISTS (SELECT FROM public.content_usage_ref u WHERE u.tenant_id=t.tenant_id AND u.item_id=t.id)`
		}
		matches, err := tx.QueryContext(ctx, query, pattern)
		if err != nil {
			return fmt.Errorf("检查 %s 材料引用: %w", table, err)
		}
		for matches.Next() {
			var key string
			if err := matches.Scan(&key); err != nil {
				matches.Close()
				return err
			}
			delete(candidates, key)
		}
		if err := matches.Err(); err != nil {
			return err
		}
		if len(candidates) == 0 {
			break
		}
	}
	return nil
}

// cron main 是部署层受控定时任务命令入口,当前负责执行真实备份并记录到 M9。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"chaimir/internal/modules/admin"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/db"
	platformids "chaimir/internal/platform/ids"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/limitio"
	"chaimir/pkg/logging"
	"chaimir/pkg/snowflake"
)

const backupContentType = "application/octet-stream"

// backupManifest 描述一次完整备份批次,记录 DB dump 与对象桶镜像的可恢复入口。
type backupManifest struct {
	Version        int                    `json:"version"`
	Batch          string                 `json:"batch"`
	CreatedAt      string                 `json:"created_at"`
	Database       backupManifestObject   `json:"database"`
	ObjectBuckets  []backupManifestBucket `json:"object_buckets"`
	TotalSizeBytes int64                  `json:"total_size_bytes"`
}

// backupManifestObject 描述清单中的单个备份对象。
type backupManifestObject struct {
	Bucket      string `json:"bucket"`
	Key         string `json:"key"`
	ObjectRef   string `json:"object_ref"`
	SizeBytes   int64  `json:"size_bytes"`
	ContentType string `json:"content_type"`
}

// backupManifestBucket 描述一个源桶被复制到备份桶后的摘要。
type backupManifestBucket struct {
	SourceBucket string `json:"source_bucket"`
	DestPrefix   string `json:"dest_prefix"`
	ObjectCount  int64  `json:"object_count"`
	SizeBytes    int64  `json:"size_bytes"`
}

// main 解析任务名并把执行失败显式转为非零退出码。
func main() {
	if err := run(); err != nil {
		logging.ErrorContext(context.Background(), "cron exited", err)
		os.Exit(1)
	}
}

// run 初始化配置和基础设施,只运行明确支持的任务。
func run() error {
	task := flag.String("task", "", "cron task name")
	tenantID := flag.Int64("tenant-id", 0, "school whose public materials will be inspected")
	apply := flag.Bool("apply", false, "delete unreferenced public materials during offline maintenance")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if *task == "material-gc" && *tenantID > 0 && flag.NArg() == 0 {
		return runMaterialGC(ctx, *tenantID, *apply)
	}
	if strings.TrimSpace(*task) != "backup" || *tenantID != 0 || *apply || flag.NArg() != 0 {
		return fmt.Errorf("未知或未实现的 cron task: %s", strings.TrimSpace(*task))
	}
	cfg, err := config.LoadBackup()
	if err != nil {
		return err
	}
	logging.Setup(cfg.Logging)
	ctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds-cfg.ShutdownTimeoutSeconds)*time.Second)
	defer cancel()
	database, err := db.NewMaintenance(ctx, cfg.Postgres)
	if err != nil {
		return err
	}
	defer database.Close()
	ids, err := snowflake.NewNode(cfg.NodeID)
	if err != nil {
		return err
	}
	recorder, err := admin.NewBackupRecorderFromDatabase(database, ids)
	if err != nil {
		return err
	}
	return runBackup(ctx, cfg, ids, recorder)
}

// runBackup 执行数据库与对象存储备份,最终把结果写入 M9 backup_record。
func runBackup(ctx context.Context, cfg *config.BackupConfig, ids snowflake.Generator, recorder *admin.BackupRecorder) (resultErr error) {
	if cfg == nil || ids == nil || recorder == nil {
		return fmt.Errorf("备份任务依赖不完整")
	}
	batch := "backup-" + platformids.Format(ids.Generate())
	result := admin.BackupRecordCreate{Type: admin.BackupTypeFull, Status: admin.BackupStatusFailed, StartedAt: timex.Now()}
	// 失败结果只依赖数据库，不能要求已故障的对象存储再写标记。
	defer func() {
		if resultErr == nil && ctx.Err() != nil {
			resultErr = ctx.Err()
			result.Status = admin.BackupStatusFailed
			result.StorageRef = ""
		}
		result.FinishedAt = timex.Now()
		recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(cfg.ShutdownTimeoutSeconds)*time.Second/3)
		defer cancel()
		if err := errors.Join(recorder.RecordResult(recordCtx, result), recordCtx.Err()); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("记录备份结果失败: %w", err))
			return
		}
		if resultErr == nil {
			slog.Info("backup completed", slog.String("batch", batch), slog.Int64("size_bytes", result.SizeBytes))
		}
	}()
	objects, err := storage.New(ctx, cfg.ObjectStorage)
	if err != nil {
		return err
	}
	workDir, err := os.MkdirTemp("", "chaimir-backup-")
	if err != nil {
		return fmt.Errorf("创建备份工作目录失败: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(workDir); err != nil {
			slog.Warn("backup workdir cleanup failed", slog.String("error", logging.ErrorText(err)), slog.String("path", workDir))
		}
	}()

	dumpPath := filepath.Join(workDir, "postgres.dump")
	if err := dumpPostgres(ctx, cfg, dumpPath); err != nil {
		return err
	}
	dbKey, err := storage.ObjectKey(0, "admin", "backup", batch, "postgres.dump")
	if err != nil {
		return err
	}
	dbSize, ref, err := uploadFile(ctx, objects, objects.BucketBackup(), dbKey, dumpPath)
	if err != nil {
		return err
	}
	result.SizeBytes += dbSize
	objectSize, bucketSummaries, err := mirrorObjectBuckets(ctx, objects, batch)
	if err != nil {
		return err
	}
	result.SizeBytes += objectSize
	storageRef, manifestSize, err := writeBackupManifest(ctx, objects, backupManifest{
		Version:   1,
		Batch:     batch,
		CreatedAt: timex.RFC3339OrEmpty(timex.Now()),
		Database: backupManifestObject{
			Bucket:      objects.BucketBackup(),
			Key:         dbKey,
			ObjectRef:   ref,
			SizeBytes:   dbSize,
			ContentType: backupContentType,
		},
		ObjectBuckets:  bucketSummaries,
		TotalSizeBytes: result.SizeBytes,
	})
	if err != nil {
		return err
	}
	result.SizeBytes += manifestSize
	result.StorageRef = storageRef
	result.Status = admin.BackupStatusSucceeded
	return nil
}

// writeBackupManifest 写入完整备份清单,backup_record.storage_ref 指向该清单而不是单个产物。
func writeBackupManifest(ctx context.Context, objects *storage.Storage, manifest backupManifest) (string, int64, error) {
	if strings.TrimSpace(manifest.Batch) == "" || strings.TrimSpace(manifest.Database.ObjectRef) == "" {
		return "", 0, fmt.Errorf("备份清单缺少批次或数据库备份引用")
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", 0, fmt.Errorf("生成备份清单失败: %w", err)
	}
	key, err := storage.ObjectKey(0, "admin", "backup", manifest.Batch, "manifest.json")
	if err != nil {
		return "", 0, err
	}
	if err := objects.Put(ctx, objects.BucketBackup(), key, bytes.NewReader(data), int64(len(data)), "application/json; charset=utf-8"); err != nil {
		return "", 0, err
	}
	ref, err := storage.ObjectRefString(objects.BucketBackup(), key)
	if err != nil {
		return "", 0, err
	}
	return ref, int64(len(data)), nil
}

// dumpPostgres 使用官方 pg_dump 生成可由 pg_restore 恢复的自定义格式数据库备份。
func dumpPostgres(ctx context.Context, cfg *config.BackupConfig, outPath string) error {
	pgDumpPath, err := exec.LookPath("pg_dump")
	if err != nil {
		return fmt.Errorf("查找 pg_dump 失败: %w", err)
	}
	args := []string{
		"--format=custom",
		"--no-owner",
		"--no-privileges",
		"--no-password",
		"--file", outPath,
	}
	cmd := exec.CommandContext(ctx, pgDumpPath, args...)
	cmd.WaitDelay = time.Duration(cfg.ShutdownTimeoutSeconds) * time.Second / 3
	// The backup process also holds object storage credentials; libpq only needs these fields.
	cmd.Env = []string{
		"PGHOST=" + cfg.Postgres.Host,
		"PGPORT=" + fmt.Sprint(cfg.Postgres.Port),
		"PGUSER=" + cfg.Postgres.PrivUser,
		"PGDATABASE=" + cfg.Postgres.Database,
		"PGPASSWORD=" + cfg.Postgres.PrivPassword,
		"PGSSLMODE=" + cfg.Postgres.SSLMode,
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("pg_dump 上下文已取消: %w", err)
	}
	stdout := limitio.NewBuffer(cfg.CommandOutputMaxBytes)
	stderr := limitio.NewBuffer(cfg.CommandOutputMaxBytes)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 pg_dump 失败: %w", err)
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		err = errors.Join(err, ctx.Err())
	}
	out := append(stdout.Bytes(), stderr.Bytes()...)
	if err != nil {
		if errors.Is(err, limitio.ErrLimitExceeded) {
			return fmt.Errorf("pg_dump 输出超过配置上限: %w", err)
		}
		return fmt.Errorf("pg_dump 执行失败: %w: %s", err, logging.SanitizeError(string(out)))
	}
	return nil
}

// uploadFile 把本地 pg_dump 产物上传到备份桶。
func uploadFile(ctx context.Context, objects *storage.Storage, bucket, key, path string) (int64, string, error) {
	f, err := os.OpenInRoot(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return 0, "", fmt.Errorf("打开备份文件失败: %w", err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			slog.Warn("backup file close failed", slog.String("error", logging.ErrorText(err)), slog.String("path", path))
		}
	}()
	stat, err := f.Stat()
	if err != nil {
		return 0, "", fmt.Errorf("读取备份文件大小失败: %w", err)
	}
	if err := objects.Put(ctx, bucket, key, f, stat.Size(), backupContentType); err != nil {
		return 0, "", err
	}
	ref, err := storage.ObjectRefString(bucket, key)
	if err != nil {
		return 0, "", err
	}
	return stat.Size(), ref, nil
}

// mirrorObjectBuckets 把平台业务对象通过服务端复制归档到备份桶的批次前缀。
func mirrorObjectBuckets(ctx context.Context, objects *storage.Storage, batch string) (int64, []backupManifestBucket, error) {
	buckets := []string{objects.BucketCode(), objects.BucketAttach(), objects.BucketReport()}
	var total int64
	summaries := make([]backupManifestBucket, 0, len(buckets))
	for _, bucket := range buckets {
		summary := backupManifestBucket{SourceBucket: bucket}
		if err := objects.WalkObjects(ctx, bucket, "", func(ctx context.Context, item storage.ObjectInfo) error {
			dstKey, err := backupObjectKey(batch, item.Bucket, item.Key)
			if err != nil {
				return err
			}
			size, err := objects.CopyObject(ctx, item.Bucket, item.Key, objects.BucketBackup(), dstKey)
			if err != nil {
				return err
			}
			total += size
			summary.ObjectCount++
			summary.SizeBytes += size
			if summary.DestPrefix == "" {
				summary.DestPrefix, err = backupObjectPrefix(batch, item.Bucket)
				if err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return 0, nil, err
		}
		if summary.DestPrefix == "" {
			prefix, err := backupObjectPrefix(batch, bucket)
			if err != nil {
				return 0, nil, err
			}
			summary.DestPrefix = prefix
		}
		summaries = append(summaries, summary)
	}
	return total, summaries, nil
}

// backupObjectPrefix 返回某源桶在备份桶中的目标前缀。
func backupObjectPrefix(batch, bucket string) (string, error) {
	return storage.ObjectKey(0, "admin", "backup", batch, "objects", bucket)
}

// backupObjectKey 为源对象生成不会混淆路径边界的备份对象 key。
func backupObjectKey(batch, bucket, key string) (string, error) {
	parts := []string{batch, "objects", bucket}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" {
			return "", storage.ErrObjectRefInvalid
		}
		parts = append(parts, url.PathEscape(seg))
	}
	return storage.ObjectKey(0, "admin", "backup", parts...)
}

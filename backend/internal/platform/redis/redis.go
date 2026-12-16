// Package redis 提供限频、配额和分布式租约使用的 Redis 操作。
package redis

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"chaimir/internal/platform/config"

	goredis "github.com/redis/go-redis/v9"
)

// Client 封装 go-redis 客户端。
type Client struct {
	rdb *goredis.Client
}

var reserveQuotaScript = goredis.NewScript(`
local token = ARGV[1]
if redis.call("SISMEMBER", KEYS[1], token) == 1 then return 1 end
local count = redis.call("SCARD", KEYS[1])
if count >= tonumber(ARGV[2]) then return 0 end
redis.call("SADD", KEYS[1], token)
if count == 0 then redis.call("PEXPIRE", KEYS[1], ARGV[3]) end
return 1
`)

// New 创建 Redis 客户端并用配置化超时 Ping,缓存依赖不可用时启动失败。
func New(ctx context.Context, cfg config.RedisConfig) (*Client, error) {
	if cfg.PingTimeoutSeconds <= 0 {
		return nil, fmt.Errorf("REDIS_PING_TIMEOUT_SECONDS 必须大于 0")
	}
	rdb := goredis.NewClient(&goredis.Options{
		Addr:                  net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)),
		Password:              cfg.Password,
		DB:                    cfg.DB,
		ContextTimeoutEnabled: true,
		ReadTimeout:           3 * time.Second,
		WriteTimeout:          3 * time.Second,
		MinRetryBackoff:       8 * time.Millisecond,
		MaxRetryBackoff:       512 * time.Millisecond,
	})
	pingCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.PingTimeoutSeconds)*time.Second)
	defer cancel()
	if err := rdb.Ping(pingCtx).Err(); err != nil {
		startupErr := fmt.Errorf("redis 连通性检查失败: %w", err)
		if closeErr := rdb.Close(); closeErr != nil {
			return nil, errors.Join(startupErr, fmt.Errorf("关闭 Redis 客户端失败: %w", closeErr))
		}
		return nil, startupErr
	}
	return &Client{rdb: rdb}, nil
}

// Ping 供 HTTP 就绪探针复用同一 Redis 连接检查。
func (c *Client) Ping(ctx context.Context) error {
	if c == nil || c.rdb == nil {
		return fmt.Errorf("redis 客户端未初始化")
	}
	return c.rdb.Ping(ctx).Err()
}

// Close 释放连接。未初始化的客户端无需关闭。
func (c *Client) Close() error {
	if c == nil || c.rdb == nil {
		return nil
	}
	return c.rdb.Close()
}

// SetNX 设置键(不存在才设),用于限频窗口;返回是否设置成功。
func (c *Client) SetNX(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if c == nil || c.rdb == nil {
		return false, fmt.Errorf("redis 客户端未初始化")
	}
	if key == "" || ttl <= 0 {
		return false, fmt.Errorf("redis SetNX 参数非法")
	}
	ok, err := c.rdb.SetNX(ctx, key, 1, ttl).Result()
	if err != nil {
		return false, fmt.Errorf("redis SetNX 失败: %w", err)
	}
	return ok, nil
}

// IncrWithTTL 原子自增计数并在首次设置过期窗口;返回当前计数。
func (c *Client) IncrWithTTL(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	if c == nil || c.rdb == nil {
		return 0, fmt.Errorf("redis 客户端未初始化")
	}
	if key == "" || ttl < time.Millisecond {
		return 0, fmt.Errorf("redis IncrWithTTL 参数非法")
	}
	result, err := c.rdb.IncrEXInt(ctx, key, goredis.IncrEXIntArgs{
		Expiration: &goredis.ExpirationOption{Mode: goredis.PX, Value: ttl.Milliseconds()},
		ENX:        true,
	}).Result()
	if err != nil {
		return 0, fmt.Errorf("redis IncrWithTTL 失败: %w", err)
	}
	if result.AppliedIncrement != 1 {
		return 0, fmt.Errorf("redis IncrWithTTL 未应用计数增量")
	}
	return result.Value, nil
}

// ReserveQuota 原子检查窗口限额；同一占用标识可安全重试。
func (c *Client) ReserveQuota(ctx context.Context, key, token string, limit int, ttl time.Duration) (bool, error) {
	if c == nil || c.rdb == nil {
		return false, fmt.Errorf("redis 客户端未初始化")
	}
	if key == "" || token == "" || limit <= 0 || ttl < time.Millisecond {
		return false, fmt.Errorf("redis 限额占用参数非法")
	}
	n, err := reserveQuotaScript.Run(ctx, c.rdb, []string{key}, token, limit, ttl.Milliseconds()).Int64()
	if err != nil {
		return false, fmt.Errorf("占用 Redis 限额失败: %w", err)
	}
	return n == 1, nil
}

// RefundQuota 仅删除本次占用；窗口过期或占用已退还时无副作用。
func (c *Client) RefundQuota(ctx context.Context, key, token string) error {
	if c == nil || c.rdb == nil {
		return fmt.Errorf("redis 客户端未初始化")
	}
	if key == "" || token == "" {
		return fmt.Errorf("redis 限额退还参数非法")
	}
	if err := c.rdb.SRem(ctx, key, token).Err(); err != nil {
		return fmt.Errorf("退还 Redis 限额失败: %w", err)
	}
	return nil
}

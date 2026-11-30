// 组装通知服务依赖并校验身份。
package notify

import (
	"context"
	"fmt"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/eventbus"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/ws"
	"chaimir/pkg/apperr"
	"chaimir/pkg/snowflake"
)

// Service 承载 M10 通知业务编排。
type Service struct {
	store       Store
	ids         snowflake.Generator
	redis       RateLimiter
	hub         *ws.Hub
	bus         EventBus
	roles       RoleReader
	logins      contracts.RealtimeLoginReader
	contests    contracts.ContestReadService
	experiments contracts.ExperimentProgressReadService
	audit       audit.Writer
	cfg         config.NotifyConfig
}

// RateLimiter 定义 M10 发送窗口使用的原子计数能力。
type RateLimiter interface {
	IncrWithTTL(ctx context.Context, key string, ttl time.Duration) (int64, error)
}

// RoleReader 定义 M10 使用的账号角色只读契约。
type RoleReader interface {
	HasRole(ctx context.Context, accountID int64, role string) (bool, error)
}

// EventBus provides durable notification work and per-replica realtime delivery.
type EventBus interface {
	eventbus.Bus
	eventbus.FanoutBus
}

// ServiceDeps 是 M10 服务装配依赖。
type ServiceDeps struct {
	Store       Store
	IDs         snowflake.Generator
	Redis       RateLimiter
	Hub         *ws.Hub
	EventBus    EventBus
	Roles       RoleReader
	Logins      contracts.RealtimeLoginReader
	Contests    contracts.ContestReadService
	Experiments contracts.ExperimentProgressReadService
	Audit       audit.Writer
	Config      config.NotifyConfig
}

// NewService 构造 M10 服务。
func NewService(deps ServiceDeps) (*Service, error) {
	if deps.Store == nil || deps.IDs == nil || deps.Redis == nil || deps.Hub == nil || deps.EventBus == nil || deps.Roles == nil || deps.Logins == nil || deps.Contests == nil || deps.Experiments == nil || deps.Audit == nil {
		return nil, fmt.Errorf("notify service 依赖不完整")
	}
	if deps.Config.SendRateWindowSeconds <= 0 || deps.Config.SendRateMax <= 0 {
		return nil, fmt.Errorf("notify service 配置不完整")
	}
	return &Service{store: deps.Store, ids: deps.IDs, redis: deps.Redis, hub: deps.Hub, bus: deps.EventBus, roles: deps.Roles, logins: deps.Logins, contests: deps.Contests, experiments: deps.Experiments, audit: deps.Audit, cfg: deps.Config}, nil
}

// currentIdentityAllowPlatform 读取公告发布需要的租户或平台身份。
func currentIdentityAllowPlatform(ctx context.Context) (tenant.Identity, error) {
	id, err := tenant.RequireAuthenticatedAccount(ctx)
	if err != nil {
		return tenant.Identity{}, err
	}
	if !id.IsPlatform && id.TenantID <= 0 {
		return tenant.Identity{}, apperr.ErrUnauthorized
	}
	return id, nil
}

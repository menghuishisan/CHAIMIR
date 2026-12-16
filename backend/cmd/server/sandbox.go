// server sandbox 文件负责装配 M2 沙箱模块及其后台回收任务。
package main

import (
	"context"
	"errors"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/modules/sandbox"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/background"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/eventbus"
	platformk8s "chaimir/internal/platform/k8s"
	platformredis "chaimir/internal/platform/redis"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/ws"
	"chaimir/pkg/snowflake"

	"github.com/gin-gonic/gin"
)

// SandboxModuleDeps 是 M2 装配所需的依赖。
type SandboxModuleDeps struct {
	Router        gin.IRouter
	Database      *db.DB
	IDs           snowflake.Generator
	Config        config.SandboxConfig
	Files         storage.Service
	ScanRequired  bool
	Storage       *storage.Storage
	K8s           *platformk8s.Client
	Redis         *platformredis.Client
	Audit         audit.Writer
	EventBus      eventbus.Bus
	WSHub         *ws.Hub
	Auth          *auth.Manager
	Roles         contracts.AccountRoleReader
	Identity      contracts.TenantModuleChecker
	AuditAccounts contracts.AccountReader
}

// RegisterSandboxModule 构造沙箱 store/service/orchestrator,注册路由与后台回收任务。
func RegisterSandboxModule(addTasks func(...background.Task), deps SandboxModuleDeps) (*sandbox.Service, error) {
	if deps.Redis == nil {
		return nil, errors.New("M2 runtime catalog requires a Redis lease client")
	}
	store := sandbox.NewStore(deps.Database)
	orchestrator := sandbox.NewK8sOrchestrator(deps.K8s, deps.Config)
	svc, err := sandbox.NewService(sandbox.ServiceDeps{
		Store:                store,
		IDs:                  deps.IDs,
		Config:               deps.Config,
		Storage:              deps.Storage,
		MaterialFiles:        deps.Files,
		MaterialScanRequired: deps.ScanRequired,
		Orchestrator:         orchestrator,
		Audit:                deps.Audit,
		AuditAccounts:        deps.AuditAccounts,
		Identity:             deps.Identity,
		EventBus:             deps.EventBus,
		Sessions:             deps.WSHub,
	})
	if err != nil {
		return nil, err
	}
	if err := sandbox.RegisterRoutes(deps.Router, svc, deps.Auth, deps.Roles, deps.WSHub); err != nil {
		return nil, err
	}
	if err := sandbox.RegisterEventSubscriptions(deps.EventBus, svc); err != nil {
		return nil, err
	}
	addTasks(
		background.Task{
			Name:     "sandbox.runtime_catalog",
			Interval: time.Duration(deps.Config.RecyclePollIntervalSeconds) * time.Second,
			Run: func(ctx context.Context) error {
				err := deps.Redis.WithLease(ctx, "sandbox.runtime_catalog", 30*time.Second, svc.ReconcileRuntimeCatalogOnce)
				if errors.Is(err, platformredis.ErrLeaseHeld) {
					return nil
				}
				return err
			},
		},
		background.Task{
			Name:     "sandbox.recycle",
			Interval: time.Duration(deps.Config.RecyclePollIntervalSeconds) * time.Second,
			Run:      svc.RunRecycleOnce,
		},
		background.Task{
			Name:     "sandbox.recycle_outbox",
			Interval: time.Duration(deps.Config.LifecycleOutboxPollMs) * time.Millisecond,
			Run:      svc.RunSandboxLifecycleOutboxOnce,
		},
	)
	return svc, nil
}

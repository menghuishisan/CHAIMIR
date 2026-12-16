// server sim 文件负责装配 M4 仿真可视化引擎模块。
package main

import (
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/modules/sim"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/background"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/eventbus"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/ws"
	"chaimir/pkg/snowflake"

	"github.com/gin-gonic/gin"
)

// SimModuleDeps 是 M4 装配所需的依赖。
type SimModuleDeps struct {
	Router          gin.IRouter
	Database        *db.DB
	IDs             snowflake.Generator
	Upload          config.UploadConfig
	FileService     storage.Service
	SimBackend      config.SimBackendConfig
	Storage         *storage.Storage
	Audit           audit.Writer
	WSHub           *ws.Hub
	EventBus        eventbus.Bus
	Auth            *auth.Manager
	Roles           contracts.AccountRoleReader
	Identity        contracts.SimulationIdentity
	AuditAccounts   contracts.AccountReader
	BackendAdapters sim.BackendRegistry
}

// RegisterSimModule 装配仿真服务、路由、订阅与隔离预览任务声明。
func RegisterSimModule(addTasks func(...background.Task), deps SimModuleDeps) (*sim.Service, error) {
	store := sim.NewStore(deps.Database)
	svc, err := sim.NewService(sim.ServiceDeps{
		Store:           store,
		IDs:             deps.IDs,
		Upload:          deps.Upload,
		Storage:         deps.Storage,
		FileService:     deps.FileService,
		Audit:           deps.Audit,
		AuditAccounts:   deps.AuditAccounts,
		Identity:        deps.Identity,
		RetainSessions:  deps.WSHub.RetainScopeSessions,
		EventBus:        deps.EventBus,
		BackendAdapters: deps.BackendAdapters,
		SimBackend:      deps.SimBackend,
	})
	if err != nil {
		return nil, err
	}
	if err := sim.RegisterRoutes(deps.Router, svc, deps.Auth, deps.Roles, deps.WSHub); err != nil {
		return nil, err
	}
	if err := sim.RegisterEventSubscriptions(svc); err != nil {
		return nil, err
	}
	// 隔离预览产生扩展包上架所需的确定性检查和 Worker 预览。
	addTasks(
		background.Task{
			Name:     "sim.package_preview",
			Interval: time.Duration(deps.SimBackend.PreviewPollIntervalSeconds) * time.Second,
			Run:      svc.RunPackagePreviewOnce,
		},
	)
	return svc, nil
}

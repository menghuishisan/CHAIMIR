// server judge 文件负责装配 M3 评测引擎模块及其后台队列任务。
package main

import (
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/modules/judge"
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

// JudgeModuleDeps 是 M3 装配所需的依赖。
type JudgeModuleDeps struct {
	Router              gin.IRouter
	Database            *db.DB
	IDs                 snowflake.Generator
	Config              config.JudgeConfig
	AuthCfg             config.AuthConfig
	Storage             *storage.Storage
	Sandbox             contracts.JudgeSandboxService
	SandboxCompositions contracts.SandboxCompositionLookup
	Content             contracts.ContentJudgeReadService
	Audit               audit.Writer
	EventBus            eventbus.Bus
	WSHub               *ws.Hub
	Auth                *auth.Manager
	Roles               contracts.AccountRoleReader
	Identity            contracts.JudgeIdentity
	AuditAccounts       contracts.AccountReader
}

// RegisterJudgeModule 装配评测服务、路由、订阅与周期任务声明。
func RegisterJudgeModule(addTasks func(...background.Task), deps JudgeModuleDeps) (*judge.Service, error) {
	store := judge.NewStore(deps.Database, deps.SandboxCompositions)
	svc, err := judge.NewService(judge.ServiceDeps{
		Store:         store,
		IDs:           deps.IDs,
		Config:        deps.Config,
		Auth:          deps.AuthCfg,
		Storage:       deps.Storage,
		Sandbox:       deps.Sandbox,
		Content:       deps.Content,
		Audit:         deps.Audit,
		AuditAccounts: deps.AuditAccounts,
		Identity:      deps.Identity,
		EventBus:      deps.EventBus,
	})
	if err != nil {
		return nil, err
	}
	if err := judge.RegisterRoutes(deps.Router, svc, deps.Auth, deps.Roles, deps.WSHub); err != nil {
		return nil, err
	}
	if err := judge.RegisterEventSubscriptions(deps.EventBus, svc); err != nil {
		return nil, err
	}
	addTasks(
		background.Task{
			Name:     "judge.worker",
			Interval: time.Duration(deps.Config.QueuePollIntervalMs) * time.Millisecond,
			Run:      svc.RunWorkerOnce,
		},
		background.Task{
			Name: "judge.catalog", Interval: time.Duration(deps.Config.CatalogReconcileIntervalMs) * time.Millisecond,
			Run: svc.ReconcileJudgerCatalogOnce,
		},
	)
	return svc, nil
}

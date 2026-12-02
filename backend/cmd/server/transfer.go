// server transfer 文件负责装配统一导入导出中心基础层路由和服务。
package main

import (
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/transfer"
	"chaimir/pkg/snowflake"

	"github.com/gin-gonic/gin"
)

// TransferDeps 汇总组合根装配统一导入导出中心需要的基础设施。
type TransferDeps struct {
	Router         gin.IRouter
	Database       *db.DB
	IDs            snowflake.Generator
	Config         config.TransferConfig
	FileService    storage.Service
	Storage        *storage.Storage
	CleanupTimeout time.Duration
	Auth           *auth.Manager
	Roles          contracts.IdentityService
}

// RegisterTransfer 构造统一导入导出中心 store/service 并注册 HTTP 路由。
func RegisterTransfer(deps TransferDeps) (*transfer.Service, error) {
	store, err := transfer.NewStore(deps.Database)
	if err != nil {
		return nil, err
	}
	svc, err := transfer.NewService(transfer.ServiceDeps{
		Store:          store,
		IDs:            deps.IDs,
		Files:          deps.FileService,
		Storage:        deps.Storage,
		CleanupTimeout: deps.CleanupTimeout,
		Manager: transfer.Manager{
			Config: transfer.Config{
				MaxAttempts:   deps.Config.TaskMaxAttempts,
				RetryDelay:    time.Duration(deps.Config.TaskRetryDelayMs) * time.Millisecond,
				LeaseDuration: time.Duration(deps.Config.TaskLeaseDurationMs) * time.Millisecond,
			},
		},
	})
	if err != nil {
		return nil, err
	}
	if err := transfer.RegisterRoutes(deps.Router, svc, deps.Auth, deps.Roles); err != nil {
		return nil, err
	}
	return svc, nil
}

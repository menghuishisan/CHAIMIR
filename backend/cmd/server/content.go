// server content 文件负责装配 M5 题库与模板中心模块。
package main

import (
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/modules/content"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/upload"
	"chaimir/pkg/snowflake"

	"github.com/gin-gonic/gin"
)

// ContentModuleDeps 汇总组合根装配 M5 需要的基础设施和跨模块契约。
type ContentModuleDeps struct {
	Router           gin.IRouter
	Database         *db.DB
	IDs              snowflake.Generator
	SandboxMaterials contracts.SandboxPublicMaterialService
	Upload           config.UploadConfig
	FileService      storage.Service
	Storage          *storage.Storage
	Audit            audit.Writer
	Auth             *auth.Manager
	Roles            interface {
		contracts.AccountRoleReader
		contracts.AccountReader
	}
}

// RegisterContentModule 构造题库 store/service 并注册 HTTP 路由。
func RegisterContentModule(deps ContentModuleDeps) (*content.Service, error) {
	store := content.NewStore(deps.Database)
	svc, err := content.NewService(content.ServiceDeps{
		CleanupTimeout:            time.Duration(deps.Upload.CleanupTimeoutSeconds) * time.Second,
		Store:                     store,
		IDs:                       deps.IDs,
		Audit:                     deps.Audit,
		Accounts:                  deps.Roles,
		Storage:                   deps.Storage,
		FileService:               deps.FileService,
		SandboxMaterials:          deps.SandboxMaterials,
		ContentAttachmentMaxBytes: deps.Upload.ContentAttachmentMaxBytes,
		AttachmentScanPolicy:      upload.ScanPolicy{Required: deps.Upload.VirusScanRequired},
	})
	if err != nil {
		return nil, err
	}
	if err := content.RegisterRoutes(deps.Router, svc, deps.Auth, deps.Roles); err != nil {
		return nil, err
	}
	return svc, nil
}

package transfer

import (
	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/httpx"

	"github.com/gin-gonic/gin"
)

// RegisterRoutes 注册统一导入导出中心 HTTP API。
func RegisterRoutes(r gin.IRouter, svc *Service, authn *auth.Manager, roles contracts.AccountRoleReader) error {
	if r == nil || svc == nil || authn == nil || roles == nil {
		return apperr.ErrHTTPServiceMissing
	}
	api := transferAPI{svc: svc}
	g := r.Group("/api/v1/transfer", authn.Middleware(), auth.RequirePlatformOrAnyRole(roles, contracts.RoleStudent, contracts.RoleTeacher, contracts.RoleSchoolAdmin))
	g.GET("/tasks", api.listTasks)
	g.GET("/tasks/:id", api.getTask)
	g.POST("/tasks/:id/download-grant", api.downloadGrant)
	return nil
}

type transferAPI struct {
	svc *Service
}

func (a transferAPI) listTasks(c *gin.Context) {
	page, size, ok := httpx.Page(c)
	if !ok {
		return
	}
	tasks, total, err := a.svc.listTasks(c.Request.Context(), Status(c.Query("status")), page, size)
	httpx.WritePage(c, tasks, total, page, size, err)
}

func (a transferAPI) getTask(c *gin.Context) {
	taskID, ok := httpx.PathID(c, "id")
	if !ok {
		return
	}
	task, _, err := a.svc.accessibleTask(c.Request.Context(), taskID)
	httpx.Write(c, task.dto(), err)
}

func (a transferAPI) downloadGrant(c *gin.Context) {
	taskID, ok := httpx.PathID(c, "id")
	if !ok {
		return
	}
	out, err := a.svc.downloadGrant(c.Request.Context(), taskID)
	httpx.Write(c, out, err)
}

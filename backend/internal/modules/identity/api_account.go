// identity api_account 文件承接学校管理员账号管理和账号导入 HTTP 请求。
package identity

import (
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/httpx"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/response"

	"github.com/gin-gonic/gin"
)

// accountAPI 封装账号管理 HTTP handler 依赖。
type accountAPI struct {
	svc *Service
}

// registerAccountRoutes 注册账号管理和导入路由。
func registerAccountRoutes(r gin.IRouter, svc *Service, authn *auth.Manager) {
	api := accountAPI{svc: svc}
	g := r.Group("/accounts", authn.Middleware(), auth.RequireTenantAnyRole(svc, contracts.RoleSchoolAdmin))
	api.register(g)
}

// register 绑定账号管理资源路由到具名 handler。
func (a accountAPI) register(g gin.IRouter) {
	g.GET("", a.listAccounts)
	g.GET("/:id", a.getAccount)
	g.POST("", a.createAccount)
	g.PATCH("/:id", a.updateAccount)
	g.POST("/:id/disable", a.disableAccount)
	g.POST("/:id/enable", a.enableAccount)
	g.POST("/:id/archive", a.archiveAccount)
	g.POST("/:id/restore", a.restoreAccount)
	g.POST("/:id/cancel", a.cancelAccount)
	g.POST("/:id/force-logout", a.forceLogout)
	g.POST("/:id/reset-password", a.resetPassword)
	g.POST("/:id/grant-admin", a.grantAdmin)
	g.POST("/:id/revoke-admin", a.revokeAdmin)
	g.POST("/batch/disable", a.batchDisable)
	g.POST("/batch/restore", a.batchRestore)
	g.POST("/import/preview", a.importPreview)
	g.POST("/import/commit", a.importCommit)
	g.GET("/import/template", a.importTemplate)
	g.GET("/import/batches", a.importBatches)
}

// listAccounts 绑定账号列表查询参数并委托 service 分页读取。
func (a accountAPI) listAccounts(c *gin.Context) {
	query, ok := bindAccountQuery(c)
	if !ok {
		return
	}
	list, total, page, size, facets, err := a.svc.ListAccountsByAdmin(c.Request.Context(), query)
	httpx.WritePageWithFacets(c, list, total, page, size, facets, err)
}

// getAccount 读取本校单个账号。
func (a accountAPI) getAccount(c *gin.Context) {
	id, ok := httpx.PathID(c, "id")
	if !ok {
		return
	}
	out, err := a.svc.GetAccountByAdmin(c.Request.Context(), id)
	httpx.Write(c, out, err)
}

// createAccount 绑定单个账号创建请求。
func (a accountAPI) createAccount(c *gin.Context) {
	var req CreateAccountRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	dto, activation, err := a.svc.CreateAccountByAdmin(c.Request.Context(), req)
	if err != nil {
		response.Fail(c, err)
		return
	}
	httpx.Write(c, AccountCreateResponse{Account: dto, ActivationCode: activation}, nil)
}

// updateAccount 绑定账号可编辑字段更新请求。
func (a accountAPI) updateAccount(c *gin.Context) {
	id, ok := httpx.PathID(c, "id")
	if !ok {
		return
	}
	var req UpdateAccountRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	out, err := a.svc.UpdateAccountByAdmin(c.Request.Context(), id, req)
	httpx.Write(c, out, err)
}

// disableAccount 停用账号并吊销会话。
func (a accountAPI) disableAccount(c *gin.Context) {
	a.updateStatus(c, AccountStatusDisabled)
}

// enableAccount 启用账号。
func (a accountAPI) enableAccount(c *gin.Context) {
	a.updateStatus(c, AccountStatusActive)
}

// archiveAccount 归档账号并吊销会话。
func (a accountAPI) archiveAccount(c *gin.Context) {
	a.updateStatus(c, AccountStatusArchived)
}

// restoreAccount 恢复归档账号为正常状态。
func (a accountAPI) restoreAccount(c *gin.Context) {
	a.updateStatus(c, AccountStatusActive)
}

// cancelAccount 注销账号并写软删除标记。
func (a accountAPI) cancelAccount(c *gin.Context) {
	a.updateStatus(c, AccountStatusCancelled)
}

// updateStatus 统一绑定单账号状态流转请求。
func (a accountAPI) updateStatus(c *gin.Context, status int16) {
	id, ok := httpx.PathID(c, "id")
	if !ok {
		return
	}
	httpx.Write(c, struct{}{}, a.svc.UpdateAccountStatusByAdmin(c.Request.Context(), id, status))
}

// forceLogout 强制吊销指定账号所有会话。
func (a accountAPI) forceLogout(c *gin.Context) {
	id, ok := httpx.PathID(c, "id")
	if !ok {
		return
	}
	httpx.Write(c, struct{}{}, a.svc.ForceLogoutAccountByAdmin(c.Request.Context(), id))
}

// resetPassword 绑定管理员重置密码请求。
func (a accountAPI) resetPassword(c *gin.Context) {
	id, ok := httpx.PathID(c, "id")
	if !ok {
		return
	}
	var req AdminResetPasswordRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	httpx.Write(c, struct{}{}, a.svc.ResetAccountPasswordByAdmin(c.Request.Context(), id, req))
}

// grantAdmin 授予教师学校管理员角色。
func (a accountAPI) grantAdmin(c *gin.Context) {
	id, ok := httpx.PathID(c, "id")
	if !ok {
		return
	}
	httpx.Write(c, struct{}{}, a.svc.GrantSchoolAdmin(c.Request.Context(), id))
}

// revokeAdmin 撤销学校管理员角色。
func (a accountAPI) revokeAdmin(c *gin.Context) {
	id, ok := httpx.PathID(c, "id")
	if !ok {
		return
	}
	httpx.Write(c, struct{}{}, a.svc.RevokeSchoolAdmin(c.Request.Context(), id))
}

// batchDisable 批量停用账号。
func (a accountAPI) batchDisable(c *gin.Context) {
	a.batchStatus(c, AccountStatusDisabled)
}

// batchRestore 批量恢复账号。
func (a accountAPI) batchRestore(c *gin.Context) {
	a.batchStatus(c, AccountStatusActive)
}

// batchStatus 绑定批量账号状态流转请求。
func (a accountAPI) batchStatus(c *gin.Context, status int16) {
	var req BatchAccountIDsRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	httpx.Write(c, struct{}{}, a.svc.BatchUpdateAccountStatusByAdmin(c.Request.Context(), req, status))
}

// importPreview 绑定账号导入预览请求。
func (a accountAPI) importPreview(c *gin.Context) {
	targetType, ok := parseImportTarget(c.PostForm("type"))
	if !ok {
		response.Fail(c, apperr.ErrIdentityImportTypeInvalid)
		return
	}
	file, ok := httpx.BindFile(c, a.svc.uploadCfg.ImportMaxBytes, httpx.FileErrors{Invalid: apperr.ErrIdentityImportContentInvalid, TooLarge: apperr.ErrIdentityImportFileTooLarge})
	if !ok {
		return
	}
	out, err := a.svc.PreviewAccountImport(c.Request.Context(), targetType, file)
	httpx.Write(c, out, err)
}

// importTemplate 绑定模板类型和格式查询参数并返回下载文件。
func (a accountAPI) importTemplate(c *gin.Context) {
	targetType, ok := parseImportTarget(c.Query("type"))
	if !ok {
		response.Fail(c, apperr.ErrIdentityImportTypeInvalid)
		return
	}
	writeImportTemplate(c, targetType)
}

// importCommit 绑定账号导入提交请求。
func (a accountAPI) importCommit(c *gin.Context) {
	var req ImportCommitRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	out, err := a.svc.CommitAccountImport(c.Request.Context(), req)
	httpx.Write(c, out, err)
}

// importBatches 读取账号导入批次历史。
func (a accountAPI) importBatches(c *gin.Context) {
	out, err := a.svc.ListImportBatchesByAdmin(c.Request.Context())
	httpx.Write(c, out, err)
}

// bindAccountQuery 解析账号列表过滤和分页查询参数。
func bindAccountQuery(c *gin.Context) (AccountQuery, bool) {
	query := AccountQuery{}
	status, ok := httpx.QueryInt16(c, "status", AccountStatusArchived)
	if !ok {
		return AccountQuery{}, false
	}
	query.Status = status
	baseIdentity, ok := httpx.QueryInt16(c, "role", BaseIdentityTeacher)
	if !ok {
		return AccountQuery{}, false
	}
	query.BaseIdentity = baseIdentity
	classID, ok := httpx.QueryID(c, "class_id", false)
	if !ok {
		return AccountQuery{}, false
	}
	query.ClassID = classID
	page, size, ok := httpx.Page(c)
	if !ok {
		return AccountQuery{}, false
	}
	query.Page, query.Size = pagex.Int32(page, size)
	query.Keyword = c.Query("keyword")
	return query, true
}

// parseImportTarget 解析文档定义的 student/teacher 导入类型,不接受前端传数值角色。
func parseImportTarget(raw string) (int16, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "teacher":
		return ImportTargetTeacher, true
	case "student":
		return ImportTargetStudent, true
	default:
		return 0, false
	}
}

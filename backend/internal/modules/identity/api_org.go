// identity api_org 文件承接组织架构 CRUD、班级归档和升级 HTTP 请求。
package identity

import (
	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/httpx"

	"github.com/gin-gonic/gin"
)

// orgAPI 封装组织架构 HTTP handler 依赖。
type orgAPI struct {
	svc *Service
}

// registerOrgRoutes 注册学校管理员组织架构维护路由。
func registerOrgRoutes(r gin.IRouter, svc *Service, authn *auth.Manager) {
	api := orgAPI{svc: svc}
	read := r.Group("/org", authn.Middleware(), auth.RequireTenantAnyRole(svc, contracts.RoleTeacher, contracts.RoleSchoolAdmin))
	write := r.Group("/org", authn.Middleware(), auth.RequireTenantAnyRole(svc, contracts.RoleSchoolAdmin))
	api.registerRead(read)
	api.registerWrite(write)
}

// registerRead 注册教师与学校管理员共用的组织只读接口。
func (a orgAPI) registerRead(g gin.IRouter) {
	g.GET("/departments", a.listDepartments)
	g.GET("/majors", a.listMajors)
	g.GET("/classes", a.listClasses)
	g.GET("/classes/:id/students", a.listClassStudents)
}

// registerWrite 注册学校管理员组织写入、导入和批量状态接口。
func (a orgAPI) registerWrite(g gin.IRouter) {
	g.POST("/departments", a.createDepartment)
	g.PATCH("/departments/:id", a.updateDepartment)
	g.DELETE("/departments/:id", a.deleteDepartment)
	g.POST("/majors", a.createMajor)
	g.PATCH("/majors/:id", a.updateMajor)
	g.DELETE("/majors/:id", a.deleteMajor)
	g.POST("/classes", a.createClass)
	g.PATCH("/classes/:id", a.updateClass)
	g.DELETE("/classes/:id", a.deleteClass)
	g.POST("/import/preview", a.importOrgPreview)
	g.POST("/import/commit", a.importOrgCommit)
	g.GET("/import/template", a.importOrgTemplate)
	g.POST("/classes/archive", a.archiveClasses)
	g.POST("/classes/promote", a.promoteClasses)
}

// listDepartments 返回当前租户院系列表。
func (a orgAPI) listDepartments(c *gin.Context) {
	out, err := a.svc.ListDepartmentsForViewer(c.Request.Context())
	httpx.Write(c, out, err)
}

// createDepartment 绑定创建院系请求。
func (a orgAPI) createDepartment(c *gin.Context) {
	var req DepartmentRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	out, err := a.svc.CreateDepartmentByAdmin(c.Request.Context(), req)
	httpx.Write(c, out, err)
}

// updateDepartment 绑定更新院系请求。
func (a orgAPI) updateDepartment(c *gin.Context) {
	id, ok := httpx.PathID(c, "id")
	if !ok {
		return
	}
	var req DepartmentRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	out, err := a.svc.UpdateDepartmentByAdmin(c.Request.Context(), id, req)
	httpx.Write(c, out, err)
}

// deleteDepartment 绑定删除院系请求。
func (a orgAPI) deleteDepartment(c *gin.Context) {
	id, ok := httpx.PathID(c, "id")
	if !ok {
		return
	}
	httpx.Write(c, struct{}{}, a.svc.DeleteDepartmentByAdmin(c.Request.Context(), id))
}

// listMajors 返回专业列表,支持 department_id 查询过滤。
func (a orgAPI) listMajors(c *gin.Context) {
	departmentID, ok := httpx.QueryID(c, "department_id", false)
	if !ok {
		return
	}
	out, err := a.svc.ListMajorsForViewer(c.Request.Context(), departmentID)
	httpx.Write(c, out, err)
}

// createMajor 绑定创建专业请求。
func (a orgAPI) createMajor(c *gin.Context) {
	var req MajorRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	out, err := a.svc.CreateMajorByAdmin(c.Request.Context(), req)
	httpx.Write(c, out, err)
}

// updateMajor 绑定更新专业请求。
func (a orgAPI) updateMajor(c *gin.Context) {
	id, ok := httpx.PathID(c, "id")
	if !ok {
		return
	}
	var req MajorRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	out, err := a.svc.UpdateMajorByAdmin(c.Request.Context(), id, req)
	httpx.Write(c, out, err)
}

// deleteMajor 绑定删除专业请求。
func (a orgAPI) deleteMajor(c *gin.Context) {
	id, ok := httpx.PathID(c, "id")
	if !ok {
		return
	}
	httpx.Write(c, struct{}{}, a.svc.DeleteMajorByAdmin(c.Request.Context(), id))
}

// listClasses 返回班级列表,支持 major_id 查询过滤。
func (a orgAPI) listClasses(c *gin.Context) {
	majorID, ok := httpx.QueryID(c, "major_id", false)
	if !ok {
		return
	}
	out, err := a.svc.ListClassesForViewer(c.Request.Context(), majorID)
	httpx.Write(c, out, err)
}

// listClassStudents 返回指定班级的在校学生名录,供教师挑选学生(只出编号、姓名与学号)。
func (a orgAPI) listClassStudents(c *gin.Context) {
	classID, ok := httpx.PathID(c, "id")
	if !ok {
		return
	}
	page, size, ok := httpx.Page(c)
	if !ok {
		return
	}
	out, total, p, s, err := a.svc.ListClassStudentsForViewer(c.Request.Context(), classID, page, size)
	httpx.WritePage(c, out, total, p, s, err)
}

// createClass 绑定创建班级请求。
func (a orgAPI) createClass(c *gin.Context) {
	var req ClassRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	out, err := a.svc.CreateClassByAdmin(c.Request.Context(), req)
	httpx.Write(c, out, err)
}

// updateClass 绑定更新班级请求。
func (a orgAPI) updateClass(c *gin.Context) {
	id, ok := httpx.PathID(c, "id")
	if !ok {
		return
	}
	var req ClassRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	out, err := a.svc.UpdateClassByAdmin(c.Request.Context(), id, req)
	httpx.Write(c, out, err)
}

// deleteClass 绑定删除班级请求。
func (a orgAPI) deleteClass(c *gin.Context) {
	id, ok := httpx.PathID(c, "id")
	if !ok {
		return
	}
	httpx.Write(c, struct{}{}, a.svc.DeleteClassByAdmin(c.Request.Context(), id))
}

// importOrgPreview 绑定组织架构导入预览 multipart 请求。
func (a orgAPI) importOrgPreview(c *gin.Context) {
	file, ok := httpx.BindFile(c, a.svc.uploadCfg.ImportMaxBytes, httpx.FileErrors{Invalid: apperr.ErrIdentityImportContentInvalid, TooLarge: apperr.ErrIdentityImportFileTooLarge})
	if !ok {
		return
	}
	out, err := a.svc.PreviewOrgImportByAdmin(c.Request.Context(), file)
	httpx.Write(c, out, err)
}

// importOrgCommit 绑定组织架构导入提交请求。
func (a orgAPI) importOrgCommit(c *gin.Context) {
	var req ImportCommitRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	out, err := a.svc.CommitOrgImportByAdmin(c.Request.Context(), req)
	httpx.Write(c, out, err)
}

// importOrgTemplate 绑定组织架构导入模板下载请求。
func (a orgAPI) importOrgTemplate(c *gin.Context) {
	writeImportTemplate(c, ImportTargetOrg)
}

// archiveClasses 绑定按入学年份归档班级请求。
func (a orgAPI) archiveClasses(c *gin.Context) {
	var req ArchiveClassesRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	httpx.Write(c, struct{}{}, a.svc.ArchiveClassesByAdmin(c.Request.Context(), req))
}

// promoteClasses 绑定班级批量升级请求。
func (a orgAPI) promoteClasses(c *gin.Context) {
	var req PromoteClassesRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	httpx.Write(c, struct{}{}, a.svc.PromoteClassesByAdmin(c.Request.Context(), req))
}

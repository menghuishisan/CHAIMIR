package storage

import (
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/httpx"
	"chaimir/internal/platform/response"
	"chaimir/pkg/logging"

	"github.com/gin-gonic/gin"
)

type downloadAPI struct{ service *DownloadService }

// DownloadCookiePath 是统一文件服务入口的 Cookie 作用域。
// 签发 mode=stream 授权的业务接口按它写路径受限 Cookie,浏览器直连播放时凭它通过鉴权;
// 路径写在这里而不是各业务模块,避免作用域与真实路由漂移。
const DownloadCookiePath = "/api/v1/storage"

// RegisterDownloadRoutes 注册统一下载入口,业务模块不得再注册私有对象下载路由。
func RegisterDownloadRoutes(r gin.IRouter, downloads *DownloadService, authn *auth.Manager) error {
	if r == nil {
		return apperr.ErrHTTPRouterMissing
	}
	if downloads == nil {
		return apperr.ErrHTTPServiceMissing
	}
	if authn == nil {
		return apperr.ErrHTTPAuthMissing
	}
	api := downloadAPI{downloads}
	// 本入口接受 Bearer 头或路径受限 Cookie:`<video src>` 这类由浏览器自身发起的请求
	// 发不出 Authorization 头,而 query 的 `token` 参数位已被投放授权占用,不能同名两义
	// (见 docs/总-API接口总览.md §统一文件服务「鉴权载体」)。
	r.Group(DownloadCookiePath, authn.FileAccessMiddleware()).GET("/download", api.download)
	return nil
}

func (a downloadAPI) download(c *gin.Context) {
	ctx := c.Request.Context()
	file, err := a.service.open(ctx, c.Query("token"))
	if err != nil {
		response.Fail(c, err)
		return
	}
	defer logging.CloseContext(ctx, "close downloaded object", file.reader)
	if file.inline {
		httpx.WriteInline(c, file.name, file.contentType, file.reader)
		return
	}
	httpx.WriteAttachment(c, file.name, file.contentType, file.size, file.reader)
}

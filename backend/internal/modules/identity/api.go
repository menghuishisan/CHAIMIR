// identity api 文件负责注册 HTTP 路由、绑定请求参数、组合鉴权中间件并调用 service。
package identity

import (
	"time"

	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/httpx"

	"github.com/gin-gonic/gin"
)

// RegisterRoutes 注册 identity 模块 HTTP API。
func RegisterRoutes(r gin.IRouter, svc *Service, authn *auth.Manager, count httpx.RateCounter) error {
	if r == nil || svc == nil || authn == nil || count == nil {
		return apperr.ErrIdentityRouteDependencyMissing
	}
	api := r.Group("/api/v1")
	limit := func(prefix string) gin.HandlerFunc {
		return httpx.RateLimitMiddleware(count, prefix, svc.cfg.AuthRateMax, time.Duration(svc.cfg.AuthRateWindowSeconds)*time.Second)
	}
	registerAuthRoutes(api, svc, authn, limit("identity:auth-rate"), limit("identity:sso-rate"))
	// 私有化部署没有平台层,直接不注册 /platform 路由,避免仅靠 handler 内部返回错误。
	if svc.deploy.IsSaaS() {
		applications := httpx.RateLimitMiddleware(count, "identity:application-rate", svc.cfg.ApplicationRateMax, time.Duration(svc.cfg.ApplicationRateWindowSeconds)*time.Second)
		registerPlatformRoutes(api, svc, authn, applications)
	}
	registerTenantRoutes(api, svc, authn, limit("identity:brand-rate"))
	registerOrgRoutes(api, svc, authn)
	registerAccountRoutes(api, svc, authn)
	registerImportPreviewRoutes(api, svc, authn)
	registerMeRoutes(api, svc, authn)
	return nil
}

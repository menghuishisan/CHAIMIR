// Package httpx 提供 HTTP 参数绑定、响应和代理辅助。
package httpx

import (
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/pagex"
	platformredis "chaimir/internal/platform/redis"
	"chaimir/internal/platform/response"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/apperr"
	"chaimir/pkg/jsonvalue"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// DrainingHandler 跟踪已受理的 HTTP 处理器，关闭连接后仍等待业务收尾。
type DrainingHandler struct {
	next     http.Handler
	mu       sync.Mutex
	stopping bool
	requests sync.WaitGroup
}

// NewDrainingHandler 包装已装配的 handler，保留原生请求与响应接口。
func NewDrainingHandler(next http.Handler) *DrainingHandler {
	return &DrainingHandler{next: next}
}

// ServeHTTP 登记已受理请求，Drain 开始后的迟到请求返回 503。
func (h *DrainingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	if h.stopping {
		h.mu.Unlock()
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return
	}
	h.requests.Add(1)
	h.mu.Unlock()
	defer h.requests.Done()
	h.next.ServeHTTP(w, r)
}

// Drain 停止登记并等待全部处理器及收尾；调用方须先关闭 HTTP 和 WebSocket 连接。
func (h *DrainingHandler) Drain() {
	h.mu.Lock()
	h.stopping = true
	h.mu.Unlock()
	h.requests.Wait()
}

// AuditContextMiddleware 记录客户端 IP，供审计条目使用。
func AuditContextMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := audit.WithRequestIP(c.Request.Context(), c.ClientIP())
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

// RequestBodyLimitMiddleware 在解析前限制请求体，避免 JSON 绑定和 multipart 解析无界占用内存或临时磁盘。
// multipart 使用平台已声明的最大业务额度，具体路由仍以自身文件限额做更严格校验。
func RequestBodyLimitMiddleware(maxJSONBytes, maxMultipartBytes int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		contentType := strings.ToLower(c.GetHeader("Content-Type"))
		limit := maxJSONBytes
		if strings.HasPrefix(contentType, "multipart/") {
			limit = maxMultipartBytes
		}
		if limit > 0 && c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		}
		c.Next()
	}
}

// RateLimitMiddleware 使用 Redis 原子计数对匿名或高成本入口执行来源限流。
// Redis 不可用时拒绝请求，避免安全控制在依赖故障时静默失效。
func RateLimitMiddleware(counter *platformredis.Client, keyPrefix string, max int, window time.Duration) gin.HandlerFunc {
	return func(c *gin.Context) {
		if counter == nil || max <= 0 || window <= 0 {
			response.Fail(c, apperr.ErrInternal.WithCause(fmt.Errorf("限流依赖或配置非法")))
			c.Abort()
			return
		}
		key := strings.Join([]string{strings.TrimSpace(keyPrefix), c.FullPath(), c.ClientIP()}, ":")
		count, err := counter.IncrWithTTL(c.Request.Context(), key, window)
		if err != nil {
			response.Fail(c, apperr.ErrInternal.WithCause(err))
			c.Abort()
			return
		}
		if count > int64(max) {
			response.Fail(c, apperr.ErrRateLimited)
			c.Abort()
			return
		}
		c.Next()
	}
}

// BindJSON 绑定请求体，失败时写出统一的参数错误响应。
func BindJSON(c *gin.Context, dst any) bool {
	return BindJSONWithError(c, dst, nil)
}

// BindJSONWithError 严格解析单个 JSON 请求并执行字段校验，失败时使用指定的业务错误模板。
func BindJSONWithError(c *gin.Context, dst any, bindErr *apperr.Error) bool {
	if c.Request.Body == nil {
		return failJSONBinding(c, bindErr, io.EOF)
	}
	if err := jsonvalue.DecodeRead(c.Request.Body, dst); err != nil {
		return failJSONBinding(c, bindErr, err)
	}
	if err := binding.Validator.ValidateStruct(dst); err != nil {
		return failJSONBinding(c, bindErr, err)
	}
	return true
}

func failJSONBinding(c *gin.Context, bindErr *apperr.Error, err error) bool {
	if bindErr == nil {
		bindErr = apperr.ErrRequestBodyInvalid
	}
	response.Fail(c, bindErr.WithCause(err))
	return false
}

// Write 把 service 返回值转换成统一 HTTP 响应,让 API 文件不重复写成功/失败分支。
func Write(c *gin.Context, data any, err error) {
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, data)
}

// WritePage 把分页 service 返回值转换成统一响应,分页结构由 internal/platform/response 单一维护。
func WritePage(c *gin.Context, list any, total int64, page, size int, err error) {
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OKPage(c, list, total, page, size)
}

// WritePageWithFacets 写出带聚合分组计数的统一分页响应。
func WritePageWithFacets(c *gin.Context, list any, total int64, page, size int, facets map[string]map[string]int64, err error) {
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OKPageWithFacets(c, list, total, page, size, facets)
}

// WriteAttachment 统一输出小型附件内容,避免各模块手写不安全的 Content-Disposition。
func WriteAttachment(c *gin.Context, fileName, contentType string, data []byte) {
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": SafeAttachmentName(fileName)}))
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, contentType, data)
}

// WriteAttachmentStream 统一输出对象存储文件流,复用安全文件名与防嗅探响应头。
func WriteAttachmentStream(c *gin.Context, fileName, contentType string, size int64, reader io.Reader) {
	if strings.TrimSpace(contentType) == "" {
		contentType = "application/octet-stream"
	}
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": SafeAttachmentName(fileName)}))
	c.Header("X-Content-Type-Options", "nosniff")
	c.DataFromReader(http.StatusOK, size, contentType, reader, nil)
}

// PrefixReverseProxyConfig 描述挂在平台代理前缀下的内部 Web 服务。
type PrefixReverseProxyConfig struct {
	Target         *url.URL
	ProxyPath      string
	ExternalPrefix string
	ErrorHandler   func(http.ResponseWriter, *http.Request, error)
}

// NewPrefixReverseProxy 构造前缀感知反向代理,统一收敛上游跳转、Cookie 作用域和敏感转发头。
func NewPrefixReverseProxy(cfg PrefixReverseProxyConfig) *httputil.ReverseProxy {
	target := cfg.Target
	if target == nil {
		target = &url.URL{Scheme: "http"}
	}
	externalPrefix := cleanProxyPrefix(cfg.ExternalPrefix)
	return &httputil.ReverseProxy{
		ErrorHandler: cfg.ErrorHandler,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = cleanProxyPath(cfg.ProxyPath)
			pr.Out.Host = target.Host
			SanitizeForwardHeaders(pr.Out.Header)
			setProxyForwardedHeaders(pr, externalPrefix)
		},
		ModifyResponse: func(resp *http.Response) error {
			rewriteProxyLocation(resp.Header, target, externalPrefix)
			rewriteProxyCookies(resp.Header, externalPrefix)
			return nil
		},
	}
}

// SanitizeForwardHeaders 删除不能透传给内嵌工具的用户凭据、平台代理头和内部服务签名。
func SanitizeForwardHeaders(header http.Header) {
	for _, key := range []string{
		"Authorization",
		"Cookie",
		"Proxy-Authorization",
		"X-Api-Key",
		"X-CSRF-Token",
		"X-Forwarded-For",
		"X-Forwarded-Host",
		"X-Forwarded-Proto",
		"X-Forwarded-Prefix",
		"X-Real-IP",
		auth.ServiceNameHeader,
		auth.ServiceTenantHeader,
		auth.ServiceSourceRefHeader,
		auth.ServiceTimestampHeader,
		auth.ServiceSignatureHeader,
	} {
		header.Del(key)
	}
}

// PathID 统一解析 URL 路径 ID,非法 ID 立即写响应并阻断 handler 后续逻辑。
func PathID(c *gin.Context, name string) (int64, bool) {
	id, ok := ids.Parse(c.Param(name))
	if !ok {
		response.Fail(c, apperr.ErrPathIDInvalid)
		return 0, false
	}
	return id, true
}

// PathInt32 parses a positive int32 route component such as an ordered domain sequence.
func PathInt32(c *gin.Context, name string) (int32, bool) {
	value, ok := parsePathInteger(c, name, 32)
	if !ok || value < 1 {
		response.Fail(c, apperr.ErrPathIDInvalid)
		return 0, false
	}
	return int32(value), true
}

// PathInt16 解析 int16 路径值,由调用方提供对应的稳定领域错误。
func PathInt16(c *gin.Context, name string, invalid *apperr.Error) (int16, bool) {
	value, ok := parsePathInteger(c, name, 16)
	if !ok {
		if invalid == nil {
			invalid = apperr.ErrPathIDInvalid
		}
		response.Fail(c, invalid)
		return 0, false
	}
	return int16(value), true
}

func parsePathInteger(c *gin.Context, name string, bitSize int) (int64, bool) {
	value, err := strconv.ParseInt(strings.TrimSpace(c.Param(name)), 10, bitSize)
	return value, err == nil
}

// QueryRFC3339 解析可选 RFC3339 时间查询参数,并用稳定错误模板拒绝非法值。
func QueryRFC3339(c *gin.Context, key string, invalid *apperr.Error) (time.Time, bool) {
	raw := strings.TrimSpace(c.Query(key))
	if raw == "" {
		return time.Time{}, true
	}
	value, err := timex.ParseRFC3339(raw)
	if err != nil {
		if invalid == nil {
			invalid = apperr.ErrQueryParamInvalid
		}
		response.Fail(c, invalid)
		return time.Time{}, false
	}
	return value, true
}

// QueryID 解析查询参数中的 Snowflake 资源 ID，缺失的可选 ID 返回零值。
// 必填 ID 缺失或任意非规范十进制 ID 均使用 QueryInt 一致的参数错误响应。
func QueryID(c *gin.Context, key string, required bool) (int64, bool) {
	raw := c.Query(key)
	if raw == "" {
		if !required {
			return 0, true
		}
		response.Fail(c, apperr.ErrQueryParamInvalid)
		return 0, false
	}

	id, ok := ids.Parse(raw)
	if !ok {
		response.Fail(c, apperr.ErrQueryParamInvalid)
		return 0, false
	}
	return id, true
}

// QueryIntRule 描述 HTTP 查询整数的统一解析规则,避免每种参数场景各自实现一套函数。
type QueryIntRule struct {
	BitSize int
	Default int64
	Min     int64
	Max     int64
	HasMax  bool
}

// QueryInt 按统一规则解析整数查询参数,缺失时使用 Default,非法或越界时写统一用户向错误。
func QueryInt(c *gin.Context, key string, rule QueryIntRule) (int64, bool) {
	raw := strings.TrimSpace(c.Query(key))
	if raw == "" {
		return rule.Default, true
	}
	bitSize := rule.BitSize
	if bitSize == 0 {
		bitSize = 64
	}
	value, err := strconv.ParseInt(raw, 10, bitSize)
	if err != nil || value < rule.Min || (rule.HasMax && value > rule.Max) {
		response.Fail(c, apperr.ErrQueryParamInvalid)
		return 0, false
	}
	return value, true
}

// QueryInt16 解析并安全收窄状态类查询参数，调用方无需重复写不安全转换。
func QueryInt16(c *gin.Context, key string, rule QueryIntRule) (int16, bool) {
	rule.BitSize = 16
	value, ok := QueryInt(c, key, rule)
	if !ok {
		return 0, false
	}
	return int16(value), true
}

// QueryFloatRule 描述 HTTP 浮点查询参数的默认值与开闭区间。
type QueryFloatRule struct {
	Default      float64
	Min          float64
	Max          float64
	HasMin       bool
	HasMax       bool
	MinExclusive bool
	MaxExclusive bool
}

// QueryFloat64 按统一规则解析有限浮点查询参数,非法或越界时写统一参数错误。
func QueryFloat64(c *gin.Context, key string, rule QueryFloatRule) (float64, bool) {
	raw := strings.TrimSpace(c.Query(key))
	if raw == "" {
		return rule.Default, true
	}
	value, err := strconv.ParseFloat(raw, 64)
	valid := err == nil && !math.IsNaN(value) && !math.IsInf(value, 0)
	if valid && rule.HasMin {
		valid = value > rule.Min || !rule.MinExclusive && value == rule.Min
	}
	if valid && rule.HasMax {
		valid = value < rule.Max || !rule.MaxExclusive && value == rule.Max
	}
	if !valid {
		response.Fail(c, apperr.ErrQueryParamInvalid)
		return 0, false
	}
	return value, true
}

// Page 统一解析 page/size 查询参数,具体默认值和上限由 pagex 单一维护。
func Page(c *gin.Context) (int, int, bool) {
	page, ok := QueryInt(c, "page", QueryIntRule{Default: 0, Min: 0})
	if !ok {
		return 0, 0, false
	}
	size, ok := QueryInt(c, "size", QueryIntRule{Default: 0, Min: 0})
	if !ok {
		return 0, 0, false
	}
	p, s := pagex.Normalize(int(page), int(size))
	return p, s, true
}

// SafeAttachmentName 保留单段可打印文件名,供标准库 MIME 序列化；拒绝路径片段和头注入字符。
func SafeAttachmentName(fileName string) string {
	name := strings.TrimSpace(fileName)
	name = strings.ReplaceAll(name, "\\", "/")
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	var b strings.Builder
	for _, r := range name {
		switch {
		case r == '"' || r == '\\' || r == '\r' || r == '\n':
			b.WriteByte('_')
		case unicode.IsPrint(r):
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" || out == "." || out == ".." {
		return "download"
	}
	return out
}

// cleanProxyPath 将路由通配路径转换为上游服务的绝对路径。
func cleanProxyPath(proxyPath string) string {
	return "/" + strings.TrimPrefix(proxyPath, "/")
}

// cleanProxyPrefix 规范化浏览器可见的代理前缀,防止重写时出现双斜杠。
func cleanProxyPrefix(prefix string) string {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" || prefix == "/" {
		return ""
	}
	return "/" + strings.Trim(strings.TrimPrefix(prefix, "/"), "/")
}

// setProxyForwardedHeaders 写入平台代理控制的转发头,不信任客户端传入的同名头。
func setProxyForwardedHeaders(pr *httputil.ProxyRequest, externalPrefix string) {
	if externalPrefix != "" {
		pr.Out.Header.Set("X-Forwarded-Prefix", externalPrefix)
	}
	if host := strings.TrimSpace(pr.In.Host); host != "" {
		pr.Out.Header.Set("X-Forwarded-Host", host)
	}
	if pr.In.TLS != nil {
		pr.Out.Header.Set("X-Forwarded-Proto", "https")
		return
	}
	pr.Out.Header.Set("X-Forwarded-Proto", "http")
}

// rewriteProxyLocation 把上游服务的根路径或同源绝对跳转收回平台代理前缀。
func rewriteProxyLocation(header http.Header, target *url.URL, externalPrefix string) {
	location := strings.TrimSpace(header.Get("Location"))
	if location == "" || externalPrefix == "" {
		return
	}
	parsed, err := url.Parse(location)
	if err != nil {
		return
	}
	if parsed.IsAbs() || parsed.Host != "" {
		if !strings.EqualFold(parsed.Host, target.Host) {
			return
		}
		parsed.Scheme, parsed.Host, parsed.User = "", "", nil
		if parsed.Path == "" {
			parsed.Path = "/"
		}
	}
	if !strings.HasPrefix(parsed.Path, "/") {
		return
	}
	if parsed.Path != externalPrefix && !strings.HasPrefix(parsed.Path, externalPrefix+"/") {
		parsed.Path = externalPrefix + parsed.Path
		if parsed.RawPath != "" {
			parsed.RawPath = externalPrefix + parsed.RawPath
		}
	}
	header.Set("Location", parsed.String())
}

// rewriteProxyCookies 将上游 Cookie 限定在当前代理前缀下,避免同域 Cookie 互相污染。
func rewriteProxyCookies(header http.Header, externalPrefix string) {
	if externalPrefix == "" {
		return
	}
	cookies := header.Values("Set-Cookie")
	if len(cookies) == 0 {
		return
	}
	header.Del("Set-Cookie")
	for _, raw := range cookies {
		cookie, err := http.ParseSetCookie(raw)
		if err != nil {
			continue
		}
		cookie.Domain = ""
		switch {
		case cookie.Path == "/" || !strings.HasPrefix(cookie.Path, "/"):
			cookie.Path = externalPrefix
		case cookie.Path == externalPrefix || strings.HasPrefix(cookie.Path, externalPrefix+"/"):
		default:
			cookie.Path = externalPrefix + cookie.Path
		}
		header.Add("Set-Cookie", cookie.String())
	}
}

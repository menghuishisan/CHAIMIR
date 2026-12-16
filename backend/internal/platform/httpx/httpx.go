// Package httpx 提供 HTTP 参数绑定、响应和代理辅助。
package httpx

import (
	"cmp"
	"context"
	"errors"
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

	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/response"
	"chaimir/internal/platform/timex"
	"chaimir/internal/platform/upload"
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
		limit := maxJSONBytes
		if mediaType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type")); err == nil && mediaType == gin.MIMEMultipartPOSTForm {
			limit = maxMultipartBytes
		}
		if limit > 0 && c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		}
		c.Next()
	}
}

// RateCounter 原子递增计数，仅首次计数设置过期窗口。
type RateCounter func(context.Context, string, time.Duration) (int64, error)

// RateLimitMiddleware 按路由和来源限流，计数失败时拒绝请求。
func RateLimitMiddleware(counter RateCounter, keyPrefix string, max int, window time.Duration) gin.HandlerFunc {
	return func(c *gin.Context) {
		if counter == nil || max <= 0 || window <= 0 {
			response.Fail(c, apperr.ErrInternal.WithCause(fmt.Errorf("限流依赖或配置非法")))
			c.Abort()
			return
		}
		key := strings.Join([]string{strings.TrimSpace(keyPrefix), c.FullPath(), c.ClientIP()}, ":")
		count, err := counter(c.Request.Context(), key, window)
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
	if mediaType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type")); err != nil || mediaType != gin.MIMEJSON {
		return failJSONBinding(c, bindErr, errors.New("请求须使用 application/json"))
	}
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

// FileErrors 指定单文件表单的业务错误。省略的分类使用 Invalid。
type FileErrors struct {
	Invalid     *apperr.Error
	TooLarge    *apperr.Error
	Unavailable *apperr.Error
}

// BindFile 在交给业务前完成大小检查、读取和关闭，表单的临时文件由 net/http 回收。
func BindFile(c *gin.Context, maxBytes int64, codes FileErrors) (upload.File, bool) {
	form, err := c.MultipartForm()
	if err != nil {
		response.Fail(c, codes.Invalid.WithCause(err))
		return upload.File{}, false
	}
	parts := form.File["file"]
	if len(parts) != 1 || parts[0].Size <= 0 {
		response.Fail(c, codes.Invalid)
		return upload.File{}, false
	}
	part := parts[0]
	tooLarge := cmp.Or(codes.TooLarge, codes.Invalid)
	if part.Size > maxBytes {
		response.Fail(c, tooLarge)
		return upload.File{}, false
	}
	readError := cmp.Or(codes.Unavailable, codes.Invalid)
	file, err := part.Open()
	if err != nil {
		response.Fail(c, readError.WithCause(err))
		return upload.File{}, false
	}
	data, size, readErr := upload.ReadBounded(file, maxBytes)
	closeErr := file.Close()
	if readErr != nil {
		response.Fail(c, readError.WithCause(errors.Join(readErr, closeErr)))
		return upload.File{}, false
	}
	if closeErr != nil {
		response.Fail(c, apperr.ErrInternal.WithCause(closeErr))
		return upload.File{}, false
	}
	switch size {
	case upload.SizeEmpty:
		response.Fail(c, codes.Invalid)
	case upload.SizeTooLarge:
		response.Fail(c, tooLarge)
	default:
		return upload.File{FileName: part.Filename, ContentType: part.Header.Get("Content-Type"), Content: data}, true
	}
	return upload.File{}, false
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
	WritePageWithFacets(c, list, total, page, size, nil, err)
}

// WritePageWithFacets 写出带聚合分组计数的统一分页响应。
func WritePageWithFacets(c *gin.Context, list any, total int64, page, size int, facets pagex.Facets, err error) {
	Write(c, response.Page{List: list, Total: total, Page: page, Size: size, Facets: facets}, err)
}

// WriteAttachment 顺序发送完整附件，包括一次性授权文件和导入模板。
func WriteAttachment(c *gin.Context, fileName, contentType string, size int64, reader io.Reader) {
	setFileHeaders(c, "attachment", fileName, contentType)
	c.DataFromReader(http.StatusOK, size, contentType, reader, nil)
}

// WriteInline 通过标准库发送可重复读取和按 Range 播放的内容。
func WriteInline(c *gin.Context, fileName, contentType string, reader io.ReadSeeker) {
	setFileHeaders(c, "inline", fileName, contentType)
	http.ServeContent(c.Writer, c.Request, fileName, time.Time{}, reader)
}

func setFileHeaders(c *gin.Context, disposition, fileName, contentType string) {
	if strings.TrimSpace(contentType) == "" {
		contentType = "application/octet-stream"
	}
	c.Header("Content-Type", contentType)
	c.Header("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": safeAttachmentName(fileName)}))
	c.Header("X-Content-Type-Options", "nosniff")
}

// ServeReverseProxy forwards a prepared request to its authorized upstream and applies shared proxy header rules.
func ServeReverseProxy(c *gin.Context, request *http.Request, target *url.URL, proxyPath, externalPrefix string, unavailable *apperr.Error) {
	unavailable = cmp.Or(unavailable, apperr.ErrInternal)
	if request == nil || target == nil {
		response.Fail(c, unavailable)
		return
	}
	proxy := httputil.ReverseProxy{
		ErrorHandler: func(_ http.ResponseWriter, _ *http.Request, err error) {
			response.Fail(c, unavailable.WithCause(err))
		},
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = "/" + strings.TrimPrefix(proxyPath, "/")
			pr.Out.URL.RawPath = ""
			pr.Out.Host = target.Host
			sanitizeForwardHeaders(pr.Out.Header)
			setProxyForwardedHeaders(pr, externalPrefix)
		},
		ModifyResponse: func(resp *http.Response) error {
			rewriteProxyLocation(resp.Header, target, externalPrefix)
			rewriteProxyCookies(resp.Header, externalPrefix)
			return nil
		},
	}
	proxy.ServeHTTP(c.Writer, request)
}

// sanitizeForwardHeaders 删除凭据和平台代理转发头。
func sanitizeForwardHeaders(header http.Header) {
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
		response.Fail(c, cmp.Or(invalid, apperr.ErrPathIDInvalid))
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
		response.Fail(c, cmp.Or(invalid, apperr.ErrQueryParamInvalid))
		return time.Time{}, false
	}
	return value, true
}

// QueryID 解析查询参数中的 Snowflake 资源 ID，缺失的可选 ID 返回零值。
// 必填 ID 缺失或任意非规范十进制 ID 均返回统一的参数错误响应。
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

// QueryBool 解析可选布尔查询，只接受 true/false；缺省返回 nil，非法值写统一参数错误。
func QueryBool(c *gin.Context, key string) (*bool, bool) {
	raw := strings.ToLower(strings.TrimSpace(c.Query(key)))
	switch raw {
	case "":
		return nil, true
	case "true":
		value := true
		return &value, true
	case "false":
		value := false
		return &value, true
	default:
		response.Fail(c, apperr.ErrQueryParamInvalid)
		return nil, false
	}
}

// QueryInt16 解析非负枚举筛选，零表示不筛选。
func QueryInt16(c *gin.Context, key string, maximum int16) (int16, bool) {
	value, ok := queryInteger(c, key, 16, 0, int64(maximum))
	return int16(value), ok
}

// QueryPositiveInt32 解析必填的正整数序号。
func QueryPositiveInt32(c *gin.Context, key string) (int32, bool) {
	value, ok := queryInteger(c, key, 32, 1, math.MaxInt32)
	return int32(value), ok
}

func queryInteger(c *gin.Context, key string, bits int, minimum, maximum int64) (int64, bool) {
	raw := strings.TrimSpace(c.Query(key))
	if raw == "" && minimum == 0 {
		return 0, true
	}
	value, err := strconv.ParseInt(raw, 10, bits)
	if err != nil || value < minimum || value > maximum {
		response.Fail(c, apperr.ErrQueryParamInvalid)
		return 0, false
	}
	return value, true
}

// QueryFloat64 parses an optional finite decimal query value; an absent value returns nil.
func QueryFloat64(c *gin.Context, key string) (*float64, bool) {
	raw := strings.TrimSpace(c.Query(key))
	if raw == "" {
		return nil, true
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		response.Fail(c, apperr.ErrQueryParamInvalid)
		return nil, false
	}
	return &value, true
}

// Page 统一解析 page/size 查询参数,具体默认值和上限由 pagex 单一维护。
func Page(c *gin.Context) (int, int, bool) {
	page, ok := queryInteger(c, "page", 64, 0, math.MaxInt64)
	if !ok {
		return 0, 0, false
	}
	size, ok := queryInteger(c, "size", 64, 0, math.MaxInt64)
	if !ok {
		return 0, 0, false
	}
	p, s := pagex.Normalize(page, size)
	return p, s, true
}

func safeAttachmentName(fileName string) string {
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

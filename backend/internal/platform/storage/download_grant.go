// storage 提供统一文件服务的下载授权模型,约束对象访问必须经过租户与资源边界校验。
package storage

import (
	"fmt"
	"strings"
	"time"
	"uuid"

	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/jsonvalue"

	"github.com/golang-jwt/jwt/v5"
)

// DownloadGrant 表示统一文件服务生成的受控下载或流式授权快照。
type DownloadGrant struct {
	tokenID          uuid.UUID
	TenantID         int64
	ResourceTenantID int64
	AccountID        int64
	Module           string
	ResourceType     string
	ResourceID       string
	Mode             string `json:"mode"`
	Object           ObjectRef
	ExpiresAt        time.Time
}

// downloadGrantTokenPayload 是签名令牌的唯一传输结构,雪花 ID 始终编码为十进制字符串。
type downloadGrantTokenPayload struct {
	TenantID         string `json:"tenant_id"`
	ResourceTenantID string `json:"resource_tenant_id"`
	AccountID        ids.ID `json:"account_id"`
	Module           string `json:"module"`
	ResourceType     string `json:"resource_type"`
	ResourceID       string `json:"resource_id"`
	Mode             string `json:"mode"`
	ObjectRef        string `json:"object_ref"`
	jwt.RegisteredClaims
}

const (
	maxDownloadGrantTokenLength = 8192
	downloadGrantIssuer         = "chaimir-storage"
	downloadGrantAudience       = "download"
)

func (payload *downloadGrantTokenPayload) UnmarshalJSON(data []byte) error {
	type claims downloadGrantTokenPayload
	return jsonvalue.DecodeKnownFields(data, (*claims)(payload))
}

// IssueDownloadGrant 校验业务授权指定的对象边界，按投放方式设置有效期并签发令牌。
func (s Service) IssueDownloadGrant(req IssueDownloadGrantRequest) (string, DownloadGrant, error) {
	if strings.TrimSpace(s.signingKey) == "" {
		return "", DownloadGrant{}, fmt.Errorf("下载授权签名密钥不能为空")
	}
	if !req.AllowPlatformScope && (req.TenantID == 0 || req.ResourceTenantID == 0) {
		return "", DownloadGrant{}, fmt.Errorf("下载授权缺少平台作用域")
	}
	object, err := ParseObjectRef(req.ObjectRef)
	if err != nil {
		return "", DownloadGrant{}, err
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = DownloadModeDownload
	}
	ttl := s.downloadGrantTTL
	if mode == DownloadModeStream {
		ttl = s.streamGrantTTL
	}
	now := timex.Now()
	grant := DownloadGrant{
		tokenID: uuid.NewV4(),
		TenantID: req.TenantID, ResourceTenantID: req.ResourceTenantID, AccountID: req.AccountID,
		Module: req.Module, ResourceType: req.ResourceType, ResourceID: req.ResourceID,
		Mode: mode, Object: object, ExpiresAt: now.Add(ttl).UTC().Truncate(time.Second),
	}
	if err := validateDownloadGrant(grant, now); err != nil {
		return "", DownloadGrant{}, err
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, downloadGrantTokenPayloadFromGrant(grant)).SignedString([]byte(s.signingKey))
	if err != nil {
		return "", DownloadGrant{}, fmt.Errorf("签名下载授权失败: %w", err)
	}
	if len(token) > maxDownloadGrantTokenLength {
		return "", DownloadGrant{}, fmt.Errorf("下载授权令牌超出长度限制")
	}
	return token, grant, nil
}

func verifyDownloadGrantToken(token, signingKey string, now time.Time) (DownloadGrant, error) {
	if strings.TrimSpace(token) == "" {
		return DownloadGrant{}, fmt.Errorf("下载授权令牌不能为空")
	}
	if len(token) > maxDownloadGrantTokenLength {
		return DownloadGrant{}, fmt.Errorf("下载授权令牌超出长度限制")
	}

	var tokenPayload downloadGrantTokenPayload
	_, err := jwt.ParseWithClaims(token, &tokenPayload, func(*jwt.Token) (any, error) {
		return []byte(signingKey), nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(downloadGrantIssuer), jwt.WithAudience(downloadGrantAudience),
		jwt.WithExpirationRequired(), jwt.WithStrictDecoding(), jwt.WithTimeFunc(func() time.Time { return now }))
	if err != nil {
		return DownloadGrant{}, fmt.Errorf("校验下载授权失败: %w", err)
	}
	grant, err := tokenPayload.downloadGrant()
	if err != nil {
		return DownloadGrant{}, fmt.Errorf("解析下载授权负载失败: %w", err)
	}
	if err := validateDownloadGrant(grant, now.UTC()); err != nil {
		return DownloadGrant{}, err
	}
	return grant, nil
}

// downloadGrantTokenPayloadFromGrant 把内部授权快照转换为签名负载,不把字符串 ID 扩散到内部模型。
func downloadGrantTokenPayloadFromGrant(grant DownloadGrant) downloadGrantTokenPayload {
	return downloadGrantTokenPayload{
		TenantID:         ids.Format(grant.TenantID),
		ResourceTenantID: ids.Format(grant.ResourceTenantID),
		AccountID:        ids.ID(grant.AccountID),
		Module:           grant.Module,
		ResourceType:     grant.ResourceType,
		ResourceID:       grant.ResourceID,
		Mode:             grant.Mode,
		ObjectRef:        "s3://" + grant.Object.Bucket + "/" + grant.Object.Key,
		ID:               grant.tokenID.String(),
		Issuer:           downloadGrantIssuer, Audience: jwt.ClaimStrings{downloadGrantAudience},
		ExpiresAt: jwt.NewNumericDate(grant.ExpiresAt.UTC()),
	}
}

// downloadGrant 解析签名负载中的严格字符串 ID 与对象引用。
func (payload downloadGrantTokenPayload) downloadGrant() (DownloadGrant, error) {
	tokenID, err := uuid.Parse(payload.ID)
	if err != nil || tokenID == uuid.Nil() || tokenID.String() != payload.ID {
		return DownloadGrant{}, fmt.Errorf("下载授权 jti 非法")
	}
	if payload.ExpiresAt == nil {
		return DownloadGrant{}, fmt.Errorf("下载授权缺少过期时间")
	}
	tenantID, ok := parseGrantTenant(payload.TenantID)
	if !ok {
		return DownloadGrant{}, fmt.Errorf("下载授权 tenant_id 非法")
	}
	resourceTenantID, ok := parseGrantTenant(payload.ResourceTenantID)
	if !ok {
		return DownloadGrant{}, fmt.Errorf("下载授权 resource_tenant_id 非法")
	}
	objectRef, err := ParseObjectRef(payload.ObjectRef)
	if err != nil {
		return DownloadGrant{}, err
	}
	return DownloadGrant{
		tokenID: tokenID,
		TenantID: tenantID, ResourceTenantID: resourceTenantID, AccountID: payload.AccountID.Int64(), Module: payload.Module,
		ResourceType: payload.ResourceType, ResourceID: payload.ResourceID,
		Mode: payload.Mode, Object: objectRef, ExpiresAt: payload.ExpiresAt.Time.UTC(),
	}, nil
}

// 只有显式的字符串 "0" 表示平台作用域，缺失租户不能回落到平台。
func parseGrantTenant(value string) (int64, bool) {
	if value == "0" {
		return 0, true
	}
	return ids.Parse(value)
}

// validateDownloadGrant 在签发和验签两端统一执行授权边界校验,避免令牌内容绕过对象前缀限制。
func validateDownloadGrant(grant DownloadGrant, now time.Time) error {
	if grant.TenantID < 0 {
		return fmt.Errorf("下载授权缺少 tenant_id")
	}
	if grant.ResourceTenantID < 0 {
		return fmt.Errorf("下载授权缺少资源 tenant_id")
	}
	if grant.AccountID <= 0 {
		return fmt.Errorf("下载授权缺少 account_id")
	}
	if strings.TrimSpace(grant.Module) == "" || strings.TrimSpace(grant.ResourceType) == "" || strings.TrimSpace(grant.ResourceID) == "" {
		return fmt.Errorf("下载授权缺少资源边界")
	}
	if grant.Mode != DownloadModeDownload && grant.Mode != DownloadModeStream {
		return fmt.Errorf("下载授权 mode 非法")
	}
	if grant.ExpiresAt.IsZero() || !grant.ExpiresAt.UTC().After(now) {
		return fmt.Errorf("下载授权已过期")
	}
	if !safeObjectRefBucket(grant.Object.Bucket) || !safeObjectRefKey(grant.Object.Key) {
		return fmt.Errorf("下载授权对象引用非法")
	}

	// 重新校验对象 key 是否仍受统一租户前缀约束,避免篡改后的 payload 越权下载其他资源。
	expectedPrefix, err := ObjectKey(grant.ResourceTenantID, grant.Module, grant.ResourceType, grant.ResourceID)
	if err != nil {
		return err
	}
	if grant.Object.Key != expectedPrefix && !strings.HasPrefix(grant.Object.Key, expectedPrefix+"/") {
		return fmt.Errorf("对象引用不属于当前租户资源前缀")
	}
	return nil
}

const (
	DownloadModeDownload = "download"
	DownloadModeStream   = "stream"
)

// netx 提供出站网络配置的通用安全校验。
package netx

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// publicSpecialPurposeExceptions 是 IANA 特殊用途注册表中位于保留父前缀内但明确全局可达的地址。
var publicSpecialPurposeExceptions = [...]netip.Prefix{
	netip.MustParsePrefix("192.0.0.9/32"),
	netip.MustParsePrefix("192.0.0.10/32"),
	netip.MustParsePrefix("2001:1::1/128"),
	netip.MustParsePrefix("2001:1::2/128"),
	netip.MustParsePrefix("2001:1::3/128"),
	netip.MustParsePrefix("2001:3::/32"),
	netip.MustParsePrefix("2001:4:112::/48"),
	netip.MustParsePrefix("2001:20::/28"),
	netip.MustParsePrefix("2001:30::/28"),
}

// nonPublicSpecialPurposePrefixes 收敛 IANA 注册表中标准库未完整分类的非公网 IPv4/IPv6 前缀。
var nonPublicSpecialPurposePrefixes = [...]netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("100:0:0:1::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("5f00::/16"),
}

// ValidatePublicHTTPURL 校验外部 HTTP(S) 端点,拒绝本机、私网、链路本地和格式非法地址。
func ValidatePublicHTTPURL(raw string) (string, error) {
	return validatePublicURL(raw, "HTTP", map[string]struct{}{"http": {}, "https": {}})
}

// ValidateClusterHTTPURL 校验测试集群内 HTTP(S) 服务,只接受 Kubernetes Service DNS 名称。
func ValidateClusterHTTPURL(raw string) (string, error) {
	return validateClusterURL(raw, "HTTP", map[string]struct{}{"http": {}, "https": {}})
}

// ValidatePublicLDAPSURL 校验外部 LDAPS 端点,用于 SSO/LDAP 这类租户可配置的目录服务。
func ValidatePublicLDAPSURL(raw string) (string, error) {
	return validatePrivateCapableURL(raw, "LDAPS", map[string]struct{}{"ldaps": {}})
}

// validatePublicURL 按调用场景允许的 scheme 校验公网端点,统一阻断 SSRF 常见目标。
func validatePublicURL(raw, label string, schemes map[string]struct{}) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("外部%s端点 URL 格式非法", label)
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	if _, ok := schemes[parsed.Scheme]; !ok {
		return "", fmt.Errorf("外部%s端点协议不允许", label)
	}
	if parsed.User != nil {
		return "", fmt.Errorf("外部%s端点不允许携带凭据", label)
	}
	host := parsed.Hostname()
	if strings.TrimSpace(host) == "" || isLocalHostname(host) {
		return "", fmt.Errorf("外部%s端点主机非法", label)
	}
	if addr, err := netip.ParseAddr(host); err == nil && !isPublicAddr(addr) {
		return "", fmt.Errorf("外部%s端点地址不允许指向内网或本机", label)
	}
	return parsed.String(), nil
}

// isLocalHostname 判断显式本机主机名,避免配置绕过公网出站边界。
func isLocalHostname(host string) bool {
	switch strings.ToLower(strings.TrimSuffix(host, ".")) {
	case "localhost":
		return true
	default:
		return false
	}
}

// isPublicAddr 结合 netip 分类和 IANA 特殊用途注册表拒绝所有非公网 SSRF 目标。
func isPublicAddr(addr netip.Addr) bool {
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	if !addr.IsValid() || !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLinkLocalUnicast() {
		return false
	}
	for _, prefix := range publicSpecialPurposeExceptions {
		if prefix.Contains(addr) {
			return true
		}
	}
	for _, prefix := range nonPublicSpecialPurposePrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

// NewPublicHTTPClient 创建带公网出站限制和显式超时的 HTTP client,用于用户/租户可配置的外部端点。
func NewPublicHTTPClient(timeout time.Duration) (*http.Client, error) {
	if timeout <= 0 {
		return nil, fmt.Errorf("公网 HTTP client 超时必须大于 0")
	}
	return &http.Client{Timeout: timeout, Transport: PublicHTTPTransport(nil)}, nil
}

// NewClusterHTTPClient 创建仅允许拨号到显式 Service CIDR 的 HTTP client,用于集群内测试网关。
func NewClusterHTTPClient(timeout time.Duration, allowed []netip.Prefix) (*http.Client, error) {
	if timeout <= 0 {
		return nil, fmt.Errorf("集群 HTTP client 超时必须大于 0")
	}
	if len(allowed) == 0 {
		return nil, fmt.Errorf("集群 HTTP client 必须配置允许的 Service CIDR")
	}
	return &http.Client{Timeout: timeout, Transport: ClusterHTTPTransport(nil, allowed)}, nil
}

// PublicHTTPTransport 返回带出站地址防护的 HTTP Transport,防止 DNS 解析后落到内网地址。
func PublicHTTPTransport(base *http.Transport) *http.Transport {
	base = cloneTransport(base)
	base.Proxy = nil
	dialer := &net.Dialer{}
	base.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("解析出站地址失败: %w", err)
		}
		dialAddress, err := publicDialAddress(ctx, host, port)
		if err != nil {
			return nil, err
		}
		return dialer.DialContext(ctx, network, dialAddress)
	}
	return base
}

// ClusterHTTPTransport 返回只允许显式 Service CIDR 目标的 Transport,避免集群测试配置扩大为任意内网访问。
func ClusterHTTPTransport(base *http.Transport, allowed []netip.Prefix) *http.Transport {
	base = cloneTransport(base)
	base.Proxy = nil
	dialer := &net.Dialer{}
	base.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("解析集群出站地址失败: %w", err)
		}
		dialAddress, err := clusterDialAddress(ctx, host, port, allowed)
		if err != nil {
			return nil, err
		}
		return dialer.DialContext(ctx, network, dialAddress)
	}
	return base
}

func cloneTransport(base *http.Transport) *http.Transport {
	if base != nil {
		return base.Clone()
	}
	if defaultTransport, ok := http.DefaultTransport.(*http.Transport); ok {
		return defaultTransport.Clone()
	}
	return (&http.Transport{}).Clone()
}

// PrivateResolvedURL 把允许私网的受控 URL 解析为拨号地址,用于学校自有 LDAPS 目录服务。
func PrivateResolvedURL(ctx context.Context, raw, defaultPort string) (resolvedURL string, serverName string, err error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", "", fmt.Errorf("外部端点 URL 格式非法")
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	if parsed.Scheme != "ldaps" {
		return "", "", fmt.Errorf("外部端点协议不允许")
	}
	if parsed.User != nil {
		return "", "", fmt.Errorf("外部端点不允许携带凭据")
	}
	host := parsed.Hostname()
	port := parsed.Port()
	if port == "" {
		port = strings.TrimSpace(defaultPort)
	}
	if port == "" {
		return "", "", fmt.Errorf("外部端点缺少端口")
	}
	dialAddress, err := privateCapableDialAddress(ctx, host, port)
	if err != nil {
		return "", "", err
	}
	parsed.Host = dialAddress
	return parsed.String(), host, nil
}

// publicDialAddress 解析主机并拒绝任何非公网结果,阻断 DNS 解析到内网的 SSRF 路径。
func publicDialAddress(ctx context.Context, host, port string) (string, error) {
	if isLocalHostname(host) {
		return "", fmt.Errorf("外部端点主机非法")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if !isPublicAddr(addr) {
			return "", fmt.Errorf("外部端点地址不允许指向内网或本机")
		}
		return net.JoinHostPort(addr.String(), port), nil
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return "", fmt.Errorf("解析外部端点地址失败: %w", err)
	}
	if len(addrs) == 0 {
		return "", fmt.Errorf("外部端点没有可用地址")
	}
	for _, addr := range addrs {
		if !isPublicAddr(addr) {
			return "", fmt.Errorf("外部端点解析到内网或本机地址")
		}
	}
	return net.JoinHostPort(addrs[0].String(), port), nil
}

// validatePrivateCapableURL 校验受控私网场景的 URL,仅限制协议、凭据和本机地址,允许学校内网目录服务。
func validatePrivateCapableURL(raw, label string, schemes map[string]struct{}) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("外部%s端点 URL 格式非法", label)
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	if _, ok := schemes[parsed.Scheme]; !ok {
		return "", fmt.Errorf("外部%s端点协议不允许", label)
	}
	if parsed.User != nil {
		return "", fmt.Errorf("外部%s端点不允许携带凭据", label)
	}
	host := parsed.Hostname()
	if strings.TrimSpace(host) == "" || isLocalHostname(host) {
		return "", fmt.Errorf("外部%s端点主机非法", label)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.IsLoopback() || addr.IsUnspecified() {
			return "", fmt.Errorf("外部%s端点地址不允许指向本机", label)
		}
	}
	return parsed.String(), nil
}

// validateClusterURL 校验集群端点,拒绝 IP、凭据和非 Kubernetes Service DNS 名称。
func validateClusterURL(raw, label string, schemes map[string]struct{}) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("集群%s端点 URL 格式非法", label)
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	if _, ok := schemes[parsed.Scheme]; !ok {
		return "", fmt.Errorf("集群%s端点协议不允许", label)
	}
	if parsed.User != nil {
		return "", fmt.Errorf("集群%s端点不允许携带凭据", label)
	}
	host := parsed.Hostname()
	if strings.TrimSpace(host) == "" {
		return "", fmt.Errorf("集群%s端点主机非法", label)
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return "", fmt.Errorf("集群%s端点必须使用 Service DNS 名称", label)
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if !strings.HasSuffix(host, ".svc.cluster.local") {
		return "", fmt.Errorf("集群%s端点必须位于 .svc.cluster.local 域", label)
	}
	return parsed.String(), nil
}

// clusterDialAddress 解析 Service DNS,只选择落在明确 Service CIDR 且非本机的地址。
func clusterDialAddress(ctx context.Context, host, port string, allowed []netip.Prefix) (string, error) {
	if isLocalHostname(host) {
		return "", fmt.Errorf("集群端点主机非法")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if !isAllowedClusterAddr(addr, allowed) {
			return "", fmt.Errorf("集群端点地址不在允许的 Service CIDR 内")
		}
		return net.JoinHostPort(addr.String(), port), nil
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return "", fmt.Errorf("解析集群端点地址失败: %w", err)
	}
	for _, addr := range addrs {
		if isAllowedClusterAddr(addr, allowed) {
			return net.JoinHostPort(addr.String(), port), nil
		}
	}
	return "", fmt.Errorf("集群端点未解析到允许的 Service CIDR 地址")
}

// isAllowedClusterAddr 判断解析地址是否属于显式集群 Service CIDR 且不是本机或组播地址。
func isAllowedClusterAddr(addr netip.Addr, allowed []netip.Prefix) bool {
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	if addr.IsLoopback() || addr.IsUnspecified() || addr.IsLinkLocalUnicast() || addr.IsMulticast() {
		return false
	}
	for _, prefix := range allowed {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// privateCapableDialAddress 解析允许私网的受控目标,仅禁止本机和未解析结果。
func privateCapableDialAddress(ctx context.Context, host, port string) (string, error) {
	if isLocalHostname(host) {
		return "", fmt.Errorf("外部端点主机非法")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.IsLoopback() || addr.IsUnspecified() {
			return "", fmt.Errorf("外部端点地址不允许指向本机")
		}
		return net.JoinHostPort(addr.String(), port), nil
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return "", fmt.Errorf("解析外部端点地址失败: %w", err)
	}
	if len(addrs) == 0 {
		return "", fmt.Errorf("外部端点没有可用地址")
	}
	for _, addr := range addrs {
		if addr.IsLoopback() || addr.IsUnspecified() {
			return "", fmt.Errorf("外部端点解析到本机地址")
		}
	}
	return net.JoinHostPort(addrs[0].String(), port), nil
}

// netx 提供出站网络配置的通用安全校验。
package netx

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ValidHTTPOrigin checks the serialized browser origin, including empty query or fragment delimiters.
func ValidHTTPOrigin(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" &&
		!strings.Contains(u.Host, ",") && strings.EqualFold(raw, u.Scheme+"://"+u.Host)
}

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

// ValidatePublicHTTPURL 校验外部 HTTP(S) 端点。
func ValidatePublicHTTPURL(raw string) (string, error) {
	return validateEndpoint(raw, "外部 HTTP", isPublicAddr, "http", "https")
}

// ValidateClusterHTTPURL 只接受 Kubernetes Service DNS 名称。
func ValidateClusterHTTPURL(raw string) (string, error) {
	u, err := parseEndpoint(raw, "集群 HTTP", "http", "https")
	if err != nil {
		return "", err
	}
	if !serviceHost(u.Hostname()) {
		return "", fmt.Errorf("集群 HTTP 端点必须使用 .svc.cluster.local 服务名")
	}
	return u.String(), nil
}

func serviceHost(host string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSuffix(host, ".")), ".svc.cluster.local")
}

// ValidateDirectoryLDAPSURL 校验学校目录服务地址，允许内网或全局可达地址。
func ValidateDirectoryLDAPSURL(raw string) (string, error) {
	return validateEndpoint(raw, "外部 LDAPS", directoryAddr, "ldaps")
}

func directoryAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsValid() && (addr.IsPrivate() || isPublicAddr(addr))
}

func parseEndpoint(raw, label string, schemes ...string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Hostname() == "" || isLocalHostname(u.Hostname()) {
		return nil, fmt.Errorf("%s端点 URL 格式非法", label)
	}
	if !slices.Contains(schemes, u.Scheme) {
		return nil, fmt.Errorf("%s端点协议不允许", label)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%s端点不允许携带凭据", label)
	}
	if port := u.Port(); port != "" && !validPort(port) || strings.HasSuffix(u.Host, ":") {
		return nil, fmt.Errorf("%s端点端口非法", label)
	}
	return u, nil
}

func validPort(raw string) bool {
	port, err := strconv.ParseUint(raw, 10, 16)
	return err == nil && port > 0
}

func validateEndpoint(raw, label string, allowed func(netip.Addr) bool, schemes ...string) (string, error) {
	u, err := parseEndpoint(raw, label, schemes...)
	if err != nil {
		return "", err
	}
	if addr, err := netip.ParseAddr(u.Hostname()); err == nil && !allowed(addr) {
		return "", fmt.Errorf("%s端点地址不允许", label)
	}
	return u.String(), nil
}

func isLocalHostname(host string) bool {
	return strings.EqualFold(strings.TrimSuffix(host, "."), "localhost")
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
	return &http.Client{Timeout: timeout, Transport: httpTransport(func(ctx context.Context, host, port string) (string, error) {
		return externalDialAddress(ctx, host, port, isPublicAddr)
	})}, nil
}

// NewClusterHTTPClient 创建仅允许拨号到显式 Service CIDR 的 HTTP client,用于集群内测试网关。
func NewClusterHTTPClient(timeout time.Duration, allowed []netip.Prefix) (*http.Client, error) {
	if timeout <= 0 {
		return nil, fmt.Errorf("集群 HTTP client 超时必须大于 0")
	}
	if len(allowed) == 0 {
		return nil, fmt.Errorf("集群 HTTP client 必须配置允许的 Service CIDR")
	}
	allowed = slices.Clone(allowed)
	transport := httpTransport(func(ctx context.Context, host, port string) (string, error) {
		return clusterDialAddress(ctx, host, port, allowed)
	})
	return &http.Client{Timeout: timeout, Transport: transport}, nil
}

func httpTransport(resolve func(context.Context, string, string) (string, error)) *http.Transport {
	base := &http.Transport{}
	if transport, ok := http.DefaultTransport.(*http.Transport); ok {
		base = transport.Clone()
	}
	base.Proxy = nil
	dialer := &net.Dialer{}
	base.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("解析出站地址失败: %w", err)
		}
		target, err := resolve(ctx, host, port)
		if err != nil {
			return nil, err
		}
		return dialer.DialContext(ctx, network, target)
	}
	return base
}

// PrivateResolvedURL 将学校目录解析为固定拨号地址，原主机名用于证书验证。
func PrivateResolvedURL(ctx context.Context, raw, defaultPort string) (resolvedURL string, serverName string, err error) {
	u, err := parseEndpoint(raw, "外部 LDAPS", "ldaps")
	if err != nil {
		return "", "", err
	}
	host, port := u.Hostname(), u.Port()
	if port == "" {
		port = strings.TrimSpace(defaultPort)
		if !validPort(port) {
			return "", "", fmt.Errorf("外部端点默认端口非法")
		}
	}
	u.Host, err = externalDialAddress(ctx, host, port, directoryAddr)
	if err != nil {
		return "", "", err
	}
	return u.String(), host, nil
}

// 公网与目录端点都要求全部结果符合对应地址策略，拨号时使用已验证的地址。
func externalDialAddress(ctx context.Context, host, port string, allowed func(netip.Addr) bool) (string, error) {
	if host == "" || isLocalHostname(host) {
		return "", fmt.Errorf("外部端点主机非法")
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return "", fmt.Errorf("解析外部端点地址失败: %w", err)
	}
	if len(addrs) == 0 {
		return "", fmt.Errorf("外部端点没有可用地址")
	}
	for _, addr := range addrs {
		if !allowed(addr) {
			return "", fmt.Errorf("外部端点解析到不允许的地址")
		}
	}
	return net.JoinHostPort(addrs[0].Unmap().String(), port), nil
}

// clusterDialAddress 解析 Service DNS,只选择落在明确 Service CIDR 且非本机的地址。
func clusterDialAddress(ctx context.Context, host, port string, allowed []netip.Prefix) (string, error) {
	if !serviceHost(host) {
		return "", fmt.Errorf("集群端点必须使用 Service DNS 名称")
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

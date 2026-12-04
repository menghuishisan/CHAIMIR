// jwt_test 验证短时路径票据的类型隔离和路径绑定边界。
package auth

import (
	"errors"
	"testing"
	"time"

	"chaimir/internal/platform/config"

	"github.com/golang-jwt/jwt/v5"
)

// TestVerifyAccessRejectsOtherHMACAlgorithms 确保校验端只接受签发契约规定的 HS256。
func TestVerifyAccessRejectsOtherHMACAlgorithms(t *testing.T) {
	manager := newTestManager()
	now := time.Now().UTC()
	claims := Claims{
		TenantID: 10, AccountID: 20, SessionID: 30, Type: AccessToken,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: manager.issuer, IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute)),
		},
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS512, claims).SignedString(manager.signingKey)
	if err != nil {
		t.Fatalf("SignedString() error = %v", err)
	}
	if _, err := manager.VerifyAccess(token); err == nil {
		t.Fatal("VerifyAccess() accepted HS512 token")
	}
}

func TestVerifyAccessRequiresExpirationAndIssuedAt(t *testing.T) {
	manager := newTestManager()
	now := time.Now().UTC()
	for _, tc := range []struct {
		name      string
		issuedAt  *jwt.NumericDate
		expiresAt *jwt.NumericDate
	}{
		{"missing expiration", jwt.NewNumericDate(now), nil},
		{"missing issued-at", nil, jwt.NewNumericDate(now.Add(time.Minute))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, Claims{
				TenantID: 10, AccountID: 20, SessionID: 30, Type: AccessToken,
				RegisteredClaims: jwt.RegisteredClaims{
					Issuer: manager.issuer, IssuedAt: tc.issuedAt, ExpiresAt: tc.expiresAt,
				},
			}).SignedString(manager.signingKey)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := manager.VerifyAccess(token); err == nil || tc.expiresAt == nil && !errors.Is(err, jwt.ErrTokenRequiredClaimMissing) {
				t.Fatalf("VerifyAccess() error = %v", err)
			}
		})
	}
}

// TestBrowserAccessTicketBindsPathPrefix 确保工具票据只能进入签发时声明的工具路径树。
func TestBrowserAccessTicketBindsPathPrefix(t *testing.T) {
	manager := newTestManager()
	prefix := "/api/v1/sandbox/sandboxes/1/tools/ide"
	ticket, _, err := manager.IssueBrowserAccessTicket(SessionIdentity{
		TenantID:  10,
		AccountID: 20,
		SessionID: 30,
		Path:      prefix,
	})
	if err != nil {
		t.Fatalf("IssueBrowserAccessTicket() error = %v", err)
	}

	for _, path := range []string{prefix, prefix + "/", prefix + "/static/app.js"} {
		if _, err := manager.VerifyBrowserAccessTicket(ticket, path); err != nil {
			t.Fatalf("VerifyBrowserAccessTicket(%q) error = %v", path, err)
		}
	}
	if _, err := manager.VerifyBrowserAccessTicket(ticket, "/api/v1/sandbox/sandboxes/1/tools/other"); err == nil {
		t.Fatal("VerifyBrowserAccessTicket() accepted a sibling tool path")
	}
	if _, err := manager.VerifyAccess(ticket); err == nil {
		t.Fatal("VerifyAccess() accepted a browser access ticket")
	}
}

// newTestManager 构造鉴权单测共享的完整 Manager 配置。
func newTestManager() *Manager {
	return NewManager(config.AuthConfig{
		JWTSigningKey:             "0123456789abcdef0123456789abcdef",
		AccessTTLMin:              15,
		PathTicketTTLSeconds:      30,
		RefreshTTLDay:             7,
		JWTIssuer:                 "chaimir-test",
		HMACKey:                   "0123456789abcdef0123456789abcdef",
		ServiceAuthMaxSkewSeconds: 60,
	})
}

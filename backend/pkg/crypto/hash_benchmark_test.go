// hash_benchmark_test 测量认证和内容完整性相关哈希热点路径。
package crypto

import (
	"strings"
	"testing"
)

func TestPasswordHashPolicy(t *testing.T) {
	encoded, err := HashPassword("实际密码-123")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		password string
		want     bool
	}{{"实际密码-123", true}, {"错误密码", false}} {
		matched, err := VerifyPassword(tc.password, encoded)
		if err != nil || matched != tc.want {
			t.Fatalf("VerifyPassword match=%v error=%v want=%v", matched, err, tc.want)
		}
	}
	second, err := HashPassword("实际密码-123")
	if err != nil || second == encoded {
		t.Fatalf("independent salts: equal=%v error=%v", second == encoded, err)
	}
	for _, invalid := range []string{
		"", strings.Repeat("x", 257),
		strings.Replace(encoded, "m=65536", "m=4294967295", 1),
		strings.Replace(encoded, "t=3", "t=0", 1),
		strings.Replace(encoded, "p=4", "p=0", 1),
		strings.Replace(encoded, "v=19", "v=16", 1),
		encoded + "!",
	} {
		if matched, err := VerifyPassword("实际密码-123", invalid); err == nil || matched {
			t.Fatalf("accepted invalid or unbounded hash: %q", invalid)
		}
	}
}

func TestRandomTokenLengthAndAlphabet(t *testing.T) {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	for length := 1; length <= 80; length++ {
		token, err := RandomToken(length)
		if err != nil || len(token) != length {
			t.Fatalf("length=%d actual=%d error=%v", length, len(token), err)
		}
		if strings.Trim(token, alphabet) != "" {
			t.Fatalf("unexpected token alphabet: %q", token)
		}
	}
	for _, length := range []int{0, -1} {
		if _, err := RandomToken(length); err == nil {
			t.Fatalf("accepted length %d", length)
		}
	}
}

// BenchmarkSHA256Hex 测量常规内容摘要的吞吐和分配。
func BenchmarkSHA256Hex(b *testing.B) {
	data := []byte("benchmark payload for content integrity")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = SHA256Hex(data)
	}
}

// BenchmarkHMACSHA256 测量手机号、令牌等确定性哈希的热点成本。
func BenchmarkHMACSHA256(b *testing.B) {
	key := []byte("benchmark-hmac-key")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := HMACSHA256(key, "13900001002"); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkHashPassword 测量登录密码 Argon2id 成本,调用时应使用短 benchtime 避免占满测试机。
func BenchmarkHashPassword(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := HashPassword("benchmark-password"); err != nil {
			b.Fatal(err)
		}
	}
}

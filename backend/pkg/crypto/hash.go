// Package crypto 提供密码哈希、对称加密和安全随机凭证。
package crypto

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/alexedwards/argon2id"
)

const (
	argonTime    = 3
	argonMemory  = 64 * 1024
	argonThreads = 4
	argonKeyLen  = 32
	argonSaltLen = 16
)

func passwordParams() argon2id.Params {
	return argon2id.Params{
		Memory: argonMemory, Iterations: argonTime, Parallelism: argonThreads,
		KeyLength: argonKeyLen, SaltLength: argonSaltLen,
	}
}

// HashPassword 用 argon2id 生成密码哈希。
func HashPassword(password string) (string, error) {
	params := passwordParams()
	return argon2id.CreateHash(password, &params)
}

// VerifyPassword 恒定时间比较明文与存储哈希。
func VerifyPassword(password, encoded string) (bool, error) {
	if len(encoded) > 256 {
		return false, fmt.Errorf("密码哈希格式非法")
	}
	params, _, _, err := argon2id.DecodeHash(encoded)
	if err != nil {
		return false, fmt.Errorf("解析密码哈希失败: %w", err)
	}
	if *params != passwordParams() {
		return false, fmt.Errorf("argon2 参数不符合平台安全配置")
	}
	return argon2id.ComparePasswordAndHash(password, encoded)
}

// SHA256Hex 计算普通内容摘要的十六进制 SHA-256,用于版本、归档等非密钥完整性场景。
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ValidSHA256Hex 判断外部内容摘要是否为完整的十六进制 SHA-256。
func ValidSHA256Hex(value string) bool {
	_, err := DecodeSHA256Hex(value)
	return err == nil
}

// DecodeSHA256Hex 将边界上的十六进制 SHA-256 转为数据库使用的 32 字节摘要。
func DecodeSHA256Hex(value string) ([]byte, error) {
	value = strings.TrimSpace(value)
	if len(value) == sha256.Size*2 {
		if digest, err := hex.DecodeString(value); err == nil {
			return digest, nil
		}
	}
	return nil, fmt.Errorf("SHA-256 digest must contain exactly 32 bytes encoded as hex")
}

// SHA256HexFromBytes converts the fixed-width database representation to lowercase boundary hex.
func SHA256HexFromBytes(value []byte) (string, error) {
	if len(value) != sha256.Size {
		return "", fmt.Errorf("SHA-256 digest must contain exactly %d bytes", sha256.Size)
	}
	return hex.EncodeToString(value), nil
}

// HMACSHA256 计算原始 32 字节 HMAC-SHA256。
func HMACSHA256(key []byte, message string) ([]byte, error) {
	if len(key) == 0 {
		return nil, fmt.Errorf("HMAC 密钥不能为空")
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(message))
	return mac.Sum(nil), nil
}

// HMACSHA256Hex 计算十六进制 HMAC-SHA256,用于文本协议签名。
func HMACSHA256Hex(key []byte, message string) (string, error) {
	sum, err := HMACSHA256(key, message)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum), nil
}

// EqualHexHMAC 解码十六进制 HMAC 后做常量时间比较,用于服务间签名等外部输入。
func EqualHexHMAC(a string, b string) bool {
	left, err := hex.DecodeString(a)
	if err != nil {
		return false
	}
	right, err := hex.DecodeString(b)
	if err != nil {
		return false
	}
	return hmac.Equal(left, right)
}

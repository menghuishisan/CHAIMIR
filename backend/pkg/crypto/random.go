package crypto

import (
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
)

var tokenEncoding = base32.NewEncoding("ABCDEFGHJKLMNPQRSTUVWXYZ23456789").WithPadding(base32.NoPadding)

// RandomToken 使用系统 CSPRNG 生成固定长度的不透明凭证。
func RandomToken(length int) (string, error) {
	if length <= 0 {
		return "", errors.New("随机凭证长度必须大于 0")
	}
	// 每个输出字符必须有完整的五位随机数，不能取编码末尾的补零位。
	raw := make([]byte, length/8*5+(length%8*5+7)/8)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("生成随机凭证失败: %w", err)
	}
	return tokenEncoding.EncodeToString(raw)[:length], nil
}

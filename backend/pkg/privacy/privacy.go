// Package privacy 提供手机号和凭据数据脱敏。
package privacy

import (
	"regexp"
	"slices"
	"strings"
)

const mainlandMobile = "1[3-9][0-9]{9}"

var (
	phoneNumber = regexp.MustCompile("^" + mainlandMobile + "$")
	phoneInText = regexp.MustCompile(`\b` + mainlandMobile + `\b`)
)

var keySeparators = strings.NewReplacer("-", "", "_", "")

var credentialKeyMarkers = []string{
	"password",
	"passwd",
	"privatekey",
	"accesskey",
	"signingkey",
	"secret",
	"token",
	"credential",
	"authorization",
	"apikey",
	"cookie",
}

// NormalizePhone 返回去除首尾空白的大陆手机号，格式无效时返回空串和 false。
func NormalizePhone(raw string) (string, bool) {
	phone := strings.TrimSpace(raw)
	if !phoneNumber.MatchString(phone) {
		return "", false
	}
	return phone, true
}

// MaskPhone 为完整手机号字段保留前三位与末四位。
func MaskPhone(raw string) string {
	phone, ok := NormalizePhone(raw)
	if !ok {
		return ""
	}
	return maskPhoneDigits(phone)
}

// MaskPhonesInText 遮盖日志文本中具有词边界的完整手机号。
func MaskPhonesInText(text string) string {
	return phoneInText.ReplaceAllStringFunc(text, maskPhoneDigits)
}

func maskPhoneDigits(phone string) string {
	return phone[:3] + "****" + phone[7:]
}

// IsCredentialKey 判断字段名是否携带密码、token、密钥等凭据语义。
func IsCredentialKey(key string) bool {
	return containsKeyMarker(normalizeKey(key), credentialKeyMarkers)
}

func normalizeKey(key string) string { return keySeparators.Replace(strings.ToLower(key)) }

func containsKeyMarker(key string, markers []string) bool {
	return slices.ContainsFunc(markers, func(marker string) bool { return strings.Contains(key, marker) })
}

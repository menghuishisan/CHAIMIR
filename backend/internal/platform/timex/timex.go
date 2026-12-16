// Package timex 统一平台的 UTC 时间和日期格式。
package timex

import (
	"strings"
	"time"
)

// Now 返回平台统一的当前 UTC 时间,避免容器本地时区渗入后端边界。
func Now() time.Time {
	return time.Now().UTC()
}

// ParseRFC3339 解析含可选小数秒的 RFC3339 机器时间并归一到 UTC。
func ParseRFC3339(value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value))
	if err != nil {
		return time.Time{}, err
	}
	return parsed.UTC(), nil
}

// ParseDate 解析平台统一的 YYYY-MM-DD 日期格式。
func ParseDate(value string) (time.Time, error) {
	return time.Parse(time.DateOnly, strings.TrimSpace(value))
}

// RFC3339OrEmpty 将 API 可选时间输出为 UTC RFC3339 字符串;零值保持空字符串。
func RFC3339OrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// DateOrEmpty 将有效时间输出为 YYYY-MM-DD 日期;零值保持空字符串。
func DateOrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.DateOnly)
}

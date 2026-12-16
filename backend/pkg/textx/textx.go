// Package textx 限制用户可见文本的长度。
package textx

import "strings"

// TruncateRunes 保留最多 limit 个 Unicode 码点，供展示层决定是否追加省略号。
func TruncateRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	count := 0
	for offset := range text {
		if count == limit {
			text = text[:offset]
			break
		}
		count++
	}
	return strings.ToValidUTF8(text, "�")
}

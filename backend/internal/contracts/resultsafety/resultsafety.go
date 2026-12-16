// Package resultsafety 定义用户可见结果中的敏感字段和文本规则。
package resultsafety

import (
	"slices"
	"strings"

	"chaimir/pkg/privacy"
)

var keySeparators = strings.NewReplacer("-", "", "_", "")

var resultSensitiveKeyMarkers = []string{
	"answer",
	"solution",
	"judgeconfig",
	"testcases",
	"flag",
	"suitesource",
}

// IsResultSensitiveKey 判断字段是否不得进入用户可见结果。
func IsResultSensitiveKey(key string) bool {
	key = normalizeKey(key)
	return privacy.IsCredentialKey(key) || containsResultKeyMarker(key)
}

// ContainsResultSensitiveText 判断文本中是否包含答案、flag 或私钥片段。
func ContainsResultSensitiveText(value string) bool {
	lower := strings.ToLower(value)
	return strings.Contains(lower, "-----begin") || privacy.IsCredentialKey(value) || containsResultKeyMarker(normalizeKey(value))
}

func normalizeKey(key string) string { return keySeparators.Replace(strings.ToLower(key)) }

func containsResultKeyMarker(key string) bool {
	return slices.ContainsFunc(resultSensitiveKeyMarkers, func(marker string) bool { return strings.Contains(key, marker) })
}

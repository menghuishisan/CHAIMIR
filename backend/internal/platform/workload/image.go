package workload

import (
	"regexp"
	"strings"
)

var imageDigestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ImageDigest 提取完整 SHA-256 摘要，引用无摘要或格式错误时返回空值。
func ImageDigest(imageURL string) string {
	repository, digest, ok := strings.Cut(imageURL, "@")
	if !ok || repository == "" || !imageDigestPattern.MatchString(digest) {
		return ""
	}
	return digest
}

func ImageDisplayVersion(imageURL string) string {
	digest := ImageDigest(imageURL)
	if digest == "" {
		return "unverified"
	}
	return "sha256-" + strings.TrimPrefix(digest, "sha256:")[:16]
}

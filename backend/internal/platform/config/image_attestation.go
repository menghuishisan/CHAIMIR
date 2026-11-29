package config

import (
	"regexp"
	"strings"
)

var imageDigestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func (p PlatformImageAttestation) admitted(registry string) bool {
	repo, digest, ok := strings.Cut(p.ImageURL, "@")
	return ok && registry != "" && strings.HasPrefix(repo, registry+"/") && len(repo) > len(registry)+1 &&
		digest == p.Digest && imageDigestPattern.MatchString(digest) && p.CosignVerified && strings.EqualFold(p.TrivyStatus, "passed")
}

// AttestedDigest 返回当前允许执行的精确镜像摘要。空值表示拒绝。
func (c SandboxConfig) AttestedDigest(imageURL string) string {
	for _, p := range c.PlatformImageAttestations {
		if p.ImageURL == imageURL && p.admitted(c.ImageRegistry) {
			return p.Digest
		}
	}
	return ""
}

// AttestedImage 按清单顺序为平台目录选择指定仓库的可用镜像。
func (c SandboxConfig) AttestedImage(repository string) (string, bool) {
	prefix := c.ImageRegistry + "/" + repository + "@"
	for _, p := range c.PlatformImageAttestations {
		if strings.HasPrefix(p.ImageURL, prefix) && p.admitted(c.ImageRegistry) {
			return p.ImageURL, true
		}
	}
	return "", false
}

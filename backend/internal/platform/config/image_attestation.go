package config

import (
	"strings"

	"chaimir/internal/platform/workload"
)

func (p PlatformImageAttestation) admitted(registry string) bool {
	prefix := registry + "/"
	digest := workload.ImageDigest(p.ImageURL)
	return registry != "" && strings.HasPrefix(p.ImageURL, prefix) && !strings.HasPrefix(p.ImageURL, prefix+"@") &&
		digest != "" && digest == p.Digest && p.CosignVerified && strings.EqualFold(p.TrivyStatus, "passed")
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

// AdmittedImageURLs returns the exact addresses accepted by the image gate.
func (c SandboxConfig) AdmittedImageURLs() []string {
	urls := make([]string, 0, len(c.PlatformImageAttestations))
	for _, proof := range c.PlatformImageAttestations {
		if proof.admitted(c.ImageRegistry) {
			urls = append(urls, proof.ImageURL)
		}
	}
	return urls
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

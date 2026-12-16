// Package prepull 统一预拉取闭包的收集、校验与去重。
package prepull

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"path"
	"slices"
	"strings"

	"chaimir/internal/platform/workload"

	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
)

// ImageSpec 描述一个镜像的真实预拉取与最小自检声明。
type ImageSpec struct {
	ImageURL        string
	Command         []string
	Hold            bool
	EphemeralMounts []workload.EphemeralMountSpec
}

// Collect 校验并去重相同执行环境的自检，保留首次出现顺序，不改写输入。
func Collect(specs []ImageSpec) ([]ImageSpec, error) {
	out := make([]ImageSpec, 0, len(specs))
	seen := make(map[string]struct{}, len(specs))
	for _, spec := range specs {
		imageURL := strings.TrimSpace(spec.ImageURL)
		if workload.ImageDigest(imageURL) == "" {
			return nil, fmt.Errorf("预拉取镜像必须固定为完整 SHA-256 摘要")
		}
		if !workload.ValidCommand(spec.Command) {
			return nil, fmt.Errorf("预拉取镜像 %s 自检命令无效", imageURL)
		}
		mounts, err := canonicalMounts(spec.EphemeralMounts)
		if err != nil {
			return nil, fmt.Errorf("预拉取镜像 %s 临时目录无效: %w", imageURL, err)
		}
		item := ImageSpec{ImageURL: imageURL, Command: slices.Clone(spec.Command), Hold: spec.Hold, EphemeralMounts: mounts}
		key, err := imageSpecKey(item)
		if err != nil {
			return nil, fmt.Errorf("预拉取镜像 %s 去重身份编码失败: %w", imageURL, err)
		}
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, item)
	}
	return out, nil
}

func imageSpecKey(spec ImageSpec) (string, error) {
	encoded, err := jsonv2.Marshal(spec,
		jsonv2.Deterministic(true),
		jsonv2.FormatNilSliceAsNull(true),
		jsontext.EscapeForHTML(true),
	)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func canonicalMounts(mounts []workload.EphemeralMountSpec) ([]workload.EphemeralMountSpec, error) {
	out := make([]workload.EphemeralMountSpec, 0, len(mounts))
	byName := make(map[string]string, len(mounts))
	byPath := make(map[string]string, len(mounts))
	for _, mount := range mounts {
		name, mountPath := strings.TrimSpace(mount.Name), strings.TrimSpace(mount.MountPath)
		cleanPath := path.Clean(mountPath)
		if len(k8svalidation.IsDNS1123Label(name)) != 0 || mountPath == "" || strings.ContainsAny(mountPath, "\x00\r\n") || !path.IsAbs(mountPath) || cleanPath != mountPath || mountPath == "/" {
			return nil, fmt.Errorf("目录名称与绝对规范路径必须有效")
		}
		if previousPath, exists := byName[name]; exists {
			if previousPath != mountPath {
				return nil, fmt.Errorf("目录名称重复且指向不同路径")
			}
			continue
		}
		if previousName, exists := byPath[mountPath]; exists {
			return nil, fmt.Errorf("目录路径重复: %s 和 %s", previousName, name)
		}
		byName[name] = mountPath
		byPath[mountPath] = name
		out = append(out, workload.EphemeralMountSpec{Name: name, MountPath: mountPath})
	}
	slices.SortFunc(out, func(a, b workload.EphemeralMountSpec) int {
		return strings.Compare(a.Name+"\x00"+a.MountPath, b.Name+"\x00"+b.MountPath)
	})
	return out, nil
}

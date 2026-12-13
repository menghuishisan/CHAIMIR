// Package prepull 统一预拉取闭包的收集、校验与去重。
package prepull

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"slices"
	"strings"

	"chaimir/internal/platform/workload"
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
		if imageURL == "" {
			continue
		}
		if !workload.ValidCommand(spec.Command) {
			return nil, fmt.Errorf("预拉取镜像 %s 自检命令无效", imageURL)
		}
		item := ImageSpec{ImageURL: imageURL, Command: slices.Clone(spec.Command), Hold: spec.Hold, EphemeralMounts: canonicalMounts(spec.EphemeralMounts)}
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

func canonicalMounts(mounts []workload.EphemeralMountSpec) []workload.EphemeralMountSpec {
	var out []workload.EphemeralMountSpec
	seen := map[string]struct{}{}
	for _, mount := range mounts {
		name, mountPath := strings.TrimSpace(mount.Name), strings.TrimSpace(mount.MountPath)
		if name == "" || mountPath == "" {
			continue
		}
		key := name + "\x00" + mountPath
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, workload.EphemeralMountSpec{Name: name, MountPath: mountPath})
	}
	slices.SortFunc(out, func(a, b workload.EphemeralMountSpec) int {
		return strings.Compare(a.Name+"\x00"+a.MountPath, b.Name+"\x00"+b.MountPath)
	})
	return out
}

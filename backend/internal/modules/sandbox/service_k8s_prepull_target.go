package sandbox

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"chaimir/internal/platform/config"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	scheduling "k8s.io/component-helpers/scheduling/corev1"
	"k8s.io/klog/v2"
)

// PrepullNode 用节点 UID 区分同名节点的不同代次。
type PrepullNode struct {
	Name string `json:"name"`
	UID  string `json:"uid"`
}

// PrepullTarget 固定一次准备所覆盖的实际节点集合；Key 同时约束集群和调度配置。
type PrepullTarget struct {
	Key   string
	Nodes []PrepullNode
}

// CurrentPrepullTarget 从当前集群读取身份，不能从节点数量或服务器地址推断集群归属。
func (o *K8sOrchestrator) CurrentPrepullTarget(ctx context.Context) (PrepullTarget, error) {
	return readPrepullTarget(ctx, o.client.Clientset(), o.cfg)
}

func readPrepullTarget(ctx context.Context, cs kubernetes.Interface, cfg config.SandboxConfig) (PrepullTarget, error) {
	namespace, err := cs.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return PrepullTarget{}, fmt.Errorf("读取预拉取集群身份失败: %w", err)
	}
	if namespace.UID == "" {
		return PrepullTarget{}, fmt.Errorf("预拉取集群身份为空")
	}
	nodes, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{LabelSelector: labels.SelectorFromSet(cfg.SandboxNodeSelector).String()})
	if err != nil {
		return PrepullTarget{}, fmt.Errorf("读取预拉取目标节点失败: %w", err)
	}
	tolerations := sandboxTolerations(cfg.SandboxNodeTolerations)
	target := PrepullTarget{Nodes: make([]PrepullNode, 0, len(nodes.Items))}
	for _, node := range nodes.Items {
		if node.DeletionTimestamp != nil || node.Spec.Unschedulable {
			continue
		}
		// 健康状态的临时 taint 由 DaemonSet 原生容忍；持续故障通过实际 Pod 就绪阻断。
		_, untolerated := scheduling.FindMatchingUntoleratedTaint(klog.FromContext(ctx), node.Spec.Taints, tolerations, func(t *corev1.Taint) bool {
			switch t.Key {
			case corev1.TaintNodeNotReady, corev1.TaintNodeUnreachable, corev1.TaintNodeDiskPressure, corev1.TaintNodeMemoryPressure, corev1.TaintNodePIDPressure:
				return false
			}
			return t.Effect == corev1.TaintEffectNoSchedule || t.Effect == corev1.TaintEffectNoExecute
		}, false)
		if untolerated {
			continue
		}
		if node.Name == "" || node.UID == "" {
			return PrepullTarget{}, fmt.Errorf("预拉取目标节点身份不完整")
		}
		target.Nodes = append(target.Nodes, PrepullNode{Name: node.Name, UID: string(node.UID)})
	}
	if len(target.Nodes) == 0 {
		return PrepullTarget{}, fmt.Errorf("没有可调度的预拉取目标节点")
	}
	slices.SortFunc(target.Nodes, func(a, b PrepullNode) int { return strings.Compare(a.Name, b.Name) })
	// 容忍顺序不影响调度，排序后再计算身份，避免仅重排配置引发不必要的重验。
	slices.SortFunc(tolerations, compareToleration)
	tolerations = slices.CompactFunc(tolerations, func(a, b corev1.Toleration) bool {
		return compareToleration(a, b) == 0
	})
	selector := make(map[string]string, len(cfg.SandboxNodeSelector))
	maps.Copy(selector, cfg.SandboxNodeSelector)
	identity, err := json.Marshal(struct {
		ClusterUID  string
		Selector    map[string]string
		Tolerations []corev1.Toleration
		Nodes       []PrepullNode
	}{string(namespace.UID), selector, tolerations, target.Nodes})
	if err != nil {
		return PrepullTarget{}, err
	}
	sum := sha256.Sum256(identity)
	target.Key = hex.EncodeToString(sum[:])
	return target, nil
}

func compareToleration(a, b corev1.Toleration) int {
	return cmp.Or(
		cmp.Compare(a.Key, b.Key),
		cmp.Compare(a.Operator, b.Operator),
		cmp.Compare(a.Value, b.Value),
		cmp.Compare(a.Effect, b.Effect),
		compareTolerationSeconds(a.TolerationSeconds, b.TolerationSeconds),
	)
}

func compareTolerationSeconds(a, b *int64) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return -1
	case b == nil:
		return 1
	default:
		return cmp.Compare(*a, *b)
	}
}

func prepullTargetAffinity(target PrepullTarget) *corev1.Affinity {
	terms := make([]corev1.NodeSelectorTerm, 0, len(target.Nodes))
	for _, node := range target.Nodes {
		terms = append(terms, corev1.NodeSelectorTerm{MatchFields: []corev1.NodeSelectorRequirement{{
			Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{node.Name},
		}}})
	}
	return &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: terms}}}
}

func prepullPodsCoverTarget(pods []corev1.Pod, target PrepullTarget) bool {
	ready := make(map[string]struct{}, len(target.Nodes))
	for _, pod := range pods {
		if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
			continue
		}
		for _, condition := range pod.Status.Conditions {
			if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
				ready[pod.Spec.NodeName] = struct{}{}
			}
		}
	}
	for _, node := range target.Nodes {
		if _, ok := ready[node.Name]; !ok {
			return false
		}
	}
	return true
}

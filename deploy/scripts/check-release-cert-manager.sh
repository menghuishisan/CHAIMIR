#!/usr/bin/env bash
# Read the foundation of this release from stdin; never render it again.
set -euo pipefail
context="${1:?missing release context}"
namespace=cert-manager
deadline=$((SECONDS + 300))

fail() { echo "prod-saas 证书前置检查失败: $1" >&2; exit 1; }
budget() { (( SECONDS < deadline )) || fail '超过 300 秒总预算'; }
kube() {
  local remaining=$((deadline - SECONDS))
  budget
  (( remaining <= 10 )) || remaining=10
  kubectl --context "$context" --request-timeout="${remaining}s" "$@" 2>/dev/null
}

binding=$(jq -ers '
  def dns_name:
    type == "string" and length <= 253 and
    test("\\A[a-z0-9]([a-z0-9-]*[a-z0-9])?(\\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*\\z");
  [ .[] | .[] | select(.kind == "Ingress") ]
  | select(all(.[]; (.metadata.annotations // {}) | keys |
      all(.[]; . != "cert-manager.io/issuer" and . != "cert-manager.io/issuer-kind" and
        . != "cert-manager.io/issuer-group" and . != "kubernetes.io/tls-acme")))
  | map(select((.metadata.annotations // {}) | has("cert-manager.io/cluster-issuer")))
  | select(length == 1) | .[0]
  | [.metadata.annotations["cert-manager.io/cluster-issuer"], .spec.ingressClassName]
  | select(all(.[]; dns_name)) | @tsv
' 2>/dev/null | tr -d '\r') || fail '渲染结果必须声明唯一有效的 ClusterIssuer 和 IngressClass 引用'
IFS=$'\t' read -r issuer ingress_class <<< "$binding"

kube get namespace "$namespace" >/dev/null || fail '无法读取 cert-manager 命名空间'
kube get ingressclass.networking.k8s.io "$ingress_class" >/dev/null || fail "无法读取 IngressClass/$ingress_class"
kube get crd clusterissuers.cert-manager.io certificates.cert-manager.io certificaterequests.cert-manager.io >/dev/null || fail 'cert-manager CRD 不可用'

for name in cert-manager cert-manager-cainjector cert-manager-webhook; do
  budget
  remaining=$((deadline - SECONDS))
  kube -n "$namespace" wait --for=condition=Available "deployment/$name" --timeout="${remaining}s" >/dev/null || fail "$name 未达到 Available"
  deployment=$(kube -n "$namespace" get "deployment.apps/$name" -o json) || fail "无法读取 $name"
  jq -e --arg name "$name" --arg ns "$namespace" '
    .apiVersion == "apps/v1" and .kind == "Deployment" and
    .metadata.name == $name and .metadata.namespace == $ns and .metadata.deletionTimestamp == null and
    (.metadata.generation | type == "number" and . > 0) and .status.observedGeneration == .metadata.generation and
    ([.status.conditions[]? | select(.type == "Available") | .status] == ["True"]) and
    (.spec.template.spec | (.containers | type == "array" and length > 0) and
      all((.containers[], .initContainers[]?); .image | type == "string" and
        test("\\A[^[:space:]@]+@sha256:[0-9a-f]{64}\\z")))
  ' <<< "$deployment" >/dev/null 2>&1 || fail "$name 状态未就绪或镜像未按 digest 固定"
done

current=$(kube get clusterissuers.v1.cert-manager.io "$issuer" -o json) || fail "无法读取 ClusterIssuer/$issuer"
jq -e --arg issuer "$issuer" '
  .apiVersion == "cert-manager.io/v1" and .kind == "ClusterIssuer" and
  .metadata.name == $issuer and (.metadata.namespace // "") == "" and .metadata.deletionTimestamp == null and
  (.metadata.generation | type == "number" and . > 0) and
  (.metadata.generation as $generation |
    [.status.conditions[]? | select(.type == "Ready") | [.status, .observedGeneration]] == [["True", $generation]])
' <<< "$current" >/dev/null 2>&1 || fail "ClusterIssuer/$issuer 的当前配置未 Ready"
budget
echo "prod-saas 证书前置已就绪: ClusterIssuer/$issuer"

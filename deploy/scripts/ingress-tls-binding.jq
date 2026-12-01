def dns_label: "[a-z0-9]([a-z0-9-]*[a-z0-9])?";
def namespace_name:
  type == "string" and length <= 63 and test("\\A\(dns_label)\\z");
def dns_subdomain:
  type == "string" and length <= 253 and test("\\A\(dns_label)(\\.\(dns_label))*\\z");
def issuer_binding:
  if all(.[]; (.metadata.annotations // {}) | keys |
      all(.[]; IN("cert-manager.io/issuer", "cert-manager.io/issuer-kind",
        "cert-manager.io/issuer-group", "kubernetes.io/tls-acme") | not))
  then map(select((.metadata.annotations // {}) | has("cert-manager.io/cluster-issuer")))
    | if length == 1 then .[0] | {
        clusterIssuer: .metadata.annotations["cert-manager.io/cluster-issuer"],
        ingressClass: .spec.ingressClassName
      } | select(all(.[]; dns_subdomain)) else empty end
  else empty end
  // error("渲染结果必须声明唯一有效的 ClusterIssuer 和 IngressClass 引用");

map(select(.kind == "Ingress")) as $ingresses
| [$ingresses[] | . as $ingress
  | [.spec.rules[]?.host] as $rules
  | [.spec.tls[]?] as $tls
  | if (.apiVersion != "networking.k8s.io/v1" or (.metadata.namespace | namespace_name | not) or
        ($rules | length) == 0 or ($tls | length) == 0 or
        any($tls[]; (.secretName | dns_subdomain | not) or (.hosts | type) != "array" or
          (.hosts | length) == 0 or any(.hosts[]; dns_subdomain | not)) or
        ($rules - ($tls | map(.hosts[])) | length) != 0)
    then error("invalid Ingress TLS binding: \($ingress.metadata.name)")
    else $tls[] | {namespace: $ingress.metadata.namespace, secret: .secretName, hosts}
    end]
| group_by([.namespace, .secret])
| if length != 1 then error("expected one shared Ingress TLS Secret")
  else .[0] | {namespace: .[0].namespace, secret: .[0].secret, hosts: (map(.hosts[]) | unique)} end
| if $requireClusterIssuer then . + ($ingresses | issuer_binding) else . end

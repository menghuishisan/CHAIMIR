#!/bin/sh
set -eu

rendered=$(cat)
daemonsets=$(printf '%s\n' "$rendered" | yq ea '[select(.apiVersion == "apps/v1" and .kind == "DaemonSet" and .metadata.namespace == "kube-system" and .metadata.name == "cilium-envoy")] | length' -)
containers=$(printf '%s\n' "$rendered" | yq ea '[select(.apiVersion == "apps/v1" and .kind == "DaemonSet" and .metadata.namespace == "kube-system" and .metadata.name == "cilium-envoy") | .spec.template.spec.containers[] | select(.name == "cilium-envoy")] | length' -)
if [ "$daemonsets" != 1 ] || [ "$containers" != 1 ]; then
    echo 'Cilium chart must render exactly one kube-system cilium-envoy DaemonSet and container' >&2
    exit 1
fi

secured=$(printf '%s\n' "$rendered" | yq ea '
    (select(.apiVersion == "apps/v1" and .kind == "DaemonSet" and .metadata.namespace == "kube-system" and .metadata.name == "cilium-envoy") | .spec.template.spec.hostNetwork) = true |
    (select(.apiVersion == "apps/v1" and .kind == "DaemonSet" and .metadata.namespace == "kube-system" and .metadata.name == "cilium-envoy") | .spec.template.spec.containers[] | select(.name == "cilium-envoy") | .securityContext) *= {
        "privileged": false,
        "allowPrivilegeEscalation": false,
        "readOnlyRootFilesystem": true,
        "runAsUser": 0,
        "capabilities": {"drop": ["ALL"], "add": ["NET_ADMIN", "BPF"]}
    }
' -)

daemonsets=$(printf '%s\n' "$secured" | yq ea '[select(.apiVersion == "apps/v1" and .kind == "DaemonSet" and .metadata.namespace == "kube-system" and .metadata.name == "cilium-envoy") | select(.spec.template.spec.hostNetwork == true) | .spec.template.spec.containers[] | select(.name == "cilium-envoy" and .securityContext.privileged == false and .securityContext.allowPrivilegeEscalation == false and .securityContext.readOnlyRootFilesystem == true and .securityContext.runAsUser == 0 and (.securityContext.capabilities.drop | join(",")) == "ALL" and (.securityContext.capabilities.add | join(",")) == "NET_ADMIN,BPF")] | length' -)
if [ "$daemonsets" != 1 ]; then
    echo 'Cilium Envoy security post-render validation failed' >&2
    exit 1
fi
printf '%s\n' "$secured"

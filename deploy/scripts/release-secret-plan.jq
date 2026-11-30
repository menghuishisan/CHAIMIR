def nonempty: type == "string" and length > 0;
def namespace_name: type == "string" and length <= 63 and test("^[a-z0-9]([a-z0-9-]*[a-z0-9])?$");
def resource_name: type == "string" and length <= 253 and test("^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$");
[.foundation[] | select(.kind == "ExternalSecret")
 | if (.apiVersion != "external-secrets.io/v1" or
       (.metadata.name | resource_name | not) or (.metadata.namespace | namespace_name | not) or
       (.spec.target.name | resource_name | not) or .spec.target.creationPolicy != "Owner" or
       (.spec.secretStoreRef.name | resource_name | not) or
       ((.spec.target.template.type // "Opaque") | nonempty | not) or
       ((.spec.secretStoreRef.kind // "SecretStore") | IN("SecretStore", "ClusterSecretStore") | not) or
       ((.spec.refreshPolicy // "Periodic") | IN("Periodic", "OnChange") | not) or
       ((.spec.refreshInterval // "1h") | test("^(0([.]0+)?(ns|us|µs|ms|s|m|h))+$|^0$")) or
       .spec.dataFrom != null or .spec.target.template.data != null or
       .spec.target.template.templateFrom != null or .spec.target.manifest != null or
       (.spec.data | type) != "array" or (.spec.data | length) == 0 or
       any(.spec.data[]; (.secretKey | type) != "string" or (.secretKey | test("^[A-Za-z0-9_.-]+$") | not) or
         (.remoteRef.key | nonempty | not) or .sourceRef != null) or
       ([.spec.data[].secretKey] | length) != ([.spec.data[].secretKey] | unique | length))
   then error("unsupported release secret mapping") else . end
 | {namespace: .metadata.namespace, name: .metadata.name, target: .spec.target.name,
    store: .spec.secretStoreRef.name, storeKind: (.spec.secretStoreRef.kind // "SecretStore"),
    type: (.spec.target.template.type // "Opaque"), keys: ([.spec.data[].secretKey] | sort)}]
| if length == 0 or (map([.namespace, .name]) | unique | length) != length or
     (map([.namespace, .target]) | unique | length) != length
  then error("missing or conflicting release secret mappings") else . end

def exactly_one($what):
  if type == "array" and length == 1 then .[0] else error("expected exactly one \($what)") end;

def int32($what; $min):
  if type == "number" and . >= $min and . <= 2147483647 and floor == . then .
  else error("invalid integer: \($what)") end;

def budget_int($key; $min):
  .[$key] | if type == "string" and test("\\A[0-9]+\\z") then tonumber | int32($key; $min)
  else error("invalid integer: \($key)") end;

. as $release
| "chaimir-system" as $namespace
| [$release.app[] | select(.kind == "Deployment" and .metadata.namespace == $namespace and .metadata.name == "chaimir-backend")]
| exactly_one("backend Deployment") as $deployment
| [$deployment.spec.template.spec.containers[]? | select(.name == "server")]
| exactly_one("backend server container") as $server
| ($server.envFrom | exactly_one("backend envFrom source")
   | if (.prefix // "") == "" and .secretRef == null and (.configMapRef.optional // false) == false
        and (.configMapRef.name | type == "string" and length > 0)
     then .configMapRef.name else error("expected a required, unprefixed backend ConfigMap reference") end) as $ref
| [$release.foundation[] | select(.kind == "ConfigMap" and .metadata.namespace == $namespace and .metadata.name == $ref)]
| (exactly_one("referenced backend ConfigMap") | .data) as $data
| {PG_APP_MAX_CONNS: 1, PG_PRIV_MAX_CONNS: 1, PG_DATABASE_MAX_CONNECTIONS: 1,
   PG_RESERVED_CONNECTIONS: 0, PG_CONNECTION_SAFETY_MARGIN: 0} as $minimums
| [$server.env[]?.name | strings | select(. as $name | $minimums | has($name))]
| if length != 0 then error("backend env overrides PostgreSQL budget: \(join(", "))") else . end
| [$release.app[] | select(.kind == "HorizontalPodAutoscaler" and .metadata.namespace == $namespace and
     .spec.scaleTargetRef.kind == "Deployment" and .spec.scaleTargetRef.name == $deployment.metadata.name)]
| (if length == 0 then 0 else
     exactly_one("HPA targeting the backend Deployment")
     | if .spec.scaleTargetRef.apiVersion == $deployment.apiVersion then
         .spec.maxReplicas | int32("HPA maxReplicas"; 1)
       else error("invalid backend HPA target API version") end
   end) as $hpa_max
| [($deployment.spec.replicas | int32("backend Deployment replicas"; 0)), $hpa_max] | max as $replicas
| ($minimums | with_entries(.key as $key | .value as $min | .value = ($data | budget_int($key; $min)))) as $budget
| ($budget.PG_APP_MAX_CONNS + $budget.PG_PRIV_MAX_CONNS) as $per_replica
| $budget.PG_DATABASE_MAX_CONNECTIONS as $database
| ($budget.PG_RESERVED_CONNECTIONS + $budget.PG_CONNECTION_SAFETY_MARGIN) as $reserved
# Bound the product before multiplying so all computed integers are exact in jq.
| if $replicas > (($database - $reserved) / $per_replica | floor) then
    error("PostgreSQL connection budget exceeded: replicas=\($replicas), perReplica=\($per_replica), reservedAndMargin=\($reserved), database=\($database)")
  else
    "PostgreSQL connection budget: replicas=\($replicas), total=\($replicas * $per_replica + $reserved)/\($database)"
  end

#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
repo=$(cd .. && pwd -P)
tmp=$(mktemp -d)
fixture="$tmp/repository"
cleanup() {
  if [[ -d $fixture && ! -L $fixture && $(cd -- "$fixture" && pwd -P) == "$(cd -- "$tmp" && pwd -P)/repository" ]]; then
    find "$fixture" -depth -delete
  fi
  rm -f -- "$tmp/lock" "$tmp/render" "$tmp/bin/kubectl" "$tmp/bin/kubectl.cmd" "$tmp/snapshot.yaml" "$tmp/kubeconfig" "$tmp/dangling-kubeconfig" "$tmp/ingress-kubeconfig" "$tmp/school kubeconfig" "$tmp/cosign.pub" "$tmp/tls.crt" "$tmp/component-trace" "$tmp/component.env" "$tmp/recovery-trace" "$tmp/metrics-trace" "$tmp/pull-trace" "$tmp/pull.env" "$tmp/config.json" "$tmp/cilium-pull.ps1"
  rmdir -- "$tmp/bin" "$tmp"
}
trap cleanup EXIT
mkdir "$tmp/bin"
mkdir "$fixture"
(
  cd "$repo"
  git ls-files --cached --others --exclude-standard -z -- deploy images/lib/ImageMetadata.psm1 images/infra/external-secrets/manifest.yaml |
    while IFS= read -r -d '' file; do [[ ! -f $file ]] || printf '%s\0' "$file"; done |
    xargs -0 cp --parents -t "$fixture" --
)
(cd "$repo" && cp --parents -t "$fixture" -- deploy/Makefile deploy/config/supply-chain-tools.env deploy/image-supply-chain.compose.yaml deploy/charts/harbor/bootstrap.lock.json deploy/scripts/gvisor-runtime.ps1 deploy/scripts/gvisor-check.ps1 deploy/scripts/prepare-harbor-bootstrap.ps1 deploy/scripts/lib/GvisorRuntime.psm1 deploy/tests/gvisor-lifecycle.ps1 deploy/scripts/extract-gvisor-bundle.py deploy/scripts/lib/KindNodeImage.psm1 deploy/tests/kind-node-image.ps1 deploy/components/gvisor/process-limits.json deploy/components/gvisor/runsc.toml deploy/scripts/cilium-security-post-renderer.sh deploy/helm-plugins/chaimir-cilium-security/plugin.yaml images/lib/ImageMetadata.psm1 images/infra/gvisor/manifest.yaml images/infra/kind-node/manifest.yaml)
cd "$fixture/deploy"
lock="$fixture/images/image-digests.lock"
digest="sha256:$(printf '%064d' 1)"
for image in infra/external-secrets infra/ingress-nginx infra/kube-webhook-certgen base/chain-tools tool/workspace infra/snapshot-controller; do
  printf '%s %s\n' "$image" "$digest" >> "$lock"
done
dry_run() { make -n "$@" > "$tmp/render" 2>&1; }
(
  tool_lock=config/supply-chain-tools.env
  scanner_lock=ci/trivy.env
  for lock_file in "$tool_lock" "$scanner_lock"; do
    while IFS='=' read -r key value; do
      [[ $key == SUPPLY_CHAIN_* ]] || continue
      export "EXPECTED_$key=${value%$'\r'}" "$key=ignored.example.test/mutable:environment"
    done < "$lock_file"
  done
  docker() {
    [[ $1 == compose && $8 == run && $9 == --rm ]] || return 97
    local key expected
    for key in SUPPLY_CHAIN_HELM_IMAGE SUPPLY_CHAIN_COSIGN_IMAGE SUPPLY_CHAIN_TRIVY_IMAGE \
        SUPPLY_CHAIN_TRIVY_DB_REPOSITORY SUPPLY_CHAIN_TRIVY_JAVA_DB_REPOSITORY; do
      expected="EXPECTED_$key"
      [[ ${!key} == "${!expected}" ]] || return 98
    done
    printf 'tool:%s\n' "${10}"
  }
  export -f docker
  run_tools() {
    make '.SHELLFLAGS=--noprofile -c' supply-chain-tools-check \
      SUPPLY_CHAIN_HELM_IMAGE=ignored.example.test/helm:command-line \
      SUPPLY_CHAIN_TRIVY_IMAGE=ignored.example.test/trivy:command-line \
      compose-tool-env=ignored SUPPLY_CHAIN_COMPOSE=false > "$tmp/render" 2>&1
  }
  run_tools || { cat "$tmp/render" >&2; exit 1; }
  [[ $(tr -d '\r' < "$tmp/render" | sed -n '/^tool:/p' | paste -sd ' ' -) == 'tool:trivy tool:cosign tool:helm' ]]
  for lock_file in "$tool_lock" "$scanner_lock"; do
    mv -- "$lock_file" "$lock_file.saved"
    for invalid in missing mutable; do
      if [[ $invalid == mutable ]]; then
        sed 's/@sha256:[a-f0-9]\{64\}/:mutable/g' "$lock_file.saved" > "$lock_file"
      fi
      if run_tools || grep -q '^tool:' "$tmp/render"; then
        cat "$tmp/render" >&2
        exit 1
      fi
      grep -Fq "${lock_file##*/}" "$tmp/render"
    done
    mv -f -- "$lock_file.saved" "$lock_file"
  done
  echo 'PASS Make uses only repository tool locks and rejects bad input before Compose'
)
(
  kubectl() {
    [[ $# == 2 && $1 == kustomize && $2 == overlays/* ]] || return 99
    printf 'render:%s\n' "${2#overlays/}" >&2
    printf 'manifest:%s\n' "${2#overlays/}"
    if [[ $2 == overlays/staging && $VALIDATE_CASE == render-error ]]; then return 42; fi
  }
  kubeconform() {
    [[ $* == '-strict -ignore-missing-schemas -summary' ]] || return 99
    local manifest
    IFS= read -r manifest && [[ $manifest == manifest:* ]] || return 99
    printf 'validate:%s\n' "${manifest#manifest:}" >&2
    if [[ $manifest == manifest:staging && $VALIDATE_CASE == schema-error ]]; then return 43; fi
  }
  export -f kubectl kubeconform
  verify_trace() {
    local scenario=$1 goal=$2 expected=$3 status=0
    VALIDATE_CASE=$scenario make "$goal" > "$tmp/render" 2>&1 || status=$?
    if [[ $status == 0 && $scenario != success || $status != 0 && $scenario == success ||
          $(tr -d '\r' < "$tmp/render" | sed -n '/^\(render\|validate\):/p' | paste -sd ' ' -) != "$expected" ]]; then
      cat "$tmp/render" >&2
      return 1
    fi
  }
  verify_trace success render 'render:acceptance render:staging render:prod-saas render:prod-school'
  verify_trace success validate 'render:acceptance validate:acceptance render:staging validate:staging render:prod-saas validate:prod-saas render:prod-school validate:prod-school'
  verify_trace render-error render 'render:acceptance render:staging'
  grep -Fq 'Error 42' "$tmp/render"
  verify_trace render-error validate 'render:acceptance validate:acceptance render:staging'
  grep -Fq 'Error 42' "$tmp/render"
  verify_trace schema-error validate 'render:acceptance validate:acceptance render:staging validate:staging'
  grep -Fq 'Error 43' "$tmp/render"
  echo 'PASS overlay checks render once and stop at the first renderer or schema failure'
)
for host in Windows_NT Linux; do
  expected_shell=pwsh
  if [[ $host == Windows_NT ]]; then expected_shell=powershell; fi
  dry_run "OS=$host" image-attestations-generate
  grep -Eq "^$expected_shell -NoProfile .* -File scripts/image-attestations-generate\.ps1 .* -RefreshEnv " "$tmp/render"
done
dry_run external-secrets-up ingress-up metrics-up snapshot-up \
  INGRESS_NGINX_DIGEST=fixture-image INGRESS_WEBHOOK_CERTGEN_DIGEST=fixture-image \
  EXTERNAL_SECRETS_IMAGE=fixture-image EXTERNAL_SECRETS_VERSION=fixture-image GVISOR_CHECK_IMAGE=fixture-image \
  external-secrets-release-image=fixture-image ingress-controller-digest=fixture-image ingress-webhook-digest=fixture-image \
  chain-tools-image=fixture-image workspace-image=fixture-image external-secrets-version=fixture-image locked-image=fixture-image || { cat "$tmp/render" >&2; exit 1; }
if grep -Fq 'fixture-image' "$tmp/render"; then echo 'component recipe accepts an alternate image input' >&2; exit 1; fi
for image in infra/external-secrets base/chain-tools infra/snapshot-controller; do
  grep -Fq "$image@$digest" "$tmp/render"
done
grep -Fq "INGRESS_NGINX_DIGEST=$digest" "$tmp/render"
grep -Fq "INGRESS_WEBHOOK_CERTGEN_DIGEST=$digest" "$tmp/render"
grep -Eq 'helm upgrade --install ingress-nginx ingress-nginx/ingress-nginx --version [0-9]+\.[0-9]+\.[0-9]+' "$tmp/render"
grep -Fq -- '--kube-context kind-chaimir-cilium' "$tmp/render"
grep -Fq -- '--namespace ingress-nginx' "$tmp/render"
if grep -Fq -- '--namespace ingress-nginx --create-namespace' "$tmp/render"; then exit 1; fi
grep -Fq -- '-f /workspace/deploy/charts/ingress-nginx/values.yaml' "$tmp/render"
if grep -Eq -- '--set-string controller\.(image|admissionWebhooks\.patch\.image)\.(registry|image|tag)=' "$tmp/render"; then
  echo 'Ingress recipe overrides image metadata defined by chart values' >&2
  exit 1
fi
grep -Eq 'external-secrets/external-secrets --version "[0-9]+\.[0-9]+\.[0-9]+[^"]*"' "$tmp/render"
cp "$lock" "$tmp/lock"
alternate_lock="$tmp/lock"
if command -v cygpath >/dev/null; then alternate_lock=$(cygpath -am "$alternate_lock"); fi
printf 'base/chain-tools sha256:%064d\n' 2 >> "$lock"
if dry_run metrics-up "IMAGE_DIGEST_LOCK=$alternate_lock" "image-digest-lock=$alternate_lock"; then
  echo 'conflicting image lock accepted' >&2
  exit 1
fi
grep -Fq 'missing or invalid digest for base/chain-tools' "$tmp/render"
echo 'PASS component recipes reject alternate Make image and lock inputs'
SNAPSHOT_REAL_KUBECTL=$(command -v kubectl)
CSI_RENDERED="$tmp/snapshot.yaml"
isolated_kubeconfig="$tmp/kubeconfig"
dangling_kubeconfig="$tmp/dangling-kubeconfig"
school_kubeconfig="$tmp/school kubeconfig"
printf 'apiVersion: v1\nkind: Config\nclusters: []\ncontexts: []\nusers: []\n' > "$isolated_kubeconfig"
cp "$isolated_kubeconfig" "$school_kubeconfig"
printf 'apiVersion: v1\nkind: Config\ncurrent-context: kind-chaimir-cilium\ncontexts: []\n' > "$dangling_kubeconfig"
if command -v cygpath >/dev/null; then
  CSI_RENDERED=$(cygpath -am "$CSI_RENDERED")
  isolated_kubeconfig=$(cygpath -am "$isolated_kubeconfig")
  dangling_kubeconfig=$(cygpath -am "$dangling_kubeconfig")
  school_kubeconfig=$(cygpath -am "$school_kubeconfig")
fi
# The old context-name check succeeds even when the selected entry does not exist.
[[ $(KUBECONFIG="$dangling_kubeconfig" kubectl config current-context) == kind-chaimir-cilium ]]
if make "runtime-kubeconfig=$dangling_kubeconfig" runtime-kubeconfig-check > "$tmp/render" 2>&1; then
  echo 'kubeconfig with a dangling current context was accepted' >&2
  exit 1
fi
grep -Fq "$dangling_kubeconfig" "$tmp/render"
cat > "$dangling_kubeconfig" <<'YAML'
apiVersion: v1
kind: Config
current-context: kind-chaimir-cilium
contexts:
- name: kind-chaimir-cilium
  context:
    cluster: fixture
clusters:
- name: fixture
  cluster:
    server: https://fixture.invalid
YAML
make "runtime-kubeconfig=$dangling_kubeconfig" runtime-kubeconfig-check > "$tmp/render" 2>&1 || { cat "$tmp/render" >&2; exit 1; }
export SNAPSHOT_REAL_KUBECTL CSI_RENDERED
cat > "$tmp/bin/kubectl" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
policy_fixture='{"apiVersion":"policy.sigstore.dev/v1beta1","kind":"ClusterImagePolicy","metadata":{"name":"fixture-policy","uid":"fixture","generation":1},"spec":{"mode":"enforce"},"status":{"observedGeneration":1,"conditions":[{"type":"Ready","status":"True"}]}}'
if [[ -n ${COMPONENT_TRACE:-} ]]; then
  if [[ $KUBECONFIG != "$COMPONENT_CONFIG" ]]; then
    echo 'unexpected host kubeconfig' >&2
    exit 99
  fi
  case "$*" in
    'config current-context') echo context >> "$COMPONENT_TRACE"; echo "$COMPONENT_CONTEXT" ;;
    'config view --minify -o jsonpath='*)
      echo context >> "$COMPONENT_TRACE"
      case "$COMPONENT_CASE" in
        invalid) exit 42 ;;
        serverless) echo "$COMPONENT_CONTEXT" ;;
        wrong-local) printf 'school\nhttps://fixture.invalid' ;;
        *) printf '%s\nhttps://fixture.invalid' "$COMPONENT_CONTEXT" ;;
      esac ;;
    '-n external-secrets rollout status deployment/'*' --timeout=300s') echo rollout >> "$COMPONENT_TRACE" ;;
    'get crd externalsecrets.external-secrets.io secretstores.external-secrets.io') echo crd >> "$COMPONENT_TRACE" ;;
    '-n cosign-system create secret generic cosign-public-key '*) echo key >> "$COMPONENT_TRACE"; echo 'fixture key' ;;
    '-n cosign-system create configmap chaimir-registry-ca '*) echo ca >> "$COMPONENT_TRACE"; echo 'fixture CA' ;;
    'get namespace cosign-system --ignore-not-found=true -o name') echo namespace >> "$COMPONENT_TRACE"; echo namespace/cosign-system ;;
    'apply -f -') cat >/dev/null; echo trust >> "$COMPONENT_TRACE" ;;
    'wait --for=condition=Established crd/clusterimagepolicies.policy.sigstore.dev --timeout=120s') echo wait >> "$COMPONENT_TRACE" ;;
    "--context $COMPONENT_CONTEXT --request-timeout="*)
      shift 3
      case "$*" in
        'create --dry-run=client --validate=false -f - -o json') cat >/dev/null; echo decode >> "$COMPONENT_TRACE" ;;
        '-n cosign-system rollout status deployment/policy-controller-webhook --timeout='*) echo rollout >> "$COMPONENT_TRACE"; exit 0 ;;
        'apply --dry-run=server -f - -o json') cat >/dev/null; echo dry-run >> "$COMPONENT_TRACE" ;;
        'apply -f - -o json') cat >/dev/null; echo policy >> "$COMPONENT_TRACE" ;;
        'get clusterimagepolicy fixture-policy -o json') echo ready >> "$COMPONENT_TRACE" ;;
        *) exit 99 ;;
      esac
      printf '%s\n' "$policy_fixture" ;;
    *) printf 'Unexpected component kubectl call: %s\n' "$*" >&2; exit 99 ;;
  esac
  exit 0
fi
if [[ -n ${PULL_TRACE:-} ]]; then
  explicit=false
  if [[ ${1:-} == --kubeconfig ]]; then
    [[ $2 == "$PULL_INGRESS_CONFIG" ]]
    explicit=true
    shift 2
  fi
  if [[ $PULL_CASE == cilium-* ]]; then [[ $explicit == true ]]
  elif [[ $explicit == false ]]; then [[ $KUBECONFIG == "$PULL_INGRESS_CONFIG" ]]; fi
  pinned=false
  scoped=false
  if [[ ${1:-} == --context ]]; then
    [[ $2 == kind-chaimir-cilium ]]
    shift 2
    pinned=true
    if [[ ${1:-} == --request-timeout=30s ]]; then shift; scoped=true; fi
  fi
  if [[ $* != 'config current-context' && $* != 'config view --minify -o jsonpath='* ]]; then [[ $pinned == true ]]; fi
  case "$*" in
    'config current-context'|'config view --minify -o jsonpath='*)
      if [[ $PULL_CASE == wrong-runtime-context ]]; then
        printf 'other-context\n'
      else
        printf 'kind-chaimir-cilium\n'
      fi
      if [[ $2 == view ]]; then printf 'https://fixture.invalid\n'; fi ;;
    'get nodes') ;;
    'apply -f base/namespaces/namespaces.yaml') printf 'static-namespaces\n' >> "$PULL_TRACE" ;;
    'create namespace external-secrets --dry-run=client -o yaml') printf 'namespace external-secrets\n' ;;
    'get namespace '*\ --ignore-not-found=true\ -o\ name)
      [[ $scoped == true && $explicit == true ]]
      printf 'probe-%s\n' "$3" >> "$PULL_TRACE"
      if [[ $PULL_CASE == cilium-probe-error ]]; then printf 'namespace/%s\n' "$3"; exit 48; fi
      if [[ $3 != ingress-nginx || $PULL_CASE == cilium-existing ]]; then printf 'namespace/%s\n' "$3"; fi ;;
    'apply -f '*ingress-nginx*namespace.yaml)
      [[ $scoped == true && $explicit == true ]]
      if [[ $PULL_CASE == cilium-* ]]; then
        [[ $3 == *charts*ingress-nginx*namespace.yaml && -f $3 ]]
      else
        [[ $3 == charts/ingress-nginx/namespace.yaml ]]
      fi
      printf 'namespace\n' >> "$PULL_TRACE"
      if [[ $PULL_CASE == namespace-error ]]; then exit 44; fi ;;
    '-n '*\ create\ secret\ generic\ chaimir-harbor-pull\ *)
      source_file=${7#--from-file=.dockerconfigjson=}
      if command -v cygpath >/dev/null; then source_file=$(cygpath -am "$source_file"); fi
      [[ $scoped == true && $explicit == true && $# == 11 && $7 == --from-file=.dockerconfigjson=* && $source_file == "$PULL_CREDENTIAL" &&
         $8 == --type=kubernetes.io/dockerconfigjson && $9 == --dry-run=client && ${10} == -o && ${11} == yaml ]]
      printf 'render-%s\n' "$2" >> "$PULL_TRACE"
      printf 'secret %s\n' "$2"
      if [[ $PULL_CASE == secret-render-error || $PULL_CASE == cilium-render-error && $2 == ingress-nginx ]]; then exit 45; fi ;;
    'label --local -f - app=chaimir module=sandbox chaimir.io/managed-by=chaimir-backend chaimir.io/purpose=image-pull -o yaml')
      manifest=$(tr -d '\r')
      [[ $scoped == true && $explicit == true && ${manifest#$'\xef\xbb\xbf'} == 'secret chaimir-prepull' ]]
      printf 'label-prepull\n' >> "$PULL_TRACE"
      printf 'secret chaimir-prepull-labelled\n'
      if [[ $PULL_CASE == label-error ]]; then exit 47; fi ;;
    'apply -f -')
      read -r kind target
      kind=${kind#$'\xef\xbb\xbf'}
      target=${target%$'\r'}
      if [[ $scoped == true ]]; then
        [[ $kind == secret ]] || { printf 'Unexpected Secret manifest kind: %q\n' "$kind" >&2; exit 1; }
        [[ $explicit == true ]]
      else
        [[ $kind == namespace ]]
      fi
      printf 'apply-%s\n' "$target" >> "$PULL_TRACE"
      if [[ $scoped == true && $PULL_CASE == secret-apply-error ]]; then exit 46; fi ;;
    '-n cosign-system rollout restart deployment/policy-controller-webhook') printf 'webhook-restart\n' >> "$PULL_TRACE" ;;
    '-n cosign-system rollout status deployment/policy-controller-webhook --timeout=180s') printf 'webhook-wait\n' >> "$PULL_TRACE" ;;
    '-n ingress-nginx rollout status deployment/ingress-nginx-controller --timeout=180s')
      [[ $KUBECONFIG == "$PULL_INGRESS_CONFIG" ]]; printf 'rollout\n' >> "$PULL_TRACE" ;;
    '-n ingress-nginx get deployment,service,ingressclass')
      [[ $KUBECONFIG == "$PULL_INGRESS_CONFIG" ]]; printf 'get\n' >> "$PULL_TRACE" ;;
    *) printf 'Unexpected pull projection kubectl call: %s\n' "$*" >&2; exit 1 ;;
  esac
  exit 0
fi
if [[ -n ${RECOVERY_TRACE:-} ]]; then
  [[ $KUBECONFIG == "$RECOVERY_CONFIG" ]] || { echo 'unexpected recovery kubeconfig' >&2; exit 99; }
  case "$*" in
    'config view --minify -o jsonpath='*)
      echo preflight >> "$RECOVERY_TRACE"
      if [[ $RECOVERY_CASE == wrong-context ]]; then printf 'school\nhttps://fixture.invalid\n'; else printf 'kind-chaimir-cilium\nhttps://fixture.invalid\n'; fi
      exit 0 ;;
    'config current-context') echo kind-chaimir-cilium; exit 0 ;;
    '--context kind-chaimir-cilium --request-timeout='*)
      shift 3
      case "$*" in
        'create --dry-run=client --validate=false -f - -o json') cat >/dev/null; echo policy >> "$RECOVERY_TRACE" ;;
        '-n cosign-system rollout status deployment/policy-controller-webhook --timeout='*) exit 0 ;;
        'apply --dry-run=server -f - -o json') cat >/dev/null ;;
        'get clusterimagepolicy fixture-policy -o json') ;;
        *) exit 99 ;;
      esac
      printf '%s\n' "$policy_fixture"
      exit 0 ;;
    '-n external-secrets rollout status deployment/'*' --timeout=300s') exit 0 ;;
    'get crd externalsecrets.external-secrets.io secretstores.external-secrets.io') echo eso >> "$RECOVERY_TRACE"; exit 0 ;;
  esac
  [[ ${1:-} == --context && $2 == kind-chaimir-cilium ]] || exit 99
  shift 2
  case "$*" in
    'get nodes') echo nodes >> "$RECOVERY_TRACE" ;;
    '-n chaimir-prepull get daemonset -o name')
      printf 'discover\n' >> "$RECOVERY_TRACE"
      if [[ $RECOVERY_CASE != empty ]]; then printf '%s\n' daemonset.apps/first daemonset.apps/second; fi
      if [[ $RECOVERY_CASE == discovery-error ]]; then exit 42; fi ;;
    '-n chaimir-prepull rollout status daemonset.apps/'*)
      [[ $# == 6 && $6 == --timeout=900s ]]
      printf '%s\n' "$5" >> "$RECOVERY_TRACE"
      if [[ $RECOVERY_CASE == rollout-error ]]; then exit 43; fi ;;
    '-n chaimir-system get statefulset/chaimir-backend deployment/chaimir-frontend deployment/chaimir-sandbox-rbac-provisioner'|'get runtimeclass gvisor') ;;
    '-n '*\ rollout\ status\ *--timeout=*) [[ $2 != chaimir-prepull ]] ;;
    *) printf 'Unexpected recovery kubectl call: %s\n' "$*" >&2; exit 1 ;;
  esac
  exit 0
fi
case "$*" in
  'kustomize components/csi-snapshotter') exec "$SNAPSHOT_REAL_KUBECTL" "$@" ;;
  'set image --local -f components/csi-snapshotter/snapshot-controller-deployment.yaml '*)
    if [[ ${SNAPSHOT_RENDER_FAIL:-} == 1 ]]; then exit 42; fi
    exec "$SNAPSHOT_REAL_KUBECTL" "$@" ;;
  'apply -f -') cat > "$CSI_RENDERED" ;;
  '-n kube-system rollout status deployment/snapshot-controller --timeout=180s') test -s "$CSI_RENDERED" ;;
  *) printf 'Unexpected snapshot kubectl call: %s\n' "$*" >&2; exit 1 ;;
esac
SH
chmod +x "$tmp/bin/kubectl"
run_snapshot() (
  unset KUBERNETES_SERVICE_HOST KUBERNETES_SERVICE_PORT
  PATH="$tmp/bin:$PATH" KUBECONFIG="$isolated_kubeconfig" make snapshot-up > "$tmp/render" 2>&1
)
: > "$lock"
if run_snapshot; then echo 'absent snapshot image accepted' >&2; exit 1; fi
grep -Fq 'missing or invalid digest for infra/snapshot-controller' "$tmp/render"
[[ ! -e "$CSI_RENDERED" ]]
printf 'infra/snapshot-controller %s\n' "$digest" "$digest" > "$lock"
if run_snapshot; then echo 'duplicate snapshot image accepted' >&2; exit 1; fi
grep -Fq 'missing or invalid digest for infra/snapshot-controller' "$tmp/render"
[[ ! -e "$CSI_RENDERED" ]]
printf 'infra/snapshot-controller %s\n' "$digest" > "$lock"
if SNAPSHOT_RENDER_FAIL=1 run_snapshot; then echo 'snapshot renderer failure accepted' >&2; exit 1; fi
grep -Fq 'Error 42' "$tmp/render"
[[ ! -e "$CSI_RENDERED" ]]
run_snapshot || { cat "$tmp/render" >&2; exit 1; }
export CSI_EXPECTED_IMAGE="registry.chaimir.io/infra/snapshot-controller@$digest"
dry_run release-acceptance-seed
grep -Fq 'KUBECONFIG="config/supply-chain.kubeconfig" bash scripts/release.sh overlays/acceptance --seed-acceptance' "$tmp/render"
if grep -q 'check-image-policy.sh' "$tmp/render"; then echo 'release has duplicate policy gate' >&2; exit 1; fi
(
  kubectl() {
    [[ $KUBECONFIG == "$ACCEPTANCE_CONFIG" ]] || { echo 'Unexpected kubeconfig' >&2; return 99; }
    case "$*" in
      'config current-context'|'config view --minify -o jsonpath='*)
        echo context >&2
        case "$ACCEPTANCE_CASE" in
          wrong-context) echo unrelated-context ;;
          missing-config) return 42 ;;
          *) echo kind-chaimir-cilium ;;
        esac
        if [[ $2 == view ]]; then printf 'https://fixture.invalid\n'; fi ;;
      'kustomize overlays/acceptance') echo render >&2 ;;
      '--context kind-chaimir-cilium create --dry-run=client --validate=false -f - -o json')
        cat >/dev/null
        echo decode >&2
        return 43 ;;
      *) echo "Unexpected kubectl arguments: $*" >&2; return 99 ;;
    esac
  }
  export -f kubectl
  export ACCEPTANCE_CONFIG="$isolated_kubeconfig" KUBECONFIG="$tmp/unrelated-kubeconfig"
  for target in release-acceptance release-acceptance-seed; do
    for ACCEPTANCE_CASE in wrong-context missing-config start-release; do
      export ACCEPTANCE_CASE
      if make "runtime-kubeconfig=$ACCEPTANCE_CONFIG" "$target" > "$tmp/render" 2>&1; then
        echo "$target/$ACCEPTANCE_CASE: expected release to stop before cluster writes" >&2
        cat "$tmp/render" >&2
        exit 1
      fi
      if [[ $ACCEPTANCE_CASE == start-release ]]; then
        expected=$'context\ncontext\nrender\ndecode'
      else
        expected=context
        if [[ $ACCEPTANCE_CASE == wrong-context ]]; then
          grep -Fq 'kind-chaimir-cilium' "$tmp/render" || { cat "$tmp/render" >&2; exit 1; }
        else
          grep -Fq "$ACCEPTANCE_CONFIG" "$tmp/render" || { cat "$tmp/render" >&2; exit 1; }
        fi
      fi
      trace=$(grep -E '^(context|render|decode)$' "$tmp/render" || true)
      if [[ $trace != "$expected" ]] || grep -q '^Unexpected kubectl\|^Unexpected kubeconfig' "$tmp/render"; then
        echo "$target/$ACCEPTANCE_CASE: unexpected Kubernetes call trace" >&2
        cat "$tmp/render" >&2
        exit 1
      fi
    done
  done
  echo 'PASS both local acceptance targets ignore the caller kubeconfig and reject an unavailable or incorrect runtime context'
)
dry_run policy-controller-webhook-check policy-controller-check
grep -Fq '" webhook base/admission/image-signature-policy.yaml' "$tmp/render"
grep -Fq '" check base/admission/image-signature-policy.yaml' "$tmp/render"
if grep -q -- '--for=condition=Ready clusterimagepolicy/' "$tmp/render"; then exit 1; fi
dry_run policy-controller-up
[[ $(grep -c 'check-image-policy.sh' "$tmp/render") == 1 ]]
grep -Fq '" apply base/admission/image-signature-policy.yaml' "$tmp/render"
grep -Fq -- '--from-file=ca-bundle.crt=config/chaimir-tls/tls.crt' "$tmp/render"
if grep -Eq 'RuntimeTls|create secret tls' "$tmp/render"; then echo 'policy controller owns application TLS' >&2; exit 1; fi
export POLICY_KEY_RECIPE="$(sed -n '/key_dir=/,/^[[:blank:]]*# webhook /{ /^[[:blank:]]*# webhook /!p; }' "$tmp/render")"
dry_run tls
grep -Fq 'scripts/cilium-cluster.ps1 -Action RuntimeTls' "$tmp/render"
[[ $(wc -l < "$tmp/render") -eq 1 ]]
dry_run registry-pull-secret-sync
grep -Fq 'KUBECONFIG="config/supply-chain.kubeconfig" kubectl --context kind-chaimir-cilium get nodes' "$tmp/render"
grep -Fq -- "-Namespaces 'cosign-system','chaimir-system','chaimir-data','chaimir-prepull'" "$tmp/render"
dry_run supply-chain-tools-check
grep -Fq 'run --rm helm version' "$tmp/render"
if grep -Eq 'HARBOR_(ADMIN|DATABASE)_PASSWORD|image-supply-chain\.helm\.compose\.yaml|SUPPLY_CHAIN_KUBECONFIG_HOST_PATH' "$tmp/render"; then
  echo 'tool check receives install inputs' >&2
  exit 1
fi
dry_run harbor-up
grep -Fq 'scripts/initialize-harbor-bootstrap.ps1 ' "$tmp/render"
grep -Fq 'run --rm --env HARBOR_ADMIN_PASSWORD --env HARBOR_DATABASE_PASSWORD' "$tmp/render"
grep -Fq -- '--env SUPPLY_CHAIN_HARBOR_EXTERNAL_URL --entrypoint sh helm' "$tmp/render"
grep -Fq -- '--namespace harbor -f /workspace/deploy/charts/harbor/values.yaml' "$tmp/render"
grep -Fq -- '--set-string harborAdminPassword="$HARBOR_ADMIN_PASSWORD" --set-string database.internal.password="$HARBOR_DATABASE_PASSWORD"' "$tmp/render"
export HARBOR_INSTALL_RECIPE="$(sed -n '/^set -eu;/,$p' "$tmp/render")"
dry_run harbor-bootstrap
grep -Fq 'pull --policy missing trivy cosign' "$tmp/render"
grep -Fq 'scripts/prepare-harbor-bootstrap.ps1 ' "$tmp/render"
if grep -Eq 'pull --policy missing .*helm|image-supply-chain\.helm\.compose\.yaml' "$tmp/render"; then
  echo 'Harbor bootstrap producer pulls or invokes the unrelated Helm image' >&2
  exit 1
fi
for image in infra/external-secrets infra/ingress-nginx infra/kube-webhook-certgen base/chain-tools tool/workspace; do
  printf '%s %s\n' "$image" "$digest" >> "$lock"
done
# Make selects one explicit lifecycle; shared module tests exercise runtime behavior.
dry_run gvisor-up || { cat "$tmp/render" >&2; exit 1; }
grep -Fq 'scripts/cilium-cluster.ps1 -Action Gvisor' "$tmp/render"
dry_run "component-kubeconfig=$school_kubeconfig" gvisor-check || { cat "$tmp/render" >&2; exit 1; }
grep -Fq 'scripts/gvisor-check.ps1 -KubeconfigPath' "$tmp/render"
grep -Fq "$school_kubeconfig" "$tmp/render"
gvisor_ps=$(command -v pwsh || command -v powershell)
"$gvisor_ps" -NoProfile -File tests/kind-node-image.ps1
"$gvisor_ps" -NoProfile -File tests/gvisor-lifecycle.ps1
cp config/chaimir.env config/chaimir.env.gvisor-original
cp ../images/infra/gvisor/manifest.yaml ../images/infra/gvisor/manifest.yaml.gvisor-original
sed -i 's/deployable: true/deployable: false\n  block_reason: fixture security gate/' ../images/infra/gvisor/manifest.yaml
if DOCKER_HOST=tcp://127.0.0.1:1 "$gvisor_ps" -NoProfile -File scripts/gvisor-runtime.ps1 -Node fixture-node -ClusterName fixture > "$tmp/render" 2>&1; then
  echo 'gVisor installation bypassed the manifest release gate' >&2; exit 1
fi
grep -Fq 'gVisor release is blocked: fixture security gate' "$tmp/render"
cp ../images/infra/gvisor/manifest.yaml.gvisor-original ../images/infra/gvisor/manifest.yaml
for admission in missing-lock absent false string mismatch; do
  python - "$admission" <<'PY'
import json,sys
from pathlib import Path
p=Path('config/chaimir.env');s=Path('config/chaimir.env.gvisor-original').read_text()
registry=next(l.split('=',1)[1] for l in s.splitlines() if l.startswith('IMAGE_REGISTRY='))
digest='sha256:'+'1'.zfill(64)
proof={'image_url':registry+'/infra/gvisor@'+digest,'digest':digest,'cosign_verified':True,'trivy_status':'passed'}
case=sys.argv[1]
if case=='false':proof['cosign_verified']=False
if case=='string':proof['cosign_verified']='true'
if case=='mismatch':proof['digest']='sha256:'+'2'.zfill(64)
proofs=[] if case=='absent' else [proof]
s='\n'.join('PLATFORM_IMAGE_ATTESTATIONS_JSON='+json.dumps(proofs,separators=(',',':')) if l.startswith('PLATFORM_IMAGE_ATTESTATIONS_JSON=') else l for l in s.splitlines())+'\n'
p.write_text(s,newline='\n')
lock=Path('../images/image-digests.lock');lines=[l for l in lock.read_text().splitlines() if not l.startswith('infra/gvisor ')]
lock.write_text('\n'.join(lines+([] if case=='missing-lock' else ['infra/gvisor '+digest]))+'\n',newline='\n')
PY
  if DOCKER_HOST=tcp://127.0.0.1:1 "$gvisor_ps" -NoProfile -File scripts/gvisor-runtime.ps1 -Node fixture-node -ClusterName fixture > "$tmp/render" 2>&1; then
    echo 'gVisor installation bypassed exact artifact approval' >&2; exit 1
  fi
  grep -Fq 'gVisor immutable artifact is not approved' "$tmp/render"
done
mv config/chaimir.env.gvisor-original config/chaimir.env
mv ../images/infra/gvisor/manifest.yaml.gvisor-original ../images/infra/gvisor/manifest.yaml
sed -i '/^infra\/gvisor /d' ../images/image-digests.lock
echo 'PASS blocked gVisor manifest, missing lock and absent, false, string or mismatched proof reject before any node operation'
python - "$repo" <<'PY'
import contextlib,io,runpy,struct,sys,tarfile,tempfile
from pathlib import Path
extract=runpy.run_path(str(Path(sys.argv[1])/'deploy/scripts/extract-gvisor-bundle.py'))['extract']
names=['runsc','containerd-shim-runsc-v1']+['gvisor-bin/'+n for n in ['checkpointgofer','runsc-metric-server','runsc-netgofer','runsc-fd-parking','gvisor-sentry-prewarmer','gvisor-proc-umounter','gvisor_sentry']]
elf=bytearray(120);elf[:6]=b'\x7fELF\x02\x01';struct.pack_into('<H',elf,18,62);struct.pack_into('<Q',elf,32,64);struct.pack_into('<HH',elf,54,56,1);struct.pack_into('<I',elf,64,1)
for case in ['valid','missing','duplicate','non-executable','symlink','wrong-architecture','truncated','dynamic-loader','unexpected']:
    with tempfile.TemporaryDirectory() as directory:
        root=Path(directory);source=root/'rootfs.tar';output=root/'bundle.tar'
        members=names[:-1] if case=='missing' else names+[names[0]] if case=='duplicate' else names+['unexpected'] if case=='unexpected' else names
        with tarfile.open(source,'w') as archive:
            for i,name in enumerate(members):
                info=tarfile.TarInfo('usr/local/bin/'+name);info.mode=0o755;data=bytearray(elf)
                if i==0:
                    if case=='non-executable':info.mode=0o644
                    if case=='symlink':info.type=tarfile.SYMTYPE;info.linkname='/host/runtime'
                    if case=='wrong-architecture':struct.pack_into('<H',data,18,183)
                    if case=='truncated':struct.pack_into('<Q',data,32,999)
                    if case=='dynamic-loader':struct.pack_into('<I',data,64,3)
                info.size=len(data) if info.isfile() else 0
                archive.addfile(info,io.BytesIO(data) if info.isfile() else None)
        try:
            with contextlib.redirect_stdout(io.StringIO()):extract(source,output,'x86_64')
        except ValueError:
            assert case!='valid',case
            assert not output.exists(),case
        else:
            assert case=='valid',case
            with tarfile.open(output) as archive:
                assert {m.name for m in archive}==set(names)
                assert all(m.isfile() and m.mode==0o755 for m in archive.getmembers())
print('PASS native artifact extraction preserves the exact complete bundle and rejects unsafe files before output')
PY
dry_run "component-kubeconfig=$isolated_kubeconfig" dev-up dev-refresh || { cat "$tmp/render" >&2; exit 1; }
grep -Fq 'scripts/cilium-cluster.ps1 -Action Up' "$tmp/render"
grep -Fq 'scripts/cilium-cluster.ps1 -Action Start' "$tmp/render"
[[ $(grep -Fc 'SUPPLY_CHAIN_KUBECONFIG_HOST_PATH="config/supply-chain.kubeconfig"' "$tmp/render") -eq 3 ]]
[[ $(grep -c 'export KUBECONFIG="config/supply-chain.kubeconfig"' "$tmp/render") -eq 2 ]]
if grep -Eq ' -Action Gvisor|scripts/gvisor-check.ps1' "$tmp/render"; then echo 'dev-up duplicates runtime reconciliation outside the cluster lifecycle' >&2; exit 1; fi
grep -Fq 'KUBECONFIG="config/supply-chain.kubeconfig" kubectl top nodes' "$tmp/render"
if grep -E 'KUBECONFIG=.*(cilium-cluster.ps1|harbor-projects-ensure.ps1)' "$tmp/render"; then
  echo 'runtime kubeconfig leaked into bootstrap or Harbor preparation' >&2
  exit 1
fi
if grep -Fq "$isolated_kubeconfig" "$tmp/render"; then echo 'dev-up accepted a foreign component kubeconfig' >&2; exit 1; fi
if grep -Eq 'RuntimeTls|create secret tls' "$tmp/render"; then echo 'local workflow repeats TLS sync' >&2; exit 1; fi
# Lifecycle entry points are checked without invoking a cluster command.
dry_run cilium-cluster-up
grep -Fq 'scripts/cilium-cluster.ps1 -Action Up' "$tmp/render"
if grep -Fq 'scripts/docker-runtime.ps1' "$tmp/render"; then
  echo 'Make starts Docker outside the Cilium startup preflight' >&2
  exit 1
fi
dry_run dev-stop
grep -Fq 'scripts/cilium-cluster.ps1 -Action Stop' "$tmp/render"
if grep -Eq 'kubectl|delete| -Action Down' "$tmp/render"; then echo 'non-destructive stop reaches a cluster deletion path' >&2; exit 1; fi
dry_run cilium-cluster-down
grep -Fq 'scripts/cilium-cluster.ps1 -Action Down' "$tmp/render"
if grep -Eq 'kubectl| -Action Stop' "$tmp/render"; then echo 'cluster destruction attempts partial removal or pause' >&2; exit 1; fi
if dry_run dev-down; then echo 'partial acceptance overlay uninstall is still callable' >&2; exit 1; fi
grep -Fq 'No rule to make target' "$tmp/render"
echo 'PASS local lifecycle separates non-destructive stop from explicit cluster destruction'
run_recovery() (
  unset KUBERNETES_SERVICE_HOST KUBERNETES_SERVICE_PORT
  export RECOVERY_CASE="$1" RECOVERY_TRACE="$tmp/recovery-trace" RECOVERY_CONFIG="$dangling_kubeconfig"
  export PATH="$tmp/bin:$PATH"
  : > "$RECOVERY_TRACE"
  function curl.exe { printf 'https\n' >> "$RECOVERY_TRACE"; }
  export -f curl.exe
  make -o cilium-cluster-start '.SHELLFLAGS=--noprofile -c' "KUBECONFIG=$isolated_kubeconfig" \
    "runtime-kubeconfig=$RECOVERY_CONFIG" dev-start > "$tmp/render" 2>&1
)
if run_recovery wrong-context; then echo 'wrong runtime kubeconfig accepted by dev-start' >&2; exit 1; fi
[[ $(cat "$tmp/recovery-trace") == preflight ]]
recovery_prefix='preflight nodes policy eso discover'
if run_recovery discovery-error; then echo 'failed DaemonSet discovery accepted' >&2; exit 1; fi
grep -Fq 'Error 42' "$tmp/render" || { cat "$tmp/render" >&2; exit 1; }
[[ $(paste -sd ' ' "$tmp/recovery-trace") == "$recovery_prefix" ]]
if run_recovery rollout-error; then echo 'failed DaemonSet rollout accepted' >&2; exit 1; fi
grep -Fq 'Error 43' "$tmp/render" || { cat "$tmp/render" >&2; exit 1; }
[[ $(paste -sd ' ' "$tmp/recovery-trace") == "$recovery_prefix daemonset.apps/first" ]]
run_recovery empty || { cat "$tmp/render" >&2; exit 1; }
[[ $(paste -sd ' ' "$tmp/recovery-trace") == "$recovery_prefix https" ]]
run_recovery multiple || { cat "$tmp/render" >&2; exit 1; }
[[ $(paste -sd ' ' "$tmp/recovery-trace") == "$recovery_prefix daemonset.apps/first daemonset.apps/second https" ]]
echo 'PASS recovery fixes every cluster check to the runtime kubeconfig and waits for DaemonSets before HTTPS'

run_local_config_updates() (
  unset KUBERNETES_SERVICE_HOST KUBERNETES_SERVICE_PORT
  export RECOVERY_CONFIG="$1" RECOVERY_CASE="$2" RECOVERY_TRACE="$tmp/recovery-trace" PATH="$tmp/bin:$PATH"
  export SECRET_FIXTURE="$isolated_kubeconfig"
  : > "$RECOVERY_TRACE"
  powershell() {
    [[ $KUBECONFIG == "$RECOVERY_CONFIG" && $# == 7 && $1 == -NoProfile && $4 == -File ]] || return 99
    case "$5 $6 $7" in
      "scripts/configure-secret-source.ps1 -SecretEnvPath $SECRET_FIXTURE") echo source >> "$RECOVERY_TRACE" ;;
      'scripts/generated-config-gc.ps1 -Context kind-chaimir-cilium') echo gc >> "$RECOVERY_TRACE" ;;
      *) return 99 ;;
    esac
  }
  export -f powershell
  make -o acceptance-image-preflight -o cilium-cluster-start -o registry-pull-secret-bootstrap -o release-acceptance '.SHELLFLAGS=--noprofile -c' \
    "KUBECONFIG=$isolated_kubeconfig" "runtime-kubeconfig=$dangling_kubeconfig" "SECRET_SOURCE_FILE=$isolated_kubeconfig" \
    "$3" > "$tmp/render" 2>&1
)
run_local_config_updates "$dangling_kubeconfig" success dev-refresh || { cat "$tmp/render" >&2; exit 1; }
[[ $(paste -sd ' ' "$tmp/recovery-trace") == 'preflight nodes eso source gc' ]]
if run_local_config_updates "$dangling_kubeconfig" wrong-context generated-config-gc; then
  echo 'wrong runtime context accepted by generated-config-gc' >&2; exit 1
fi
[[ $(cat "$tmp/recovery-trace") == preflight ]]
run_local_config_updates "$isolated_kubeconfig" success secret-source-up || { cat "$tmp/render" >&2; exit 1; }
[[ $(paste -sd ' ' "$tmp/recovery-trace") == 'eso source' ]]
echo 'PASS local refresh pins its ESO check, secret sync and GC; standalone school secret sync follows the operator'

run_metrics() (
  unset KUBERNETES_SERVICE_HOST KUBERNETES_SERVICE_PORT
  export METRICS_CASE="$1" METRICS_TRACE="$tmp/metrics-trace" KUBECONFIG="$isolated_kubeconfig" METRICS_IMAGE="registry.chaimir.io/base/chain-tools@$digest"
  : > "$METRICS_TRACE"
  docker() (
    printf 'generate\n' >> "$METRICS_TRACE"
    [[ $1 == run && $3 == --pull && $4 == never && $5 == --network && $6 == none && $9 == --mount && ${11} == "$METRICS_IMAGE" ]] || exit 98
    if [[ $METRICS_CASE == generate-error ]]; then exit 43; fi
    local path=${10#type=bind,source=}
    path=${path%,target=/out}
    printf 'fixture' > "$path/tls.crt"
    printf 'fixture' > "$path/tls.key"
    printf 'fixture CA' > "$path/ca.crt"
  )
  kubectl() (
    local key
    local -a inputs=()
    case "$*" in
      '-n kube-system get secret metrics-server-tls --ignore-not-found -o go-template='*)
        printf 'probe\n' >> "$METRICS_TRACE"
        case "$METRICS_CASE" in
          probe-error) printf 'Zml4dHVyZSBDQQ=='; exit 42 ;;
          create|generate-error|create-conflict) exit 0 ;;
        esac
        for key in tls.crt tls.key ca.crt; do
          if [[ $METRICS_CASE != "missing-$key" && $METRICS_CASE != empty-secret ]]; then
            if [[ $key == ca.crt ]]; then inputs+=(--from-literal='ca.crt=fixture CA');
            else inputs+=("--from-literal=$key=fixture"); fi
          fi
        done
        "$SNAPSHOT_REAL_KUBECTL" -n kube-system create secret generic metrics-server-tls --dry-run=client "${inputs[@]}" -o "$8" ;;
      '-n kube-system create secret generic metrics-server-tls '*)
        printf 'create\n' >> "$METRICS_TRACE"
        [[ $# == 11 && ${10} == -o && ${11} == go-template=* ]] || exit 98
        local i=7 path
        for key in tls.crt tls.key ca.crt; do
          path=${!i}
          [[ $path == "--from-file=$key="*"/$key" && -s ${path#--from-file=*=} ]] || exit 98
          i=$((i + 1))
        done
        if [[ $METRICS_CASE == create-conflict ]]; then printf 'Zml4dHVyZSBDQQ=='; exit 44; fi
        "$SNAPSHOT_REAL_KUBECTL" -n kube-system create secret generic metrics-server-tls --dry-run=client \
          --from-literal=tls.crt=fixture --from-literal=tls.key=fixture --from-literal='ca.crt=fixture CA' -o "${11}" ;;
      'apply -k components/metrics-server')
        printf 'apply\n' >> "$METRICS_TRACE"
        if [[ $METRICS_CASE == apply-error ]]; then exit 45; fi ;;
      'patch apiservice v1beta1.metrics.k8s.io --type merge -p {"spec":{"caBundle":"Zml4dHVyZSBDQQ=="}}')
        printf 'bind-ca\n' >> "$METRICS_TRACE"
        if [[ $METRICS_CASE == bind-error ]]; then exit 46; fi ;;
      '-n kube-system rollout status deployment/metrics-server --timeout=300s')
        printf 'rollout\n' >> "$METRICS_TRACE"
        if [[ $METRICS_CASE == rollout-error ]]; then exit 47; fi ;;
      'top nodes') printf 'top\n' >> "$METRICS_TRACE" ;;
      *) printf 'Unexpected metrics kubectl call: %s\n' "$*" >&2; exit 99 ;;
    esac
  )
  export -f docker kubectl
  make '.SHELLFLAGS=--noprofile -c' metrics-up > "$tmp/render" 2>&1
)
check_metrics() {
  local scenario=$1 code=$2 trace=$3
  if run_metrics "$scenario"; then
    [[ $code == 0 ]] || { echo "Metrics fixture unexpectedly passed: $scenario" >&2; exit 1; }
  elif [[ $code == 0 ]] || ! grep -Eq "Error $code$" "$tmp/render"; then
    cat "$tmp/render" >&2
    exit 1
  fi
  [[ $(paste -sd ' ' "$tmp/metrics-trace") == "$trace" ]] || { cat "$tmp/metrics-trace" >&2; exit 1; }
}
check_metrics reuse 0 'probe apply bind-ca rollout top'
check_metrics create 0 'probe generate create apply bind-ca rollout top'
check_metrics probe-error 42 'probe'
for part in tls.crt tls.key ca.crt; do check_metrics "missing-$part" 1 'probe'; done
check_metrics empty-secret 1 'probe'
check_metrics generate-error 43 'probe generate'
check_metrics create-conflict 44 'probe generate create'
check_metrics apply-error 45 'probe apply'
check_metrics bind-error 46 'probe apply bind-ca'
check_metrics rollout-error 47 'probe apply bind-ca rollout'
echo 'PASS metrics installs only with a complete Secret and stops at each failed step'

pull_dir="$tmp"
if command -v cygpath >/dev/null; then
  pull_dir=$(cygpath -am "$tmp")
  # Windows PowerShell resolves a native launcher, not the Bash shebang stub.
  printf '@echo off\r\n"%s" "%s/bin/kubectl" %%*\r\nexit /b %%ERRORLEVEL%%\r\n' "$(cygpath -am "$BASH")" "$pull_dir" > "$tmp/bin/kubectl.cmd"
fi
printf 'SUPPLY_CHAIN_DOCKER_CONFIG_HOST_DIR=%s\n' "$pull_dir" > "$tmp/pull.env"
printf '{}\n' > "$tmp/config.json"
cp "$isolated_kubeconfig" "$tmp/ingress-kubeconfig"
printf 'fixture\n' > "$tmp/cosign.pub"
printf 'fixture\n' > "$tmp/tls.crt"
printf 'SUPPLY_CHAIN_COSIGN_KEY_HOST_DIR=%s\n' "$pull_dir" > "$tmp/component.env"
(
  export PATH="$tmp/bin:$PATH" COMPONENT_TRACE="$pull_dir/component-trace"
  export KUBECONFIG="$pull_dir/unrelated" SUPPLY_CHAIN_KUBECONFIG_HOST_PATH="$pull_dir/wrong-helm-target"
  docker() {
    [[ $SUPPLY_CHAIN_KUBECONFIG_HOST_PATH == "$COMPONENT_CONFIG" &&
       $1 == compose && $8 == -f && $9 == image-supply-chain.helm.compose.yaml && ${10} == run ]] || return 98
    echo helm >> "$COMPONENT_TRACE"
    if [[ $COMPONENT_CASE == helm-error ]]; then return 45; fi
  }
  export -f docker
  for target in external-secrets-up policy-controller-up; do
    for COMPONENT_CASE in missing invalid serverless wrong-local local school helm-error; do
      expected_status=success
      COMPONENT_CONFIG="$isolated_kubeconfig"
      COMPONENT_CONTEXT=kind-chaimir-cilium
      local_config="$isolated_kubeconfig"
      alternate=()
      case "$COMPONENT_CASE" in
        missing) local_config="$pull_dir/absent"; COMPONENT_CONFIG="$local_config"; expected=''; expected_status=failure ;;
        invalid|serverless|wrong-local) expected=context; expected_status=failure ;;
        school)
          COMPONENT_CONFIG="$school_kubeconfig"; COMPONENT_CONTEXT=school
          alternate=("component-kubeconfig=$COMPONENT_CONFIG") ;;
        helm-error) expected_status=failure ;;
      esac
      if [[ $COMPONENT_CASE == local || $COMPONENT_CASE == school || $COMPONENT_CASE == helm-error ]]; then
        if [[ $target == external-secrets-up ]]; then
          expected='context helm'
          if [[ $expected_status == success ]]; then expected+=' rollout rollout rollout crd'; fi
        else
          expected='context key ca namespace trust helm'
          if [[ $expected_status == success ]]; then expected+=' wait context decode rollout dry-run policy ready ready'; fi
        fi
      fi
      export COMPONENT_CASE COMPONENT_CONFIG COMPONENT_CONTEXT
      : > "$COMPONENT_TRACE"
      status=success
      make -j2 -o supply-chain-tools-pull '.SHELLFLAGS=--noprofile -c' \
        "runtime-kubeconfig=$local_config" "SUPPLY_CHAIN_CONFIG=$pull_dir/component.env" \
        "TLS_DIR=$pull_dir" helm-install=false "${alternate[@]}" "$target" > "$tmp/render" 2>&1 || status=failure
      if [[ $status != "$expected_status" || $(paste -sd ' ' "$COMPONENT_TRACE") != "$expected" ]]; then
        printf '%s/%s: got %s and trace %s; expected %s and %s\n' "$target" "$COMPONENT_CASE" "$status" "$(paste -sd ' ' "$COMPONENT_TRACE")" "$expected_status" "$expected" >&2
        cat "$tmp/render" >&2
        exit 1
      fi
    done
  done
  echo 'PASS both component installations use one explicit kubeconfig from preflight through readiness'
)
run_pull_projection() (
  unset KUBERNETES_SERVICE_HOST KUBERNETES_SERVICE_PORT
  export PULL_CASE="$1" PULL_TRACE="$pull_dir/pull-trace" PULL_CREDENTIAL="$pull_dir/config.json" KUBECONFIG="$isolated_kubeconfig"
  export PULL_INGRESS_CONFIG="$pull_dir/ingress-kubeconfig" SUPPLY_CHAIN_KUBECONFIG_HOST_PATH="$pull_dir/not-the-ingress-config"
  export PATH="$tmp/bin:$PATH"
  : > "$PULL_TRACE"
  if [[ $PULL_CASE == missing-credential ]]; then
    printf 'SUPPLY_CHAIN_DOCKER_CONFIG_HOST_DIR=%s/missing\n' "$pull_dir" > "$tmp/pull.env"
  fi
  docker() {
    [[ $1 == compose && $8 == -f && $9 == image-supply-chain.helm.compose.yaml && ${10} == run ]] || return 98
    if [[ $SUPPLY_CHAIN_KUBECONFIG_HOST_PATH != "$PULL_INGRESS_CONFIG" ]]; then
      printf 'Unexpected Helm kubeconfig: got %q, expected %q\n' "$SUPPLY_CHAIN_KUBECONFIG_HOST_PATH" "$PULL_INGRESS_CONFIG" >&2
      return 1
    fi
    printf 'helm\n' >> "$PULL_TRACE"
  }
  export -f docker
  make -j2 -o harbor-projects-ensure '.SHELLFLAGS=--noprofile -c' \
    "SUPPLY_CHAIN_CONFIG=$pull_dir/pull.env" "runtime-kubeconfig=$PULL_INGRESS_CONFIG" "$2" > "$tmp/render" 2>&1
)
run_ingress() { run_pull_projection "$1" ingress-up; }
for projection in ingress-up registry-pull-secret-bootstrap registry-pull-secret-sync; do
  if run_pull_projection wrong-runtime-context "$projection"; then echo "wrong runtime context accepted by $projection" >&2; exit 1; fi
  grep -Fq 'kind-chaimir-cilium' "$tmp/render"
  [[ ! -s $tmp/pull-trace ]]
done
if run_ingress missing-credential; then echo 'missing Ingress credential accepted' >&2; exit 1; fi
grep -Fq 'Harbor pull credential file is missing' "$tmp/render"
[[ ! -s $tmp/pull-trace ]]
printf 'SUPPLY_CHAIN_DOCKER_CONFIG_HOST_DIR=%s\n' "$pull_dir" > "$tmp/pull.env"
if run_ingress namespace-error; then echo 'failed Ingress namespace preparation accepted' >&2; exit 1; fi
grep -Fq 'Could not apply Namespace manifest' "$tmp/render" || { cat "$tmp/render" >&2; exit 1; }
[[ $(cat "$tmp/pull-trace") == namespace ]]
if run_ingress secret-render-error; then echo 'failed Ingress secret render accepted' >&2; exit 1; fi
grep -Fq 'Could not render Harbor pull Secret' "$tmp/render" || { cat "$tmp/render" >&2; exit 1; }
[[ $(paste -sd ' ' "$tmp/pull-trace") == 'namespace render-ingress-nginx' ]]
if run_ingress secret-apply-error; then cat "$tmp/render" "$tmp/pull-trace" >&2; echo 'failed Ingress secret apply accepted' >&2; exit 1; fi
grep -Fq 'Could not apply Harbor pull Secret' "$tmp/render" || { cat "$tmp/render" >&2; exit 1; }
[[ $(paste -sd ' ' "$tmp/pull-trace") == 'namespace render-ingress-nginx apply-ingress-nginx' ]] || { cat "$tmp/render" >&2; exit 1; }
run_ingress success || { cat "$tmp/render" >&2; exit 1; }
[[ $(paste -sd ' ' "$tmp/pull-trace") == 'namespace render-ingress-nginx apply-ingress-nginx helm rollout get' ]]
echo 'PASS Ingress rejects invalid inputs before writes and uses the same kubeconfig for namespace, Secret, Helm and rollout'
run_pull_projection success registry-pull-secret-bootstrap || { cat "$tmp/render" >&2; exit 1; }
[[ $(paste -sd ' ' "$tmp/pull-trace") == 'static-namespaces apply-external-secrets render-external-secrets apply-external-secrets render-chaimir-system apply-chaimir-system render-chaimir-data apply-chaimir-data render-chaimir-prepull label-prepull apply-chaimir-prepull-labelled' ]]
run_pull_projection success registry-pull-secret-sync || { cat "$tmp/render" >&2; exit 1; }
[[ $(paste -sd ' ' "$tmp/pull-trace") == 'render-cosign-system apply-cosign-system render-chaimir-system apply-chaimir-system render-chaimir-data apply-chaimir-data render-chaimir-prepull label-prepull apply-chaimir-prepull-labelled webhook-restart webhook-wait' ]]
if run_pull_projection secret-render-error registry-pull-secret-sync; then echo 'failed Secret render accepted' >&2; exit 1; fi
[[ $(paste -sd ' ' "$tmp/pull-trace") == 'render-cosign-system' ]]
if run_pull_projection secret-apply-error registry-pull-secret-sync; then echo 'failed Secret apply accepted' >&2; exit 1; fi
[[ $(paste -sd ' ' "$tmp/pull-trace") == 'render-cosign-system apply-cosign-system' ]]
if run_pull_projection label-error registry-pull-secret-sync; then echo 'failed Secret label accepted' >&2; exit 1; fi
grep -Fq 'Could not label Harbor pull Secret' "$tmp/render"
[[ $(paste -sd ' ' "$tmp/pull-trace") == 'render-cosign-system apply-cosign-system render-chaimir-system apply-chaimir-system render-chaimir-data apply-chaimir-data render-chaimir-prepull label-prepull' ]]
echo 'PASS Harbor pull projection preserves stage targets and stops on render, label or apply failure'
cat > "$tmp/cilium-pull.ps1" <<'PS'
param([string]$Fixture)
$ErrorActionPreference = 'Stop'
$source = (Resolve-Path 'scripts/cilium-cluster.ps1').Path
$ast = [System.Management.Automation.Language.Parser]::ParseFile($source, [ref]$null, [ref]$null)
foreach ($name in 'Invoke-Native', 'Sync-RegistryPullSecrets') {
    $definition = $ast.Find({ param($node)
        $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq $name
    }, $false)
    . ([scriptblock]::Create($definition.Extent.Text))
}
Import-Module (Resolve-Path 'scripts/lib/HarborPullSecret.psm1').Path -ErrorAction Stop
function Wait-KubernetesApi {}
$runtimeContext = 'kind-chaimir-cilium'
$runtimeKubeconfigPath = "$Fixture/ingress-kubeconfig"
$runtimeKubectlArgs = @('--kubeconfig', $runtimeKubeconfigPath, '--context', $runtimeContext)
$ingressNamespacePath = (Resolve-Path 'charts/ingress-nginx/namespace.yaml').Path
$dockerConfigPath = Get-HarborPullConfigPath -ConfigPath (Join-Path $Fixture 'pull.env')
$tmpRoot = Join-Path $Fixture 'must-not-exist'
try { Sync-RegistryPullSecrets } finally {
    if (Test-Path -LiteralPath $tmpRoot) { throw 'Cilium wrote a pull Secret file' }
}
PS
run_cilium_pull() (
  unset KUBERNETES_SERVICE_HOST KUBERNETES_SERVICE_PORT
  export PULL_CASE="$1" PULL_TRACE="$pull_dir/pull-trace" PULL_CREDENTIAL="$pull_dir/config.json" KUBECONFIG="$isolated_kubeconfig"
  export PULL_INGRESS_CONFIG="$pull_dir/ingress-kubeconfig"
  export PATH="$tmp/bin:$PATH"
  : > "$PULL_TRACE"
  local_ps=pwsh
  if [[ ${OS:-} == Windows_NT ]]; then local_ps=powershell; fi
  "$local_ps" -NoProfile -File "$pull_dir/cilium-pull.ps1" "$pull_dir" > "$tmp/render" 2>&1
)
run_cilium_pull cilium-missing || { cat "$tmp/render" >&2; exit 1; }
[[ $(paste -sd ' ' "$tmp/pull-trace") == 'probe-kube-system render-kube-system apply-kube-system probe-ingress-nginx namespace render-ingress-nginx apply-ingress-nginx probe-cosign-system render-cosign-system apply-cosign-system' ]]
run_cilium_pull cilium-existing || { cat "$tmp/render" >&2; exit 1; }
[[ $(paste -sd ' ' "$tmp/pull-trace") == 'probe-kube-system render-kube-system apply-kube-system probe-ingress-nginx render-ingress-nginx apply-ingress-nginx probe-cosign-system render-cosign-system apply-cosign-system' ]]
if run_cilium_pull cilium-probe-error; then echo 'failed Cilium namespace probe accepted' >&2; exit 1; fi
[[ $(cat "$tmp/pull-trace") == probe-kube-system ]]
if run_cilium_pull cilium-render-error; then echo 'failed Cilium Secret render accepted' >&2; exit 1; fi
grep -Fq 'Could not render Harbor pull Secret' "$tmp/render"
[[ $(paste -sd ' ' "$tmp/pull-trace") == 'probe-kube-system render-kube-system apply-kube-system probe-ingress-nginx namespace render-ingress-nginx' ]]
echo 'PASS Cilium repairs only missing namespaces and stops before submitting failed renders without storing Secret files'
# Parse actual rendered objects; Python/PyYAML is shared with release checks.
export METADATA_TEST_BASH="$BASH"
if command -v cygpath >/dev/null; then METADATA_TEST_BASH=$(cygpath -am "$BASH"); fi
cd "$repo/deploy"
python - <<'PY'
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time
import tomllib
import yaml

root = Path.cwd().parent
powershell = shutil.which('pwsh') or shutil.which('powershell')
assert powershell, 'PowerShell is required for image metadata tests'

kind = yaml.safe_load((root / 'deploy/clusters/cilium-kind/kind.yaml').read_bytes())
registry_patch, = kind['containerdConfigPatches']
assert tomllib.loads(registry_patch) == {'imports': ['/etc/containerd/conf.d/*.toml'], 'plugins': {'io.containerd.cri.v1.images': {'registry': {'config_path': '/etc/containerd/certs.d'}}}}
kubelet, = [yaml.safe_load(p) for p in kind['kubeadmConfigPatches'] if yaml.safe_load(p)['kind'] == 'KubeletConfiguration']
assert isinstance(kubelet['podPidsLimit'], int) and kubelet['podPidsLimit'] > 0
assert all(int(kubelet[k]['pid']) > 0 for k in ('systemReserved', 'kubeReserved'))
limits = json.loads((root / 'deploy/components/gvisor/process-limits.json').read_text())['rlimits']
assert len(limits) == 2 and {r['type'] for r in limits} == {'RLIMIT_NPROC', 'RLIMIT_NOFILE'}
assert all(isinstance(r['hard'], int) and r['hard'] == r['soft'] and r['hard'] > 0 for r in limits)
handler = tomllib.loads((root / 'deploy/components/gvisor/runsc.toml').read_text())['plugins']['io.containerd.cri.v1.runtime']['containerd']['runtimes']['runsc']
assert handler == {'runtime_type': 'io.containerd.runsc.v1', 'runtime_path': '/usr/local/bin/containerd-shim-runsc-v1', 'base_runtime_spec': '/etc/containerd/chaimir-gvisor-base.json'}
print('PASS Kind selects native registry imports, bounded host PIDs and the dedicated runsc OCI process limits')

with tempfile.TemporaryDirectory(prefix='chaimir-registry-config-') as directory:
    harness = Path(directory) / 'verify.ps1'
    harness.write_text(r'''
param([string]$Repository)
$ErrorActionPreference = 'Stop'
$ast = [Management.Automation.Language.Parser]::ParseFile(
    (Join-Path $Repository 'deploy/scripts/cilium-cluster.ps1'), [ref]$null, [ref]$null)
$definition = @($ast.EndBlock.Statements | Where-Object {
    $_ -is [Management.Automation.Language.FunctionDefinitionAst] -and $_.Name -ceq 'Assert-RegistryNodeConfig'
})
if ($definition.Count -ne 1) { throw 'Missing native registry check' }
. ([scriptblock]::Create($definition[0].Extent.Text))
function Invoke-ChaimirDocker {
    param([string[]]$Arguments)
    if (($Arguments -join '|') -cne 'exec|fixture-node|containerd|config|dump') {
        throw 'Registry preflight must inspect only the selected node'
    }
    return $script:probe
}
$valid = @'
[plugins.'io.containerd.cri.v1.images'.registry]
  config_path = '/etc/containerd/certs.d'
'@
foreach ($case in @(
    @{ Code = 0; Text = $valid; Passed = $true },
    @{ Code = 1; Text = $valid; Passed = $false },
    @{ Code = 0; Text = ''; Passed = $false },
    @{ Code = 0; Text = $valid.Replace('/etc/containerd/certs.d', '/wrong'); Passed = $false },
    @{ Code = 0; Text = $valid.Replace('.images', '.runtime'); Passed = $false }
)) {
    $script:probe = $case
    $accepted = $true
    try { Assert-RegistryNodeConfig 'fixture-node' } catch { $accepted = $false }
    if ($accepted -ne $case.Passed) { throw 'Incorrect CRI registry trust-path decision' }
}
''', encoding='utf-8', newline='\n')
    result = subprocess.run([powershell, '-NoProfile', '-File', str(harness), str(root)], capture_output=True)
    assert result.returncode == 0, result
print('PASS registry preflight rejects a failed dump, absent path, wrong path and wrong CRI plugin')

metrics = {obj['kind']: obj for obj in yaml.safe_load_all((root / 'deploy/components/metrics-server/metrics-server.yaml').read_bytes())}
metrics_pod = metrics['Deployment']['spec']['template']['spec']
metrics_container, = metrics_pod['containers']
assert '--kubelet-insecure-tls' not in {arg.split('=', 1)[0] for arg in metrics_container['args']}
assert {'--tls-cert-file=/tls/tls.crt', '--tls-private-key-file=/tls/tls.key'} <= set(metrics_container['args'])
tls_mount, = [mount for mount in metrics_container['volumeMounts'] if mount['mountPath'] == '/tls']
assert tls_mount['readOnly'] is True
tls_volume, = [volume for volume in metrics_pod['volumes'] if volume['name'] == tls_mount['name']]
assert tls_volume['secret']['secretName'] == 'metrics-server-tls'
assert metrics_container['livenessProbe']['timeoutSeconds'] >= 5
assert metrics_container['readinessProbe']['timeoutSeconds'] >= 5
assert not metrics['APIService']['spec'].get('insecureSkipTLSVerify', False)

ingress_ns = yaml.safe_load((root / 'deploy/charts/ingress-nginx/namespace.yaml').read_bytes())
assert ingress_ns['apiVersion'] == 'v1' and ingress_ns['kind'] == 'Namespace'
assert ingress_ns['metadata']['name'] == 'ingress-nginx'
assert ingress_ns['metadata']['labels'] == {
    'app.kubernetes.io/name': 'ingress-nginx',
    'app.kubernetes.io/part-of': 'chaimir-trusted-control-plane',
    **{f'pod-security.kubernetes.io/{mode}': 'restricted' for mode in ('enforce', 'audit', 'warn')},
}
ingress_policy = yaml.safe_load((root / 'deploy/components/cilium/ingress-control-plane-network-policy.yaml').read_bytes())
assert ingress_policy['kind'] == 'CiliumNetworkPolicy'
assert ingress_policy['metadata']['namespace'] == ingress_ns['metadata']['name']
trusted = list(yaml.safe_load_all((root / 'deploy/components/cilium/trusted-control-plane-network-policies.yaml').read_bytes()))
trusted_ingress = [obj['kind'] for obj in trusted if obj and (
    obj['metadata'].get('namespace') == 'ingress-nginx' or obj['metadata']['name'] == 'ingress-nginx')]
assert trusted_ingress == ['NetworkPolicy'], 'Trusted control plane must not also declare the Ingress namespace'

services = yaml.safe_load((root / 'deploy/image-supply-chain.compose.yaml').read_bytes())['services']
helm = services['helm']
assert helm['network_mode'] == 'host', 'Helm must reach the target API through the host network'
assert 'extra_hosts' not in helm, 'Helm does not own Harbor DNS'
for service in services.values():
    assert not any(key.startswith(('HARBOR_', 'SUPPLY_CHAIN_HARBOR_', 'SUPPLY_CHAIN_INGRESS_NGINX_'))
                   for key in service.get('environment', {})), 'Chart inputs belong to the install invocation'
    assert not any('COSIGN_PASSWORD' in key or 'COSIGN_PRIVATE_KEY_PASSWORD' in str(value)
                   for key, value in service.get('environment', {}).items()), 'Cosign credentials belong to the signing invocation'
    assert not any(mount['target'].startswith('/cosign') or 'COSIGN_KEY_HOST_DIR' in str(mount.get('source', ''))
                   for mount in service.get('volumes', [])), 'Cosign keys belong to individual operations'
    assert not any(mount['target'] in ('/workspace', '/var/run/docker.sock') or mount.get('source') in ('.', '..', './', '../')
                   for mount in service.get('volumes', [])), 'Do not project the repository or Docker socket'
assert {mount['target'] for mount in services['cosign']['volumes']} == {'/docker-config', '/registry-ca/ca.crt'}
assert {mount['target']: mount['source'] for mount in helm['volumes']} == {
    '/workspace/deploy/charts': './charts', '/workspace/deploy/helm-plugins': './helm-plugins',
    '/workspace/deploy/scripts/external-secrets-post-renderer.sh': './scripts/external-secrets-post-renderer.sh',
    '/workspace/deploy/scripts/cilium-security-post-renderer.sh': './scripts/cilium-security-post-renderer.sh',
}
scanner_config, = [mount for mount in services['trivy']['volumes'] if mount['target'] == '/trivy.yaml']
assert scanner_config['source'] == './ci/trivy.yaml' and scanner_config['read_only'] is True
assert 'KUBECONFIG' not in helm['environment']
install = yaml.safe_load((root / 'deploy/image-supply-chain.helm.compose.yaml').read_bytes())['services']
assert set(install) == {'helm'}
assert install['helm']['environment'] == {'KUBECONFIG': '/kubeconfig'}
kubeconfig, = install['helm']['volumes']
assert kubeconfig['target'] == install['helm']['environment']['KUBECONFIG']
assert kubeconfig['type'] == 'bind' and kubeconfig['read_only'] is True
assert kubeconfig['bind']['create_host_path'] is False
assert kubeconfig['source'].startswith('${SUPPLY_CHAIN_KUBECONFIG_HOST_PATH:?')

def check_policy_public_key():
    prelude = r'''
set -euo pipefail
kubectl() {
  case "$*" in
    'get namespace cosign-system --ignore-not-found=true -o name')
      if [[ ${TRUST_FAILURE:-} == probe ]]; then printf 'namespace/cosign-system\n'; return 45; fi
      if [[ ${TRUST_FAILURE:-} != missing-namespace ]]; then printf 'namespace/cosign-system\n'; fi ;;
    'create namespace cosign-system') printf 'create\n' >> "$TRUST_TRACE" ;;
    '-n cosign-system create secret generic cosign-public-key '*)
      [[ $# == 10 && $7 == '--from-file=cosign.pub=keys with space/cosign.pub' ]]
      cat 'keys with space/cosign.pub'
      if [[ ${TRUST_FAILURE:-} == key ]]; then return 43; fi ;;
    '-n cosign-system create configmap chaimir-registry-ca '*)
      [[ $# == 9 && $6 == '--from-file=ca-bundle.crt=config/chaimir-tls/tls.crt' ]]
      cat config/chaimir-tls/tls.crt
      if [[ ${TRUST_FAILURE:-} == ca ]]; then return 44; fi ;;
    'apply -f -') printf 'write\n' >> "$TRUST_TRACE"; cat ;;
    *) return 42 ;;
  esac
}
'''
    with tempfile.TemporaryDirectory(prefix='chaimir-policy-key-') as directory:
        fixture = Path(directory)
        deploy = fixture / 'deploy'
        config = deploy / 'config/chaimir.env'
        config.parent.mkdir(parents=True)
        ca = config.parent / 'chaimir-tls/tls.crt'
        ca.parent.mkdir()
        ca.write_text('fixture CA', encoding='ascii')
        module = fixture / 'images/lib/ImageMetadata.psm1'
        module.parent.mkdir(parents=True)
        shutil.copyfile(root / 'images/lib/ImageMetadata.psm1', module)
        default = config.parent / 'cosign/cosign.pub'
        default.parent.mkdir()
        default.write_text('unconfigured public key', encoding='ascii')
        expected = deploy / 'keys with space/cosign.pub'
        expected.parent.mkdir()
        config.write_text('SUPPLY_CHAIN_COSIGN_KEY_HOST_DIR=keys with space\n', encoding='ascii')
        args = [os.environ['METADATA_TEST_BASH'], '-c', prelude + '\n' + os.environ['POLICY_KEY_RECIPE']]
        trace = deploy / 'trust-writes'
        env = {**os.environ, 'TRUST_TRACE': 'trust-writes'}
        missing = subprocess.run(args, cwd=deploy, env=env, capture_output=True, timeout=15)
        assert missing.returncode != 0 and b'keys with space/cosign.pub' in missing.stdout and not trace.exists(), missing
        expected.write_text('configured public key', encoding='ascii')
        for failure, code in [('key', 43), ('ca', 44), ('probe', 45)]:
            result = subprocess.run(args, cwd=deploy, env={**env, 'TRUST_FAILURE': failure}, capture_output=True, timeout=15)
            assert result.returncode == code and not trace.exists(), (failure, result)
        result = subprocess.run(args, cwd=deploy, env=env, capture_output=True, timeout=15)
        assert result.returncode == 0 and result.stdout == b'configured public key\n---\nfixture CA\n', result
        assert trace.read_text(encoding='ascii').splitlines() == ['write']
        trace.unlink()
        result = subprocess.run(args, cwd=deploy, env={**env, 'TRUST_FAILURE': 'missing-namespace'}, capture_output=True, timeout=15)
        assert result.returncode == 0 and trace.read_text(encoding='ascii').splitlines() == ['create', 'write'], result
    print('PASS local admission renders both configured trust objects before writing either')

check_policy_public_key()

def check_harbor_bootstrap():
    config = (root / 'deploy/config/chaimir.env').read_text(encoding='utf-8')
    assert not any(key.startswith('SUPPLY_CHAIN_HARBOR_CHART_')
                   for key in [*config.splitlines(), *helm['environment']]), 'Chart identity belongs to the lock'
    with tempfile.TemporaryDirectory(prefix='chaimir-harbor-chart-') as directory:
        fixture = Path(directory)
        lock_path = fixture / 'deploy/charts/harbor/bootstrap.lock.json'
        lock_path.parent.mkdir(parents=True)
        lock = json.loads((root / 'deploy/charts/harbor/bootstrap.lock.json').read_bytes())
        lock['chart']['version'] = '99.4.3'
        lock_path.write_text(json.dumps(lock), encoding='ascii')

        builder = fixture / 'deploy/scripts/prepare-harbor-sources.py'
        builder.parent.mkdir()
        builder.write_bytes((root / 'deploy/scripts/prepare-harbor-sources.py').read_bytes())
        scanner_lock = fixture / 'deploy/ci/trivy.env'
        scanner_lock.parent.mkdir()
        scanner_lock.write_bytes((root / 'deploy/ci/trivy.env').read_bytes())
        scanner = next(row.split('=', 1)[1] for row in scanner_lock.read_text().splitlines() if row.startswith('SUPPLY_CHAIN_TRIVY_IMAGE='))
        module_path = fixture / 'images/lib/ImageMetadata.psm1'
        module_path.parent.mkdir(parents=True)
        source = (root / 'images/lib/ImageMetadata.psm1').read_text(encoding='utf-8-sig')
        stub = r'''
function Invoke-ChaimirDocker {
    param([string[]]$Arguments, [int]$TimeoutSeconds)
    if ($Arguments -contains 'verify-blob' -and $Arguments -contains '--private-infrastructure') {
        $keyMount = @($Arguments | Where-Object { $_ -match ':/cosign(?:/|:|$)' })
        if ($keyMount.Count -ne 1 -or $keyMount[0] -cne "${env:EXPECTED_PUBLIC_KEY}:/cosign/cosign.pub:ro" -or
            $Arguments -cnotcontains $env:EXPECTED_COSIGN_IMAGE -or ($Arguments -join ' ') -match 'PASSWORD|(?:^| )(-e|--env)(?: |[=])') {
            throw 'Harbor bootstrap must use the locked Cosign image with only a read-only public key'
        }
        if ($Arguments[-1] -eq '/evidence/bootstrap.json') {
            $mount = $Arguments | Where-Object { $_ -like '*:/evidence:ro' }
            $snapshot = Join-Path ($mount -replace ':/evidence:ro$') 'bootstrap.json'
            if ((Get-Content -Raw -LiteralPath $snapshot) -cne $env:SIGNED_EVIDENCE) {
                throw 'Cosign did not receive the expected evidence snapshot'
            }
            if ($env:SWAP_EVIDENCE -eq '1') {
                [IO.File]::WriteAllText((Join-Path $PWD.Path 'evidence/current.json'), '{}')
            }
        }
        return @{ Code = 0; Text = 'controlled blob verification' }
    }
    [IO.File]::AppendAllText($env:NODE_OPERATIONS, ($Arguments -join ' ') + "`n")
    $text = switch -Regex ($Arguments -join ' ') {
        '^inspect ' { 'fixture|true'; break }
        '^exec harbor-node sha256sum ' { "$env:NODE_ARCHIVE_HASH  $($Arguments[-1])"; break }
        ' ctr .* images list -q$' { if ($env:IMPORTED -and -not $env:REMOVED) { "$($env:IMPORT_REPOSITORY):$($env:IMPORT_TAG_PREFIX)-core" }; if ($env:STALE_TEMP -eq '1' -and -not $env:REMOVED) { "$($env:IMPORT_REPOSITORY):b-00000000000000000000000000000000-core"; "$($env:IMPORT_REPOSITORY)@sha256:$('b' * 64)" }; if ($env:TAGGED) { $env:REF }; break }
        ' ctr .* images list$' {
            $rows = @()
            if ($env:IMPORTED) {
                $temporaryReference = "$($env:IMPORT_REPOSITORY):$($env:IMPORT_TAG_PREFIX)-core"
                $rows += "$temporaryReference application/vnd.oci.image.manifest.v1+json $env:IMPORTED_MANIFEST_DIGEST 1 KiB linux/amd64 -"
            }
            if ($env:TAGGED) { $rows += "$env:REF application/vnd.oci.image.manifest.v1+json $env:IMPORTED_MANIFEST_DIGEST 1 KiB linux/amd64 -" }
            $rows
            break
        }
        ' ctr .* images import ' { $env:IMPORTED = '1'; break }
        ' ctr .* images tag ' { $env:TAGGED = '1'; break }
        ' ctr .* images rm ' { $env:REMOVED = '1'; break }
        ' crictl inspecti ' { @{status = @{id = $env:CRI_CONFIG; repoDigests = @($env:REF; if ($env:EXTRA_ALIAS) { $env:EXTRA_ALIAS }); repoTags = @()}} | ConvertTo-Json -Compress; break }
        '^(cp |exec harbor-node (mkdir |rm |ctr .* images import ))' { ''; break }
        default { throw "Unexpected Docker operation: $Arguments" }
    }
    return @{ Code = 0; Text = ($text -join "`n") }
}
'''
        assert source.count('function Invoke-ChaimirDocker {') == 1
        source = source.replace('function Invoke-ChaimirDocker {', 'function Unused-ChaimirDocker {')
        module_path.write_text(source.replace('Export-ModuleMember', stub + '\nExport-ModuleMember', 1), encoding='utf-8-sig')

        registry = 'registry.example.test'
        digest = 'sha256:' + 'a' * 64
        (fixture / 'harbor.env').write_text(
            f'SUPPLY_CHAIN_REGISTRY={registry}\nSUPPLY_CHAIN_REGISTRY_ENDPOINT={registry}\n'
            f'IMAGE_REGISTRY={registry}\nSUPPLY_CHAIN_HARBOR_EXTERNAL_URL=https://{registry}\n'
            'SUPPLY_CHAIN_COSIGN_IMAGE=ignored.example.test/cosign:config\n'
            'SUPPLY_CHAIN_COSIGN_KEY_HOST_DIR=cosign\n'
            'SUPPLY_CHAIN_HARBOR_BOOTSTRAP_EVIDENCE_PATH=evidence/current.json\n', encoding='ascii')
        tool_lock = fixture / 'deploy/config/supply-chain-tools.env'
        tool_lock.parent.mkdir()
        tool_lock.write_text(f'SUPPLY_CHAIN_COSIGN_IMAGE={registry}/cosign@{digest}\n'
                             f'SUPPLY_CHAIN_HELM_IMAGE={registry}/helm@{digest}\n', encoding='ascii')
        key = fixture / 'deploy/cosign/cosign.pub'
        key.parent.mkdir()
        key.touch()
        evidence = fixture / 'evidence'
        evidence.mkdir()
        (fixture / 'harbor.kubeconfig').touch()

        def write_blob(name, data):
            path = evidence / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(data)
            return {'file': name, 'sha256': 'sha256:' + hashlib.sha256(data).hexdigest()}

        run_id = 'a' * 32
        components = []
        for item in lock['topology']['components']:
            archive_name = f"runs/{run_id}/oci/components/{item['id']}.oci.tar"
            archive = write_blob(archive_name, f"oci archive {item['id']}".encode())
            config_digest = 'sha256:' + hashlib.sha256(item['id'].encode()).hexdigest()
            report = write_blob(f"runs/{run_id}/trivy/{item['id']}.json", json.dumps({
                'Metadata': {'ImageID': config_digest}, 'Results': [{'Target': 'fixture'}]}).encode())
            sbom = write_blob(f"runs/{run_id}/sbom/{item['id']}.cdx.json", json.dumps({
                'bomFormat': 'CycloneDX', 'components': [{'name': 'fixture'}],
                'metadata': {'component': {'properties': [{'name': 'aquasecurity:trivy:ImageID', 'value': config_digest}]}}
            }).encode())
            components.append(dict(id=item['id'], repository=f"{registry}/{item['image']}",
                digest='sha256:' + hashlib.sha256(archive_name.encode()).hexdigest(), config_digest=config_digest, oci_file=archive_name, oci_sha256=archive['sha256'],
                trivy_high=0, trivy_critical=0, trivy_secrets=0, trivy_report=report, sbom=sbom))
        signed_evidence = json.dumps(dict(schema_version=2, scanner=scanner,
            builder_sha256='sha256:' + hashlib.sha256(builder.read_bytes()).hexdigest(),
            lock_sha256='sha256:' + hashlib.sha256(lock_path.read_bytes()).hexdigest(),
            chart_archive_sha256=lock['chart']['archive_sha256'], platform=lock['platform'],
            import_repository='docker.io/library/chaimir-harbor-bootstrap', import_tag_prefix=f'b-{run_id}', components=components))
        evidence_path = evidence / 'current.json'
        pointer = json.dumps(dict(run_id=run_id))
        evidence_path.write_text(pointer, encoding='ascii')
        run_evidence = evidence / 'runs' / run_id / 'bootstrap-evidence.json'
        run_evidence.write_text(signed_evidence, encoding='ascii')
        run_evidence.with_suffix('.json.sig').touch()

        script = root / 'deploy/scripts/initialize-harbor-bootstrap.ps1'
        operations = fixture / 'operations.txt'
        def run(command, **env):
            return subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=fixture,
                env=os.environ | dict(BOOTSTRAP_SCRIPT=str(script), SIGNED_EVIDENCE=signed_evidence,
                    EXPECTED_PUBLIC_KEY=str(key), EXPECTED_COSIGN_IMAGE=f'{registry}/cosign@{digest}',
                    SUPPLY_CHAIN_COSIGN_IMAGE='ignored.example.test/cosign:environment',
                    NODE_OPERATIONS=str(operations), REF=f"{registry}/{lock['topology']['components'][0]['image']}@{components[0]['digest']}",
                    EXPECTED_COMPONENT_DIGEST=components[0]['digest'], EXPECTED_CONFIG=components[0]['config_digest'], CRI_CONFIG=components[0]['config_digest'],
                    IMPORT_REPOSITORY='docker.io/library/chaimir-harbor-bootstrap', IMPORT_TAG_PREFIX=f'b-{run_id}') | env,
                capture_output=True, timeout=30)

        output = fixture / '.tmp/harbor-bootstrap/helm.12345678/chart'
        output.mkdir(parents=True)
        (output.parent / 'harbor.kubeconfig').touch()
        archive = output.parent.parent / 'chart/harbor-99.4.3.tgz'
        archive.parent.mkdir()
        bootstrap = "$env:PATH = ''; & $env:BOOTSTRAP_SCRIPT -RepoRoot $PWD.Path -ConfigPath harbor.env -KubeconfigPath (Join-Path $PWD.Path .tmp/harbor-bootstrap/helm.12345678/harbor.kubeconfig) -OutputDirectory .tmp/harbor-bootstrap/helm.12345678/chart"
        cross_install = run(bootstrap.replace(".tmp/harbor-bootstrap/helm.12345678/harbor.kubeconfig", "harbor.kubeconfig"))
        assert cross_install.returncode != 0 and b'controlled blob verification' not in cross_install.stdout, cross_install
        missing = run(bootstrap, SWAP_EVIDENCE='1')
        assert missing.returncode != 0 and b'harbor-99.4.3.tgz' in missing.stderr, missing
        assert missing.stdout.count(b'controlled blob verification') == 1, missing
        assert evidence_path.read_text(encoding='ascii') == '{}'
        assert run_evidence.read_text(encoding='ascii') == signed_evidence
        assert not list(output.glob('evidence-*'))
        invalid = run(bootstrap)
        assert invalid.returncode != 0 and b'controlled blob verification' not in invalid.stdout, invalid
        evidence_path.write_text(pointer, encoding='ascii')
        first_sbom = evidence / components[0]['sbom']['file']
        original_sbom = first_sbom.read_bytes()
        foreign_run = 'b' * 32
        for ref in ('builder_sha256', 'scanner', 'digest', 'trivy_report', 'sbom', 'oci_file', 'import_tag_prefix', 'config_digest', 'other_sbom'):
            mixed = json.loads(signed_evidence)
            component = mixed['components'][0]
            if ref in ('builder_sha256', 'scanner'):
                mixed[ref] += 'changed'
            elif ref == 'digest':
                component[ref] = 'latest'
            elif ref == 'config_digest':
                component[ref] = mixed['components'][1][ref]
            elif ref == 'other_sbom':
                data = (evidence / mixed['components'][1]['sbom']['file']).read_bytes()
                component['sbom'] = write_blob(component['sbom']['file'], data)
            elif ref == 'import_tag_prefix':
                mixed[ref] = 'b-' + foreign_run
            elif ref == 'oci_file':
                component[ref] = component[ref].replace(run_id, foreign_run)
            else:
                component[ref]['file'] = component[ref]['file'].replace(run_id, foreign_run)
            mixed_json = json.dumps(mixed)
            run_evidence.write_text(mixed_json, encoding='ascii')
            rejected = run(bootstrap, SIGNED_EVIDENCE=mixed_json)
            assert rejected.returncode != 0 and b'controlled blob verification' in rejected.stdout, rejected
            assert b'harbor-99.4.3.tgz' not in rejected.stderr and not operations.exists(), rejected
        first_sbom.write_bytes(original_sbom)
        run_evidence.write_text(signed_evidence, encoding='ascii')
        archive.write_bytes(b'not the locked archive')
        mismatch = run(bootstrap)
        assert mismatch.returncode != 0 and lock['chart']['archive_sha256'].encode() in mismatch.stderr, mismatch
        assert not (output / 'harbor').exists() and not (output / 'bootstrap-images.values.yaml').exists()
        assert not operations.exists()
        existing = output / 'owner.txt'
        existing.write_bytes(b'prior invocation')
        refused = run(bootstrap)
        assert refused.returncode != 0 and b'controlled blob verification' not in refused.stdout, refused
        assert existing.read_bytes() == b'prior invocation'

        preload = r'''
$ErrorActionPreference = 'Stop'
Import-Module (Join-Path $PWD.Path 'images/lib/ImageMetadata.psm1')
function kubectl.exe {
    if ($args[0] -cne '--kubeconfig' -or $args[1] -cne (Join-Path $PWD.Path 'harbor.kubeconfig')) { throw 'Wrong preload target' }
    $global:LASTEXITCODE = 0
    $providerID = if ($env:TARGET_PROVIDER) { $env:TARGET_PROVIDER } else { 'kind://docker/fixture/harbor-node' }
    @{items = @(@{metadata = @{name = 'harbor-node'}; spec = @{providerID = $providerID}})} | ConvertTo-Json -Compress -Depth 5
}
$tree = [System.Management.Automation.Language.Parser]::ParseFile($env:BOOTSTRAP_SCRIPT, [ref]$null, [ref]$null)
foreach ($definition in $tree.FindAll({param($node) $node -is [System.Management.Automation.Language.FunctionDefinitionAst]}, $false)) {
    . ([scriptblock]::Create($definition.Extent.Text))
}
Import-HarborBootstrapImages -KubeconfigPath (Join-Path $PWD.Path harbor.kubeconfig) `
    -VerifiedComponents @(@{id = 'core'; repository = 'registry.example.test/middleware/harbor-core'; digest = $env:EXPECTED_COMPONENT_DIGEST; config_digest = $env:EXPECTED_CONFIG;
        oci_path = (Join-Path $PWD.Path 'evidence/runs/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/oci/components/core.oci.tar'); oci_sha256 = $env:EXPECTED_ARCHIVE_HASH}) `
    -ImportRepository $env:IMPORT_REPOSITORY -ImportTagPrefix $env:IMPORT_TAG_PREFIX -DockerTimeoutSeconds 10
'''
        archive_path = evidence / 'runs' / run_id / 'oci' / 'components' / 'core.oci.tar'
        expected_archive_hash = hashlib.sha256(archive_path.read_bytes()).hexdigest()
        corrupt = run(preload, EXPECTED_ARCHIVE_HASH='sha256:' + expected_archive_hash, NODE_ARCHIVE_HASH='0' * 64)
        assert corrupt.returncode != 0 and b'sha256sum' in operations.read_bytes(), corrupt
        assert b'images import' not in operations.read_bytes() and b'rm -rf' in operations.read_bytes(), corrupt
        operations.unlink()
        wrong_cluster = run(preload, TARGET_PROVIDER='kind://docker/unexpected/harbor-node')
        assert wrong_cluster.returncode != 0 and b'Harbor' in wrong_cluster.stderr and b'inspect' in operations.read_bytes()
        assert b'cp ' not in operations.read_bytes() and b'images import' not in operations.read_bytes()
        operations.unlink()
        stale_alias = run(preload, EXPECTED_ARCHIVE_HASH='sha256:' + expected_archive_hash, NODE_ARCHIVE_HASH=expected_archive_hash,
                          IMPORTED_MANIFEST_DIGEST=components[0]['digest'], STALE_TEMP='1')
        assert stale_alias.returncode == 0 and b'preloaded_node=harbor-node components=1' in stale_alias.stdout, stale_alias
        stale_log = operations.read_bytes()
        assert stale_log.count(b'images rm') == 3 and b'b-00000000000000000000000000000000-core' in stale_log
        operations.unlink()
        for mismatch in [dict(CRI_CONFIG='sha256:' + '0' * 64), dict(EXTRA_ALIAS='docker.io/library/chaimir-harbor-bootstrap@sha256:' + 'b' * 64)]:
            refused = run(preload.replace('-DockerTimeoutSeconds 10', '-DockerTimeoutSeconds 1'),
                          EXPECTED_ARCHIVE_HASH='sha256:' + expected_archive_hash, TAGGED='1',
                          IMPORTED_MANIFEST_DIGEST=components[0]['digest'], **mismatch)
            assert refused.returncode != 0 and b'CRI' in refused.stderr and b'preloaded_node' not in refused.stdout, refused
            operations.unlink()
        correct = run(preload, EXPECTED_ARCHIVE_HASH='sha256:' + expected_archive_hash, NODE_ARCHIVE_HASH=expected_archive_hash,
                      IMPORTED_MANIFEST_DIGEST=components[0]['digest'])
        assert correct.returncode == 0 and b'preloaded_node=harbor-node components=1' in correct.stdout, correct
        log = operations.read_bytes()
        assert log.index(b'sha256sum') < log.index(b'images import') < log.index(b'images tag') < log.index(b'crictl inspecti') < log.index(b'rm -rf')
        operations.unlink()
        repeated = run(preload, EXPECTED_ARCHIVE_HASH='sha256:' + expected_archive_hash, NODE_ARCHIVE_HASH=expected_archive_hash,
                       IMPORTED_MANIFEST_DIGEST=components[0]['digest'], TAGGED='1')
        assert repeated.returncode == 0 and b'preloaded_node=harbor-node components=1' in repeated.stdout, repeated
        assert b'images tag' not in operations.read_bytes() and b'images import' not in operations.read_bytes() and b'cp ' not in operations.read_bytes()
        operations.unlink()
        wrong_existing = run(preload, EXPECTED_ARCHIVE_HASH='sha256:' + expected_archive_hash,
                             NODE_ARCHIVE_HASH=expected_archive_hash, IMPORTED_MANIFEST_DIGEST='sha256:' + '0' * 64, TAGGED='1')
        assert wrong_existing.returncode != 0 and b'canonical' in wrong_existing.stderr, wrong_existing
        assert b'images import' not in operations.read_bytes() and b'images tag' not in operations.read_bytes()
        operations.unlink()
        wrong_digest = run(preload, EXPECTED_ARCHIVE_HASH='sha256:' + expected_archive_hash,
                           NODE_ARCHIVE_HASH=expected_archive_hash, IMPORTED_MANIFEST_DIGEST='sha256:' + '0' * 64)
        assert wrong_digest.returncode != 0 and b'manifest digest' in wrong_digest.stderr, wrong_digest
        assert b'images tag' not in operations.read_bytes()
    print('PASS Harbor bootstrap binds the lock, chart, OCI archive and imported manifest digest before canonical node tagging')

check_harbor_bootstrap()

def check_harbor_bootstrap_producer_lock():
    script = root / 'deploy/scripts/prepare-harbor-bootstrap.ps1'
    lock = json.loads((root / 'deploy/charts/harbor/bootstrap.lock.json').read_bytes())
    with tempfile.TemporaryDirectory(prefix='chaimir-harbor-producer-lock-') as directory:
        fixture = Path(directory)
        config = fixture / 'bootstrap.env'
        secret = fixture / 'bootstrap.secret.env'
        lock_path = fixture / 'bootstrap.lock.json'
        config.write_text(
            'SUPPLY_CHAIN_REGISTRY=registry.example.test\n'
            'SUPPLY_CHAIN_REGISTRY_ENDPOINT=registry.example.test\n'
            'SUPPLY_CHAIN_HARBOR_EXTERNAL_URL=https://registry.example.test\n'
            'IMAGE_REGISTRY=registry.example.test\n'
            f'SUPPLY_CHAIN_COSIGN_KEY_HOST_DIR={fixture / "missing-keys"}\n'
            'SUPPLY_CHAIN_HARBOR_BOOTSTRAP_EVIDENCE_PATH=.tmp/harbor-bootstrap-test/evidence.json\n',
            encoding='ascii')
        secret.write_text('COSIGN_PRIVATE_KEY_PASSWORD=fixture\n', encoding='ascii')

        def run(lock_value):
            lock_path.write_text(json.dumps(lock_value), encoding='ascii')
            return subprocess.run(
                [powershell, '-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', str(script),
                 '-RepoRoot', str(root), '-ConfigPath', str(config), '-SecretPath', str(secret),
                 '-LockPath', str(lock_path)],
                cwd=root, capture_output=True, timeout=30)

        valid = run(lock)
        valid_output = valid.stdout + valid.stderr
        assert valid.returncode != 0 and b'Cosign bootstrap' in valid_output and b'SetEquals' not in valid_output, valid

        drifted = json.loads(json.dumps(lock))
        drifted['topology']['components'][0]['id'] = 'unlisted'
        invalid = run(drifted)
        invalid_output = invalid.stdout + invalid.stderr
        assert invalid.returncode != 0 and b'Cosign bootstrap' not in invalid_output, invalid
        print('PASS Harbor bootstrap producer accepts the exact component topology and rejects drift before tool execution')

        report_path = fixture / 'trivy-report.json'
        command = r'''
$ErrorActionPreference = 'Stop'
Import-Module (Join-Path $PWD.Path 'images/lib/ImageMetadata.psm1') -Force
$failure = Get-ChaimirTrivyPolicyFailure -Path $env:TRIVY_REPORT -Image fixture -ConfigDigest ('sha256:' + ('a' * 64))
if ($failure) { throw $failure }
'''

        def assert_report(expected_success):
            report = json.loads(report_path.read_bytes())
            report['Metadata'] = {'ImageID': 'sha256:' + 'a' * 64}
            report_path.write_text(json.dumps(report), encoding='ascii')
            result = subprocess.run(
                [powershell, '-NoProfile', '-Command', command], cwd=root,
                env=os.environ | {'TRIVY_REPORT': str(report_path)},
                capture_output=True, timeout=30)
            assert (result.returncode == 0) is expected_success, result
            return result

        report_path.write_text(json.dumps({'Results': [{'Target': 'fixture', 'Vulnerabilities': []}]}), encoding='ascii')
        assert_report(True)
        for invalid_report in ({}, {'Results': []}, {'Results': [None]}):
            report_path.write_text(json.dumps(invalid_report), encoding='ascii')
            assert_report(False)
        report_path.write_text(json.dumps({'Results': [{'Target': 'fixture', 'Vulnerabilities': [
            {'Severity': 'HIGH'}, {'Severity': 'CRITICAL'}]}]}), encoding='ascii')
        assert b'HIGH=1 CRITICAL=1' in assert_report(False).stderr
        report_path.write_text(json.dumps({'Results': [{'Target': 'fixture', 'Vulnerabilities': [], 'Secrets': [
            {'RuleID': 'redacted-test', 'Category': 'test', 'Severity': 'HIGH', 'StartLine': 1,
             'EndLine': 1, 'Match': 'redacted-placeholder'}]}]}), encoding='ascii')
        secret_blocked = assert_report(False)
        assert b'SECRETS=1' in secret_blocked.stderr, secret_blocked
        source_text = script.read_text(encoding='utf-8-sig')
        assert 'prepare-harbor-sources.py' in source_text and 'imagetools' not in source_text
        redact_command = r'''
$tree = [System.Management.Automation.Language.Parser]::ParseFile($env:PRODUCER_SCRIPT, [ref]$null, [ref]$null)
$definition = $tree.Find({param($node) $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -ceq 'Protect-ExternalToolOutput'}, $false)
. ([scriptblock]::Create($definition.Extent.Text))
$safe = Protect-ExternalToolOutput 'failed https://cdn.example.test/blob?Expires=fixture&Signature=fixture: EOF'
if ($safe -notmatch 'https://cdn\.example\.test/blob\?<redacted>' -or $safe -match 'Expires=fixture|Signature=fixture') { throw 'signed URL query was not redacted' }
'''
        redacted = subprocess.run(
            [powershell, '-NoProfile', '-Command', redact_command], cwd=root,
            env=os.environ | {'PRODUCER_SCRIPT': str(script)}, capture_output=True, timeout=30)
        assert redacted.returncode == 0 and b'fixture' not in redacted.stdout + redacted.stderr, redacted

        failure_cleanup_command = r'''
$ErrorActionPreference = 'Stop'
$tree = [System.Management.Automation.Language.Parser]::ParseFile($env:PRODUCER_SCRIPT, [ref]$null, [ref]$null)
foreach ($name in @('Remove-GeneratedDirectory', 'Preserve-FailedRunDiagnostics', 'Publish-HarborRun', 'Protect-HarborEvidence', 'Invoke-SupplyChainTool')) {
    $definition = $tree.Find({param($node) $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -ceq $name}, $false)
    if ($null -eq $definition) { throw "missing function: $name" }
    . ([scriptblock]::Create($definition.Extent.Text))
}
$deployRoot = Join-Path $PWD.Path 'deploy'
$ConfigPath = Join-Path $deployRoot 'config/chaimir.env'
$TimeoutSeconds = 30
$cosignKey = 'test.key'
$cosignPublicKey = 'test.pub'
$secret = @{ COSIGN_PRIVATE_KEY_PASSWORD = 'fixture' }
$toolRuntimeEnvironment = @{}
$operations = [Collections.Generic.List[string]]::new()
function Invoke-ChaimirDocker {
    param([string[]]$Arguments, [hashtable]$Environment, [int]$TimeoutSeconds, [string]$WorkingDirectory)
    $mounts = @($Arguments | Where-Object { $_ -like '*:/cosign/*' -or $_ -like '*:/evidence:*' })
    if ($mounts.Count -ne 2) { throw 'Unexpected Harbor mount set' }
    if ($Arguments -ccontains 'sign-blob') {
        if ($mounts -cnotcontains "${runRoot}:/evidence:rw" -or $mounts -cnotcontains 'test.key:/cosign/cosign.key:ro' -or
            $Environment.COSIGN_PASSWORD -cne 'fixture' -or $Arguments -cnotcontains 'COSIGN_PASSWORD') { throw 'Unexpected signing inputs' }
        $operations.Add('sign')
    } elseif ($Arguments -ccontains 'verify-blob') {
        if ($mounts -cnotcontains "${runRoot}:/evidence:ro" -or $mounts -cnotcontains 'test.pub:/cosign/cosign.pub:ro' -or
            $Environment.ContainsKey('COSIGN_PASSWORD') -or $Arguments -ccontains 'COSIGN_PASSWORD') { throw 'Unexpected verification inputs' }
        $operations.Add('verify')
    } else { throw 'Unexpected Cosign operation' }
    return @{ Code = 0; Text = '' }
}
$runRoot = $env:FAILURE_ROOT
Protect-HarborEvidence
if (($operations -join ',') -cne 'sign,verify') { throw 'Expected sign then verify' }
$root = $env:FAILURE_ROOT
$pointer = Join-Path $root 'current.json'
function New-TestRun([string]$RunID) {
    $run = Join-Path $root "runs/.staging-$RunID"
    foreach ($item in 'oci/components/core.oci.tar', 'trivy/core.json', 'sbom/core.cdx.json', 'bootstrap-evidence.json', 'bootstrap-evidence.json.sig') {
        $file = Join-Path $run $item
        [void][IO.Directory]::CreateDirectory((Split-Path -Parent $file))
        [IO.File]::WriteAllText($file, $RunID)
    }
    return $run
}
foreach ($id in @(('a' * 32), ('b' * 32))) {
    $run = New-TestRun $id
    Publish-HarborRun -RunID $id -RunRoot $run -EvidencePath $pointer
    if ((Get-Content -Raw $pointer | ConvertFrom-Json).run_id -cne $id -or
        [IO.File]::ReadAllText((Join-Path $root "runs/$id/bootstrap-evidence.json.sig")) -cne $id) {
        throw 'atomic publication did not switch to a complete run'
    }
}
$id = 'c' * 32
$run = New-TestRun $id
$blockedPointer = Join-Path $root 'blocked.json'
[void][IO.Directory]::CreateDirectory($blockedPointer)
$failedPublication = $false
try { Publish-HarborRun -RunID $id -RunRoot $run -EvidencePath $blockedPointer }
catch { $failedPublication = $true }
if (-not $failedPublication -or -not (Test-Path -LiteralPath $run -PathType Container) -or
    (Test-Path -LiteralPath (Join-Path $root "runs/$id")) -or (Get-ChildItem $root -Filter '*.tmp')) {
    throw 'failed publication did not recover staging run'
}
$failed = Join-Path $root "failed/$id"
[void][IO.Directory]::CreateDirectory($failed)
[IO.File]::WriteAllText((Join-Path $failed 'prior'), 'keep')
$result = Preserve-FailedRunDiagnostics -RunRoot $run -FailedRoot $failed
if (-not $result -or (Test-Path (Join-Path $result 'oci')) -or
    -not (Test-Path (Join-Path $result 'trivy/core.json')) -or -not (Test-Path (Join-Path $result 'sbom/core.cdx.json')) -or
    [IO.File]::ReadAllText((Join-Path $failed 'prior')) -cne 'keep' -or
    (Get-Content -Raw $pointer | ConvertFrom-Json).run_id -cne ('b' * 32) -or
    -not (Test-Path (Join-Path $root ('runs/' + ('a' * 32) + '/oci/components/core.oci.tar')))) {
    throw 'failure retention contract violated'
}
'''
        failure_cleanup = subprocess.run(
            [powershell, '-NoProfile', '-Command', failure_cleanup_command], cwd=root,
            env=os.environ | {'PRODUCER_SCRIPT': str(script), 'FAILURE_ROOT': str(fixture / 'failure-root')}, capture_output=True, timeout=30)
        assert failure_cleanup.returncode == 0, failure_cleanup
    print('PASS Harbor atomic switch, rollback, OCI cleanup, diagnostic retention and shared Trivy policy')

check_harbor_bootstrap_producer_lock()

def check_harbor_install_workspace():
    prelude = r'''
powershell() {
  local kubeconfig
  if [[ $* == *'-Action HarborTls -HarborKubeconfigPath '* ]]; then
    kubeconfig="${*: -1}"
    [[ $kubeconfig == */harbor.kubeconfig && ! -e $kubeconfig ]]
    printf '%s' "$FIXTURE_RUN" > "$kubeconfig"
    [[ $FIXTURE_RUN != fail-tls ]]
    return
  fi
  test "${*: -4:1}" = -KubeconfigPath
  kubeconfig="${*: -3:1}"
  test "${*: -2:1}" = -OutputDirectory
  local output="${*: -1}" work
  work=${output%/chart}
  [[ $output == "$work/chart" && $kubeconfig == "$work/harbor.kubeconfig" ]]
  test "$(<"$kubeconfig")" = "$FIXTURE_RUN"
  [[ -z $(ls -A -- "$output") ]]
  printf '%s\n' "${work##*/}"
  printf '%s' "$FIXTURE_RUN" > "$output/verified"
  [[ $FIXTURE_RUN != fail ]]
}
docker() {
  local mount work
  [[ $* == *'-f image-supply-chain.compose.yaml -f image-supply-chain.helm.compose.yaml run --rm '* ]]
  while [[ $1 != --volume ]]; do shift; done
  mount=$2
  [[ $mount == */chart:/bootstrap:ro ]]
  work=${mount%/chart:/bootstrap:ro}
  [[ ${work##*/} =~ ^helm\.[a-zA-Z0-9]{8}$ ]]
  test "$(<"$work/chart/verified")" = "$FIXTURE_RUN"
  [[ $SUPPLY_CHAIN_KUBECONFIG_HOST_PATH == "$work/harbor.kubeconfig" ]]
  test "$(<"$SUPPLY_CHAIN_KUBECONFIG_HOST_PATH")" = "$FIXTURE_RUN"
  [[ $SUPPLY_CHAIN_HARBOR_EXTERNAL_URL == https://registry.example.test ]]
  [[ $HARBOR_ADMIN_PASSWORD == 'admin fixture' && $HARBOR_DATABASE_PASSWORD == 'db fixture' ]]
  [[ "${*: -1}" == *'/bootstrap/harbor'*'/bootstrap/bootstrap-images.values.yaml'* ]]
  [[ "${*: -1}" != *--create-namespace* ]]
  printf 'helm=%s\n' "${work##*/}"
}
'''
    with tempfile.TemporaryDirectory(prefix='chaimir-harbor-install-') as directory:
        fixture = Path(directory)
        config = fixture / 'deploy/config'
        config.mkdir(parents=True)
        (config / 'chaimir.env').write_text('SUPPLY_CHAIN_HARBOR_EXTERNAL_URL=https://registry.example.test\n', encoding='ascii')
        (config / 'supply-chain.secret.env').write_text('HARBOR_ADMIN_PASSWORD=admin fixture\n'
                                                       'HARBOR_DATABASE_PASSWORD=db fixture\n', encoding='ascii')
        stage = fixture / '.tmp/harbor-bootstrap/chart'
        stage.mkdir(parents=True)
        (stage / 'harbor.tgz').write_bytes(b'staged archive')
        args = [os.environ['METADATA_TEST_BASH'], '-c', prelude + '\n' + os.environ['HARBOR_INSTALL_RECIPE']]
        def launch(run):
            return subprocess.Popen(args, cwd=config.parent, env=os.environ | {
                'FIXTURE_RUN': run,
                'SUPPLY_CHAIN_KUBECONFIG_HOST_PATH': 'runtime.kubeconfig',
                'SUPPLY_CHAIN_HARBOR_EXTERNAL_URL': 'https://ambient.example.test',
            },
                                    stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        runs = [launch(run) for run in ('first', 'second', 'fail', 'fail-tls')]
        results = [process.communicate(timeout=15) for process in runs]
        names = []
        for process, (out, err) in zip(runs[:2], results[:2]):
            assert process.returncode == 0, (out, err)
            name, helm_name = out.splitlines()
            assert helm_name == b'helm=' + name, out
            names.append(name)
        assert len(set(names)) == 2
        assert runs[2].returncode != 0 and b'helm=' not in results[2][0], results[2]
        assert runs[3].returncode != 0 and not results[3][0], results[3]
        (config / 'chaimir.env').write_text('', encoding='ascii')
        missing_url = launch('missing-url')
        out, err = missing_url.communicate(timeout=15)
        assert missing_url.returncode != 0 and not out and b'SUPPLY_CHAIN_HARBOR_EXTERNAL_URL is required' in err, (out, err)
        assert sorted(path.name for path in stage.parent.iterdir()) == ['chart']
        assert (stage / 'harbor.tgz').read_bytes() == b'staged archive'
    print('PASS Harbor TLS, preload and Helm share one invocation target; failures stop and clean up')

check_harbor_install_workspace()

snapshot_component = root / 'deploy/components/csi-snapshotter'
snapshot_manifest = yaml.safe_load((root / 'images/infra/snapshot-controller/manifest.yaml').read_bytes())
snapshot_resources = [item for item in yaml.safe_load_all(Path(os.environ['CSI_RENDERED']).read_bytes()) if item]
snapshot_deployment = next(item for item in snapshot_resources if item['kind'] == 'Deployment')
snapshot_pod = snapshot_deployment['spec']['template']['spec']
snapshot_container, = snapshot_pod['containers']
assert snapshot_container['name'] == 'snapshot-controller'
assert snapshot_container['image'] == os.environ['CSI_EXPECTED_IMAGE']
assert snapshot_deployment['metadata']['namespace'] == 'kube-system'
assert snapshot_pod.get('imagePullSecrets') == [{'name': 'chaimir-harbor-pull'}], 'snapshot-controller must reference the namespace Harbor pull secret'
assert snapshot_pod['serviceAccountName'] == 'snapshot-controller' and snapshot_pod['automountServiceAccountToken'] is True
assert snapshot_pod['securityContext']['runAsNonRoot'] is True
assert snapshot_pod['securityContext']['seccompProfile']['type'] == 'RuntimeDefault'
snapshot_security = snapshot_container['securityContext']
assert snapshot_security['allowPrivilegeEscalation'] is False and snapshot_security['readOnlyRootFilesystem'] is True
assert snapshot_security['capabilities']['drop'] == ['ALL'] and not snapshot_security.get('privileged', False)
assert not snapshot_pod.get('hostNetwork', False)
declared_security = snapshot_manifest['security']
assert declared_security['automount_service_account_token'] is snapshot_pod['automountServiceAccountToken']
assert declared_security['run_as_non_root'] is snapshot_pod['securityContext']['runAsNonRoot']
assert declared_security['allow_privilege_escalation'] is snapshot_security['allowPrivilegeEscalation']
assert declared_security['read_only_root_filesystem'] is snapshot_security['readOnlyRootFilesystem']
assert declared_security['drop_capabilities'] == snapshot_security['capabilities']['drop']
assert declared_security['privileged'] is snapshot_security.get('privileged', False)
assert declared_security['host_network'] is snapshot_pod.get('hostNetwork', False)
snapshot_args = dict(arg.split('=', 1) for arg in snapshot_container['args'])
assert snapshot_args['--leader-election'] == snapshot_args['--prevent-volume-mode-conversion'] == 'true'
assert snapshot_args['--feature-gates'] == 'CSIVolumeGroupSnapshot=false'
assert snapshot_args['--enable-distributed-snapshotting'] == 'false'
snapshot_crds = {item['metadata']['name'] for item in snapshot_resources if item['kind'] == 'CustomResourceDefinition'}
assert snapshot_crds == {f'{name}.snapshot.storage.k8s.io' for name in ('volumesnapshots', 'volumesnapshotcontents', 'volumesnapshotclasses')}
for item in snapshot_resources:
    if item['kind'] not in ('ClusterRole', 'Role'):
        continue
    permitted = {'': {'persistentvolumes', 'persistentvolumeclaims', 'events'},
                 'snapshot.storage.k8s.io': {'volumesnapshotclasses', 'volumesnapshotcontents', 'volumesnapshotcontents/status',
                                            'volumesnapshots', 'volumesnapshots/status'}} if item['kind'] == 'ClusterRole' else {
                     'coordination.k8s.io': {'leases'}}
    for rule in item['rules']:
        for group in rule['apiGroups']:
            assert set(rule['resources']) <= permitted[group] and '*' not in rule['verbs'], rule
expected_snapshot_resources = [item for path in snapshot_component.glob('*.yaml') if path.name != 'kustomization.yaml'
                               for item in yaml.safe_load_all(path.read_bytes()) if item]
def snapshot_identity(item):
    return item['kind'], item['metadata'].get('namespace'), item['metadata']['name']
assert sorted(map(snapshot_identity, snapshot_resources)) == sorted(map(snapshot_identity, expected_snapshot_resources))
print('PASS snapshot-up binds the exact digest and Harbor pull secret to the hardened single-volume controller')

def image_digest_artifacts():
    action_path = 'deploy/ci/build-scan-sign-push'
    module_path = 'images/lib/ImageMetadata.psm1'
    signing_path = 'deploy/ci/setup-image-signing'
    signing = yaml.safe_load((root / signing_path / 'action.yml').read_text(encoding='utf-8'))
    assert signing['runs']['using'] == 'composite'
    installers = signing['runs']['steps']
    assert len(installers) == 1
    installer = installers[0]
    assert re.fullmatch(r'sigstore/cosign-installer@[a-f0-9]{40}', installer['uses'])
    assert re.fullmatch(r'v[0-9]+\.[0-9]+\.[0-9]+', installer['with']['cosign-release'])
    assert 'if' not in installer and 'continue-on-error' not in installer
    action = yaml.safe_load((root / action_path / 'action.yml').read_text(encoding='utf-8'))
    steps = action['runs']['steps']
    resolve = next(step for step in steps if step.get('id') == 'image-inputs')
    login = next(step for step in steps if 'docker login ' in step.get('run', ''))
    build = next(step for step in steps if 'docker build ' in step.get('run', ''))
    push = next(step for step in steps if step.get('id') == 'digest')
    scan = next(step for step in steps if '--format cyclonedx' in step.get('run', ''))
    producer = next(step for step in steps if step.get('id') == 'digest-lock')
    proof = next(step for step in steps if 'cosign verify-attestation ' in step.get('run', ''))
    cleanup = next(step for step in steps if step.get('id') == 'cleanup-sbom')
    assert steps.index(resolve) < steps.index(login) < steps.index(build) < steps.index(scan)
    assert not {'image', 'tag'} & action['inputs'].keys()
    assert all(step['env']['IMAGE_TARGET'] == '${{ steps.image-inputs.outputs.target }}' for step in (build, scan, push))
    assert all('${{' not in step['run'] for step in (build, scan, push, proof))
    assert steps.index(scan) < steps.index(push) < steps.index(proof) < steps.index(cleanup) < steps.index(producer)
    assert all('if' not in step and 'continue-on-error' not in step for step in (scan, push, proof, producer))
    assert scan['run'].count('--image-src docker') == 2
    sbom_output = '${{ steps.' + scan['id'] + '.outputs.sbom_path }}'
    assert proof['env']['SBOM_PATH'] == cleanup['env']['SBOM_PATH'] == sbom_output
    assert cleanup['if'] == '${{ always() }}'
    assert producer['env']['VERIFIED_REF'] == '${{ steps.digest.outputs.digest_ref }}'
    assert producer['env']['VERIFIED_REF'] == proof['env']['DIGEST_REF']
    assert action['outputs']['digest-lock']['value'] == '${{ steps.digest-lock.outputs.path }}'
    for workflow in ('backend', 'frontend', 'image-build-wave'):
        data = yaml.safe_load((root / '.github/workflows' / f'{workflow}.yml').read_text(encoding='utf-8'))
        for job in data['jobs'].values():
            steps = job.get('steps', [])
            builds = [step for step in steps if step.get('uses') == './' + action_path]
            if not builds:
                continue
            assert all('logical-image' in step['with'] and not {'image', 'tag'} & step['with'].keys() for step in builds)
            setups = [step for step in steps if step.get('uses') == './' + signing_path]
            assert len(setups) == 1 and steps.index(setups[0]) < min(map(steps.index, builds)), workflow
            assert 'if' not in setups[0] and 'continue-on-error' not in setups[0], workflow
            assert not any(step.get('uses', '').startswith('sigstore/cosign-installer@') for step in steps), workflow
            uploads = [step for step in steps if step.get('uses', '').startswith('actions/upload-artifact@')]
            expected = ['${{ steps.' + step['id'] + '.outputs.digest-lock }}' for step in builds]
            assert len(uploads) == 1 and uploads[0]['with']['path'].splitlines() == expected, workflow
            break
        else:
            raise AssertionError(f'{workflow}: missing shared image build action')
    image_workflow = yaml.safe_load((root / '.github/workflows/images.yml').read_text(encoding='utf-8'))
    triggers = image_workflow.get('on', image_workflow.get(True))
    for event in ('push', 'pull_request'):
        assert not (triggers[event] or {}).get('paths') and not (triggers[event] or {}).get('paths-ignore'), event
    print('PASS publishing jobs install the shared pinned signer once before image builds')

    with tempfile.TemporaryDirectory(prefix='chaimir-digest-artifact-') as directory:
        workspace = Path(directory) / 'source'
        runner_temp = Path(directory) / 'runner temp'
        runner_temp.mkdir()
        (workspace / module_path).parent.mkdir(parents=True)
        shutil.copyfile(root / module_path, workspace / module_path)
        output = runner_temp / 'github-output'
        reference = 'registry.example.test:5000/service/cron@sha256:' + 'a' * 64
        command = "$ErrorActionPreference = 'Stop'\n" + producer['run']

        def produce(value, temp=str(runner_temp)):
            return subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=workspace, capture_output=True,
                                  env=os.environ | {'GITHUB_OUTPUT': str(output), 'VERIFIED_REF': value, 'RUNNER_TEMP': temp})

        for failed in (produce(reference.upper()), produce(reference, temp='')):
            assert failed.returncode != 0 and not output.exists() and not list(Path(directory).rglob('*.lock')), failed
        outputs = set()
        for verified_ref in (reference, reference.replace('/cron@', '/backend@')):
            success = produce(verified_ref)
            assert success.returncode == 0, success
            key, _, value = output.read_text(encoding='utf-8-sig').splitlines()[-1].partition('=')
            path = Path(value)
            assert key == 'path' and path.is_absolute() and runner_temp in path.parents, value
            assert path.read_bytes() == f'{verified_ref}\n'.encode('ascii')
            outputs.add(path)
        assert len(outputs) == 2 and outputs == set(runner_temp.rglob('*.lock'))
        assert not list(workspace.rglob('*.lock'))

        # Run the real dependency resolution step without executing a build.
        for path in ('deploy/ci/trivy.env', 'images/image-digests.lock', 'images/service/backend/manifest.yaml',
                     'images/service/backend/Dockerfile'):
            (workspace / path).parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(root / path, workspace / path)
        candidates = runner_temp / 'build-inputs'
        candidates.mkdir()
        candidate = candidates / 'base_go-builder.lock'
        registry = 'registry.example.test:5000'
        digest = 'sha256:' + 'e' * 64
        unused_candidate = candidates / 'base_runtime-min.lock'
        unused_candidate.write_text(f'{registry}/base/runtime-min@sha256:{"b" * 64}\n', encoding='ascii')
        published_runtime = next(line.split()[1] for line in (workspace / 'images/image-digests.lock').read_text().splitlines()
                                 if line.startswith('base/runtime-min '))
        output = workspace / 'image-input-output'
        commit = 'a' * 40
        env = os.environ | {'REGISTRY': registry, 'LOGICAL_IMAGE': 'service/backend', 'GITHUB_SHA': commit,
                            'GITHUB_OUTPUT': str(output), 'CANDIDATE_FRAGMENTS': str(candidates),
                            'REQUIRED_CANDIDATES': 'base/go-builder'}
        command = "$ErrorActionPreference = 'Stop'\n$PSDefaultParameterValues['Out-File:Encoding'] = 'utf8'\n" + resolve['run']
        for invalid in ({'REGISTRY': registry.upper()}, {'REGISTRY': f'{registry}/other'},
                        {'LOGICAL_IMAGE': f'{registry}/service/backend'}, {'LOGICAL_IMAGE': 'service/backend:old'},
                        {'GITHUB_SHA': 'not-a-commit'}):
            result = subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=workspace,
                                    capture_output=True, env=env | invalid)
            assert result.returncode != 0 and not output.exists(), result
        for host in ('foreign.example.test', registry):
            candidate.write_text(f'{host}/base/go-builder@{digest}\n', encoding='ascii')
            result = subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=workspace, capture_output=True, env=env)
            if host != registry:
                assert result.returncode != 0 and b'Verified registry' in result.stderr and not output.exists(), result
            else:
                assert result.returncode == 0, result
                lines = output.read_text(encoding='utf-8-sig').splitlines()
                assert f'GO_BUILDER_IMAGE={registry}/base/go-builder@{digest}' in lines, lines
                assert f'RUNTIME_IMAGE={registry}/base/runtime-min@{published_runtime}' in lines, lines
                assert [line for line in lines if line.startswith('target=')] == [f'target={registry}/service/backend:{commit}']
        output.unlink()
        unrelated = candidates / 'infra_redis.lock'
        unrelated.write_text(f'{registry}/infra/redis@{digest}\n', encoding='ascii')
        for invalid in ({'CANDIDATE_FRAGMENTS': ''}, {'REQUIRED_CANDIDATES': 'infra/redis'}):
            result = subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=workspace,
                                    capture_output=True, env=env | invalid)
            assert result.returncode != 0 and not output.exists(), result
        candidate.unlink()
        result = subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=workspace,
                                capture_output=True, env=env)
        assert result.returncode != 0 and not output.exists(), result
        result = subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=workspace,
                                capture_output=True, env=env | {'REQUIRED_CANDIDATES': '', 'CANDIDATE_FRAGMENTS': str(unrelated)})
        assert result.returncode == 0, result
        assert f'RUNTIME_IMAGE={registry}/base/runtime-min@{published_runtime}' in output.read_text(encoding='utf-8-sig').splitlines()

        candidate.write_text(f'{registry}/base/go-builder@{digest}\n', encoding='ascii')
        for image in ('runtime/op-geth', 'infra/grafana'):
            for filename in ('manifest.yaml', 'Dockerfile'):
                path = workspace / 'images' / image / filename
                path.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(root / 'images' / image / filename, path)
            output.unlink(missing_ok=True)
            result = subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=workspace,
                                    capture_output=True, env=env | {'LOGICAL_IMAGE': image})
            assert result.returncode == 0, result
            lines = output.read_text(encoding='utf-8-sig').splitlines()
            assert f'GO_BUILDER_IMAGE={registry}/base/go-builder@{digest}' in lines, lines

        manifest = workspace / 'images/runtime/op-geth/manifest.yaml'
        clean = manifest.read_text(encoding='utf-8')
        bogus_digest = 'sha256:' + 'b' * 64
        for invalid, marker in (
            (clean.replace('  dockerfile: Dockerfile\n', '  dockerfile: Dockerfile\n  args:\n'
                           f'    GO_BUILDER_IMAGE: another.test/base/go-builder@{bogus_digest}\n'), b'args:'),
            (clean.replace('upstream:\n', 'upstream:\n  builder_image: another.test/base/go-builder\n'
                           f'  builder_digest: {bogus_digest}\n'), b'upstream.builder_image'),
        ):
            assert invalid != clean
            manifest.write_text(invalid, encoding='utf-8')
            output.unlink(missing_ok=True)
            result = subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=workspace,
                                    capture_output=True, env=env | {'LOGICAL_IMAGE': 'runtime/op-geth'})
            assert result.returncode != 0 and marker in result.stderr and not output.exists(), result
        # A new component owns both its internal and external build references.
        image = 'tool/course-ledger'
        manifest = workspace / 'images' / image / 'manifest.yaml'
        manifest.parent.mkdir(parents=True)
        dockerfile = manifest.with_name('Dockerfile')
        dockerfile.write_text('ARG COURSE_IMAGE=invalid.invalid/base/course:required\n'
                              'ARG COMPILER_IMAGE=invalid.invalid/base/compiler:required\n'
                              'FROM ${COMPILER_IMAGE} AS build\nFROM ${COURSE_IMAGE}\n', encoding='ascii')
        clean = ('supply_chain:\n  deployable: true\n  pull_by_digest: true\n'
                 'build:\n  sources:\n    COURSE_IMAGE: base/course-ledger\n'
                 f'    COMPILER_IMAGE: school.test/compiler@{digest}\n')
        lock = workspace / 'images/image-digests.lock'
        with lock.open('a', encoding='ascii') as stream:
            stream.write(f'base/course-ledger {digest}\n')
        for text, valid in ((clean, True), (clean.replace(digest, 'latest'), False),
                            (clean + '    COURSE_IMAGE: base/other\n', False),
                            (clean + '    UNUSED_IMAGE: base/course-ledger\n', False),
                            (clean.replace('base/course-ledger', 'base/no-lock'), False)):
            manifest.write_text(text, encoding='ascii')
            output.unlink(missing_ok=True)
            result = subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=workspace,
                                    capture_output=True, env=env | {'LOGICAL_IMAGE': image, 'REQUIRED_CANDIDATES': ''})
            assert (result.returncode == 0) == valid and output.exists() == valid, result
            if valid:
                lines = output.read_text(encoding='utf-8-sig').splitlines()
                assert f'COURSE_IMAGE={registry}/base/course-ledger@{digest}' in lines, lines
                assert f'COMPILER_IMAGE=school.test/compiler@{digest}' in lines, lines
    print('PASS verified image fragments use one writer and only selected dependencies override the published lock')

    tag = 'candidate-test'
    image = 'registry.example.test:5000/service/backend'
    digest = 'sha256:' + 'a' * 64
    receipt = f'{tag}: digest: {digest} size: 1234'
    command = r'''
docker() {
    [[ $# == 2 && $1 == push && $2 == "$IMAGE_TARGET" ]] || return 99
    printf '%s\n' 'The push refers to repository [registry.example.test:5000/service/backend]' "$RECEIPT"
    return "$PUSH_STATUS"
}
''' + push['run']
    with tempfile.TemporaryDirectory(prefix='chaimir-push-receipt-') as directory:
        output = Path(directory) / 'github-output'
        script = Path(directory) / 'push-test.sh'
        script.write_bytes(command.encode('utf-8'))
        for status, report in ((0, ''), (0, receipt.upper()), (0, 'other-' + receipt),
                               (0, f'{receipt}\n{receipt}'), (3, receipt), (0, receipt)):
            env = os.environ | {'IMAGE_TARGET': f'{image}:{tag}', 'RECEIPT': report, 'PUSH_STATUS': str(status),
                                'GITHUB_OUTPUT': str(output)}
            result = subprocess.run([os.environ['METADATA_TEST_BASH'], '--noprofile', '--norc', script.as_posix()],
                                    cwd=directory, env=env, capture_output=True)
            if status == 0 and report == receipt:
                assert result.returncode == 0 and output.read_text().splitlines() == [f'digest_ref={image}@{digest}'], result
            else:
                assert result.returncode != 0 and not output.exists(), result
    print('PASS CI push binds signature input to one successful push result')

    def run_step(workspace, env, body):
        script = workspace / 'step.sh'
        script.write_bytes(body.encode('utf-8'))
        return subprocess.run([os.environ['METADATA_TEST_BASH'], '--noprofile', '--norc', script.as_posix()],
                              cwd=workspace, env=os.environ | env, capture_output=True)

    scan_stub = r"""
docker() {
    local mount= output= format=
    [[ $1 == run && $2 == --rm && ${!#} == "$IMAGE:$TAG" ]] || return 99
    while (($#)); do
        case $1 in
            -v) if [[ $2 == *:/output ]]; then mount=${2%:/output}; fi; shift ;;
            --output) output=$2; shift ;;
            --format) format=$2; shift ;;
        esac
        shift
    done
    if [[ $format == table ]]; then return "$TABLE_STATUS"; fi
    [[ $format == cyclonedx && -d $mount && $mount != "$RUNNER_TEMP" && $output == /output/* ]] || return 98
    case $SBOM_RESULT in
        missing) return 0 ;;
        empty) : > "$mount/${output#/output/}" ;;
        failed|success) printf '%s' "$IMAGE" > "$mount/${output#/output/}" ;;
        *) return 97 ;;
    esac
    if [[ $SBOM_RESULT == failed ]]; then return 3; fi
}
"""
    proof_stub = r"""
cosign() {
    case $1 in
        public-key) printf 'fixture public key\n' ;;
        sign|verify|verify-attestation) [[ ${!#} == "$DIGEST_REF" ]] ;;
        attest)
            [[ ${!#} == "$DIGEST_REF" ]] || return 99
            while [[ $# -gt 1 && $1 != --predicate ]]; do shift; done
            [[ $1 == --predicate && $2 == "$SBOM_PATH" && $(<"$2") == "$IMAGE" ]] || return 98
            printf '%s' "$2" > "$PROOF_USED"
            ;;
        *) return 97 ;;
    esac
}
"""
    with tempfile.TemporaryDirectory(prefix='chaimir-ci-sbom-') as directory:
        workspace = Path(directory)
        runner_temp = workspace / 'runner temp'
        runner_temp.mkdir()
        stale = runner_temp / 'chaimir-image-sbom.cdx.json'
        stale.write_bytes(b'previous image SBOM')
        output, proof_used = (workspace / name for name in ('github-output', 'proof-used'))
        base_env = {'GITHUB_OUTPUT': output.as_posix(), 'RUNNER_TEMP': runner_temp.as_posix(),
                    'GITHUB_WORKSPACE': workspace.as_posix(), 'TRIVY_IMAGE': 'fixture-scanner',
                    'TRIVY_SKIP_FILES': '', 'TAG': tag, 'TABLE_STATUS': '0'}
        def run_scan(name, outcome, table_status='0'):
            output.unlink(missing_ok=True)
            env = base_env | {'IMAGE': name, 'IMAGE_TARGET': f'{name}:{tag}',
                              'SBOM_RESULT': outcome, 'TABLE_STATUS': table_status}
            return run_step(workspace, env, scan_stub + scan['run'])

        def get_sbom(name):
            result = run_scan(name, 'success')
            assert result.returncode == 0, result
            key, _, value = output.read_text(encoding='utf-8').strip().partition('=')
            path = Path(value)
            assert key == 'sbom_path' and path.parent.parent == runner_temp and path.read_text() == name, (key, path)
            return path

        first = get_sbom(image)
        for outcome, table_status, expected in (('success', '5', 5), ('failed', '0', 3),
                                                 ('missing', '0', 1), ('empty', '0', 1)):
            result = run_scan('registry.example.test/service/migrate', outcome, table_status)
            assert result.returncode == expected and not output.exists(), result
            assert set(runner_temp.iterdir()) == {stale, first.parent}
            assert first.read_text() == image and stale.read_bytes() == b'previous image SBOM'

        cron_image = 'registry.example.test/service/cron'
        current = get_sbom(cron_image)
        assert current.parent != first.parent
        env = base_env | {'IMAGE': cron_image, 'SBOM_PATH': current.as_posix(), 'DIGEST_REF': cron_image + '@' + digest,
                          'COSIGN_PRIVATE_KEY': 'fixture-key', 'PROOF_USED': proof_used.as_posix()}
        result = run_step(workspace, env, proof_stub + proof['run'])
        assert result.returncode == 0 and proof_used.read_text() == current.as_posix(), result
        for path in (current.as_posix(), '', first.as_posix()):
            result = run_step(workspace, {'SBOM_PATH': path}, cleanup['run'])
            assert result.returncode == 0, result
            assert not current.parent.exists() and stale.read_bytes() == b'previous image SBOM'
            if path != first.as_posix():
                assert first.read_text() == image
        assert set(runner_temp.iterdir()) == {stale}
    print('PASS CI signs only its current SBOM and cleans only artifacts owned by the invocation')

image_digest_artifacts()

backend_workflow = yaml.safe_load((root / '.github/workflows/backend.yml').read_text(encoding='utf-8'))
backend_jobs = backend_workflow['jobs']
detect = backend_jobs['detect-image-build']
verify = backend_jobs['verify-image-build']
verify_steps = verify['steps']
benchmark = next(step for step in verify_steps if step.get('id') == 'benchmark-report')
upload = next(step for step in verify_steps if step.get('id') == 'upload-benchmark-report')
gate = next(step for step in verify_steps if step.get('id') == 'benchmark-gate')
assert detect['outputs']['comparison_base'] == '${{ steps.detect.outputs.comparison_base }}'
assert verify['needs'] == 'detect-image-build'
assert benchmark['env']['COMPARISON_BASE'] == '${{ needs.detect-image-build.outputs.comparison_base }}'
assert 'git worktree add --detach "$benchmark_base" "${COMPARISON_BASE:?}"' in benchmark['run']
assert '${{ github.event' not in benchmark['run'] and 'git rev-parse' not in benchmark['run']
assert verify_steps.index(benchmark) < verify_steps.index(upload) < verify_steps.index(gate)
assert 'if' not in upload and 'continue-on-error' not in gate
assert upload['with']['if-no-files-found'] == 'error'
assert upload['with']['path'].splitlines() == [f'backend/benchmark-{name}' for name in
                                             ('base.txt', 'current.txt', 'comparison.txt', 'comparison.csv')]
with tempfile.TemporaryDirectory(prefix='chaimir-benchmark-gate-') as directory:
    cwd = Path(directory)
    script = cwd / 'benchmark-gate.sh'
    script.write_bytes(gate['run'].encode('utf-8'))
    for delta, expected in (('+10.00%', 0), ('+10.01%', 1), ('~', 0)):
        (cwd / 'benchmark-comparison.csv').write_text(f',sec/op,,,,\nBenchmarkFixture,1,2,3,4,{delta}\n', encoding='utf-8')
        result = subprocess.run([os.environ['METADATA_TEST_BASH'], '--noprofile', '--norc', script.as_posix()],
                                cwd=cwd, env=os.environ | backend_workflow['env'], capture_output=True)
        assert result.returncode == expected, result
print('PASS backend benchmark consumes the selected commit and uploads before enforcing thresholds')

def check_promotion_fragments():
    sync = root / 'images/sync-image-metadata.ps1'
    with tempfile.TemporaryDirectory(prefix='chaimir-promotion-') as directory:
        repo = Path(directory)
        images = ('service/backend', 'service/frontend', 'infra/snapshot-controller')
        for image in images:
            manifest = Path('images') / image / 'manifest.yaml'
            (repo / manifest).parent.mkdir(parents=True)
            shutil.copyfile(root / manifest, repo / manifest)
        lock = repo / 'images/image-digests.lock'
        lock.write_bytes(b'')
        base = repo / 'deploy/base/kustomization.yaml'
        middleware = repo / 'deploy/components/middleware/kustomization.yaml'
        for path, names in ((base, images[:2]), (middleware, ('infra/upstream',))):
            path.parent.mkdir(parents=True)
            path.write_bytes(('# miroir v\u00e9rifi\u00e9\nimages:\n' + ''.join(
                f'  - name: chaimir/{name.removeprefix("service/")}\n    newName: registry.example.test/{name}\n'
                for name in names)).rstrip('\n').encode('utf-8'))
        config = repo / 'deploy/config/chaimir.env'
        config.parent.mkdir()
        local_config = repo / 'backend/.env'
        adapter = 'SIM_BACKEND_STDIO_ADAPTERS_JSON'
        adapters = f'{adapter}=[{{"image":"registry.example.test/service/backend@sha256:{"0" * 64}"}}]\n'
        key = 'PLATFORM_IMAGE_ATTESTATIONS_JSON'
        proof_env = f'IMAGE_REGISTRY=registry.example.test\n{key}=[]\n'
        original = proof_env + adapters

        def write_config(text):
            config.write_bytes(text.replace('\n', '\r\n').encode('utf-8-sig'))

        required = (lock, base, middleware, config)

        def files_before():
            return {file: file.read_bytes() if file.exists() else None for file in (*required, local_config)}

        write_config(original)
        before = files_before()
        fragments = repo / 'fragments'
        fragments.mkdir()
        command = '& $env:SYNC -RepoRoot $PWD.Path -FragmentsPath ./fragments'

        def promote(options=''):
            return subprocess.run([powershell, '-NoProfile', '-Command', command + options], cwd=repo, capture_output=True,
                                  env=os.environ | {'SYNC': str(sync)})

        def fragment(name, digest, registry='registry.example.test'):
            return f'{registry}/{name}@{digest}\n'.encode('ascii')

        entries = [(name, f'sha256:{digit * 64}') for name, digit in zip(images, 'abc')]
        first, second, snapshot = (fragment(name, digest) for name, digest in entries)
        one, two = (fragments / f'{name}.lock' for name in ('one', 'two'))
        for invalid, marker in (({one: first + second}, b'one.lock'), ({one: first, two: first}, b'service/backend'),
                                ({one: fragment(*entries[0], registry='foreign.example.test')}, b'Verified registry'),
                                ({one: f'{entries[0][0]} {entries[0][1]}\n'.encode('ascii')}, b'one.lock')):
            for file, contents in invalid.items():
                file.write_bytes(contents)
            result = promote()
            assert result.returncode != 0 and marker in result.stderr, result
            assert files_before() == before, result
            for file in invalid:
                file.unlink()

        one.write_bytes(first)
        nested = fragments / 'nested'
        nested.mkdir()
        (nested / two.name).write_bytes(second)
        result = promote()
        assert result.returncode != 0 and b'nested' in result.stderr, result
        assert files_before() == before, result
        (nested / two.name).unlink()
        nested.rmdir()
        two.write_bytes(second)
        (fragments / 'snapshot.lock').write_bytes(snapshot)
        for missing in required:
            missing.unlink()
            rejected = files_before()
            result = promote()
            assert result.returncode != 0 and missing.name.encode('ascii') in result.stderr, (missing, result)
            assert files_before() == rejected, result
            missing.write_bytes(before[missing])
        config.write_bytes(b'\xff')
        rejected = files_before()
        result = promote()
        assert result.returncode != 0 and b'GetString' in result.stderr, result
        assert files_before() == rejected, result
        config.write_bytes(before[config])
        for option in ('DigestLockPath', 'KustomizePaths', 'EnvPaths', 'AttestationEnvPaths', 'SimAdapterEnvKey', 'ExpectedDigestLockPath'):
            result = promote(f' -{option} ignored')
            assert result.returncode != 0 and b'NamedParameterNotFound' in result.stderr, (option, result)
            assert files_before() == before, result
        for invalid_proof, marker in (('', key), (f'{key}=[]\n{key}=[]\n', key),
                                      (f'{key}=["foreign/image"]\n', key), (f'{key}=[{{\n', 'ConvertFrom-Json')):
            write_config(original.replace(f'{key}=[]\n', invalid_proof))
            rejected = files_before()
            result = promote()
            assert result.returncode != 0 and marker.encode('ascii') in result.stderr, result
            assert files_before() == rejected, result
        write_config(original)
        result = promote()
        assert result.returncode == 0 and lock.read_bytes() == ''.join(f'{name} {digest}\n' for name, digest in sorted(entries)).encode('ascii'), result
        assert not local_config.exists(), result
        base_bytes = base.read_bytes()
        assert base_bytes.startswith('# miroir v\u00e9rifi\u00e9\n'.encode('utf-8')) and not base_bytes.endswith(b'\n')
        assert all(f'sha256:{digit * 64}'.encode('ascii') in base_bytes for digit in ('a', 'b'))
        config_bytes = config.read_bytes()
        assert config_bytes.startswith(b'\xef\xbb\xbf') and config_bytes.count(b'\r\n') == config_bytes.count(b'\n') == 3
        env = dict(line.split('=', 1) for line in config_bytes.decode('utf-8-sig').splitlines())
        assert json.loads(env[adapter])[0]['image'].endswith('sha256:' + 'a' * 64)
        assert len(json.loads(env[key])) == 3

        upstream = repo / 'images/infra/upstream/manifest.yaml'
        upstream.parent.mkdir(parents=True)
        upstream.write_text('image: infra/upstream\ncategory: infra\nname: upstream\nsource:\n  type: upstream-pinned\n'
                            'supply_chain:\n  deployable: true\n  pull_by_digest: true\nupstream:\n  registry: mirror.example.test\n'
                            '  image: testing/image\n  digest: sha256:' + 'd' * 64 + '\n', encoding='ascii')
        for verified in (one, two, fragments / 'snapshot.lock'):
            verified.unlink()
        before = files_before()
        (fragments / 'upstream.lock').write_bytes(fragment('infra/upstream', 'sha256:' + 'e' * 64))
        result = promote()
        assert result.returncode != 0 and b'manifest.upstream.digest' in result.stderr, result
        assert files_before() == before, result
        upstream_digest = 'sha256:' + 'd' * 64
        (fragments / 'upstream.lock').write_bytes(fragment('infra/upstream', upstream_digest))
        config_text = config_bytes.decode('utf-8-sig').replace('\r\n', '\n')
        records = json.loads(env[key])
        backend_proof = next(item for item in records if '/service/backend@' in item['image_url'])
        for field, invalid in (('cosign_verified', 'false'), ('digest', 'sha256:' + 'e' * 64)):
            original_value = backend_proof[field]
            backend_proof[field] = invalid
            write_config(config_text.replace(env[key], json.dumps(records)))
            rejected = files_before()
            result = promote()
            assert result.returncode != 0 and b'service/backend' in result.stderr, (field, result)
            assert files_before() == rejected, result
            backend_proof[field] = original_value
        backend_proof['trivy_status'] = 'PASSED'
        write_config(config_text.replace(env[key], json.dumps(records)))
        write_config(config_text.replace('IMAGE_REGISTRY=registry.example.test',
                                          'IMAGE_REGISTRY=foreign.example.test'))
        rejected = files_before()
        result = promote()
        assert result.returncode != 0 and b'Verified registry' in result.stderr, result
        assert files_before() == rejected, result
        write_config(config_text.replace(env[key], f'{key}=[{{'))
        rejected = files_before()
        result = promote()
        assert result.returncode != 0 and b'ConvertFrom-Json' in result.stderr, result
        assert files_before() == rejected, result
        backend_proof['trivy_status'] = 'passed'
        write_config(config_text)
        result = promote()
        assert result.returncode == 0 and f'infra/upstream {upstream_digest}'.encode() in lock.read_bytes(), result
        projection, = yaml.safe_load(middleware.read_bytes())['images']
        assert projection['digest'] == upstream_digest, projection
        promoted_env = dict(line.split('=', 1) for line in config.read_text(encoding='utf-8-sig').splitlines())
        proofs = promoted_env[key]
        proof = {'image_url': f'registry.example.test/infra/upstream@{upstream_digest}', 'digest': upstream_digest,
                 'cosign_verified': True, 'trivy_status': 'passed'}
        assert json.loads(proofs) == sorted([*records, proof], key=lambda item: item['image_url']), proofs
        assert json.loads(promoted_env[adapter])[0]['image'].endswith('sha256:' + 'a' * 64)
        assert not local_config.exists()

        # Isolate the upstream from the build manifests to exercise the strict source contract too.
        source_repo = repo / 'validate-upstream'
        source_manifest = source_repo / upstream.relative_to(repo)
        source_manifest.parent.mkdir(parents=True)
        shutil.copyfile(upstream, source_manifest)
        source_manifest.with_name('README.md').touch()
        (source_repo / 'deploy/ci').mkdir(parents=True)
        shutil.copyfile(root / 'deploy/ci/trivy.env', source_repo / 'deploy/ci/trivy.env')
        (source_repo / 'backend').mkdir()
        shutil.copyfile(root / 'backend/go.mod', source_repo / 'backend/go.mod')
        source_lock = source_repo / 'images/image-digests.lock'
        source_config = source_repo / 'deploy/config/chaimir.env'
        source_config.parent.mkdir()
        shutil.copyfile(root / 'deploy/config/supply-chain-tools.env', source_config.with_name('supply-chain-tools.env'))
        validator = root / 'images/validate-image-metadata.ps1'
        validation = [powershell, '-NoProfile', '-File', str(validator), '-RepoRoot', str(source_repo)]
        for locked, records, unpromoted, passes in (
            ('', [], True, True), ('', [], False, False), ('', [proof], True, False),
            (upstream_digest, [], True, False), (upstream_digest, [proof], False, True),
            (upstream_digest, [proof | {'digest': 'sha256:' + 'e' * 64}], True, False),
            (upstream_digest, [proof | {'cosign_verified': 'false'}], True, False),
            (upstream_digest, [proof | {'cosign_verified': 1}], True, False),
            (upstream_digest, [proof | {'trivy_status': 'failed'}], True, False),
            (upstream_digest, [proof, proof], True, False),
        ):
            source_lock.write_text(f'infra/upstream {locked}\n' if locked else '', encoding='ascii')
            source_config.write_text('IMAGE_REGISTRY=registry.example.test\n'
                                     f'PLATFORM_IMAGE_ATTESTATIONS_JSON={json.dumps(records)}\n', encoding='ascii')
            result = subprocess.run(validation + (['-AllowUnpromoted'] if unpromoted else []), capture_output=True)
            assert (result.returncode == 0) == passes, result
            if not passes:
                assert b'infra/upstream' in result.stderr, result
        source_config.unlink()
        result = subprocess.run(validation + ['-AllowUnpromoted'], capture_output=True)
        assert result.returncode != 0 and b'chaimir.env' in result.stderr, result
        source_config.write_text('IMAGE_REGISTRY=registry.example.test\n'
                                 f'PLATFORM_IMAGE_ATTESTATIONS_JSON={json.dumps([proof])}\n', encoding='ascii')
        result = subprocess.run(validation + ['-UnknownMetadataOption'], capture_output=True)
        assert result.returncode != 0 and b'NamedParameterNotFound' in result.stderr, result
    print('PASS promotion rejects invalid fragments and projections before writes and preserves composed output')

check_promotion_fragments()

def check_hosted_promotion_source():
    with tempfile.TemporaryDirectory(prefix='chaimir-promotion-source-') as directory:
        repo = Path(directory)

        def put(name, text):
            path = repo / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(text.encode('utf-8'))
            return path

        def git(*args):
            result = subprocess.run(['git', *args], cwd=repo, capture_output=True)
            assert result.returncode == 0, (args, result.stdout, result.stderr)
            return result.stdout.decode().strip()

        def digest(digit):
            return 'sha256:' + digit * 64

        def lock_entries(entries):
            return ''.join(f'{name} {digest(entries[name])}\n' for name in sorted(entries))

        backend, builder, runtime, unrelated = 'service/backend', 'base/go-builder', 'base/runtime-min', 'base/chain-tools'
        source_entries = {backend: 'a', builder: 'b', runtime: 'c', unrelated: 'f'}
        for name in source_entries:
            build = ('build:\n  context: ../../..\n  dockerfile: images/service/backend/Dockerfile\n'
                     '  sources:\n    GO_BUILDER_IMAGE: base/go-builder\n    RUNTIME_IMAGE: base/runtime-min\n'
                     if name == backend else '')
            put(f'images/{name}/manifest.yaml', f'image: {name}\nsource:\n  type: platform-built\n'
                'supply_chain:\n  deployable: true\n  pull_by_digest: true\n' + build)
            put(f'images/{name}/Dockerfile', 'ARG GO_BUILDER_IMAGE\nARG RUNTIME_IMAGE\nFROM ${GO_BUILDER_IMAGE}\n'
                'COPY backend/source.txt /app/source.txt\n'
                if name == backend else 'FROM scratch\n')
        put('backend/source.txt', 'release source\n')
        put('.dockerignore', 'backend/ignored/\n')
        parser = 'images/lib/ImageMetadata.psm1'
        action = 'deploy/ci/build-scan-sign-push/action.yml'
        for name in (parser, action, 'images/lib/ImagePromotionSource.psm1'):
            (repo / name).parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(root / name, repo / name)
        shutil.copytree(root / 'deploy/ci/image-inputs', repo / 'deploy/ci/image-inputs')
        sync = repo / 'images/sync-image-metadata.ps1'
        shutil.copyfile(root / 'images/sync-image-metadata.ps1', sync)
        lock = put('images/image-digests.lock', lock_entries(source_entries))
        base = put('deploy/base/kustomization.yaml', 'images: []\n')
        middleware = put('deploy/components/middleware/kustomization.yaml', 'images: []\n')
        adapters = f'SIM_BACKEND_STDIO_ADAPTERS_JSON=[{{"image":"registry.example.test/{backend}@{digest("a")}"}}]\n'
        config = put('deploy/config/chaimir.env', 'IMAGE_REGISTRY=registry.example.test\n'
                     'PLATFORM_IMAGE_ATTESTATIONS_JSON=[]\n' + adapters)
        documents = (lock, base, middleware, config, repo / 'backend/.env')

        def snapshot():
            return {path: path.read_bytes() if path.exists() else None for path in documents}

        git('init', '-q')
        git('config', 'core.autocrlf', 'false')
        git('config', 'user.name', 'fixture')
        git('config', 'user.email', 'fixture@example.test')
        git('add', '.')
        git('commit', '-qm', 'source')
        source = git('rev-parse', 'HEAD')
        original = snapshot()
        put('fragments/backend.lock', f'registry.example.test/{backend}@{digest("d")}\n')

        def reset(overrides=None):
            for path, contents in original.items():
                if contents is not None:
                    path.write_bytes(contents)
            lock.write_bytes(lock_entries(source_entries | (overrides or {})).encode('ascii'))

        workflow = yaml.safe_load((root / '.github/workflows/image-metadata-promotion.yml').read_text(encoding='utf-8'))
        steps = workflow['jobs']['promote']['steps']
        paths_step, branch_step, publish_step = (next(step for step in steps if step.get('id') == step_id)
                                                for step_id in ('promotion-paths', 'branch', 'publish'))
        checkout = next(step for step in steps if step.get('uses', '').startswith('actions/checkout@'))
        assert checkout['with']['ref'] == 'main' and steps.index(checkout) < steps.index(paths_step) < steps.index(branch_step)
        for step in (branch_step, publish_step):
            assert step['env']['METADATA_PATHS'] == '${{ steps.promotion-paths.outputs.paths }}', step
        output = repo / 'github-output'
        result = subprocess.run([powershell, '-NoProfile', '-Command', paths_step['run']], cwd=repo,
                                capture_output=True, env=os.environ | {'GITHUB_OUTPUT': str(output)})
        assert result.returncode == 0, result
        header, *paths, end, branch_output = output.read_text(encoding='utf-8').splitlines()
        assert header == 'paths<<PROMOTION_PATHS' and end == 'PROMOTION_PATHS', output.read_bytes()
        assert sorted(paths) == sorted(path.relative_to(repo).as_posix() for path in documents[:-1]), paths
        key, branch = branch_output.split('=', 1)
        assert key == 'branch' and branch
        for step in (branch_step, publish_step, steps[-1]):
            assert step['env']['AUTOMATION_BRANCH'] == '${{ steps.promotion-paths.outputs.branch }}', step

        publish_script = put('publish.sh', publish_step['run'])
        def publish():
            return subprocess.run([os.environ['METADATA_TEST_BASH'], '--noprofile', '--norc', publish_script.as_posix()],
                                  cwd=repo, capture_output=True, env=os.environ | {'METADATA_PATHS': '\n'.join(paths),
                                      'PREVIOUS_TIP': source, 'TARGET_COMMIT': source, 'GITHUB_OUTPUT': output.as_posix()})

        unchanged = publish()
        assert unchanged.returncode == 0 and git('rev-parse', 'HEAD') == source, unchanged
        outside = put('backend/source.txt', 'outside promotion paths\n')
        rejected = publish()
        assert rejected.returncode != 0 and git('rev-parse', 'HEAD') == source, rejected
        git('add', outside.relative_to(repo).as_posix())
        rejected = publish()
        assert rejected.returncode != 0 and git('rev-parse', 'HEAD') == source, rejected
        put('backend/source.txt', 'release source\n')
        git('add', outside.relative_to(repo).as_posix())
        print('PASS hosted promotion shares the trusted path output and rejects unrelated tracked changes')

        sync_step = next(step for step in steps if './images/sync-image-metadata.ps1' in step.get('run', ''))
        command = "$ErrorActionPreference = 'Stop'\n" + sync_step['run']

        def commit_lock(message):
            git('add', 'images/image-digests.lock')
            if git('diff', '--cached', '--name-only'):
                git('commit', '-qm', message)
            return git('rev-parse', 'HEAD')

        def promote(reject=None, source_commit=source, target_commit=None, pending_commit='', expected=None):
            if target_commit is None:
                target_commit = commit_lock('target lock')
            before = snapshot()
            result = subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=repo,
                capture_output=True, env=os.environ | {'GITHUB_SHA': source_commit, 'TARGET_COMMIT': target_commit,
                    'PENDING_COMMIT': pending_commit, 'FRAGMENTS_PATH': str(repo / 'fragments')})
            if reject:
                assert result.returncode != 0 and reject.encode() in result.stderr, result
                assert snapshot() == before, result
            else:
                assert result.returncode == 0, result
                for image, digit in (expected or {backend: 'd'}).items():
                    assert f'{image} {digest(digit)}'.encode() in lock.read_bytes(), result

        reset({builder: 'e'})
        promote(reject=builder)
        reset()
        promote()
        # Replaying an already promoted candidate is allowed.
        promote()
        local_env = repo / 'backend/.env'
        local_env.parent.mkdir(parents=True, exist_ok=True)
        local_env.write_text('local workspace file, not a hosted promotion input\n', encoding='utf-8')
        local_contents = local_env.read_bytes()
        promote()
        assert local_env.read_bytes() == local_contents
        local_env.unlink()
        put('backend/ignored/local.txt', 'not in context\n')
        put('backend/unrelated.txt', 'not copied\n')
        promote()
        backend_source = put('backend/source.txt', 'working tree drift\n')
        promote(reject='backend/source.txt')
        backend_source.write_bytes(b'release source\n')
        reset({unrelated: 'e'})
        promote()
        assert f'{unrelated} {digest("e")}'.encode() in lock.read_bytes()
        reset({builder: 'e'})
        candidate = put('fragments/base.lock', f'registry.example.test/{builder}@{digest("e")}\n')
        promote()
        assert f'{builder} {digest("e")}'.encode() in lock.read_bytes()
        reset({builder: '9'})
        promote(reject=builder)
        candidate.unlink()
        reset({backend: 'e'})
        promote(reject=backend)
        reset()
        lock.write_bytes(lock_entries({backend: 'a', runtime: 'c'}).encode('ascii'))
        promote(reject=builder)
        missing_source = commit_lock('missing base')
        promote(reject=builder, source_commit=missing_source)
        reset()
        promote(reject=builder, source_commit=missing_source)
        reset()
        for name in (f'images/{backend}/manifest.yaml', f'images/{backend}/Dockerfile', parser, action):
            path = repo / name
            contents = path.read_bytes()
            path.write_bytes(contents + b'\n# drift\n')
            promote(reject=name)
            path.write_bytes(contents)
        manifest = repo / f'images/{builder}/manifest.yaml'
        contents = manifest.read_text(encoding='ascii')
        manifest.unlink()
        promote(reject=builder)
        put(f'images/{builder}/manifest.yaml', contents.replace('deployable: true', 'deployable: false') +
            '  block_reason: retired\n')
        promote(reject=builder)
        print('PASS hosted promotion checks source definitions and direct base digests before writes')

        put(f'images/{builder}/manifest.yaml', contents)
        reset()
        target = commit_lock('main before promotion')
        promote(target_commit=target)
        metadata_paths = [path.relative_to(repo).as_posix() for path in documents if path.exists()]
        git('add', *metadata_paths)
        git('commit', '-qm', 'pending service')
        pending = git('rev-parse', 'HEAD')

        source_gate = yaml.safe_load((root / '.github/workflows/ci.yml').read_text(encoding='utf-8'))['jobs']['source-contracts']['steps']
        merge_gate = next((step for step in source_gate if step.get('id') == 'image-promotion-source'), None)
        assert merge_gate is not None, 'Source contracts never compare pending image inputs with the merge tree'
        checkout = next(step for step in source_gate if step.get('uses', '').startswith('actions/checkout@'))
        assert checkout['with']['fetch-depth'] == 0
        assert merge_gate['if'] == "github.event_name == 'pull_request' || github.event_name == 'merge_group'"
        git('update-ref', f'refs/remotes/origin/{branch}', pending)

        def check_merge(event_name='merge_group', base_commit=target, head=pending, reject=None, same_repo=True):
            merge_head = git('rev-parse', 'HEAD')
            payload = ({'merge_group': {'base_sha': base_commit, 'head_sha': merge_head}} if event_name == 'merge_group' else
                       {'pull_request': {'head': {'sha': head, 'repo': {'id': 23 if same_repo else 24}},
                                         'base': {'repo': {'id': 23}}}})
            event = put('event.json', json.dumps(payload))
            before = snapshot()
            result = subprocess.run([powershell, '-NoProfile', '-Command', merge_gate['run']], cwd=repo,
                capture_output=True, env=os.environ | {'GITHUB_EVENT_PATH': str(event),
                    'GITHUB_EVENT_NAME': event_name, 'GITHUB_SHA': merge_head})
            if reject:
                assert result.returncode != 0 and reject.encode() in result.stderr, result
            else:
                assert result.returncode == 0, result
            assert snapshot() == before, result

        git('switch', '--detach', target)
        git('merge', '--no-ff', '--no-edit', pending)
        check_merge('pull_request')
        check_merge('pull_request', same_repo=False, reject=backend)
        check_merge()
        git('update-ref', '-d', f'refs/remotes/origin/{branch}')
        check_merge(reject=branch)
        git('switch', '--detach', target)
        check_merge()  # Source-only changes do not depend on the automation branch.
        git('update-ref', f'refs/remotes/origin/{branch}', pending)

        git('switch', '--detach', pending)
        put('deploy/config/chaimir.env', config.read_text(encoding='utf-8').replace('registry.example.test', 'other.example.test'))
        git('add', 'deploy/config/chaimir.env')
        git('commit', '-qm', 'queued registry change')
        check_merge(reject='IMAGE_REGISTRY')

        git('switch', '--detach', target)
        put('backend/source.txt', 'queued source change\n')
        git('add', 'backend/source.txt')
        git('commit', '-qm', 'independent source PR')
        check_merge()
        git('merge', '--no-ff', '--no-edit', pending)
        check_merge(reject='backend/source.txt')

        git('switch', '--detach', target)
        lock.write_bytes(lock_entries(source_entries | {builder: 'e'}).encode('ascii'))
        new_base = commit_lock('direct base changed before queue')
        lock.write_bytes(lock_entries(source_entries | {backend: 'd', builder: 'e'}).encode('ascii'))
        commit_lock('combined queue preserved new direct base')
        check_merge(base_commit=new_base, reject=builder)

        git('switch', '--detach', target)
        lock.write_bytes(lock_entries(source_entries | {backend: '9'}).encode('ascii'))
        replacement = commit_lock('different service digest already published')
        lock.write_bytes(lock_entries(source_entries | {backend: 'd'}).encode('ascii'))
        commit_lock('replay pending digest after replacement')
        check_merge(base_commit=replacement, reject=backend)
        print('PASS source contracts require an unchanged trusted image candidate on the final merge tree')

        git('switch', '--detach', pending)
        backend_fragment = repo / 'fragments/backend.lock'
        backend_fragment.unlink()
        candidate = put('fragments/base.lock', f'registry.example.test/{builder}@{digest("e")}\n')
        promote(reject=builder, target_commit=target, pending_commit=pending)
        promote(reject=backend, target_commit=target)  # A pending digest without a verified head cannot pass.
        promote(reject='TargetCommit', target_commit='')

        put('fragments/backend.lock', f'registry.example.test/{backend}@{digest("d")}\n')
        promote(target_commit=target, pending_commit=pending, expected={backend: 'd', builder: 'e'})
        git('add', *metadata_paths)
        git('commit', '-qm', 'valid replacement batch')
        candidate.unlink()
        backend_fragment.unlink()

        git('switch', '--detach', target)
        put('backend/source.txt', 'main source change\n')
        git('add', 'backend/source.txt')
        git('commit', '-qm', 'main changed only the copied source')
        new_target = git('rev-parse', 'HEAD')
        put('fragments/backend.lock', f'registry.example.test/{backend}@{digest("d")}\n')
        promote(reject='backend/source.txt', target_commit=new_target)
        backend_fragment.unlink()
        git('switch', '--detach', pending)
        git('rebase', new_target)
        put('fragments/unrelated.lock', f'registry.example.test/{unrelated}@{digest("1")}\n')
        promote(reject='backend/source.txt', target_commit=new_target, pending_commit=pending)

        git('switch', '--detach', target)
        lock.write_bytes(lock_entries(source_entries | {builder: 'e'}).encode('ascii'))
        new_target = commit_lock('main changed direct base')
        git('switch', '--detach', pending)
        git('rebase', new_target)
        promote(reject=builder, target_commit=new_target, pending_commit=pending)

        git('switch', '--detach', target)
        (repo / f'images/{backend}/Dockerfile').write_bytes(b'ARG GO_BUILDER_IMAGE\nARG RUNTIME_IMAGE\nFROM ${GO_BUILDER_IMAGE}\n')
        git('add', f'images/{backend}/Dockerfile')
        git('commit', '-qm', 'main changed pending build definition')
        new_target = git('rev-parse', 'HEAD')
        git('switch', '--detach', pending)
        git('rebase', new_target)
        promote(reject=f'images/{backend}/Dockerfile', target_commit=new_target, pending_commit=pending)

        git('switch', '--detach', pending)
        promote(target_commit=target, pending_commit=pending, expected={backend: 'd', unrelated: '1'})
        print('PASS hosted promotion protects pending candidates against later batches and main replays')

check_hosted_promotion_source()

def check_common_image_selection():
    workflow = yaml.safe_load((root / '.github/workflows/images.yml').read_text(encoding='utf-8'))
    jobs = workflow['jobs']
    steps = jobs['discover']['steps']
    discover = next(step for step in steps if step.get('id') == 'set')
    checkout = next(step for step in steps if step.get('uses', '').startswith('actions/checkout@'))
    assert checkout['with']['ref'] == '${{ github.event.pull_request.head.sha || github.sha }}'
    assert checkout['with']['fetch-depth'] == 0 and checkout['with']['persist-credentials'] is False
    empty = json.dumps({'include': []}, separators=(',', ':'))
    for key in ('producers', 'leaves'):
        gate = jobs[f'build-{key}']['if']
        assert "github.ref == 'refs/heads/main'" in gate and "github.event_name == 'push'" in gate, gate
        assert f"needs.discover.outputs.{key} != '{empty}'" in gate, gate
        assert "github.event_name == 'workflow_dispatch'" in gate and 'pull_request' not in gate, gate
    assert "needs.build-producers.result == 'success'" in jobs['build-leaves']['if']
    assert "needs.build-leaves.result == 'success'" in jobs['merge-digest-batch']['if']
    with tempfile.TemporaryDirectory(prefix='chaimir-common-selection-') as directory:
        repo = Path(directory) / 'source'
        repo.mkdir()
        output = Path(directory) / 'output'
        names = subprocess.check_output(['git', 'ls-files', '--cached', '--others', '--exclude-standard', '-z', '--', 'images', 'deploy/ci/image-inputs',
                                         '.dockerignore', '.github/workflows/images.yml',
                                         '.github/workflows/image-build-wave.yml'], cwd=root).decode().split('\0')
        selector = 'deploy/ci/select-common-images.ps1'
        names.append('deploy/ci/image-build-plan.py')
        if selector not in names:
            names.append(selector)
        for name in filter(None, names):
            if name.startswith('images/') and not (name.endswith('/manifest.yaml') or name.endswith('/Dockerfile')
                                                      or name in ('images/lib/ImageMetadata.psm1', 'images/image-digests.lock')):
                continue
            target = repo / name
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(root / name, target)
        for name in ('frontend/packages/sim-sdk/src/case.ts', 'frontend/packages/sim-sdk/package.json',
                     'frontend/apps/web/src/case.ts', 'backend/cmd/backend/case.go', 'README.md'):
            target = repo / name
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text('initial\n', encoding='utf-8')

        def git(*args):
            return subprocess.check_output(['git', *args], cwd=repo, stderr=subprocess.STDOUT).decode().strip()

        git('init', '-q')
        git('config', 'user.email', 'fixture@example.test')
        git('config', 'user.name', 'Image selection fixture')
        git('config', 'core.autocrlf', 'false')
        git('add', '.')
        git('commit', '-qm', 'selection baseline')
        initial = git('rev-parse', 'HEAD')
        command = "$ErrorActionPreference = 'Stop'\n$PSDefaultParameterValues['Out-File:Encoding'] = 'utf8'\n" + discover['run']

        def select(expected=None, *, base=None, event='push', reject=False):
            output.unlink(missing_ok=True)
            result = subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=repo, capture_output=True,
                                    env=os.environ | {'GITHUB_EVENT_NAME': event, 'GITHUB_OUTPUT': str(output),
                                                      'DIFF_BASE': base or git('rev-parse', 'HEAD^')})
            if reject:
                assert result.returncode != 0 and not output.exists(), result
                return
            assert result.returncode == 0, result
            outputs = dict(line.split('=', 1) for line in output.read_text(encoding='utf-8-sig').splitlines())
            parents = [group['entries'] for group in json.loads(outputs['producers'])['include']]
            leaves = json.loads(outputs['leaves'])['include']
            entries = {}
            for batch in [*parents, leaves]:
                for item in batch:
                    deps = item['required_candidates'].split()
                    level = max((entries[dep][0] + 1 for dep in deps), default=0)
                    assert item['logical'] not in entries
                    entries[item['logical']] = (level, item)
            assert sorted(json.loads(outputs['expected'])) == sorted(entries)
            if expected is not None:
                assert set(entries) == set(expected), (expected, list(entries), result.stderr.decode(errors='replace'))
            for image, (index, entry) in entries.items():
                assert entry['safe'] == image.replace('/', '-'), entry
                for dependency in entry['required_candidates'].split():
                    assert dependency in entries and entries[dependency][0] < index, (image, dependency, entries)
            return entries

        def change(files):
            previous = git('rev-parse', 'HEAD')
            for name, content in files.items():
                target = repo / name
                if content is None:
                    target.unlink()
                else:
                    target.parent.mkdir(parents=True, exist_ok=True)
                    target.write_text(content, encoding='utf-8')
            git('add', '-A')
            git('commit', '-qm', 'selection case')
            return previous

        base = change({'frontend/packages/sim-sdk/src/case.ts': 'changed\n', 'README.md': 'documentation\n'})
        runner = select({'sim/package-runner'}, base=base)
        assert not runner['sim/package-runner'][1]['required_candidates'], runner
        base = change({'frontend/apps/web/src/case.ts': 'unrelated web\n'})
        select(set(), base=base)
        base = change({'README.md': 'only documentation\n'})
        select(set(), base=base)
        base = change({'backend/cmd/backend/case.go': 'service only\n'})
        select(set(), base=base)
        lock_name = 'images/image-digests.lock'
        promoted = (repo / lock_name).read_text(encoding='utf-8')
        base = change({lock_name: promoted + '# promotion\n',
                       'deploy/config/chaimir.env': 'projection\n', 'deploy/base/kustomization.yaml': 'projection\n'})
        select(set(), base=base)
        base = change({'frontend/packages/sim-sdk/src/case.ts': None, 'tools/moved.ts': 'changed\n'})
        select({'sim/package-runner'}, base=base)
        base = change({'frontend/packages/sim-sdk/package.json': None})
        select({'sim/package-runner'}, base=base)
        dockerfile = 'images/sim/package-runner/Dockerfile'
        base = change({dockerfile: (repo / dockerfile).read_text(encoding='utf-8') + '\nCOPY extra/sim-input.json /opt/input.json\n',
                       'extra/sim-input.json': '{}\n'})
        select({'sim/package-runner'}, base=base)
        base = change({'extra/sim-input.json': '{"new":true}\n'})
        select({'sim/package-runner'}, base=base)
        builder = 'images/base/node-builder/Dockerfile'
        base = change({builder: (repo / builder).read_text(encoding='utf-8') + '\nLABEL fixture=changed\n'})
        selected = select({'base/node-builder', 'sim/package-runner', 'infra/prometheus'}, base=base)
        assert selected['sim/package-runner'][1]['required_candidates'] == 'base/node-builder', selected
        history = 'runtime/evm-history'
        genesis = 'base/ethereum-genesis'
        lock_without_genesis = ''.join(line for line in promoted.splitlines(keepends=True) if not line.startswith(genesis + ' '))
        history_dockerfile = f'images/{history}/Dockerfile'
        base = change({lock_name: lock_without_genesis, history_dockerfile: (repo / history_dockerfile).read_text() + '\n# history input\n'})
        rebuilt = select({genesis, history}, base=base)
        assert rebuilt[history][1]['required_candidates'] == genesis, rebuilt
        go_builder = 'images/base/go-builder/Dockerfile'
        base = change({go_builder: (repo / go_builder).read_text(encoding='utf-8') + '\nLABEL fixture=changed\n'})
        selected = select(base=base)
        assert selected['base/go-builder'][0] == 0 and selected['infra/cilium-builder'][0] == 1, selected
        assert selected['infra/cilium'][0] == 2 and selected['infra/cilium-operator'][0] == 2, selected
        cilium_parents = {'infra/cilium-builder', 'infra/cilium-runtime'}
        if not any(line.startswith('infra/cilium-envoy ') for line in promoted.splitlines()):
            cilium_parents.add('infra/cilium-envoy')
        assert set(selected['infra/cilium'][1]['required_candidates'].split()) == cilium_parents, selected
        assert 'service/backend' not in selected, selected
        base = change({'deploy/ci/setup-image-signing/action.yml': 'shared signing change\n'})
        shared = select(base=base)
        full = select(base=initial, event='workflow_dispatch')
        assert shared.keys() == full.keys() and len(full) > 10, (shared, full)
        assert not any(name.startswith('service/') for name in full), full
        assert 'infra/snapshot-controller' in full, full
        assert not {'tool/blockscout', 'infra/thegraph-node'} & full.keys(), full
        assert select(base='0' * 40).keys() == full.keys()
        for path in (selector, 'deploy/ci/image-build-plan.py', '.github/workflows/images.yml', '.github/workflows/image-build-wave.yml'):
            base = change({path: (repo / path).read_text(encoding='utf-8') + '\n# orchestration input\n'})
            assert select(base=base).keys() == full.keys(), path
        # Extend the deepest existing chain through a newly registered image.
        source = 'images/base/chain-tools/manifest.yaml'
        fixture = (repo / source).read_text(encoding='utf-8').replace('chain-tools', 'deep-fixture')
        fixture = fixture.replace('build:\n', 'build:\n  sources:\n    PARENT_IMAGE: infra/cilium\n')
        change({'images/base/deep-fixture/manifest.yaml': fixture,
                'images/base/deep-fixture/Dockerfile': 'ARG PARENT_IMAGE\nFROM ${PARENT_IMAGE}\n'})
        deep = select(base=initial, event='workflow_dispatch')
        assert deep['base/deep-fixture'][0] >= 3, deep['base/deep-fixture']
        parsed = dict(line.split('=', 1) for line in output.read_text(encoding='utf-8-sig').splitlines())
        for group in json.loads(parsed['producers'])['include']:
            with tempfile.TemporaryDirectory() as checkout:
                (Path(checkout) / '.git').mkdir()
                subprocess.run([sys.executable, str(repo / 'deploy/ci/image-build-plan.py'), 'action'],
                               cwd=checkout, check=True, env=os.environ | {'IMAGE_GROUP': json.dumps(group['entries'])})
                action = yaml.safe_load((Path(checkout) / '.git/chaimir-image-group/action.yml').read_bytes())
                done = set()
                for step in action['runs']['steps']:
                    assert step['uses'] == './deploy/ci/build-scan-sign-push'
                    assert done >= set(step['with']['required-candidates'].split())
                    done.add(step['with']['logical-image'])
                assert done == {entry['logical'] for entry in group['entries']}
        missing_parent = ''.join(line for line in promoted.splitlines(keepends=True) if not line.startswith('base/node-builder '))
        base = change({lock_name: missing_parent, 'extra/sim-input.json': 'unpublished parent required\n'})
        rebuilt = select(base=base)
        assert 'base/node-builder' in rebuilt['sim/package-runner'][1]['required_candidates'].split()
        change({lock_name: promoted})
        select(base='a' * 40, reject=True)
        select(base='invalid', reject=True)
        select(set(), base=git('rev-parse', 'HEAD'))

        # PR head and target both advance: unrelated target changes must not enter the selection.
        fork = git('rev-parse', 'HEAD')
        git('checkout', '-qb', 'fixture-target')
        change({builder: (repo / builder).read_text(encoding='utf-8') + '\nLABEL target=changed\n'})
        target = git('rev-parse', 'HEAD')
        git('checkout', '--detach', fork)
        change({'extra/sim-input.json': '{"pr":true}\n'})
        select({'sim/package-runner'}, base=target, event='pull_request')
    print('PASS common selection uses actual inputs, downstream closure, contiguous waves, empty batches and PR ancestry')

check_common_image_selection()

def check_wave_handoff():
    workflow = yaml.safe_load((root / '.github/workflows/images.yml').read_text(encoding='utf-8'))
    wave = yaml.safe_load((root / '.github/workflows/image-build-wave.yml').read_text(encoding='utf-8'))
    call = wave.get('on', wave.get(True))['workflow_call']
    assert set(call['inputs']) == {'matrix'}, call['inputs']
    wave_steps = wave['jobs']['build']['steps']
    wave_download = next(step for step in wave_steps if step.get('uses', '').startswith('actions/download-artifact@'))
    wave_build = next(step for step in wave_steps if step.get('id') == 'build')
    assert wave_steps.index(wave_download) < wave_steps.index(wave_build)
    assert wave_download['if'] == "matrix.required_candidates != ''"
    assert wave_download['with']['path'].startswith('${{ runner.temp }}/')
    assert wave_build['with']['candidate-fragments'] == '${{ steps.' + wave_download['id'] + '.outputs.download-path }}'
    assert wave_build['with']['required-candidates'] == '${{ matrix.required_candidates }}'
    assert set(workflow['jobs']['build-leaves']['with']) == {'matrix'}
    discover = next(step for step in workflow['jobs']['discover']['steps'] if step.get('id') == 'set')
    with tempfile.TemporaryDirectory(prefix='chaimir-image-matrix-') as directory:
        output = Path(directory) / 'output'
        command = "$ErrorActionPreference = 'Stop'\n$PSDefaultParameterValues['Out-File:Encoding'] = 'utf8'\n" + discover['run']
        result = subprocess.run([powershell, '-NoProfile', '-Command', command],
                                cwd=root, capture_output=True, env=os.environ | {
                                    'GITHUB_EVENT_NAME': 'workflow_dispatch', 'GITHUB_OUTPUT': str(output)})
        assert result.returncode == 0, result
        outputs = dict(line.split('=', 1) for line in output.read_text(encoding='utf-8-sig').splitlines())
        entries = json.loads(outputs['leaves'])['include']
        for group in json.loads(outputs['producers'])['include']:
            entries.extend(group['entries'])
        snapshot_entry, = (entry for entry in entries if entry['logical'] == 'infra/snapshot-controller')
        assert not snapshot_entry['required_candidates'], snapshot_entry
        runner_entry, = (entry for entry in entries if entry['logical'] == 'sim/package-runner')
        assert 'base/node-builder' in runner_entry['required_candidates'].split(), runner_entry
    steps = workflow['jobs']['merge-digest-batch']['steps']
    download = next(step for step in steps if step.get('uses', '').startswith('actions/download-artifact@'))
    upload = next(step for step in steps if step.get('id') == 'upload-digests')
    gate = next(step for step in steps if 'EXPECTED_IMAGES' in step.get('env', {}))
    assert steps.index(download) < steps.index(gate) < steps.index(upload)
    downloaded_path = '${{ steps.' + download['id'] + '.outputs.download-path }}'
    assert download['with']['path'].startswith('${{ runner.temp }}/')
    assert 'if' not in gate and gate['env']['FRAGMENTS_PATH'] == upload['with']['path'] == downloaded_path
    promotion = yaml.safe_load((root / '.github/workflows/image-metadata-promotion.yml').read_text(encoding='utf-8'))
    promotion_steps = promotion['jobs']['promote']['steps']
    promotion_download = next(step for step in promotion_steps if step.get('uses', '').startswith('actions/download-artifact@'))
    sync = next(step for step in promotion_steps if './images/sync-image-metadata.ps1' in step.get('run', ''))
    assert promotion_steps.index(promotion_download) < promotion_steps.index(sync)
    assert promotion_download['with']['path'].startswith('${{ runner.temp }}/')
    assert sync['env']['FRAGMENTS_PATH'] == '${{ steps.' + promotion_download['id'] + '.outputs.download-path }}'
    assert '-FragmentsPath $env:FRAGMENTS_PATH' in sync['run']
    assert '-SourceCommit $env:GITHUB_SHA' in sync['run']
    assert '-TargetCommit $env:TARGET_COMMIT @pending' in sync['run']
    assert sync['env']['TARGET_COMMIT'] == '${{ steps.branch.outputs.target_commit }}'
    assert sync['env']['PENDING_COMMIT'] == '${{ steps.branch.outputs.pending_commit }}'
    branch = next(step for step in promotion_steps if step.get('id') == 'branch')
    assert 'target_commit=$(git rev-parse HEAD)' in branch['run']
    assert 'git merge-base --is-ancestor "$GITHUB_SHA" "$target_commit"' in branch['run']
    assert 'git rebase "$target_commit"' in branch['run']
    assert 'echo "pending_commit=$previous_tip"' in branch['run']
    assert 'echo "target_commit=$target_commit"' in branch['run']
    with tempfile.TemporaryDirectory(prefix='chaimir-digest-wave-') as directory:
        workspace = Path(directory) / 'source'
        module = Path('images/lib/ImageMetadata.psm1')
        (workspace / module).parent.mkdir(parents=True)
        shutil.copyfile(root / module, workspace / module)
        fragments = Path(directory) / 'downloaded batch'
        fragments.mkdir()
        command = "$ErrorActionPreference = 'Stop'\n" + gate['run']
        env = os.environ | {'REGISTRY': 'registry.example.test',  'EXPECTED_IMAGES': '["service/backend","service/frontend"]',
                            'FRAGMENTS_PATH': str(fragments)}

        def run_gate():
            return subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=workspace,
                                  capture_output=True, env=env)

        (fragments / 'service_backend.lock').write_text(f'registry.example.test/service/backend@sha256:{"a" * 64}\n', encoding='ascii')
        result = run_gate()
        assert result.returncode != 0, result
        frontend = fragments / 'service_frontend.lock'
        frontend.write_text(f'foreign.example.test/service/frontend@sha256:{"b" * 64}\n', encoding='ascii')
        result = run_gate()
        assert result.returncode != 0 and b'Verified registry' in result.stderr, result
        frontend.write_bytes(frontend.read_bytes().replace(b'foreign.example.test', b'registry.example.test'))
        before = {file.name: file.read_bytes() for file in fragments.iterdir()}
        result = run_gate()
        assert result.returncode == 0, result
        assert before == {file.name: file.read_bytes() for file in fragments.iterdir()}
        assert not list(workspace.rglob('*.lock'))
    print('PASS common image matrix includes the snapshot controller and waves hand off the original fragments outside source')

check_wave_handoff()

def check_local_attestation_handoff():
    script = root / 'deploy/scripts/image-attestations-generate.ps1'
    with tempfile.TemporaryDirectory(prefix='chaimir-local-proof-') as directory:
        repo = Path(directory)
        for path in ('images/service/backend/manifest.yaml', 'images/service/frontend/manifest.yaml',
                     'deploy/ci/trivy.env', 'deploy/config/supply-chain-tools.env'):
            (repo / path).parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(root / path, repo / path)
        module = Path('images/lib/ImageMetadata.psm1')
        (repo / module).parent.mkdir()
        source = (root / module).read_text(encoding='utf-8')
        # Replace only the external process boundary in the disposable module. No Docker executable is invoked.
        assert source.count('function Invoke-ChaimirProcess {') == 1
        stub = r'''
function Invoke-ChaimirProcess {
    param($FilePath, $Arguments, $TimeoutSeconds, $WorkingDirectory, $Environment)
    $expectedDocker = if ([Environment]::OSVersion.Platform -eq [PlatformID]::Win32NT) { 'docker.exe' } else { 'docker' }
    if ($FilePath -cne $expectedDocker) { throw "Unexpected subprocess: $FilePath" }
    if ($TimeoutSeconds -ne 17 -or $Arguments[0] -ne 'compose' -or $Arguments[4] -ne $env:EXPECTED_CONFIG -or
        $WorkingDirectory -ne (Join-Path $PWD.Path 'deploy')) { throw 'Compose invocation lost its config, timeout, or working directory' }
    $scannerLock = Read-ChaimirTrivyLock -RepoRoot $PWD.Path
    foreach ($key in $scannerLock.Keys) {
        if ($Environment[$key] -cne $scannerLock[$key]) { throw "Missing locked scanner input: $key" }
    }
    if ($Environment['SUPPLY_CHAIN_COSIGN_IMAGE'] -cne $env:EXPECTED_COSIGN_IMAGE -or
        $Environment['SUPPLY_CHAIN_HELM_IMAGE'] -cne $env:EXPECTED_HELM_IMAGE -or
        $Environment.ContainsKey('COSIGN_PRIVATE_KEY_PASSWORD') -or
        $Environment['SUPPLY_CHAIN_TRIVY_CACHE_SCOPE'] -cnotmatch '^[0-9a-f]{64}$' -or
        -not [IO.Path]::IsPathRooted($Environment['SUPPLY_CHAIN_EVIDENCE_HOST_DIR'])) { throw 'Compose invocation lost its scoped environment' }
    $toolIndex = if ($Arguments[9] -ceq 'trivy') { 9 } else { [Array]::IndexOf($Arguments, 'cosign') }
    $tool = $Arguments[$toolIndex]
    $operation = $Arguments[$toolIndex + 1]
    $options = ($Arguments[9..($toolIndex - 1)] -join '|')
    $password = $false
    $failed = $false
    if ($tool -ceq 'trivy') {
        if ($toolIndex -ne 9 -or $operation -cne 'image') { throw 'Unexpected Trivy invocation' }
        $sourceIndex = [Array]::IndexOf($Arguments, '--image-src')
        if ($sourceIndex -lt 0 -or $Arguments[$sourceIndex + 1] -cne 'remote') { throw 'Trivy must scan the remote registry digest' }
        $output = $Arguments[[Array]::IndexOf($Arguments, '--output') + 1]
        $hostOutput = Join-Path $Environment['SUPPLY_CHAIN_EVIDENCE_HOST_DIR'] $output.Substring(10)
        if ($output -clike '/evidence/sbom/*.cdx.json') {
            $attemptMarker = Join-Path (Split-Path -Parent $hostOutput) '.first-attempt'
            if ($env:SBOM_MODE -ceq 'failed-attempt' -and -not [IO.File]::Exists($attemptMarker)) {
                [IO.File]::WriteAllText($attemptMarker, '')
                [IO.File]::WriteAllText($hostOutput, $Arguments[-1])
                $failed = $true
            } elseif ($env:SBOM_MODE -ceq 'write') {
                [IO.File]::WriteAllText($hostOutput, $Arguments[-1])
            }
        } else {
            if ($Arguments[[Array]::IndexOf($Arguments, '--config') + 1] -cne '/trivy.yaml') { throw 'Trivy must use the canonical configuration' }
            if ($env:EMPTY_SCAN_REPORT -eq '1') { [IO.File]::WriteAllText($hostOutput, '') }
            elseif ($env:FAIL_SCAN_REPORT -eq '1') {
                [IO.File]::WriteAllText($hostOutput, '{"Results":[{"Vulnerabilities":[{"Severity":"HIGH"}]}]}')
                $failed = $true
            }
            else { [IO.File]::WriteAllText($hostOutput, '{}') }
        }
    } elseif ($tool -ceq 'cosign') {
        $keyDir = $env:EXPECTED_KEY_DIR
        $generationDirectory = $null
        $mount = switch -CaseSensitive -Regex ($operation) {
            '^generate-key-pair$' {
                $password = $true
                $volume = $Arguments[[Array]::IndexOf($Arguments, '--volume') + 1]
                if (-not $volume.EndsWith(':/cosign')) { throw 'Wrong Cosign generation mount' }
                $generationDirectory = $volume.Substring(0, $volume.Length - ':/cosign'.Length)
                if ($generationDirectory -cne $keyDir -and
                    ((Split-Path -Parent $generationDirectory) -cne (Split-Path -Parent $keyDir) -or
                    (Split-Path -Leaf $generationDirectory) -cnotlike '.cosign-keygen-*')) { throw 'Wrong Cosign generation directory' }
                $volume
            }
            '^(sign|attest)$' { $password = $true; "$(Join-Path $keyDir 'cosign.key'):/cosign/cosign.key:ro" }
            '^(verify|verify-attestation)$' { "$(Join-Path $keyDir 'cosign.pub'):/cosign/cosign.pub:ro" }
            default { throw "Unexpected Cosign operation: $operation" }
        }
        $expectedOptions = "--volume|$mount"
        if ($password) { $expectedOptions += '|--env|COSIGN_PASSWORD' }
        if ($operation -ceq 'attest') {
            $ref = $Arguments[-1]
            $name = ($ref.Substring($ref.IndexOf('/') + 1).Split('@')[0]).Replace('/', '_')
            $predicate = Join-Path $Environment['SUPPLY_CHAIN_EVIDENCE_HOST_DIR'] "sbom/$name.cdx.json"
            $expectedOptions += "|--volume|${predicate}:/predicate.json:ro"
            if ($Arguments[[Array]::IndexOf($Arguments, '--predicate') + 1] -cne '/predicate.json' -or
                [IO.File]::ReadAllText($predicate) -cne $ref) { throw 'Cosign must sign the SBOM produced for this digest' }
        }
        if ($options -cne $expectedOptions) { throw "Wrong Cosign options for ${operation}: $options" }
        if ($operation -ceq 'sign' -and $env:ATTESTATION_SIGN_GATE) {
            [IO.File]::WriteAllText("$env:ATTESTATION_SIGN_GATE.ready", '')
            $deadline = [DateTime]::UtcNow.AddSeconds(45)
            while (-not [IO.File]::Exists("$env:ATTESTATION_SIGN_GATE.go")) {
                if ([DateTime]::UtcNow -ge $deadline) { throw 'Timed out waiting for the interleaved attestation' }
                Start-Sleep -Milliseconds 25
            }
        }
    } else { throw 'Unexpected Compose tool' }
    if ($password) {
        if ($Environment['COSIGN_PASSWORD'] -cne 'fixture') { throw 'Cosign did not receive the configured signing password' }
    } elseif ($Environment.ContainsKey('COSIGN_PASSWORD')) { throw "Unexpected password projection for $tool $operation" }
    if ($Arguments -ccontains 'fixture' -or $Arguments -ccontains 'COSIGN_PASSWORD=fixture') { throw 'Cosign password leaked to arguments' }
    if ($tool -ceq 'cosign' -and $operation -ceq 'generate-key-pair') {
        if (($Arguments[($toolIndex + 2)..($Arguments.Length - 1)] -join '|') -cne '--output-key-prefix|/cosign/cosign') {
            throw 'Cosign key generation lost its output path'
        }
        $value = if ($env:KEYGEN_GATE) { 'first key' } else { 'fixture key' }
        [IO.File]::WriteAllText((Join-Path $generationDirectory 'cosign.key'), $value)
        if ($env:KEYGEN_GATE) {
            [IO.File]::WriteAllText("$env:KEYGEN_GATE.ready", '')
            $deadline = [DateTime]::UtcNow.AddSeconds(20)
            while (-not [IO.File]::Exists("$env:KEYGEN_GATE.go")) {
                if ([DateTime]::UtcNow -ge $deadline) { throw 'Timed out waiting for interleaved Cosign key generation' }
                Start-Sleep -Milliseconds 25
            }
        }
        if ($env:KEYGEN_MODE -ceq 'complete') {
            [IO.File]::WriteAllText((Join-Path $generationDirectory 'cosign.pub'), $value)
        }
        $failed = $env:KEYGEN_MODE -ceq 'fail'
    }
    [IO.File]::AppendAllText($env:TOOL_LOG, ($Arguments -join ' ') + "`n")
    $verifyingFrontend = ('verify-attestation' -in $Arguments -and $Arguments[-1] -like '*/service/frontend@*')
    if ($verifyingFrontend -and $env:DRIFT_LOCK -eq '1') {
        $lock = Join-Path (Split-Path $WorkingDirectory -Parent) 'images/image-digests.lock'
        $contents = [IO.File]::ReadAllText($lock).Replace(('service/frontend sha256:' + ('a' * 64)), ('service/frontend sha256:' + ('b' * 64)))
        [IO.File]::WriteAllText($lock, $contents)
    }
    if ($verifyingFrontend -and $env:DRIFT_ENV -eq '1') {
        $target = Join-Path $PWD.Path 'config.env'
        [IO.File]::Move($target, "$target.moved")
    }
    if ($verifyingFrontend -and $env:DRIFT_ENV -eq '2') {
        $target = Join-Path $PWD.Path 'config.env'
        $contents = [IO.File]::ReadAllText($target) -creplace '(?m)^IMAGE_REGISTRY=.*$', 'IMAGE_REGISTRY=foreign.example.test'
        [IO.File]::WriteAllText($target, $contents)
    }
    $failed = $failed -or ($env:FAIL_VERIFY -eq '1' -and $verifyingFrontend)
    return @{Code = [int]$failed; Text = ''}
}
'''
        source = source.replace('function Invoke-ChaimirProcess {', 'function Unused-ChaimirProcess {')
        write_gate = r'''
    if ($env:ATTESTATION_WRITE_GATE -and -not [IO.File]::Exists("$env:ATTESTATION_WRITE_GATE.ready")) {
        [IO.File]::WriteAllText("$env:ATTESTATION_WRITE_GATE.ready", '')
        $watch = [Diagnostics.Stopwatch]::StartNew()
        while (-not [IO.File]::Exists("$env:ATTESTATION_WRITE_GATE.go")) {
            if ($watch.Elapsed.TotalSeconds -ge 20) { throw 'Timed out waiting at attestation projection write' }
            Start-Sleep -Milliseconds 25
        }
    }
'''
        writer = "function Write-ChaimirProjectionDocument {\n    param($Document)"
        assert source.count(writer) == 1
        source = source.replace(writer, writer + write_gate, 1)
        (repo / module).write_text(source.replace('Export-ModuleMember', stub + '\nExport-ModuleMember', 1), encoding='utf-8')
        key_dir = repo / 'deploy/config/local cosign'
        key_dir.mkdir(parents=True)
        for name in ('cosign.key', 'cosign.pub'):
            (key_dir / name).write_bytes(b'fixture key')
        registry = 'registry.example.test'
        digest = 'sha256:' + 'a' * 64
        (repo / 'deploy/config/supply-chain-tools.env').write_text(
            f'SUPPLY_CHAIN_COSIGN_IMAGE={registry}/cosign@{digest}\n'
            f'SUPPLY_CHAIN_HELM_IMAGE={registry}/helm@{digest}\n', encoding='ascii')
        config = repo / 'config.env'
        config.write_text(f'IMAGE_REGISTRY={registry}\nSUPPLY_CHAIN_REGISTRY={registry}\n'
                          f'SUPPLY_CHAIN_REGISTRY_ENDPOINT={registry}\nSUPPLY_CHAIN_HARBOR_EXTERNAL_URL=https://{registry}\n'
                          'SUPPLY_CHAIN_COSIGN_IMAGE=ignored.example.test/cosign:config\n'
                          'SUPPLY_CHAIN_HELM_IMAGE=ignored.example.test/helm:config\n'
                          'SUPPLY_CHAIN_COSIGN_KEY_HOST_DIR=config/local cosign\n', encoding='ascii')
        config_source = config.read_text(encoding='ascii')
        (repo / 'secret.env').write_text('COSIGN_PRIVATE_KEY_PASSWORD=fixture\n', encoding='ascii')
        candidates = repo / 'candidate.lock'
        tool_log = repo / 'calls.log'
        names = ('service/backend', 'service/frontend')
        lock_entries = [f'{name} {digest}\n'.encode('ascii') for name in names]
        expected = {f'{name.replace("/", "_")}.lock': f'{registry}/{name}@{digest}\n'.encode('ascii') for name in names}
        command = ('& $env:ATTEST -RepoRoot $PWD.Path -ConfigPath ./config.env -SecretPath ./secret.env '
                   '-DigestLock ./candidate.lock -Images @("service/backend", "service/frontend") '
                   '-EvidenceDir proof -DigestFragmentsDir delivery/fragments -ToolMaxAttempts 1 -ToolTimeoutSeconds 17')
        delivery = repo / 'proof/delivery/fragments'

        def start_attestation(fail=False, invocation=command, drift=False, env_drift=0, key_path=key_dir,
                              sbom_mode='write', sign_gate='', empty_scan_report=False, fail_scan_report=False,
                              projection_gate='', keygen_mode='complete', keygen_gate=''):
            return subprocess.Popen([powershell, '-NoProfile', '-Command', invocation], cwd=repo,
                                    stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                    env=os.environ | {'ATTEST': str(script), 'TOOL_LOG': str(tool_log), 'EXPECTED_CONFIG': str(config),
                                                      'EXPECTED_KEY_DIR': str(key_path), 'EXPECTED_COSIGN_IMAGE': f'{registry}/cosign@{digest}',
                                                      'EXPECTED_HELM_IMAGE': f'{registry}/helm@{digest}',
                                                      'SUPPLY_CHAIN_COSIGN_IMAGE': 'ignored.example.test/cosign:mutable',
                                                      'SUPPLY_CHAIN_HELM_IMAGE': 'ignored.example.test/helm:mutable',
                                                      'ATTESTATION_SIGN_GATE': sign_gate,
                                                      'ATTESTATION_WRITE_GATE': str(projection_gate),
                                                      'KEYGEN_MODE': keygen_mode, 'KEYGEN_GATE': str(keygen_gate),
                                                      'SBOM_MODE': sbom_mode,
                                                      'EMPTY_SCAN_REPORT': '1' if empty_scan_report else '0',
                                                      'FAIL_SCAN_REPORT': '1' if fail_scan_report else '0',
                                                      'FAIL_VERIFY': '1' if fail else '0',
                                                      'DRIFT_LOCK': '1' if drift else '0',
                                                      'DRIFT_ENV': str(env_drift)})

        def attest(**options):
            with start_attestation(**options) as process:
                stdout, stderr = process.communicate()
                return subprocess.CompletedProcess(process.args, process.returncode, stdout, stderr)

        def evidence_path(result, name):
            prefix = name + '='
            return Path(next(line[len(prefix):] for line in result.stdout.decode('utf-8').splitlines() if line.startswith(prefix)))

        candidates.write_bytes(lock_entries[0])
        result = attest()
        assert result.returncode != 0 and b'service/frontend' in result.stderr, result
        assert not tool_log.exists() and not delivery.exists(), result
        candidates.write_bytes(b''.join(lock_entries))
        result = attest(fail=True)
        assert result.returncode != 0 and tool_log.exists() and not delivery.exists(), result
        assert evidence_path(result, 'blocked_json').is_file(), result
        calls = tool_log.read_text(encoding='ascii')
        assert calls.count(' verify-attestation ') == 2, calls
        result = attest()
        assert result.returncode == 0 and b'digest_fragments_dir=' in result.stdout, result
        assert expected == {file.name: file.read_bytes() for file in delivery.iterdir()}
        calls = tool_log.read_bytes()
        result = attest()
        assert result.returncode != 0 and tool_log.read_bytes() == calls, result
        assert expected == {file.name: file.read_bytes() for file in delivery.iterdir()}

        other_digest = 'sha256:' + 'c' * 64
        (repo / 'other.lock').write_text(f'service/backend {other_digest}\n', encoding='ascii')
        outer = command.replace('@("service/backend", "service/frontend")', '@("service/backend")').replace('delivery/fragments', 'outer')
        inner = outer.replace('./candidate.lock', './other.lock').replace('-DigestFragmentsDir outer', '-DigestFragmentsDir inner')
        gate = repo / 'sign'
        with start_attestation(invocation=outer, sign_gate=str(gate)) as process:
            try:
                deadline = time.monotonic() + 20
                while not gate.with_suffix('.ready').exists() and process.poll() is None and time.monotonic() < deadline:
                    time.sleep(0.025)
                assert gate.with_suffix('.ready').exists(), 'First attestation did not reach signing'
                second = attest(invocation=inner)
                assert second.returncode == 0, second
            finally:
                gate.with_suffix('.go').touch()
            stdout, stderr = process.communicate()
            result = subprocess.CompletedProcess(process.args, process.returncode, stdout, stderr)
        assert result.returncode == 0, (result, evidence_path(result, 'blocked_json').read_text(encoding='utf-8'))
        assert evidence_path(result, 'summary').parent != evidence_path(second, 'summary').parent
        for run, execution, expected_digest in (('outer', result, digest), ('inner', second, other_digest)):
            ref = f'{registry}/service/backend@{expected_digest}'
            assert (repo / f'proof/{run}/service_backend.lock').read_text(encoding='ascii') == ref + '\n'
            assert (evidence_path(execution, 'sbom_dir') / 'service_backend.cdx.json').read_text(encoding='ascii') == ref
            assert json.loads(evidence_path(execution, 'json').read_bytes())[0]['image_url'] == ref
        calls = tool_log.read_bytes()

        original_config = config.read_text(encoding='ascii')
        new_keys = key_dir.with_name('new cosign')
        config.write_text(original_config.replace('=config/local cosign', '=config/new cosign'), encoding='ascii')
        generate_command = command.replace('-EvidenceDir proof ', '-EvidenceDir fresh-proof ')
        result = attest(invocation=generate_command, key_path=new_keys)
        assert result.returncode != 0 and b'-GenerateKeyIfMissing' in result.stderr, result
        assert tool_log.read_bytes() == calls and not new_keys.exists(), result
        generate_command += ' -GenerateKeyIfMissing'
        for mode in ('fail', 'incomplete'):
            retrying = generate_command.replace('-ToolMaxAttempts 1', '-ToolMaxAttempts 2 -ToolRetryDelaySeconds 0')
            result = attest(invocation=retrying, key_path=new_keys, keygen_mode=mode)
            assert result.returncode != 0 and not new_keys.exists(), (mode, result, list(new_keys.glob('*')))
            new_calls = tool_log.read_bytes()[len(calls):].decode('ascii').splitlines()
            assert len(new_calls) == 1 and ' cosign generate-key-pair ' in new_calls[0], new_calls
            assert not list(new_keys.parent.glob('.cosign-keygen-*'))
            calls = tool_log.read_bytes()

        new_keys.mkdir()
        half_key = new_keys / 'cosign.key'
        half_key.write_bytes(b'preserve this file')
        result = attest(invocation=generate_command, key_path=new_keys)
        assert result.returncode != 0 and half_key.read_bytes() == b'preserve this file', result
        assert not (new_keys / 'cosign.pub').exists() and tool_log.read_bytes() == calls
        half_key.unlink()
        new_keys.rmdir()

        gate = repo / 'keygen'
        other = generate_command.replace('delivery/fragments', 'delivery/other-fragments')
        with start_attestation(invocation=other, key_path=new_keys, keygen_gate=gate) as first:
            try:
                deadline = time.monotonic() + 8
                while not gate.with_suffix('.ready').exists() and first.poll() is None and time.monotonic() < deadline:
                    time.sleep(0.025)
                assert gate.with_suffix('.ready').exists(), 'first key generation did not reach the private write'
                assert not new_keys.exists(), 'staged private key became visible at the formal location'
                result = attest(invocation=generate_command, key_path=new_keys)
                assert result.returncode == 0, result
            finally:
                gate.with_suffix('.go').touch()
            stdout, stderr = first.communicate(timeout=10)
            assert first.returncode != 0, (stdout, stderr)
        for name in ('cosign.key', 'cosign.pub'):
            assert (new_keys / name).read_text(encoding='ascii') == 'fixture key'
        generated_calls = tool_log.read_bytes()[len(calls):].decode('ascii').splitlines()
        assert len(generated_calls) == 14 and ' cosign generate-key-pair ' in generated_calls[0], generated_calls
        assert ' cosign generate-key-pair ' in generated_calls[-1], generated_calls
        assert all(' generate-key-pair ' not in line for line in generated_calls[1:-1]), generated_calls
        assert not (repo / 'fresh-proof/delivery/other-fragments').exists()
        assert not list(new_keys.parent.glob('.cosign-keygen-*'))
        config.write_text(original_config, encoding='ascii')
        calls = tool_log.read_bytes()

        upstream = repo / 'images/infra/upstream/manifest.yaml'
        upstream.parent.mkdir(parents=True)
        upstream_digest = 'sha256:' + 'b' * 64
        upstream.write_text('image: infra/upstream\nsource:\n  type: upstream-pinned\n'
                            'supply_chain:\n  deployable: true\nupstream:\n  registry: mirror.example.test\n'
                            f'  image: testing/upstream\n  digest: {upstream_digest}\n', encoding='ascii')
        upstream_command = command.replace('@("service/backend", "service/frontend")', '@("infra/upstream")').replace('proof -', 'upstream-proof -')
        upstream_fragments = repo / 'upstream-proof/delivery/fragments'
        candidates.write_text(f'infra/upstream {digest}\n', encoding='ascii')
        result = attest(invocation=upstream_command)
        assert result.returncode != 0 and b'manifest.upstream.digest' in result.stderr, result
        assert tool_log.read_bytes() == calls and not upstream_fragments.exists(), result
        candidates.write_bytes(b'')
        result = attest(invocation=upstream_command.replace('-DigestFragmentsDir delivery/fragments ', ''))
        assert result.returncode != 0 and b'DigestFragmentsDir' in result.stderr, result
        assert tool_log.read_bytes() == calls and not upstream_fragments.exists(), result
        stale_sbom = repo / 'upstream-proof/sbom/infra_upstream.cdx.json'
        stale_sbom.parent.mkdir(parents=True)
        stale_sbom.write_bytes(b'old SBOM')
        result = attest(invocation=upstream_command, sbom_mode='omit')
        assert result.returncode != 0 and not upstream_fragments.exists(), result
        assert stale_sbom.read_bytes() == b'old SBOM'
        assert not (evidence_path(result, 'sbom_dir') / stale_sbom.name).exists()
        omitted_calls = tool_log.read_bytes()[len(calls):].decode('ascii').splitlines()
        assert len(omitted_calls) == 2 and all(' trivy image ' in line for line in omitted_calls), omitted_calls
        calls = tool_log.read_bytes()
        retry = upstream_command.replace('-ToolMaxAttempts 1', '-ToolMaxAttempts 2 -ToolRetryDelaySeconds 0')
        result = attest(invocation=retry, sbom_mode='failed-attempt')
        assert result.returncode != 0 and not upstream_fragments.exists(), result
        retry_calls = tool_log.read_bytes()[len(calls):].decode('ascii').splitlines()
        assert len(retry_calls) == 3 and all(' trivy image ' in line for line in retry_calls), retry_calls
        calls = tool_log.read_bytes()
        result = attest(invocation=upstream_command, empty_scan_report=True)
        assert result.returncode != 0 and not upstream_fragments.exists(), result
        empty_report_calls = tool_log.read_bytes()[len(calls):].decode('ascii').splitlines()
        assert len(empty_report_calls) == 1 and ' trivy image ' in empty_report_calls[0], empty_report_calls
        calls = tool_log.read_bytes()
        result = attest(invocation=upstream_command, fail_scan_report=True)
        assert result.returncode != 0 and not upstream_fragments.exists(), result
        blocked = json.loads(evidence_path(result, 'blocked_json').read_bytes())
        assert 'HIGH=1, CRITICAL=0' in blocked['reason'], blocked
        report = Path(blocked['trivy_report'])
        assert json.loads(report.read_bytes())['Results'][0]['Vulnerabilities'][0]['Severity'] == 'HIGH'
        failed_report_calls = tool_log.read_bytes()[len(calls):].decode('ascii').splitlines()
        assert len(failed_report_calls) == 1 and ' trivy image ' in failed_report_calls[0], failed_report_calls
        calls = tool_log.read_bytes()
        result = attest(invocation=upstream_command)
        assert result.returncode == 0, result
        assert {file.read_text(encoding='ascii') for file in upstream_fragments.iterdir()} == {f'{registry}/infra/upstream@{upstream_digest}\n'}
        upstream_calls = tool_log.read_bytes()[len(calls):].decode('ascii').splitlines()
        assert len(upstream_calls) == 6 and all(line.endswith(f'{registry}/infra/upstream@{upstream_digest}') for line in upstream_calls), upstream_calls

        formal_lock = repo / 'images/image-digests.lock'
        formal_lock.write_bytes(b''.join(lock_entries))
        candidates.write_bytes(f'service/backend {upstream_digest}\n'.encode('ascii'))
        old_proofs = 'PLATFORM_IMAGE_ATTESTATIONS_JSON=[{"fixture":"old"}]\n'
        config_before = config.read_text(encoding='ascii') + old_proofs
        base = ('& $env:ATTEST -RepoRoot $PWD.Path -ConfigPath ./config.env -SecretPath ./secret.env '
                '-EvidenceDir refresh-proof -ToolMaxAttempts 1 -ToolTimeoutSeconds 17')
        calls = tool_log.read_bytes()
        invalid_modes = ('', '-DigestLock ./candidate.lock', '-Images @("service/backend")',
                         '-RefreshEnv -DigestLock ./candidate.lock', '-RefreshEnv -Images @("service/backend")',
                         '-RefreshEnv -DigestFragmentsDir another-delivery', '-NoEnvWrite',
                         '-DigestFragmentsDir another-delivery -DeployEnvPath ./config.env',
                         '-RefreshEnv -DeployEnvPath ./missing.env', '-RefreshEnv -BackendEnvPath ./missing.env')
        bypasses = []
        for options in invalid_modes:
            config.write_text(config_before, encoding='ascii')
            result = attest(invocation=f'{base} {options}')
            deploy_after = config.read_text(encoding='ascii')
            if result.returncode == 0 or deploy_after != config_before or (repo / 'backend/.env').exists():
                bypasses.append((options, result.returncode, deploy_after.splitlines()[-1]))
        assert not bypasses, bypasses
        assert tool_log.read_bytes() == calls and not (repo / 'refresh-proof').exists()

        result = attest(invocation=f'{base} -DigestFragmentsDir candidate-delivery -DigestLock ./candidate.lock')
        assert result.returncode == 0, result
        assert (repo / 'refresh-proof/candidate-delivery/service_backend.lock').read_bytes() == f'{registry}/service/backend@{upstream_digest}\n'.encode('ascii')
        assert config.read_text(encoding='ascii') == config_before
        calls = tool_log.read_bytes()
        foreign = repo / 'foreign.env'
        invalid_configs = (
            (config, config_before.replace(f'IMAGE_REGISTRY={registry}', 'IMAGE_REGISTRY=foreign.example.test', 1), ''),
            (config, old_proofs, ''),
            (config, f'IMAGE_REGISTRY={registry}\n' + config_before, ''),
            (foreign, 'IMAGE_REGISTRY=foreign.example.test\n' + old_proofs, '-DeployEnvPath ./foreign.env'),
        )
        for path, contents, options in invalid_configs:
            path.write_text(contents, encoding='ascii')
            before = {file: file.read_bytes() for file in (path, config)}
            result = attest(invocation=f'{base} -RefreshEnv {options}')
            assert result.returncode != 0 and result.stderr, result
            assert tool_log.read_bytes() == calls and all(file.read_bytes() == data for file, data in before.items()), result
            if path == config:
                config.write_text(config_before, encoding='ascii')
            else:
                path.unlink()
        result = attest(fail=True, invocation=f'{base} -RefreshEnv')
        assert result.returncode != 0 and tool_log.read_bytes().count(b' verify-attestation ') == calls.count(b' verify-attestation ') + 2, result
        assert config.read_text(encoding='ascii') == config_before
        result = attest(drift=True, invocation=f'{base} -RefreshEnv')
        assert result.returncode != 0 and f'service/frontend {upstream_digest}'.encode('ascii') in formal_lock.read_bytes(), result
        assert config.read_text(encoding='ascii') == config_before
        formal_lock.write_bytes(b''.join(lock_entries))
        config_bytes = config.read_bytes()
        result = attest(env_drift=1, invocation=f'{base} -RefreshEnv')
        assert result.returncode != 0 and not config.exists(), result
        assert config.with_name('config.env.moved').read_bytes() == config_bytes, 'refresh rewrote deploy config after the target disappeared'
        config.with_name('config.env.moved').rename(config)
        result = attest(env_drift=2, invocation=f'{base} -RefreshEnv')
        assert result.returncode != 0 and b'IMAGE_REGISTRY' in result.stderr, result
        assert config.read_text(encoding='ascii') == config_before.replace(f'IMAGE_REGISTRY={registry}', 'IMAGE_REGISTRY=foreign.example.test', 1)
        config.write_bytes(config_bytes)

        config.write_text(config_before + old_proofs, encoding='ascii')
        duplicate_before = config.read_bytes()
        result = attest(invocation=f'{base} -RefreshEnv')
        assert result.returncode != 0 and b'PLATFORM_IMAGE_ATTESTATIONS_JSON' in result.stderr, result
        assert config.read_bytes() == duplicate_before

        config_header = '# preuve vérifiée\r\n' + config_source.replace('\n', '\r\n').rstrip('\r\n')
        config.write_bytes(config_header.encode('utf-8'))
        result = attest(invocation=f'{base} -RefreshEnv')
        assert result.returncode == 0 and b'digest_fragments_dir=' not in result.stdout, result
        proofs = [{"image_url": f'{registry}/{name}@{digest}', "digest": digest,
                   "cosign_verified": True, "trivy_status": "passed"} for name in names]
        config_after = config.read_bytes()
        assert config_after.startswith((config_header + '\r\n').encode('utf-8')) and not config_after.endswith(b'\n')
        entries = [line.split('=', 1)[1] for line in config.read_text(encoding='utf-8').splitlines()
                   if line.startswith('PLATFORM_IMAGE_ATTESTATIONS_JSON=')]
        assert len(entries) == 1 and json.loads(entries[0]) == proofs, entries
        assert not (repo / 'backend/.env').exists()

        # Pause refresh after its final digest check, before the single deploy configuration write.
        deployed_config = repo / 'deploy/config/chaimir.env'
        adapters = f'SIM_BACKEND_STDIO_ADAPTERS_JSON=[{{"image":"{registry}/service/backend@{digest}"}}]\n'
        deployed_config.write_bytes(config.read_bytes() + adapters.encode('ascii'))
        projections = tuple(repo / path for path in ('deploy/base/kustomization.yaml', 'deploy/components/middleware/kustomization.yaml'))
        for path in projections:
            path.parent.mkdir(parents=True)
            path.write_text('images: []\n', encoding='ascii')
        fragments = repo / 'concurrent-fragments'
        fragments.mkdir()
        (fragments / 'service_frontend.lock').write_text(f'{registry}/service/frontend@{upstream_digest}\n', encoding='ascii')

        def promote_concurrently():
            return subprocess.run([powershell, '-NoProfile', '-Command',
                                   '& $env:SYNC -RepoRoot $PWD.Path -FragmentsPath ./concurrent-fragments'],
                                  cwd=repo, capture_output=True, timeout=12,
                                  env=os.environ | {'SYNC': str(root / 'images/sync-image-metadata.ps1')})

        def frontend_proof(path):
            value = next(line.split('=', 1)[1] for line in path.read_text(encoding='utf-8').splitlines()
                         if line.startswith('PLATFORM_IMAGE_ATTESTATIONS_JSON='))
            return next(item['digest'] for item in json.loads(value) if '/service/frontend@' in item['image_url'])

        gate = repo / 'projection'
        refresh = f'{base} -RefreshEnv -DeployEnvPath ./deploy/config/chaimir.env'
        files = (formal_lock, deployed_config, *projections)
        before = {file: file.read_bytes() for file in files}
        with start_attestation(invocation=refresh, projection_gate=gate) as process:
            try:
                deadline = time.monotonic() + 8
                while not gate.with_suffix('.ready').exists() and process.poll() is None and time.monotonic() < deadline:
                    time.sleep(0.025)
                assert gate.with_suffix('.ready').exists(), 'refresh did not reach projection write'
                concurrent = promote_concurrently()
                after = {file: file.read_bytes() for file in files}
            finally:
                gate.with_suffix('.go').touch()
            stdout, stderr = process.communicate(timeout=10)
            assert process.returncode == 0, (stdout, stderr)
        assert concurrent.returncode != 0 and b'image metadata write lease' in concurrent.stderr, (
            concurrent, formal_lock.read_text(encoding='ascii'), frontend_proof(deployed_config))
        assert before == after, 'refused promotion must not change any formal file'
        assert frontend_proof(deployed_config) == digest
        result = promote_concurrently()
        assert result.returncode == 0, result
        assert f'service/frontend {upstream_digest}' in formal_lock.read_text(encoding='ascii')
        assert frontend_proof(deployed_config) == upstream_digest
    print('PASS local attestation publishes only a new, complete verified fragment directory')
    print('PASS Cosign key generation, signing and verification receive only their operation inputs')
    print('PASS local env refresh rejects candidate and partial inputs and writes only full verified proofs')
    print('PASS formal env refresh and digest promotion cannot interleave writes in one checkout')

check_local_attestation_handoff()

with tempfile.TemporaryDirectory(prefix='chaimir-locked-references-') as directory:
    repo = Path(directory)
    script = repo / 'deploy/scripts/generate-controlled-event-material.ps1'
    asset = script.parent / 'assets/chaimir-transfer-token.sol'
    asset.parent.mkdir(parents=True)
    shutil.copyfile(root / script.relative_to(repo), script)
    shutil.copyfile(root / asset.relative_to(repo), asset)
    config = repo / 'deploy/config/chaimir.env'
    config.parent.mkdir()
    config.write_text('SUPPLY_CHAIN_REGISTRY=registry.test.invalid\n'
                      'SUPPLY_CHAIN_REGISTRY_ENDPOINT=registry.test.invalid\n'
                      'SUPPLY_CHAIN_HARBOR_EXTERNAL_URL=https://registry.test.invalid\n'
                      'IMAGE_REGISTRY=registry.test.invalid\n', encoding='ascii')
    module_path = repo / 'images/lib/ImageMetadata.psm1'
    module_path.parent.mkdir(parents=True)
    module = (root / module_path.relative_to(repo)).read_text(encoding='utf-8-sig')
    assert module.count('function Invoke-ChaimirDocker {') == 1
    stub = r'''
function Invoke-ChaimirDocker([string[]]$Arguments) {
    [IO.File]::AppendAllText((Join-Path $PSScriptRoot 'docker.trace'), ($Arguments -join ' '))
    throw 'Docker fixture stop'
}
'''
    module = module.replace('function Invoke-ChaimirDocker {', 'function Unused-ChaimirDocker {')
    module_path.write_text(module.replace('Export-ModuleMember', stub + '\nExport-ModuleMember', 1), encoding='utf-8-sig')
    harness = repo / 'test.ps1'
    harness.write_text(r'''
$ErrorActionPreference = 'Stop'
$modulePath = Join-Path $PSScriptRoot 'images/lib/ImageMetadata.psm1'
$scriptPath = Join-Path $PSScriptRoot 'deploy/scripts/generate-controlled-event-material.ps1'
$lockPath = Join-Path $PSScriptRoot 'candidate.lock'
$trace = Join-Path $PSScriptRoot 'images/lib/docker.trace'
$output = Join-Path $PSScriptRoot 'material.json'
$runtime = 'runtime/evm-foundry'
$tools = 'base/chain-tools'
$digest = 'sha256:' + ('a1' * 32)
$helperDigest = 'sha256:' + ('b2' * 32)
$full = @("$runtime $digest", "$tools $helperDigest")
Import-Module $modulePath -Force
Set-Content -LiteralPath $lockPath -Encoding Ascii -Value $full
$lock = Read-ChaimirDigestLock -Path $lockPath -Required
if ((Resolve-ChaimirLockedImageReference $lock 'registry.test.invalid' $runtime) -cne "registry.test.invalid/$runtime@$digest") {
    throw 'Locked reference did not preserve the registry, name and exact digest'
}

function Assert-Rejected([string[]]$Lines, [string]$Runtime, [string]$Message) {
    Set-Content -LiteralPath $lockPath -Encoding Ascii -Value $Lines
    try {
        & $scriptPath -DigestLockPath $lockPath -ExistingNetwork fixture-net -OutputPath $output -RuntimeImage $Runtime
        throw 'Expected lock rejection'
    } catch {
        if (-not $_.Exception.Message.Contains($Message)) { throw }
    }
    if ((Test-Path -LiteralPath $trace) -or (Test-Path -LiteralPath $output)) {
        throw 'Invalid image input reached a runtime call or wrote material'
    }
}
Assert-Rejected @("$tools $helperDigest") $runtime '镜像锁缺少 runtime/evm-foundry'
Assert-Rejected @("$runtime $digest") $runtime '镜像锁缺少 base/chain-tools'
Assert-Rejected $full 'runtime/EVM-foundry' '非法镜像逻辑名: runtime/EVM-foundry'
Assert-Rejected @("$runtime sha256:abc", "$tools $helperDigest") $runtime 'digest 锁格式非法'

Set-Content -LiteralPath $lockPath -Encoding Ascii -Value $full
try {
    & $scriptPath -DigestLockPath $lockPath -ExistingNetwork fixture-net -OutputPath $output -RuntimeImage $runtime
    throw 'Expected first runtime call'
} catch {
    if ($_.Exception.Message -cne 'Docker fixture stop') { throw }
}
if ([IO.File]::ReadAllText($trace) -cne 'network inspect fixture-net' -or (Test-Path -LiteralPath $output)) {
    throw 'A complete lock did not reach the existing-network preflight first'
}
''', encoding='utf-8-sig')
    result = subprocess.run([powershell, '-NoProfile', '-File', str(harness)], capture_output=True, timeout=30)
    assert result.returncode == 0, result
    print('PASS locked references preserve exact digests and event material rejects invalid locks before Docker')

def check_candidate_build_delivery():
    with tempfile.TemporaryDirectory(prefix='chaimir-candidate-build-') as directory:
        repo = Path(directory)
        (repo / 'images/lib').mkdir(parents=True)
        script = repo / 'images/build-images.ps1'
        shutil.copyfile(root / 'images/build-images.ps1', script)
        module = (root / 'images/lib/ImageMetadata.psm1').read_text(encoding='utf-8')
        assert module.count('function Invoke-ChaimirDocker {') == 1
        stub = r'''
function Invoke-ChaimirDocker {
    param($Arguments, $TimeoutSeconds)
    if (($Arguments -join ' ') -notlike '*buildx build*--push*') { throw 'Unexpected Docker operation' }
    [IO.File]::AppendAllText($env:BUILD_LOG, ($Arguments -join ' ') + "`n")
    $metadataIndex = [array]::IndexOf($Arguments, '--metadata-file')
    if ($metadataIndex -ne ($Arguments.Length - 3)) { throw 'Missing Buildx metadata file before context' }
    $metadata = $Arguments[$metadataIndex + 1]
    if ($metadata -notlike (Join-Path $env:BUILD_REPO '.tmp/image-build-metadata/chaimir-build-*.json')) {
        throw 'Buildx metadata must use the repository-owned isolated directory'
    }
    if (Test-Path -LiteralPath $metadata) { throw 'Build attempt reused metadata' }
    $backend = ($Arguments -join ' ') -like '*/service/backend:*'
    $digit = if ($backend) { 'f' } else { 'e' }
    $firstAttempt = $backend -and -not (Test-Path -LiteralPath $env:RETRY_MARKER)
    $failed = $backend -and ($env:BUILD_MODE -eq 'build-fail' -or ($env:BUILD_MODE -eq 'retry-no-metadata' -and $firstAttempt))
    $mode = if ($backend) { $env:BUILD_MODE } else { '' }
    if ($mode -eq 'retry-no-metadata' -and $firstAttempt) { [IO.File]::WriteAllText($env:RETRY_MARKER, $metadata) }
    if ($mode -eq 'bad-metadata') { $digit = 'F' }
    if ($mode -eq 'retry-no-metadata' -and -not $firstAttempt) {
        if ([IO.File]::ReadAllText($env:RETRY_MARKER) -eq $metadata) { throw 'Build retry reused metadata path' }
    } elseif ($mode -ne 'missing-metadata') {
        [IO.File]::WriteAllText($metadata, ('{"provenance":{"build-arg:NO_PROXY":"test","build-arg:no_proxy":"test"},"containerimage.digest":"sha256:' + ($digit * 64) + '"}'))
    }
    return @{Code = [int]$failed; Text = ''}
}
'''
        module = module.replace('function Invoke-ChaimirDocker {', 'function Unused-ChaimirDocker {')
        (repo / 'images/lib/ImageMetadata.psm1').write_text(module.replace('Export-ModuleMember', stub + '\nExport-ModuleMember', 1), encoding='utf-8')
        for name in ('base/runtime-min', 'service/backend'):
            path = repo / 'images' / name
            path.mkdir(parents=True)
            build = 'build:\n  sources:\n    RUNTIME_IMAGE: base/runtime-min\n' if name == 'service/backend' else ''
            (path / 'manifest.yaml').write_text(f'image: {name}\nsource:\n  type: platform-built\n'
                                              'supply_chain:\n  deployable: true\n' + build, encoding='ascii')
            dockerfile = 'FROM scratch\n' if name.startswith('base/') else 'ARG RUNTIME_IMAGE\nFROM ${RUNTIME_IMAGE}\n'
            (path / 'Dockerfile').write_text(dockerfile, encoding='ascii')
        formal = repo / 'images/image-digests.lock'
        original = ('base/runtime-min sha256:' + 'c' * 64 + '\nservice/frontend sha256:' + 'd' * 64 + '\n').encode('ascii')
        formal.write_bytes(original)
        (repo / 'ca.crt').touch()
        (repo / 'auth').mkdir()
        (repo / 'auth/config.json').write_text('{}', encoding='ascii')
        cleanup = r'''
param($RepoRoot, $Registry, $DigestLockPath, [string[]]$CandidateDigestLockPath, [string[]]$KeepTags, [switch]$Apply)
$ErrorActionPreference = 'Stop'
Import-Module (Join-Path $PSScriptRoot 'lib/ImageMetadata.psm1') -Force
$candidate = $CandidateDigestLockPath | Where-Object { $_ -like '*.candidate-*.lock' }
if (@($candidate).Count -ne 1 -or $CandidateDigestLockPath.Count -ne 3 -or
    $CandidateDigestLockPath -notcontains $env:EXTRA_CANDIDATE -or -not $Apply -or
    $KeepTags.Count -ne 2 -or $KeepTags -notcontains 'candidate-probe' -or $KeepTags -notcontains 'candidate-retain') {
    throw 'Cleanup contract lost'
}
$items = Read-ChaimirDigestLock -Path $candidate -Required
if ($items['service/backend'] -ne ('sha256:' + ('f' * 64))) { throw 'Cleanup did not protect the new candidate' }
if ($env:BUILD_MODE -eq 'cleanup-fail') { throw 'Controlled cleanup failure' }
if ($env:BUILD_MODE -eq 'race') { [IO.File]::WriteAllText($env:CANDIDATE_OUTPUT, 'concurrent-owner') }
'''
        (repo / 'images/cleanup-local-images.ps1').write_text(cleanup, encoding='utf-8')
        log = repo / 'build.log'
        output = repo / 'new, candidates/output.lock'
        extra_candidate = repo / 'extra, candidate.lock'
        build_temp = repo / 'temp files'
        build_temp.mkdir()
        extra_candidate.write_bytes(original)
        prefix = r'''
function curl.exe {
    throw 'Build must not resolve a mutable tag after pushing'
}
'''
        command = (prefix + '& ./images/build-images.ps1 -Registry registry.example.test -Tag candidate-probe '
                   '-Images @("base/runtime-min", "service/backend") -RetryDelaySeconds 0 -DockerConfig ./auth '
                   '-CleanupCandidateDigestLockPaths $env:EXTRA_CANDIDATE -CleanupKeepTags candidate-retain ')

        def build(mode='', extra='-DigestLockOut $env:CANDIDATE_OUTPUT'):
            attempts = 2 if mode == 'retry-no-metadata' else 1
            return subprocess.run([powershell, '-NoProfile', '-Command', f'{command} -MaxAttempts {attempts} {extra}'], cwd=repo, capture_output=True,
                                  env=os.environ | {'BUILD_MODE': mode, 'BUILD_LOG': str(log),
                                                    'BUILD_REPO': str(repo),
                                                    'TMPDIR': str(build_temp), 'TMP': str(build_temp), 'TEMP': str(build_temp),
                                                    'RETRY_MARKER': str(repo / 'retry-attempt'),
                                                    'CANDIDATE_OUTPUT': str(output),
                                                    'EXTRA_CANDIDATE': str(extra_candidate),
                                                    'SUPPLY_CHAIN_REGISTRY_CA_HOST_PATH': str(repo / 'ca.crt')})

        for extra in ('', '-DigestLockOut ./images/image-digests.lock', '-DigestLock ./absent.lock -DigestLockOut ./absent.lock'):
            result = build(extra=extra)
            assert result.returncode != 0 and not log.exists() and formal.read_bytes() == original, result
        for mode in ('build-fail', 'missing-metadata', 'bad-metadata', 'retry-no-metadata', 'cleanup-fail', 'race'):
            result = build(mode)
            assert result.returncode != 0 and formal.read_bytes() == original, result
            assert not list(repo.rglob('.candidate-*.lock')), result
            assert not list((repo / '.tmp/image-build-metadata').glob('chaimir-build-*.json')), result
            if mode == 'race':
                assert output.read_bytes() == b'concurrent-owner', result
                output.unlink()
            else:
                assert not output.exists(), result
        result = build()
        assert result.returncode == 0 and formal.read_bytes() == original, result
        expected = (f'base/runtime-min sha256:{"e" * 64}\nservice/backend sha256:{"f" * 64}\n'
                    f'service/frontend sha256:{"d" * 64}\n').encode('ascii')
        assert output.read_bytes() == expected and not list(repo.rglob('.candidate-*.lock')), result
        assert not list((repo / '.tmp/image-build-metadata').glob('chaimir-build-*.json')), result
        assert f'RUNTIME_IMAGE=registry.example.test/base/runtime-min@sha256:{"e" * 64}' in log.read_text(encoding='ascii')
        calls = log.read_bytes()
        result = build()
        assert result.returncode != 0 and log.read_bytes() == calls and output.read_bytes() == expected, result
        # Request the leaf alone using a lock that has never published its parent.
        output.unlink()
        log.unlink()
        (repo / 'unpublished.lock').write_text(f'service/frontend sha256:{"d" * 64}\n', encoding='ascii')
        command = command.replace('@("base/runtime-min", "service/backend")', '@("service/backend")')
        result = build(extra='-DigestLock ./unpublished.lock -DigestLockOut $env:CANDIDATE_OUTPUT')
        assert result.returncode == 0 and output.read_bytes() == expected and formal.read_bytes() == original, result
        builds = log.read_text(encoding='ascii').splitlines()
        assert len(builds) == 2 and '/base/runtime-min:candidate-probe' in builds[0]
        assert f'RUNTIME_IMAGE=registry.example.test/base/runtime-min@sha256:{"e" * 64}' in builds[1]
        output.unlink()
        log.unlink()
        manifest = repo / 'images/service/backend/manifest.yaml'
        manifest.write_text(manifest.read_text().replace('base/runtime-min', 'base/missing-parent'))
        result = build()
        assert result.returncode != 0 and not log.exists() and not output.exists(), result
    print('PASS candidate build preserves formal metadata and publishes only after complete build and cleanup')

check_candidate_build_delivery()

def check_pull_selection_and_retry():
    with tempfile.TemporaryDirectory(prefix='chaimir-pull-selection-') as directory:
        fixture = Path(directory)
        shutil.copyfile(root / 'images/pull-images.ps1', fixture / 'pull-images.ps1')
        (fixture / 'lib').mkdir()
        module = (root / 'images/lib/ImageMetadata.psm1').read_text(encoding='utf-8')
        assert module.count('function Invoke-ChaimirDocker {') == 1
        stub = r'''
function Invoke-ChaimirDocker {
    param([string[]]$Arguments, [int]$TimeoutSeconds)
    $index = if (Test-Path -LiteralPath $env:PULL_LOG) { [IO.File]::ReadAllLines($env:PULL_LOG).Length } else { 0 }
    $actual = ConvertTo-Json -InputObject $Arguments -Compress
    [IO.File]::AppendAllText($env:PULL_LOG, $actual + "`n")
    $steps = (ConvertFrom-Json -InputObject $env:PULL_STEPS).steps
    if ($index -ge $steps.Count) { throw "Unexpected Docker operation: $actual" }
    $step = $steps[$index]
    if ($actual -cne (ConvertTo-Json -InputObject $step.args -Compress) -or $TimeoutSeconds -ne 7) {
        throw "Unexpected Docker arguments or timeout: $actual ($TimeoutSeconds)"
    }
    return $step.result
}
'''
        module = module.replace('function Invoke-ChaimirDocker {', 'function Unused-ChaimirDocker {')
        (fixture / 'lib/ImageMetadata.psm1').write_text(module.replace('Export-ModuleMember', stub + '\nExport-ModuleMember', 1),
                                                       encoding='utf-8')
        for name, block in [('service/backend', ''), ('service/frontend', ''),
                            ('infra/blocked', '  block_reason: controlled fixture\n')]:
            manifest = fixture / name / 'manifest.yaml'
            manifest.parent.mkdir(parents=True)
            deployable = 'false' if block else 'true'
            manifest.write_text(f'image: {name}\nsource:\n  type: platform-built\nsupply_chain:\n'
                                f'  deployable: {deployable}\n{block}', encoding='ascii')
        digest = 'sha256:' + 'a' * 64
        (fixture / 'candidate.lock').write_text(f'service/backend {digest}\n', encoding='ascii')
        log = fixture / 'docker.log'

        def pull(scope, *names, steps=()):
            log.unlink(missing_ok=True)
            selection = '-Images @(' + ','.join(map(json.dumps, names)) + ')' if names else ''
            command = ("$env:PATH = ''; & ./pull-images.ps1 -Registry registry.example.test -DockerConfig 'test auth' "
                       f'-Scope {scope} -DigestLock ./candidate.lock -DockerTimeoutSeconds 7 -RetryDelaySeconds 0 {selection}')
            result = subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=fixture,
                                    env=os.environ | {'PULL_LOG': str(log), 'PULL_STEPS': json.dumps({'steps': steps})},
                                    capture_output=True, timeout=20)
            if steps:
                assert log.exists(), result
                assert [json.loads(line) for line in log.read_text(encoding='ascii').splitlines()] == [s['args'] for s in steps], result
            return result

        def step(*args, code=0, stdout='', text='', timed_out=False):
            return {'args': ['--config', 'test auth', *args],
                    'result': {'Code': code, 'Stdout': stdout, 'Text': text, 'TimedOut': timed_out}}

        def listing(**result):
            return step('image', 'ls', '--digests', '--no-trunc', '--format', '{{.Repository}}|{{.Digest}}', **result)

        for scope, rejected in [('built', 'infra/typo'), ('upstream-pinned', 'service/backend'),
                                ('all', 'infra/blocked'), ('all', 'Service/Backend'),
                                ('all', 'service/frontend')]:
            result = pull(scope, rejected)
            assert result.returncode != 0 and rejected.encode('ascii') in result.stderr and not log.exists(), result
        result = pull('built', 'service/backend', 'infra/typo')
        assert result.returncode != 0 and b'infra/typo' in result.stderr and not log.exists(), result
        result = pull('upstream-pinned')
        assert result.returncode == 0 and b'Prepared 0 image references' in result.stdout and not log.exists(), result
        backend = f'registry.example.test/service/backend@{digest}'
        result = pull('built', 'service/backend', steps=(listing(), step('pull', backend)))
        assert result.returncode == 0 and b'pulled=1' in result.stdout, result
        result = pull('built', 'service/backend', steps=(listing(code=124, timed_out=True),))
        assert result.returncode != 0 and b'exit=124' in result.stderr, result
        local_ref = f'registry.example.test/service/backend|{digest}'
        result = pull('built', 'service/backend', steps=(listing(stdout=local_ref),))
        assert result.returncode == 0 and b'existing=1 pulled=0' in result.stdout, result
        result = pull('built', 'service/backend', steps=(
            listing(text=local_ref),
            step('pull', backend, code=124, text='manifest unknown', timed_out=True),
            step('image', 'rm', backend, code=124, timed_out=True),
            step('pull', backend, code=1, text='502 Bad Gateway'),
            step('image', 'rm', backend),
            step('pull', backend),
        ))
        assert result.returncode == 0 and b'pulled=1' in result.stdout, result
        manifest = fixture / 'infra/upstream/manifest.yaml'
        manifest.parent.mkdir(parents=True)
        upstream_header = ('image: infra/upstream\nsource:\n  type: upstream-pinned\n'
                           'supply_chain:\n  deployable: true\nupstream:\n')
        upstream_identity = f'  registry: upstream.example.test\n  image: testing/image\n  digest: {digest}\n'
        components = ('  components:\n    - image: unrelated/image\n'
                      f'      registry: other.example.test\n      digest: {digest}\n')
        for invalid in (upstream_identity.replace(digest, 'sha256:bad'), upstream_identity.replace(digest, digest.upper()),
                        upstream_identity.replace('testing/image', 'testing/image:latest'), components,
                        upstream_identity.replace('testing/image', 'testing/../image'),
                        upstream_identity.replace('upstream.example.test', 'ambiguous'),
                        upstream_identity + '  digest: sha256:' + 'b' * 64 + '\n'):
            manifest.write_text(upstream_header + invalid, encoding='ascii')
            result = pull('all', 'service/backend', 'infra/upstream')
            assert result.returncode != 0 and b'upstream' in result.stderr and not log.exists(), result
        manifest.write_text(upstream_header + components + upstream_identity, encoding='ascii')
        result = pull('built', 'infra/upstream')
        assert result.returncode != 0 and b'infra/upstream' in result.stderr and not log.exists(), result
        upstream = f'upstream.example.test/testing/image@{digest}'
        result = pull('upstream-pinned', 'infra/upstream', steps=(listing(), step('pull', upstream)))
        assert result.returncode == 0 and b'pulled=1' in result.stdout, result
        result = pull('all', 'infra/upstream', 'service/backend', steps=(
            listing(), step('pull', upstream, code=1, text='manifest unknown'),
            step('image', 'rm', upstream), step('pull', backend),
        ))
        assert result.returncode != 0 and upstream.encode('ascii') in result.stderr and backend.encode('ascii') not in result.stderr, result
    print('PASS digest pull validates selection before Docker, uses one bounded CLI, and isolates retries by reference')

check_pull_selection_and_retry()

def check_native_process_budget():
    command = r'''
$ErrorActionPreference = 'Stop'
Import-Module $env:PROCESS_MODULE -Force
$clock = [Diagnostics.Stopwatch]::StartNew()
$result = Invoke-ChaimirProcess -FilePath $env:PROCESS_PYTHON -Arguments @('-c', $env:PROCESS_CODE) -TimeoutSeconds 1
@{result=$result; elapsed=$clock.ElapsedMilliseconds} | ConvertTo-Json -Compress
'''

    def invoke(code):
        result = subprocess.run([powershell, '-NoProfile', '-Command', command], capture_output=True, timeout=15,
                                env=os.environ | {'PROCESS_MODULE': str(root / 'images/lib/ImageMetadata.psm1'),
                                                  'PROCESS_PYTHON': sys.executable, 'PROCESS_CODE': code})
        assert result.returncode == 0, result
        return json.loads(result.stdout)

    normal = invoke("import sys; print('stdout'); print('stderr', file=sys.stderr); sys.exit(37)")['result']
    assert normal['Code'] == 37 and not normal['TimedOut'] and normal['Stdout'].strip() == 'stdout' and normal['Stderr'].strip() == 'stderr', normal
    running = invoke('import time; time.sleep(20)')
    assert running['result']['Code'] == 124 and running['result']['TimedOut'], running
    held_pipe = invoke("import sys, subprocess; subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(6)'], stdout=sys.stdout, stderr=sys.stderr)")
    assert held_pipe['result']['Code'] == 124 and held_pipe['result']['TimedOut'] and held_pipe['elapsed'] < 5000, held_pipe
    print('PASS native process preserves exit code and output, and times out when a child keeps output pipes open')

check_native_process_budget()

def check_local_startup_preflight(copy, fixture_lock, formal):
    deploy = copy / 'deploy'
    sentinel = deploy / 'stop-before-runtime.ps1'
    sentinel.write_text("[Console]::Error.WriteLine('fixture-runtime-invoked')\nexit 42\n", encoding='ascii')
    (deploy / 'stop-before-runtime.sh').write_text("echo fixture-runtime-invoked >&2\nexit 42\n", encoding='ascii')
    (deploy / 'config/supply-chain.kubeconfig').write_text(yaml.safe_dump({
        'apiVersion': 'v1', 'kind': 'Config', 'current-context': 'kind-chaimir-cilium',
        'contexts': [{'name': 'kind-chaimir-cilium', 'context': {'cluster': 'fixture', 'user': 'fixture'}}],
        'clusters': [{'name': 'fixture', 'cluster': {'server': 'https://127.0.0.1:1'}}],
        'users': [{'name': 'fixture', 'user': {}}],
    }), encoding='utf-8')
    config = deploy / 'unrelated-kubeconfig'
    config.write_text('invalid local kubeconfig\n', encoding='ascii')
    env = {**os.environ, 'KUBECONFIG': str(config)}
    tools = deploy / 'fixture-bin'
    tools.mkdir()
    docker = tools / 'docker'
    docker.write_text('#!/usr/bin/env bash\necho fixture-runtime-invoked >&2\nexit 42\n', encoding='ascii')
    docker.chmod(0o755)
    env['PATH'] = str(tools) + os.pathsep + env['PATH']
    if os.name != 'nt' and not shutil.which('powershell'):
        # Host lifecycle recipes use Windows PowerShell; CI runs their sentinel under pwsh.
        (tools / 'powershell').symlink_to(powershell)

    def run(target):
        # Either route to the Docker precondition stops in a subprocess fixture.
        result = subprocess.run(['make', '-j4', 'DOCKER_RUNTIME_SCRIPT=stop-before-runtime.ps1',
                                 'CILIUM_CLUSTER_SCRIPT=stop-before-runtime.ps1',
                                 'runtime-file-kubectl=bash stop-before-runtime.sh',
                                 'acceptance-overlay=overlays/staging', target],
                                cwd=deploy, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        assert result.returncode != 0, (target, result)
        return result.stdout

    middle = deploy / 'components/middleware/kustomization.yaml'
    original_middle = middle.read_text(encoding='utf-8')
    overlay = deploy / 'overlays/acceptance/kustomization.yaml'
    original_overlay = overlay.read_text(encoding='utf-8')
    data = yaml.safe_load(original_middle)
    digests = dict(line.split() for line in formal.splitlines() if line and not line.startswith('#'))
    for image in data['images']:
        logical = image['newName'].split('/', 1)[1]
        digests.setdefault(logical, 'sha256:' + '1' * 64)
        image['digest'] = digests[logical]
    clamav = next(image for image in data['images'] if image['name'] == 'chaimir/infra/clamav')

    def write_lock(items):
        fixture_lock.write_text(''.join(f'{name} {digest}\n' for name, digest in items.items()), encoding='ascii')

    components = {
        'infra/ingress-nginx': 'ingress-up',
        'infra/kube-webhook-certgen': 'ingress-up',
        'infra/external-secrets': 'external-secrets-up',
    }
    for image in components:
        digests.setdefault(image, 'sha256:' + '2' * 64)
    eso_manifest = copy / 'images/infra/external-secrets/manifest.yaml'
    original_eso = eso_manifest.read_text(encoding='utf-8')

    try:
        canonical = clamav.pop('digest')
        middle.write_text(yaml.safe_dump(data), encoding='utf-8')
        write_lock({name: value for name, value in digests.items() if name != 'infra/clamav'})
        for target in ('dev-up', 'dev-refresh'):
            output = run(target)
            assert b'infra/clamav' in output and b'fixture-runtime-invoked' not in output, (target, output)
        assert b'fixture-runtime-invoked' in run('dev-start')

        write_lock(digests)
        clamav['digest'] = 'sha256:' + 'f' * 64
        middle.write_text(yaml.safe_dump(data), encoding='utf-8')
        for target in ('dev-up', 'dev-refresh'):
            output = run(target)
            assert b'infra/clamav' in output and b'fixture-runtime-invoked' not in output, (target, output)

        clamav['digest'] = canonical
        middle.write_text(yaml.safe_dump(data), encoding='utf-8')
        overlay.write_text(original_overlay + '\ninvalid-yaml: [\n', encoding='utf-8')
        for target in ('dev-up', 'dev-refresh'):
            output = run(target)
            assert b'invalid Kustomization' in output and b'verify-overlay-image-lock.ps1' not in output, (target, output)
            assert b'fixture-runtime-invoked' not in output, (target, output)

        overlay.write_text(original_overlay, encoding='utf-8')
        for target in ('dev-up', 'dev-refresh'):
            output = run(target)
            verified = output.find(b'Overlay image lock verified:')
            runtime = output.find(b'fixture-runtime-invoked')
            assert 0 <= verified < runtime, (target, output)

        failures = []
        for image, standalone in components.items():
            write_lock({name: value for name, value in digests.items() if name != image})
            for target in ('dev-up', standalone):
                output = run(target)
                if image.encode('ascii') not in output or b'fixture-runtime-invoked' in output:
                    failures.append((image, target, output))
        write_lock({name: value for name, value in digests.items() if name not in components})
        assert b'fixture-runtime-invoked' in run('dev-start')
        assert b'fixture-runtime-invoked' in run('dev-refresh')

        write_lock(digests)
        for target in ('ingress-up', 'external-secrets-up'):
            assert b'fixture-runtime-invoked' in run(target)
        manifest = yaml.safe_load(original_eso)
        del manifest['upstream']['version']
        for version in (None, 'v2.*'):
            if version is not None:
                manifest['upstream']['version'] = version
            eso_manifest.write_text(yaml.safe_dump(manifest), encoding='utf-8')
            for target in ('dev-up', 'external-secrets-up'):
                output = run(target)
                if b'External Secrets manifest: missing or invalid upstream version' not in output or b'fixture-runtime-invoked' in output:
                    failures.append((version, target, output))
        assert not failures, failures
    finally:
        eso_manifest.write_text(original_eso, encoding='utf-8')
        middle.write_text(original_middle, encoding='utf-8')
        overlay.write_text(original_overlay, encoding='utf-8')
        fixture_lock.write_text(formal, encoding='utf-8')
    print('PASS local startup validates the actual overlay and installation inputs before runtime side effects')


def check_overlay_image_lock(copy):
    overlay = copy / 'deploy/overlays/staging'
    verifier = copy / 'deploy/scripts/verify-overlay-image-lock.ps1'
    for path in [Path('images/lib/ImageMetadata.psm1'), Path('images/image-digests.lock'),
                 *(path.relative_to(root) for path in (root / 'images').glob('*/*/manifest.yaml'))]:
        (copy / path).parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(root / path, copy / path)
    fixture_lock = copy / 'images/image-digests.lock'
    formal = fixture_lock.read_text(encoding='utf-8')
    check_local_startup_preflight(copy, fixture_lock, formal)

    def verify(path, *, projection=False, edit=None):
        if edit is None:
            command = [os.environ['METADATA_TEST_BASH'], 'scripts/check-rendered-overlay-images.sh', path.relative_to(copy / 'deploy').as_posix()]
            if projection:
                command.append('--check-projection')
            return subprocess.run(command, cwd=copy / 'deploy', capture_output=True)
        command = [powershell, '-NoProfile', '-File', str(verifier), '-OverlayPath', str(path)]
        if projection:
            command.append('-CheckProjection')
        rendered = subprocess.check_output(['kubectl', 'kustomize', str(path)])
        resources = [obj for obj in yaml.safe_load_all(rendered) if obj]
        edit(resources)
        return subprocess.run(command, input=''.join(json.dumps(obj) + '\n' for obj in resources).encode(), capture_output=True)

    for name in ('acceptance', 'staging', 'prod-saas', 'prod-school'):
        result = verify(copy / 'deploy/overlays' / name, projection=True)
        assert result.returncode == 0, result
    result = verify(overlay)
    assert result.returncode == 0, result

    base = copy / 'deploy/base/kustomization.yaml'
    original = base.read_text(encoding='utf-8')
    backend = next(image for image in yaml.safe_load(original)['images'] if image['name'] == 'chaimir/backend')
    canonical_digest = backend['digest']
    repository = backend['newName']
    registry, logical_image = repository.split('/', 1)
    assert registry != registry.upper()
    altered_repository = f'{registry.upper()}/{logical_image}'

    def assert_rejected():
        result = verify(overlay)
        assert result.returncode != 0 and b'service/backend' in result.stderr, result

    for altered in (
        original.replace(canonical_digest, 'sha256:' + canonical_digest.removeprefix('sha256:').upper()),
        original.replace(repository, altered_repository),
    ):
        assert altered != original
        base.write_text(altered, encoding='utf-8')
        assert_rejected()
    base.write_text(original, encoding='utf-8')

    # One workload keeps the canonical reference while the provisioner renders a variant.
    provisioner = copy / 'deploy/base/backend/rbac-provisioner-deployment.yaml'
    original = provisioner.read_text(encoding='utf-8')
    placeholder = f"{backend['name']}:placeholder"
    assert placeholder in original
    provisioner.write_text(original.replace(placeholder, f'{altered_repository}@{canonical_digest}'), encoding='utf-8')
    images = subprocess.check_output(['kubectl', 'kustomize', str(overlay)], text=True)
    assert f'image: {repository}@{canonical_digest}' in images
    assert f'image: {altered_repository}@{canonical_digest}' in images
    assert_rejected()
    provisioner.write_text(original, encoding='utf-8')

    def add_init(resources):
        cron = next(obj for obj in resources if obj['kind'] == 'CronJob')
        cron['spec']['jobTemplate']['spec']['template']['spec']['initContainers'] = [
            {'name': 'wrong-repository', 'image': 'somewhere.invalid/infra/redis:latest'}]

    result = verify(overlay, edit=add_init)
    assert result.returncode != 0 and b'wrong-repository' in result.stderr, result

    def add_unregistered(resources):
        deployment = next(obj for obj in resources if obj['kind'] == 'Deployment')
        deployment['spec']['template']['spec']['ephemeralContainers'] = [
            {'name': 'unregistered', 'image': f'{registry}/infra/unregistered@sha256:' + '1' * 64}]

    fixture_lock.write_text(formal + 'infra/unregistered sha256:' + '1' * 64 + '\n', encoding='ascii')
    for projection in (False, True):
        result = verify(overlay, projection=projection, edit=add_unregistered)
        assert result.returncode != 0 and b'infra/unregistered' in result.stderr, result

    middle = copy / 'deploy/components/middleware/kustomization.yaml'
    original = middle.read_text(encoding='utf-8')
    data = yaml.safe_load(original)
    acceptance = copy / 'deploy/overlays/acceptance'
    clamav = next(img for img in data['images'] if img['name'] == 'chaimir/infra/clamav')
    other = ''.join(line + '\n' for line in formal.splitlines() if not line.startswith('infra/clamav '))
    clamav.pop('digest', None)
    middle.write_text(yaml.safe_dump(data), encoding='utf-8')
    fixture_lock.write_text(other, encoding='ascii')
    result = verify(acceptance, projection=True)
    assert result.returncode == 0, result
    result = verify(acceptance)
    assert result.returncode != 0 and b'infra/clamav' in result.stderr, result
    digest = 'sha256:' + '1' * 64
    fixture_lock.write_text(other + f'infra/clamav {digest}\n', encoding='ascii')
    result = verify(acceptance, projection=True)
    assert result.returncode != 0 and b'infra/clamav' in result.stderr, result
    clamav['digest'] = 'sha256:' + '2' * 64
    middle.write_text(yaml.safe_dump(data), encoding='utf-8')
    result = verify(acceptance, projection=True)
    assert result.returncode != 0 and b'infra/clamav' in result.stderr, result
    clamav['digest'] = digest
    middle.write_text(yaml.safe_dump(data), encoding='utf-8')
    result = verify(acceptance, projection=True)
    assert result.returncode == 0, result
    middle.write_text(original, encoding='utf-8')

    upstream = copy / 'images/infra/upstream/manifest.yaml'
    upstream.parent.mkdir()
    upstream.write_text('image: infra/upstream\nsource:\n  type: upstream-pinned\n'
                        'supply_chain:\n  deployable: true\nupstream:\n  registry: mirror.example.test\n'
                        f'  image: testing/upstream\n  digest: {digest}\n', encoding='ascii')

    def add_upstream(resources):
        deployment = next(obj for obj in resources if obj['kind'] == 'Deployment')
        deployment['spec']['template']['spec']['initContainers'] = [
            {'name': 'upstream', 'image': f'{registry}/infra/upstream{suffix}'}]

    for locked, suffix, expected_release, expected_projection in (
        ('', ':placeholder', False, True),
        ('', f'@{digest}', False, False),
        ('sha256:' + '2' * 64, '@sha256:' + '2' * 64, False, False),
        (digest, f'@{digest}', True, True),
    ):
        fixture_lock.write_text(formal + (f'infra/upstream {locked}\n' if locked else ''), encoding='ascii')
        for projection, expected in ((False, expected_release), (True, expected_projection)):
            result = verify(overlay, projection=projection, edit=add_upstream)
            assert (result.returncode == 0) == expected, result
            if not expected:
                assert b'infra/upstream' in result.stderr, result
    fixture_lock.unlink()
    for projection in (False, True):
        result = verify(overlay, projection=projection)
        assert result.returncode != 0 and b'image-digests.lock' in result.stderr, result
    print('PASS structured overlay image checks reject drift and distinguish projection from release')

with tempfile.TemporaryDirectory(prefix='cilium-tls-') as directory:
    fixture = Path(directory)
    harness = fixture / 'test.ps1'
    harness.write_text(r'''
param([string]$Repository)
$ErrorActionPreference = 'Stop'
$sourceRoot = Join-Path $Repository 'deploy/scripts'
$ast = [System.Management.Automation.Language.Parser]::ParseFile(
    (Join-Path $sourceRoot 'cilium-cluster.ps1'), [ref]$null, [ref]$null)
$dependencyDelete = $ast.Find({ param($node)
    if ($node -isnot [System.Management.Automation.Language.CommandAst]) { return $false }
    $target = $node.Find({ param($part)
        $part -is [System.Management.Automation.Language.VariableExpressionAst] -and
        $part.VariablePath.UserPath -eq 'DependencyContext'
    }, $true)
    $verb = $node.Find({ param($part)
        $part -is [System.Management.Automation.Language.StringConstantExpressionAst] -and $part.Value -eq 'delete'
    }, $true)
    $null -ne $target -and $null -ne $verb
}, $true)
if ($null -ne $dependencyDelete) { throw 'Cilium must not delete resources in the dependency cluster' }
$install = $ast.Find({ param($node)
    $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq 'Install-Cilium'
}, $false)
& {
    . ([scriptblock]::Create($install.Extent.Text))
    Import-Module (Join-Path $Repository 'images/lib/ImageMetadata.psm1')
    $deployRoot = Join-Path $Repository 'deploy'
    $composePath = Join-Path $deployRoot 'image-supply-chain.compose.yaml'
    $helmComposePath = Join-Path $deployRoot 'image-supply-chain.helm.compose.yaml'
    $composeEnvPath = Join-Path $deployRoot 'config/chaimir.env'
    $runtimeKubeconfigPath = 'fixture runtime kubeconfig'
    $runtimeKubectlArgs = @('--kubeconfig', $runtimeKubeconfigPath, '--context', 'kind-chaimir-cilium')
    $composeToolImages = Read-ChaimirComposeToolLocks -RepoRoot $Repository
    $ingressNamespacePath = 'ingress-namespace'
    $trustedPolicyPath = 'trusted-policy'
    $healthPolicyPath = 'health-policy'
    $ingressPolicyPath = 'ingress-policy'
    $ciliumChart = 'fixture/chart'
    $ciliumImages = @{ Agent = 'agent'; Operator = 'operator'; Envoy = 'envoy' }
    $imagePullSecret = 'pull-secret'
    $ClusterName = 'chaimir-cilium'
    $installProbe = @{ trace = @(); code = 0 }
    function Invoke-Native($FilePath, $Arguments) {
        if ($FilePath -cne 'kubectl' -or ($Arguments[0..6] -join '|') -cne
            (($runtimeKubectlArgs + @('apply', '-f', $Arguments[-1])) -join '|')) { throw 'Wrong apply target' }
        $installProbe.trace += $Arguments[-1]
    }
    function Invoke-ChaimirDocker($WorkingDirectory, $Environment, $TimeoutSeconds, $Arguments) {
        $prefix = @('compose', '--project-name', 'chaimir-supply-chain', '--env-file', $composeEnvPath,
                    '-f', $composePath, '-f', $helmComposePath, 'run', '--rm', 'helm', 'upgrade', '--install', 'cilium', $ciliumChart)
        if (($Arguments[0..($prefix.Count - 1)] -join '|') -cne ($prefix -join '|') -or
            $WorkingDirectory -cne $deployRoot -or $TimeoutSeconds -le 0 -or
            $Environment['SUPPLY_CHAIN_KUBECONFIG_HOST_PATH'] -cne $runtimeKubeconfigPath -or
            $env:SUPPLY_CHAIN_KUBECONFIG_HOST_PATH -cne 'unrelated host target') { throw 'Wrong Helm execution context' }
        foreach ($key in $composeToolImages.Keys) {
            if ($Environment[$key] -cne $composeToolImages[$key]) { throw "Missing locked image: $key" }
        }
        if (($Arguments[-2..-1] -join '|') -cne '--post-renderer|chaimir-cilium-security') {
            throw 'Cilium install bypassed its native Helm security postrenderer'
        }
        $installProbe.trace += 'helm'
        return @{ Code = $installProbe.code; Text = 'fixture output' }
    }
    function Wait-CiliumComponents($TimeoutSeconds) { $installProbe.trace += 'wait' }
    $env:SUPPLY_CHAIN_KUBECONFIG_HOST_PATH = 'unrelated host target'
    $null = Install-Cilium
    if (($installProbe.trace -join ' ') -cne 'ingress-namespace trusted-policy helm wait health-policy trusted-policy ingress-policy') {
        throw 'Wrong Cilium write or readiness order'
    }
    $installProbe.trace = @()
    $installProbe.code = 124
    $failure = ''
    try { $null = Install-Cilium } catch { $failure = $_.Exception.Message }
    if ($failure -cnotmatch 'exit=124' -or ($installProbe.trace -join ' ') -cne 'ingress-namespace trusted-policy helm') {
        throw 'Helm failure must stop Cilium before readiness or subsequent writes'
    }
}
foreach ($name in 'Read-CiliumTlsBinding', 'Invoke-CanonicalTlsTool', 'Sync-CanonicalTlsSecret') {
    $definition = $ast.Find({ param($node)
        $node -is [System.Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq $name
    }, $false)
    . ([scriptblock]::Create($definition.Extent.Text.Replace('$PSScriptRoot', '$sourceRoot')))
}
$edgeManifest = Get-Content -Encoding UTF8 -LiteralPath (Join-Path $Repository 'deploy/clusters/cilium-kind/external-edge-gateway.yaml')
$render = & kubectl kustomize (Join-Path $Repository 'deploy/overlays/acceptance')
if ($LASTEXITCODE -ne 0) { throw 'Acceptance overlay did not render' }
$edge = Read-CiliumTlsBinding -Manifest $edgeManifest
$runtime = Read-CiliumTlsBinding -Manifest $render
if ($edge.namespace -cne 'chaimir-edge' -or $edge.secret -cne 'chaimir-edge-tls' -or
    $runtime.namespace -cne 'chaimir-system' -or $runtime.secret -cne 'chaimir-tls' -or
    ($edge.hosts -join ',') -cne 'tools.chaimir.io,www.chaimir.io' -or
    ($runtime.hosts -join ',') -cne 'tools.chaimir.io,www.chaimir.io') { throw 'Unexpected Ingress binding' }

$rejected = $false
try {
    Read-CiliumTlsBinding -Manifest ($edgeManifest -creplace '^( +)- www\.chaimir\.io$', '$1- wrong.invalid') | Out-Null
} catch {
    $rejected = $true
}
if (-not $rejected) { throw 'Accepted an Ingress rule not covered by TLS' }

$registryCAPath = Join-Path $PSScriptRoot 'staged/tls.crt'
$registryHost = 'registry-test.invalid'
$digest = 'sha256:' + ('a' * 64)
$registryKeyPath = Join-Path $PSScriptRoot 'staged/tls.key'
function Invoke-Native([string]$FilePath, [string[]]$Arguments) {
    if ((Split-Path -Leaf $FilePath) -cne 'bash.exe') { throw 'Expected Git Bash' }
    & $FilePath @Arguments
    if ($LASTEXITCODE -ne 0) { throw 'TLS script failed' }
}
$hostsToCheck = @($registryHost, $edge.hosts[0], $runtime.hosts[1])
Invoke-CanonicalTlsTool -Hosts $hostsToCheck
$originalKeyHash = (Get-FileHash $registryKeyPath).Hash
Invoke-CanonicalTlsTool -Hosts $hostsToCheck -CheckOnly
$refused = $false
try { Invoke-CanonicalTlsTool -Hosts @('other.invalid') -CheckOnly } catch { $refused = $true }
if (-not $refused -or (Get-FileHash $registryKeyPath).Hash -cne $originalKeyHash) { throw 'TLS check changed key or accepted wrong SAN' }
$tmpRoot = Join-Path $PSScriptRoot 'must-not-exist'
$script:writes = @()
$script:failRender = $false
function kubectl {
    if ($args[0] -cne '--context' -or $args[1] -cne 'target-only' -or $args[2] -cne '--request-timeout=30s') {
        throw 'Unexpected context or request budget'
    }
    $global:LASTEXITCODE = 0
    switch -CaseSensitive ($args[3]) {
        'create' {
            if (($args[4..8] -join ' ') -cne 'namespace chaimir-edge --dry-run=client -o yaml') { throw 'Unexpected namespace' }
            'Namespace: chaimir-edge'
        }
        '-n' {
            if (($args[4..7] -join ' ') -cne 'chaimir-edge create secret tls' -or $args[8] -cne 'chaimir-edge-tls' -or
                $args[9] -cne "--cert=$registryCAPath" -or $args[10] -cne "--key=$registryKeyPath" -or
                ($args[11..13] -join ' ') -cne '--dry-run=client -o yaml') { throw 'Unexpected Secret input' }
            if ($script:failRender) { $global:LASTEXITCODE = 1 }
            'Secret: fixture-key-data'
        }
        'apply' {
            if (($args[4..5] -join ' ') -cne '-f -') { throw 'Expected apply over stdin' }
            $script:writes += @($input) -join "`n"
        }
        default { throw 'Unexpected kubectl operation' }
    }
}
Sync-CanonicalTlsSecret -Context 'target-only' -Namespace $edge.namespace -Name $edge.secret -CreateNamespace
if (($script:writes -join '|') -cne 'Namespace: chaimir-edge|Secret: fixture-key-data' -or (Test-Path -LiteralPath $tmpRoot)) {
    throw 'TLS Secret was not sent directly to the fixed target'
}
$script:writes = @()
$script:failRender = $true
$rejected = $false
try {
    Sync-CanonicalTlsSecret -Context 'target-only' -Namespace $edge.namespace -Name $edge.secret
} catch {
    $rejected = $true
}
if (-not $rejected -or $script:writes.Count -ne 0) { throw 'Applied partial output after failed Secret render' }
''', encoding='utf-8')
    result = subprocess.run([powershell, '-NoProfile', '-File', str(harness), str(root)], capture_output=True,
                            env={**os.environ, 'KUBECONFIG': str(fixture / 'no-kubeconfig')})
    assert result.returncode == 0, result
    print('PASS Cilium preserves the dependency cluster and syncs TLS from real bindings without secret files')

with tempfile.TemporaryDirectory(prefix='kind-kubeconfig-') as directory:
    fixture = Path(directory)
    harness = fixture / 'test.ps1'
    harness.write_text(r'''
param([string]$Repository)
$ErrorActionPreference = 'Stop'
$deployRoot = $PSScriptRoot
$kindConfigPath = Join-Path $Repository 'deploy/clusters/cilium-kind/kind.yaml'
$nodeImage = 'fixture-node'
$source = Join-Path $deployRoot 'unrelated kubeconfig'
New-Item -ItemType Directory -Path (Join-Path $deployRoot 'config') | Out-Null
$env:KUBECONFIG = $source
@'
apiVersion: v1
kind: Config
current-context: kind-chaimir-cilium
contexts:
- name: kind-chaimir-cilium
  context: {cluster: foreign}
clusters:
- name: foreign
  cluster: {server: 'https://unrelated.invalid'}
'@ | Set-Content -LiteralPath $source -Encoding Ascii
$sourceHash = (Get-FileHash -LiteralPath $source).Hash

# Load production definitions without running the live lifecycle or watcher.
$ast = [Management.Automation.Language.Parser]::ParseFile(
    (Join-Path $Repository 'deploy/scripts/cilium-cluster.ps1'), [ref]$null, [ref]$null)
foreach ($statement in $ast.EndBlock.Statements) {
    if (($statement -is [Management.Automation.Language.AssignmentStatementAst] -and
         $statement.Left.VariablePath.UserPath -in @('ClusterName','runtimeContext','runtimeKubeconfigPath','runtimeKubectlArgs')) -or
        ($statement -is [Management.Automation.Language.FunctionDefinitionAst] -and
         $statement.Name -in @('Ensure-Cluster','Invoke-Native','Wait-KubernetesApi','Remove-Cluster'))) {
        . ([scriptblock]::Create($statement.Extent.Text))
    }
}
$projectFile = Join-Path $deployRoot 'config/supply-chain.kubeconfig'
$probe = @{ Trace = @(); Existing = $false; Fail = '' }
function Get-Kind { 'Invoke-KindFixture' }
function Resume-ClusterNodes { $probe.Trace += 'resume' }
function Assert-ClusterNodeImages {}
function New-ClusterNodes([string]$Kind) {
    Invoke-Native -FilePath $Kind -Arguments @('create', 'cluster', '--name', $ClusterName, '--config', $kindConfigPath, '--image', $nodeImage, '--kubeconfig', $runtimeKubeconfigPath)
}
function Invoke-KindFixture {
    $global:LASTEXITCODE = 0
    if (($args -join ' ') -ceq 'get clusters') {
        $probe.Trace += 'list'
        if ($probe.Existing) { 'chaimir-cilium' }
        return
    }
    $operation = $args[0]
    $probe.Trace += $operation
    $resource = if ($operation -ceq 'export') { 'kubeconfig' } else { 'cluster' }
    $expected = @($operation, $resource, '--name', 'chaimir-cilium')
    if ($operation -ceq 'create') { $expected += @('--config', $kindConfigPath, '--image', $nodeImage) }
    $expected += @('--kubeconfig', $projectFile)
    if (($args -join '|') -cne ($expected -join '|')) { throw 'Kind must target only the project kubeconfig' }
    if ($operation -ceq $probe.Fail) { $global:LASTEXITCODE = 41; return }
    switch ($operation) {
        'create' { 'created' | Set-Content -LiteralPath $projectFile }
        'export' { 'refreshed' | Set-Content -LiteralPath $projectFile }
        'delete' { 'cleared' | Set-Content -LiteralPath $projectFile }
        default { throw 'Unknown Kind operation' }
    }
}
function kubectl {
    if (($args -join '|') -cne (@('--kubeconfig', $projectFile, '--context', 'kind-chaimir-cilium',
        '--request-timeout=30s', 'get', '--raw=/readyz') -join '|') -or -not (Test-Path -LiteralPath $projectFile)) {
        throw "Kubernetes readiness did not use the initialized project file: $($args -join ' ')"
    }
    $probe.Trace += 'ready'
    $global:LASTEXITCODE = 0
}
function Assert-Trace([string]$Expected) {
    if (($probe.Trace -join ' ') -cne $Expected -or $env:KUBECONFIG -cne $source -or
        (Get-FileHash -LiteralPath $source).Hash -cne $sourceHash) { throw "Unexpected lifecycle: $($probe.Trace)" }
    $probe.Trace = @()
}
foreach ($failure in 'create','missing','export','delete') {
    $probe.Existing = $failure -in @('export','delete')
    $probe.Fail = $failure
    $failed = $false
    try {
        if ($failure -eq 'delete') { Remove-Cluster }
        else { Ensure-Cluster -RequireExisting:($failure -eq 'missing') }
    } catch {
        $failed = if ($failure -eq 'missing') { $_.Exception.Message.Contains('make dev-up') }
                  else { $_.Exception.Message.Contains('(41)') }
    }
    if (-not $failed) { throw "Failure did not stop the lifecycle: $failure" }
    switch ($failure) {
        'create' { Assert-Trace 'list create' }
        'missing' { Assert-Trace 'list' }
        'export' { Assert-Trace 'list resume export' }
        'delete' { Assert-Trace 'delete' }
    }
}
$probe.Existing = $false
$probe.Fail = ''
Ensure-Cluster
Assert-Trace 'list create resume ready'
if ((Get-Content -LiteralPath $projectFile) -cne 'created') { throw 'Creation did not publish project config' }
$probe.Existing = $true
Ensure-Cluster -RequireExisting
Assert-Trace 'list resume export ready'
if ((Get-Content -LiteralPath $projectFile) -cne 'refreshed') { throw 'Recovery did not refresh project config' }

$ast = [Management.Automation.Language.Parser]::ParseFile(
    (Join-Path $Repository 'deploy/scripts/docker-runtime-watcher.ps1'), [ref]$null, [ref]$null)
foreach ($statement in $ast.EndBlock.Statements) {
    if (($statement -is [Management.Automation.Language.AssignmentStatementAst] -and
         $statement.Left.VariablePath.UserPath -in @('clusterContext','runtimeKubeconfigPath','dependencyContext',
             'edgeNamespace','edgeEndpointSlice','controlPlaneContainer')) -or
        ($statement -is [Management.Automation.Language.FunctionDefinitionAst] -and
         $statement.Name -in @('Read-ClusterJson','Test-ExternalEdgeReady'))) {
        . ([scriptblock]::Create($statement.Extent.Text))
    }
}
function Invoke-ChaimirProcess([string]$FilePath, [string[]]$Arguments, [int]$TimeoutSeconds) {
    if ($TimeoutSeconds -ne 30) { throw 'Watcher probe must be bounded' }
    $stdout = switch -CaseSensitive ($FilePath) {
        'docker.exe' { '172.16.1.1' }
        'kubectl.exe' {
            if ($Arguments[0] -ceq '--kubeconfig') {
                if (($Arguments -join '|') -cne (@('--kubeconfig', $projectFile, '--context', 'kind-chaimir-cilium',
                    '--request-timeout=30s', 'get', 'nodes', '-o', 'json') -join '|')) { throw 'Watcher runtime target changed' }
                $probe.Trace += 'runtime'
                '{"items":["fixture"]}'
            } else {
                if ($Arguments[0] -cne '--context' -or $Arguments[1] -cne 'docker-desktop' -or
                    $Arguments[5] -cne 'endpointslice' -or $env:KUBECONFIG -cne $source) { throw 'Watcher edge target changed' }
                $probe.Trace += 'dependency'
                '172.16.1.1 true 30443'
            }
        }
        default { throw 'Unexpected watcher probe' }
    }
    @{ TimedOut = $false; Code = 0; Stdout = $stdout; Stderr = '' }
}
if ((Read-ClusterJson -Arguments @('get','nodes')).items[0] -cne 'fixture' -or -not (Test-ExternalEdgeReady)) {
    throw 'Watcher did not read both present targets'
}
Assert-Trace 'runtime dependency'
Remove-Cluster
Assert-Trace 'delete'
if ((Get-Content -LiteralPath $projectFile) -cne 'cleared') { throw 'Teardown did not clear project credentials' }
''', encoding='utf-8')
    result = subprocess.run([powershell, '-NoProfile', '-File', str(harness), str(root)], capture_output=True)
    assert result.returncode == 0, result
    print('PASS Kind lifecycle and watcher use the project config without changing the caller config')

with tempfile.TemporaryDirectory(prefix='cilium-tls-actions-') as directory:
    fixture = Path(directory)
    harness = fixture / 'test.ps1'
    # Exercise the production action with only synthetic local material and no cluster or Docker.
    for rel in (
        'deploy/scripts/cilium-cluster.ps1', 'deploy/scripts/ingress-tls-binding.jq',
        'deploy/scripts/check-tls-certificate.sh', 'deploy/scripts/ensure-local-tls-certificate.sh',
        'deploy/scripts/lib/CiliumEndpointState.psm1', 'deploy/scripts/lib/HarborPullSecret.psm1',
        'deploy/scripts/lib/KindNodeImage.psm1', 'images/infra/kind-node/manifest.yaml',
        'deploy/scripts/lib/GvisorRuntime.psm1', 'images/infra/gvisor/manifest.yaml',
        'deploy/clusters/cilium-kind/external-edge-gateway.yaml', 'deploy/config/chaimir.env',
        'deploy/config/supply-chain-tools.env', 'deploy/ci/trivy.env',
        'deploy/image-supply-chain.compose.yaml', 'deploy/image-supply-chain.helm.compose.yaml',
        'images/lib/ImageMetadata.psm1', 'images/image-digests.lock',
    ):
        target = fixture / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(root / rel, target)
    tls_dir = fixture / 'deploy/config/chaimir-tls'
    tls_dir.mkdir()
    for name in ('check-tls-certificate.sh', 'ensure-local-tls-certificate.sh'):
        (fixture / 'deploy/scripts' / name).write_text('''set -eu
case $0 in
 *check-tls-certificate.sh) test "$1" = "$CERT_DIR/tls.crt" && test "$2" = "$CERT_DIR/tls.key" || exit 1; shift 2;;
 *) test "$1" = "$CERT_DIR"; shift;;
esac
test "$*" = 'registry.chaimir.io tools.chaimir.io www.chaimir.io'
echo ok >> "$CERT_DIR/checks"
test "${FAIL_CHECK:-}" != yes
''', encoding='ascii', newline='\n')
    for name in ('tls.crt', 'tls.key'):
        (tls_dir / name).write_bytes(b'fixture')
    auth = fixture / 'deploy/config/docker-auth'
    auth.mkdir()
    (auth / 'config.json').write_text('{}', encoding='ascii')
    for script, marker in [('docker-runtime.ps1', 'runtime-step'), ('docker-runtime-watcher.ps1', 'watcher-step')]:
        (fixture / 'deploy/scripts' / script).write_text(
            f"param([string]$Action)\nthrow ('{marker}:' + $Action)\n", encoding='ascii')
    harness.write_text(r'''
param([string]$Repository)
$ErrorActionPreference = 'Stop'
$realKubectl = (Get-Command kubectl -CommandType Application).Source
if ($realKubectl -is [array]) { $realKubectl = $realKubectl[0] }
$certDirectory = Join-Path $PSScriptRoot 'deploy/config/chaimir-tls'
$env:CERT_DIR = $certDirectory.Replace('\', '/')
$checks = Join-Path $certDirectory 'checks'
function Get-CheckCount { if (Test-Path $checks) { return @(Get-Content $checks).Count }; return 0 }
$scriptPath = Join-Path $PSScriptRoot 'deploy/scripts/cilium-cluster.ps1'
$runtimePath = Join-Path $PSScriptRoot 'deploy/config/supply-chain.kubeconfig'
$probe = @{ writes = @(); harborPath = ''; exports = 0 }
function Assert-ActionStops([string]$Action, [string]$Expected) {
    $failure = ''
    try { & $scriptPath -Action $Action } catch { $failure = $_.Exception.Message }
    if (-not $failure.Contains($Expected) -or (Get-CheckCount) -ne 0 -or $probe.writes.Count -ne 0) {
        throw "Unexpected ${Action} stop: $failure"
    }
}
function docker { throw 'Local certificate preparation must be independent of Docker' }
function kubectl {
    if ($args[0] -ceq 'kustomize' -and (Split-Path -Leaf $args[1]) -ceq 'acceptance') {
        & $realKubectl kustomize (Join-Path $Repository 'deploy/overlays/acceptance')
        return
    }
    if (($args -join ' ') -ceq 'patch --local -f - --type merge -p {} -o json') {
        $input | & $realKubectl @args
        return
    }
    if ($probe.harborPath -ne '' -and ($args -join ' ') -ceq '--request-timeout=30s config view --raw --flatten --minify --context docker-desktop -o json') {
        $probe.exports++
        & $realKubectl @args
        return
    }
    $context = 'kind-chaimir-cilium'
    $namespace = 'chaimir-system'
    $secret = 'chaimir-tls'
    $targetFile = $runtimePath
    if ($probe.harborPath -ne '') {
        $targetFile = $probe.harborPath
        $context = 'docker-desktop'
        $namespace = 'harbor'
        $secret = 'harbor-tls'
    }
    if ($args[0] -cne '--kubeconfig' -or $args[1] -cne $targetFile) { throw 'TLS sync must use its selected kubeconfig' }
    $args = $args[2..($args.Count - 1)]
    if (($args[0..2] -join ' ') -cne "--context $context --request-timeout=30s" -or
        (Get-CheckCount) -ne 1 -or $env:FAIL_CHECK) { throw "Unexpected kubectl invocation: $($args -join ' ')" }
    $global:LASTEXITCODE = 0
    switch -CaseSensitive ($args[3]) {
        'create' {
            if (($args[4..8] -join ' ') -cne "namespace $namespace --dry-run=client -o yaml") { throw 'Wrong destination namespace' }
            'namespace-render'
        }
        '-n' {
            if (($args[4..8] -join ' ') -cne "$namespace create secret tls $secret") { throw 'Wrong destination Secret' }
            'secret-render'
        }
        'apply' {
            if (($args[4..5] -join ' ') -cne '-f -') { throw 'Expected apply over stdin' }
            $probe.writes += @($input) -join "`n"
        }
        default { throw 'Unexpected kubectl operation' }
    }
}
$lock = Join-Path $PSScriptRoot 'images/image-digests.lock'
$originalLock = [IO.File]::ReadAllBytes($lock)
$digest = 'sha256:' + ('a' * 64)
$nodeManifest = Join-Path $PSScriptRoot 'images/infra/kind-node/manifest.yaml'
[IO.File]::WriteAllText($nodeManifest, ([IO.File]::ReadAllText($nodeManifest).Replace('deployable: false', 'deployable: true')))
$nodeConfig = Join-Path $PSScriptRoot 'deploy/config/chaimir.env'
$nodeProof = @{ image_url = "registry.chaimir.io/infra/kind-node@$digest"; digest = $digest; cosign_verified = $true; trivy_status = 'passed' }
$gvisorProof = @{ image_url = "registry.chaimir.io/infra/gvisor@$digest"; digest = $digest; cosign_verified = $true; trivy_status = 'passed' }
$nodeProofJson = ConvertTo-Json -InputObject @($nodeProof, $gvisorProof) -Compress
[IO.File]::WriteAllText($nodeConfig, ([IO.File]::ReadAllText($nodeConfig) -replace '(?m)^PLATFORM_IMAGE_ATTESTATIONS_JSON=.*$', "PLATFORM_IMAGE_ATTESTATIONS_JSON=$nodeProofJson"))
$cilium = @('infra/cilium', 'infra/cilium-operator', 'infra/cilium-envoy')
$required = @($cilium + 'base/chain-tools' + 'infra/kind-node' + 'infra/gvisor' + 'tool/workspace')
foreach ($missing in $required) {
    @($required | Where-Object { $_ -cne $missing } | ForEach-Object { "$_ $digest" }) |
        Set-Content -LiteralPath $lock -Encoding Ascii
    Assert-ActionStops -Action Up -Expected $missing
}
@($required | ForEach-Object { "$_ $digest" }) | Set-Content -LiteralPath $lock -Encoding Ascii
Assert-ActionStops -Action Up -Expected 'runtime-step:Ensure'
foreach ($relativePath in @('deploy/config/supply-chain-tools.env', 'deploy/ci/trivy.env',
                            'deploy/image-supply-chain.helm.compose.yaml', 'deploy/image-supply-chain.compose.yaml')) {
    $path = Join-Path $PSScriptRoot $relativePath
    $original = [IO.File]::ReadAllBytes($path)
    Move-Item -LiteralPath $path -Destination "$path.saved"
    try {
        Assert-ActionStops -Action Up -Expected (Split-Path -Leaf $path)
        Assert-ActionStops -Action Start -Expected 'runtime-step:Ensure'
        if ($path.EndsWith('.env')) {
            $mutable = [Text.Encoding]::ASCII.GetString($original) -creplace '@sha256:[a-f0-9]{64}', ':mutable'
            [IO.File]::WriteAllText($path, $mutable)
            Assert-ActionStops -Action Up -Expected (Split-Path -Leaf $path)
        }
    } finally {
        [IO.File]::WriteAllBytes($path, $original)
        Remove-Item -LiteralPath "$path.saved"
    }
}
@(($cilium + 'base/chain-tools' + 'infra/kind-node' + 'infra/gvisor' + 'tool/workspace') | ForEach-Object { "$_ $digest" }) |
    Set-Content -LiteralPath $lock -Encoding Ascii
Assert-ActionStops -Action Start -Expected 'runtime-step:Ensure'
@(($cilium + 'infra/kind-node' + 'infra/gvisor') | ForEach-Object { "$_ $digest" }) |
    Set-Content -LiteralPath $lock -Encoding Ascii
Assert-ActionStops -Action Check -Expected 'tool/workspace'
Remove-Item -LiteralPath $lock
& $scriptPath -Action RuntimeTls
if (($probe.writes -join '|') -cne 'namespace-render|secret-render') { throw 'Missing fixed-target sync' }
$probe.writes = @()
if (Test-Path $checks) { Remove-Item -LiteralPath $checks }
$rejected = $false
try { & $scriptPath -Action RuntimeTls -ClusterName 'other' } catch [System.Management.Automation.ParameterBindingException] {
    $rejected = $true
}
if (-not $rejected -or (Get-CheckCount) -ne 0 -or $probe.writes.Count -ne 0) {
    throw 'Runtime TLS accepted a different Kind cluster'
}
$env:FAIL_CHECK = 'yes'
$rejected = $false
try { & $scriptPath -Action RuntimeTls } catch { $rejected = $_.Exception.Message.Contains('make dev-start') }
if (-not $rejected -or (Get-CheckCount) -ne 1 -or $probe.writes.Count -ne 0) {
    throw 'Failed certificate check did not stop before cluster contact'
}
$source = Join-Path $PSScriptRoot 'source.kubeconfig'
@{
    apiVersion = 'v1'; kind = 'Config'; 'current-context' = 'unrelated'
    contexts = @(@{name = 'docker-desktop'; context = @{cluster = 'desktop'; user = 'fixture'}},
                 @{name = 'unrelated'; context = @{cluster = 'unrelated'}})
    clusters = @(@{name = 'desktop'; cluster = @{server = 'https://kubernetes.docker.internal:6443'; 'certificate-authority' = 'deploy/config/chaimir-tls/tls.crt'}},
                 @{name = 'unrelated'; cluster = @{server = 'https://unrelated.invalid'}})
    users = @(@{name = 'fixture'; user = @{token = 'fixture-token'}})
} | ConvertTo-Json -Depth 8 | Set-Content -Encoding Ascii -LiteralPath $source
$env:KUBECONFIG = $source
$sourceHash = (Get-FileHash -LiteralPath $source).Hash
if (Test-Path $checks) { Remove-Item -LiteralPath $checks }
$env:FAIL_CHECK = ''
$probe.harborPath = Join-Path $PSScriptRoot 'invocation.kubeconfig'
& $scriptPath -Action HarborTls -HarborKubeconfigPath $probe.harborPath
$export = Get-Content -LiteralPath $probe.harborPath -Raw | ConvertFrom-Json
if ($probe.exports -ne 1 -or ($probe.writes -join '|') -cne 'namespace-render|secret-render' -or
    $export.'current-context' -cne 'docker-desktop' -or $export.clusters[0].cluster.server -cne 'https://127.0.0.1:6443' -or
    $export.clusters[0].cluster.'tls-server-name' -cne 'localhost' -or
    $export.clusters[0].cluster.'certificate-authority-data' -cne 'Zml4dHVyZQ==' -or
    (Get-FileHash -LiteralPath $source).Hash -cne $sourceHash -or
    (Test-Path -LiteralPath (Join-Path $PSScriptRoot 'deploy/config/supply-chain.kubeconfig'))) {
    throw 'Harbor is not independent of the platform Kind cluster'
}
$rejected = $false
try { & $scriptPath -Action HarborTls -HarborKubeconfigPath $probe.harborPath } catch { $rejected = $true }
if (-not $rejected -or $probe.exports -ne 1 -or (Get-CheckCount) -ne 1 -or $probe.writes.Count -ne 2) {
    throw 'Harbor accepted a reused invocation file'
}
''', encoding='utf-8')
    result = subprocess.run([powershell, '-NoProfile', '-File', str(harness), str(root)], capture_output=True,
                            env={**os.environ, 'KUBECONFIG': str(fixture / 'no-kubeconfig')})
    assert result.returncode == 0, result
    assert all((tls_dir / name).read_bytes() == b'fixture' for name in ('tls.crt', 'tls.key'))
    print('PASS Cilium rejects missing action images before runtime, and TLS actions use only their selected targets')

names = ('acceptance', 'staging', 'prod-saas', 'prod-school')
def render_overlay(base, overlay):
    result = subprocess.run(['kubectl', 'kustomize', str(base / 'deploy/overlays' / overlay)], capture_output=True, check=True)
    objects = [obj for obj in yaml.safe_load_all(result.stdout) if obj]
    config_map = next(obj for obj in objects if obj['kind'] == 'ConfigMap' and obj['metadata'].get('namespace') == 'chaimir-system' and obj['metadata']['name'].startswith('chaimir-config-'))
    return objects, config_map

def check_generated_config_owners(objects, overlay):
    owned = {(obj['kind'], obj['metadata'].get('namespace'), obj['metadata']['name']) for obj in objects
             if obj['metadata'].get('labels', {}).get('chaimir.io/generated-config') == 'true'}
    expected = {('chaimir-system', 'chaimir-config-'), ('chaimir-data', 'chaimir-data-config-')}
    assert len(owned) == len(expected) and all(
        sum(kind == 'ConfigMap' and ns == namespace and name.startswith(prefix)
            for kind, ns, name in owned) == 1 for namespace, prefix in expected
    ), overlay + ': generated ConfigMap ownership drift'

def check_generated_config_gc():
    system = {'namespace': 'chaimir-system'}
    deployment = {'kind': 'Deployment', 'metadata': system, 'spec': {'template': {'spec': {
        'containers': [{'name': 'server'}],
        'initContainers': [{'env': [{'valueFrom': {'configMapKeyRef': {'name': 'chaimir-config-live'}}}]}],
    }}}}
    pod = {'kind': 'Pod', 'metadata': system, 'spec': {'containers': [{'name': 'server'}], 'volumes': [
        {'projected': {'sources': [{'configMap': {'name': 'chaimir-config-pod'}}]}},
    ]}}
    cron = {'kind': 'CronJob', 'metadata': {'namespace': 'chaimir-data'}, 'spec': {'jobTemplate': {
        'spec': {'template': {'spec': {'containers': [
            {'envFrom': [{'configMapRef': {'name': 'chaimir-data-config-live'}}]},
        ]}}},
    }}}
    replica = {'kind': 'ReplicaSet', 'metadata': system, 'spec': {'replicas': 0, 'template': {'spec': {
        'containers': [{'envFrom': [{'configMapRef': {'name': 'chaimir-config-replica'}}]}],
    }}}}

    def revision(namespace, owner, config, *, orphaned=False):
        owners = [] if orphaned else [{'apiVersion': 'apps/v1', 'kind': owner, 'controller': True}]
        return {'kind': 'ControllerRevision', 'metadata': {'namespace': namespace, 'name': owner.lower() + '-old',
                'ownerReferences': owners},
                'data': {'spec': {'template': {'$patch': 'replace', 'spec': {
                    'containers': [{'envFrom': [{'configMapRef': {'name': config}}]}],
                }}}}}

    history = [replica, revision('chaimir-data', 'StatefulSet', 'chaimir-data-config-revision'),
               revision('chaimir-system', 'DaemonSet', 'chaimir-config-revision', orphaned=True)]
    malformed = {**history[1], 'data': {}}
    # Shadow kubectl in the same PowerShell process; every unmatched invocation fails closed.
    command = r'''
$ErrorActionPreference = 'Stop'
function kubectl {
    if ($args[0] -cne '--context' -or $args[1] -cne 'fixture') { throw 'unexpected cluster' }
    $query = $args[3..($args.Count - 1)] -join ' '
    $global:LASTEXITCODE = 0
    switch -CaseSensitive ($query) {
        '-n chaimir-system get configmap -l chaimir.io/generated-config=true -o json' {
            # The fake API applies the label selector; unmanaged objects never enter the result.
            '{"items":[{"metadata":{"name":"chaimir-config-live"}},{"metadata":{"name":"chaimir-config-pod"}},{"metadata":{"name":"chaimir-config-replica"}},{"metadata":{"name":"chaimir-config-revision"}},{"metadata":{"name":"chaimir-config-retired"}}]}'
        }
        '-n chaimir-data get configmap -l chaimir.io/generated-config=true -o json' {
            '{"items":[{"metadata":{"name":"chaimir-data-config-live"}},{"metadata":{"name":"chaimir-data-config-revision"}},{"metadata":{"name":"chaimir-data-config-retired"}}]}'
        }
        'get deployment,statefulset,daemonset,job,cronjob,pod,replicaset,controllerrevision -A -o json' {
            if ($env:GC_SCENARIO -eq 'read-error') { $global:LASTEXITCODE = 1; break }
            $env:GC_WORKLOADS
        }
        { $_ -cmatch '^-n chaimir-(system|data) delete configmap (chaimir-[a-z-]+) --wait=true --timeout=120s$' } {
            "deleted:$($query.Split(' ')[4])"
        }
        default { throw "unexpected kubectl arguments: $query" }
    }
}
& $env:GC_SCRIPT -Context fixture
'''
    for scenario in ('success', 'expired-history', 'missing-data', 'bad-revision', 'bad-list', 'read-error'):
        active = [deployment, pod, cron] if scenario != 'missing-data' else [deployment, pod]
        retained = [] if scenario == 'expired-history' else [malformed] if scenario == 'bad-revision' else history
        snapshot = {} if scenario == 'bad-list' else {'items': active + retained}
        result = subprocess.run([powershell, '-NoProfile', '-Command', command], capture_output=True,
                                env=os.environ | {'GC_SCENARIO': scenario, 'GC_WORKLOADS': json.dumps(snapshot),
                                                  'GC_SCRIPT': str(root / 'deploy/scripts/generated-config-gc.ps1')})
        deleted = [line for line in result.stdout.splitlines() if line.startswith(b'deleted:')]
        outcome = (scenario, result.returncode, result.stdout, result.stderr)
        if scenario in ('success', 'expired-history'):
            expected = [b'deleted:chaimir-config-retired', b'deleted:chaimir-data-config-retired']
            if scenario == 'expired-history':
                expected += [b'deleted:chaimir-config-replica', b'deleted:chaimir-config-revision', b'deleted:chaimir-data-config-revision']
            assert result.returncode == 0 and sorted(deleted) == sorted(expected), outcome
        else:
            assert result.returncode != 0 and not deleted and b'unexpected kubectl' not in result.stderr, outcome
            rejection = {'missing-data': b'chaimir-data', 'bad-revision': b'ControllerRevision chaimir-data/statefulset-old',
                         'bad-list': '列表不完整'.encode(), 'read-error': '读取工作负载及修订'.encode()}
            assert rejection[scenario] in result.stderr, outcome
    print('PASS local generated ConfigMap collection preserves live and revision references and refuses incomplete discovery')

def check_config_projection(container, config_map, keys, target):
    assert 'envFrom' not in container, target + ': imports an entire configuration or secret'
    expected = {
        key: {'name': key, 'valueFrom': {'configMapKeyRef': {'name': config_map['metadata']['name'], 'key': key}}}
        for key in keys
    }
    fields = container.get('env', [])
    assert len(fields) == len(expected) and {item['name']: item for item in fields} == expected, target + ': configuration projection drift'
    assert keys <= config_map['data'].keys(), target + ': projected config keys absent'

def check_provisioner_config(objects, config_map, overlay):
    name = 'chaimir-sandbox-rbac-provisioner'
    deployment = next(obj for obj in objects if obj['kind'] == 'Deployment' and obj['metadata']['name'] == name and obj['metadata'].get('namespace') == 'chaimir-system')
    pod = deployment['spec']['template']['spec']
    container = next(item for item in pod['containers'] if item['name'] == 'provisioner')
    assert pod['serviceAccountName'] == name and pod['automountServiceAccountToken'] is True, overlay + ': provisioner cluster identity drift'
    assert container['command'] == ['/app/provisioner'], overlay + ': provisioner entry changed'
    check_config_projection(container, config_map, {
        'SANDBOX_RBAC_PROVISIONER_POLL_INTERVAL_SECONDS', 'LOG_LEVEL', 'LOG_FORMAT', 'KUBECONFIG_PATH',
    }, overlay + ': RBAC provisioner')

def check_frontend_runtime_config(objects, config_map, overlay):
    deployment = next(obj for obj in objects if obj['kind'] == 'Deployment' and obj['metadata']['name'] == 'chaimir-frontend' and obj['metadata'].get('namespace') == 'chaimir-system')
    pod = deployment['spec']['template']['spec']
    assert pod.get('automountServiceAccountToken') is False, overlay + ': frontend must not mount a ServiceAccount token'
    assert pod.get('enableServiceLinks') is False, overlay + ': frontend must not use Service links'
    assert all('serviceAccountToken' not in source for volume in pod['volumes']
               for source in volume.get('projected', {}).get('sources', [])), overlay + ': frontend projects an API token'
    init = next(container for container in pod['initContainers'] if container['name'] == 'runtime-config')
    nginx = next(container for container in pod['containers'] if container['name'] == 'nginx')
    check_config_projection(init, config_map, {'DEPLOY_MODE', 'SANDBOX_TOOL_ORIGIN'}, overlay + ': frontend init')
    assert init['image'] == nginx['image'] and init['command'] == ['/usr/local/bin/chaimir-runtime-config'], overlay + ': frontend config writer entry changed'
    volume = 'frontend-runtime-config'
    assert any(item == {'name': volume, 'emptyDir': {}} for item in pod['volumes']), overlay + ': config volume changed'
    writer = next(item for item in init['volumeMounts'] if item['name'] == volume)
    reader = next(item for item in nginx['volumeMounts'] if item['name'] == volume)
    assert writer == {'name': volume, 'mountPath': '/runtime-config'}, overlay + ': config writer mount changed'
    assert reader == {
        'name': volume, 'mountPath': '/usr/share/nginx/html/runtime-config.json',
        'subPath': 'runtime-config.json', 'readOnly': True,
    }, overlay + ': generated config must be served from a read-only mount'

def check_backend_server_inputs(objects, config_map, overlay):
    target = overlay + ': backend server'
    workload = next(obj for obj in objects if obj['kind'] == 'StatefulSet' and obj['metadata']['name'] == 'chaimir-backend')
    peer = next(obj for obj in objects if obj['kind'] == 'Service' and obj['metadata']['name'] == workload['spec']['serviceName'])
    assert peer['spec']['clusterIP'] == 'None' and peer['spec']['selector'] == workload['spec']['selector']['matchLabels'], target
    server = next(item for item in workload['spec']['template']['spec']['containers'] if item['name'] == 'server')
    assert 'command' not in server and 'args' not in server, target + ': must use the default no-argument image entrypoint'
    assert server['envFrom'] == [{'configMapRef': {'name': config_map['metadata']['name']}}], target + ': must import only the ConfigMap'
    keys = {
        'PG_PASSWORD', 'PG_PRIV_USER', 'PG_PRIV_PASSWORD', 'REDIS_PASSWORD', 'NATS_TOKEN',
        'OBJECT_STORAGE_ACCESS_KEY', 'OBJECT_STORAGE_SECRET_KEY', 'JWT_SIGNING_KEY',
        'APP_ENCRYPTION_KEY', 'APP_HMAC_KEY', 'SMS_HTTP_TOKEN', 'GRADE_TRANSCRIPT_SIGNING_KEY',
    }
    secret = next(obj['spec'] for obj in objects if obj['kind'] == 'ExternalSecret'
                  and obj['metadata']['name'] == 'chaimir-secret' and obj['metadata'].get('namespace') == 'chaimir-system')
    assert secret['target']['name'] == 'chaimir-secret', target + ': managed Secret target changed'
    assert keys <= {entry['secretKey'] for entry in secret['data']}, target + ': projected Secret keys absent'
    expected = {key: {'name': key, 'valueFrom': {'secretKeyRef': {'name': 'chaimir-secret', 'key': key}}} for key in keys}
    expected['SNOWFLAKE_NODE_ID'] = {'name': 'SNOWFLAKE_NODE_ID', 'valueFrom': {'fieldRef': {'fieldPath': "metadata.labels['apps.kubernetes.io/pod-index']"}}}
    fields = server.get('env', [])
    assert len(fields) == len(expected) and {item['name']: item for item in fields} == expected, target + ': Secret projection drift'

def backup_budget(objects, config_map, overlay):
    config = config_map['data']
    job = next(obj for obj in objects if obj['kind'] == 'CronJob' and obj['metadata']['name'] == 'chaimir-daily-backup')['spec']['jobTemplate']['spec']
    pod = job['template']['spec']
    total, shutdown = int(config['ADMIN_BACKUP_TIMEOUT_SECONDS']), int(config['ADMIN_BACKUP_SHUTDOWN_TIMEOUT_SECONDS'])
    assert 3 <= shutdown < total <= 2147483647, overlay + ': invalid backup budget'
    assert type(job['activeDeadlineSeconds']) is int and job['activeDeadlineSeconds'] == total, overlay + ': Job budget drift'
    assert type(pod['terminationGracePeriodSeconds']) is int and pod['terminationGracePeriodSeconds'] == shutdown, overlay + ': shutdown budget drift'
    assert pod['automountServiceAccountToken'] is False, overlay + ': backup token exposed'
    backup = next(container for container in pod['containers'] if container['name'] == 'backup')
    assert backup['args'] == ['--task=backup'], overlay + ': backup entry changed'
    assert 'envFrom' not in backup, overlay + ': backup imports entire configuration or secret'
    sources = {
        'configMapKeyRef': (config_map['metadata']['name'], {
            'PG_HOST', 'PG_PORT', 'PG_DATABASE', 'PG_SSLMODE',
            'PG_STARTUP_TIMEOUT_SECONDS', 'PG_STARTUP_RETRY_INTERVAL_MILLISECONDS',
            'OBJECT_STORAGE_ENDPOINT', 'OBJECT_STORAGE_REGION', 'OBJECT_STORAGE_BUCKET_CODE',
            'OBJECT_STORAGE_BUCKET_ATTACHMENT', 'OBJECT_STORAGE_BUCKET_REPORT',
            'OBJECT_STORAGE_BUCKET_BACKUP', 'OBJECT_STORAGE_PING_TIMEOUT_SECONDS',
            'LOG_LEVEL', 'LOG_FORMAT',
            'ADMIN_BACKUP_COMMAND_OUTPUT_MAX_BYTES', 'ADMIN_BACKUP_TIMEOUT_SECONDS',
            'ADMIN_BACKUP_SHUTDOWN_TIMEOUT_SECONDS',
        }),
        'secretKeyRef': ('chaimir-secret', {
            'PG_PRIV_USER', 'PG_PRIV_PASSWORD', 'OBJECT_STORAGE_ACCESS_KEY', 'OBJECT_STORAGE_SECRET_KEY',
        }),
    }
    expected = {
        key: {'name': key, 'valueFrom': {kind: {'name': source, 'key': key}}}
        for kind, (source, keys) in sources.items() for key in keys
    }
    fields = backup['env']
    assert len(fields) == len(expected) and {item['name']: item for item in fields} == expected, overlay + ': backup environment boundary drift'
    assert sources['configMapKeyRef'][1] <= config.keys(), overlay + ': backup config keys absent'
    secret = next(obj['spec'] for obj in objects if obj['kind'] == 'ExternalSecret' and obj['metadata']['name'] == 'chaimir-secret' and obj['metadata'].get('namespace') == 'chaimir-system')
    assert secret['target']['name'] == sources['secretKeyRef'][0], overlay + ': backup secret target drift'
    assert sources['secretKeyRef'][1] <= {entry['secretKey'] for entry in secret['data']}, overlay + ': backup secret keys absent'
    return total, shutdown

for name in names:
    objects, config_map = render_overlay(root, name)
    check_frontend_runtime_config(objects, config_map, name)
    check_provisioner_config(objects, config_map, name)
    check_backend_server_inputs(objects, config_map, name)
    check_generated_config_owners(objects, name)
    backup_budget(objects, config_map, name)
print('PASS frontend Pod input boundary and runtime configuration handoff across four overlays')
print('PASS RBAC provisioner configuration projection and cluster identity across four overlays')
print('PASS backend server entrypoint and Secret projection across four overlays')
check_generated_config_gc()
with tempfile.TemporaryDirectory(prefix='chaimir-deploy-render-') as directory:
    copy = Path(directory)
    candidates = subprocess.check_output(['git', 'ls-files', '--cached', '--others', '--exclude-standard', '-z', '--', 'deploy'], cwd=root).decode('utf-8').split('\0')
    for relative in filter(None, candidates):
        source = root / relative
        if source.is_file():
            target = copy / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(source, target)
    check_overlay_image_lock(copy)
    env = copy / 'deploy/config/chaimir.env'
    values = {'ADMIN_BACKUP_TIMEOUT_SECONDS': '71', 'ADMIN_BACKUP_SHUTDOWN_TIMEOUT_SECONDS': '9'}
    lines = env.read_text(encoding='utf-8').splitlines()
    env.write_text('\n'.join(key + '=' + values[key] if (key := line.partition('=')[0]) in values else line for line in lines) + '\n', encoding='utf-8')
    for name in names:
        objects, config_map = render_overlay(copy, name)
        assert backup_budget(objects, config_map, name) == (71, 9), name + ': changed budget not propagated'
print('PASS backup budgets, Job grace, environment boundary and changed-env propagation across four overlays')
PY
echo 'Bootstrap metadata: valid, conflicting, absent and unrelated inputs passed'

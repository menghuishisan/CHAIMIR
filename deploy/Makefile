# Chaimir 完整集群部署与验收编排。
# 依据 docs/总-部署架构设计.md:所有运行环境执行统一生产安全基线。
# 用法:make dev-up(首次 bootstrap);make dev-start(恢复现有环境);make dev-refresh(刷新应用/迁移);make dev-stop(保留数据停止)。
#
# 前置:docker、kubectl(内置 kustomize)。Harbor/Trivy/Cosign/Helm 统一走容器化工具入口。
# 注:本仓库用 kubectl 内置 kustomize(kubectl kustomize / kubectl apply -k)。

SHELL := /bin/bash
SECRET_SOURCE_FILE := config/secret.env
SUPPLY_CHAIN_CONFIG := config/chaimir.env
SUPPLY_CHAIN_SECRET_FILE := config/supply-chain.secret.env
SUPPLY_CHAIN_SECRET_EXAMPLE := config/supply-chain.secret.env.example
override SUPPLY_CHAIN_COMPOSE = $(compose-tool-env) docker compose --project-name chaimir-supply-chain --env-file "$(SUPPLY_CHAIN_CONFIG)" -f image-supply-chain.compose.yaml
CILIUM_CLUSTER_SCRIPT := scripts/cilium-cluster.ps1
DOCKER_RUNTIME_SCRIPT := scripts/docker-runtime.ps1
DOCKER_RUNTIME_WATCHER_SCRIPT := scripts/docker-runtime-watcher.ps1
override image-digest-lock := ../images/image-digests.lock
override acceptance-overlay := overlays/acceptance
# Resolve only the prerequisites of the requested target, using the supply-chain reader.
override metadata-shell := $(if $(filter Windows_NT,$(OS)),powershell,pwsh)
override metadata-command = $(metadata-shell) -NoProfile -Command "Import-Module ../images/lib/ImageMetadata.psm1 -ErrorAction Stop; $(1)"
override read-metadata = $(shell $(call metadata-command,$(1)))
comma := ,
runtime-context := kind-chaimir-cilium
runtime-kubeconfig := config/supply-chain.kubeconfig
with-runtime-kubeconfig := KUBECONFIG="$(runtime-kubeconfig)"
runtime-file-kubectl := $(with-runtime-kubeconfig) kubectl --context $(runtime-context)
component-kubeconfig ?= $(runtime-kubeconfig)
with-component-kubeconfig = KUBECONFIG="$(component-kubeconfig)"
override helm-install = SUPPLY_CHAIN_KUBECONFIG_HOST_PATH="$(1)" $(SUPPLY_CHAIN_COMPOSE) -f image-supply-chain.helm.compose.yaml run --rm
check-kubeconfig = set -eu; file="$(1)"; \
	if ! test -f "$$file" || ! test -r "$$file" || \
		! target=$$(KUBECONFIG="$$file" kubectl config view --minify -o 'jsonpath={.current-context}{"\n"}{.clusters[0].cluster.server}') || \
		[[ "$$target" != ?*$$'\n'?* ]]; then \
		echo "$$file 必须是包含当前 context 和 API 地址的可读 kubeconfig" >&2; exit 1; \
	fi; \
	current=$${target%%$$'\n'*}; \
	if test "$$file" = "$(runtime-kubeconfig)" && test "$$current" != "$(runtime-context)"; then \
		echo "$$file 的当前 context 必须为 $(runtime-context)" >&2; exit 1; \
	fi
sync-harbor-pull = $(metadata-shell) -NoProfile -Command "& { Import-Module ./scripts/lib/HarborPullSecret.psm1 -ErrorAction Stop; Sync-HarborPullSecrets -CredentialPath (Get-HarborPullConfigPath -ConfigPath '$(SUPPLY_CHAIN_CONFIG)') -Context '$(runtime-context)' -KubeconfigPath '$(runtime-kubeconfig)' -Namespaces $(1) $(2) }"
override locked-digest = $(or $(call read-metadata,(Read-ChaimirDigestLock -Path '$(image-digest-lock)' -Required)['$(1)']),$(error $(image-digest-lock): missing or invalid digest for $(1)))
override locked-image = registry.chaimir.io/$(1)@$(call locked-digest,$(1))
override chain-tools-image = $(call locked-image,base/chain-tools)
TLS_DIR := config/chaimir-tls
POLICY_CONTROLLER_VERSION := 0.10.6
# 多镜像预拉取 DaemonSet 会在一次准入请求中校验完整镜像集合,保持 fail-closed 并给签名层拉取保留足够时间。
POLICY_CONTROLLER_WEBHOOK_TIMEOUT_SECONDS := 30
POLICY_CONTROLLER_WEBHOOK_REPLICAS := 2
POLICY_CONTROLLER_WEBHOOK_CPU_REQUEST := 200m
POLICY_CONTROLLER_WEBHOOK_CPU_LIMIT := 500m
# gVisor 节点运行时使用对象版本与 SHA512 双重固定,禁止跟随 latest 内容漂移。
GVISOR_RUNSC_URL := https://storage.googleapis.com/gvisor/releases/release/20260817.0/x86_64/runsc?generation=1787184197271930
GVISOR_RUNSC_SHA512 := 84936438d583ec976800f464e75a83e1515f0890b451b9b4db219c4472b54ca9b106a6772ee683f1e64cce2128871d7637b14d800591f8451b8137f6c39fb2ef
GVISOR_SHIM_URL := https://storage.googleapis.com/gvisor/releases/release/20260817.0/x86_64/containerd-shim-runsc-v1?generation=1787184196456562
GVISOR_SHIM_SHA512 := b60d1c418b841ab046951cc7a91f490a221198fbe81ec55dc364432578fddd44e97063793ce6651be397af2f64ec47170dff77a45db277819c3fb08fec9f3ced

.NOTPARALLEL: dev-up dev-start dev-refresh dev-stop

.PHONY: help
help: ## 显示可用目标
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}'

# ---- 一键起步 ----
.PHONY: docker-runtime-ready
docker-runtime-ready: ## 有界检查 Docker Desktop/WSL，不可用时自动受控恢复
	powershell -NoProfile -ExecutionPolicy Bypass -File $(DOCKER_RUNTIME_SCRIPT) -Action Ensure

.PHONY: docker-runtime-recover
docker-runtime-recover: ## 显式重启 Docker Desktop/WSL 并等待 Docker API 恢复
	powershell -NoProfile -ExecutionPolicy Bypass -File $(DOCKER_RUNTIME_SCRIPT) -Action Recover

.PHONY: docker-runtime-watcher-install
docker-runtime-watcher-install: ## 提权安装登录后自动恢复 Docker/WSL、Cilium 与 HTTPS 的同一监护任务
	powershell -NoProfile -ExecutionPolicy Bypass -File $(DOCKER_RUNTIME_WATCHER_SCRIPT) -Action Install

.PHONY: docker-runtime-watcher-uninstall
docker-runtime-watcher-uninstall: ## 卸载 Docker 恢复 watcher 计划任务
	powershell -NoProfile -ExecutionPolicy Bypass -File $(DOCKER_RUNTIME_WATCHER_SCRIPT) -Action Uninstall

.PHONY: docker-runtime-watcher-check
docker-runtime-watcher-check: ## 单次执行 Docker 恢复 watcher 探测并按需恢复 Cilium
	powershell -NoProfile -ExecutionPolicy Bypass -File $(DOCKER_RUNTIME_WATCHER_SCRIPT) -Action RunOnce

.PHONY: cilium-cluster-up
cilium-cluster-up: ## 创建或修复无默认 CNI 集群,安装并验收生产基线 Cilium
	powershell -NoProfile -ExecutionPolicy Bypass -File $(CILIUM_CLUSTER_SCRIPT) -Action Up

.PHONY: cilium-cluster-start
cilium-cluster-start: docker-runtime-ready ## 恢复现有 Cilium 集群与外部 HTTPS 入口,不重复安装或数据面验收
	powershell -NoProfile -ExecutionPolicy Bypass -File $(CILIUM_CLUSTER_SCRIPT) -Action Start

.PHONY: cilium-cluster-check
cilium-cluster-check: docker-runtime-ready ## 校验 Cilium 独占状态、正式镜像和真实 NetworkPolicy 数据面
	powershell -NoProfile -ExecutionPolicy Bypass -File $(CILIUM_CLUSTER_SCRIPT) -Action Check

.PHONY: cilium-edge-up
cilium-edge-up: docker-runtime-ready ## 将外部 canonical HTTPS 入口连接到 Cilium 集群
	powershell -NoProfile -ExecutionPolicy Bypass -File $(CILIUM_CLUSTER_SCRIPT) -Action Edge

.PHONY: cilium-cluster-down
cilium-cluster-down: ## 销毁项目 Kind 集群及其内部数据,不删除外部 Harbor
	powershell -NoProfile -ExecutionPolicy Bypass -File $(CILIUM_CLUSTER_SCRIPT) -Action Down

.PHONY: cilium-cluster-stop
cilium-cluster-stop: ## 暂停项目 Kind 节点,保留数据库进程、volume 与镜像缓存
	powershell -NoProfile -ExecutionPolicy Bypass -File $(CILIUM_CLUSTER_SCRIPT) -Action Stop

.PHONY: dev-up
# Applied only by shared component recipes, not exported to Cilium or Harbor bootstrap.
dev-up dev-refresh: override local-component-target := $(with-runtime-kubeconfig)
dev-up: override component-kubeconfig = $(runtime-kubeconfig)
dev-up: acceptance-image-preflight ingress-install-inputs external-secrets-install-inputs cilium-cluster-up context-check gvisor-up gvisor-check ingress-up metrics-up policy-controller-up registry-pull-secret-bootstrap external-secrets-up secret-source-up registry-pull-secret-sync release-acceptance-seed generated-config-gc cilium-edge-up ## 按统一生产安全基线拉起完整平台和验收夹具
	@echo "环境就绪。前端: https://www.chaimir.io (需将 www.chaimir.io 指向 127.0.0.1 并信任 config/chaimir-tls/tls.crt)"

.PHONY: dev-start
dev-start: cilium-cluster-start context-check existing-workloads-wait ## 快速恢复已完成引导的环境,不重复安装、迁移或 seed
	@echo "环境已启动。前端: https://www.chaimir.io"

.PHONY: dev-refresh
dev-refresh: acceptance-image-preflight cilium-cluster-start context-check secret-source-up registry-pull-secret-bootstrap release-acceptance generated-config-gc ## 刷新应用与迁移,保留已有业务数据和验收进度
	@echo "环境已刷新。前端: https://www.chaimir.io"

.PHONY: acceptance-image-preflight
acceptance-image-preflight:
	bash scripts/check-rendered-overlay-images.sh $(acceptance-overlay)

.PHONY: dev-stop
dev-stop: cilium-cluster-stop ## 暂停项目环境但保留数据库进程、volume 与镜像缓存
	@echo "环境已停止。下次执行 make dev-start 恢复。"

.PHONY: context-check
context-check: runtime-kubeconfig-check ## 校验本地运行集群并显示节点
	$(runtime-file-kubectl) get nodes

.PHONY: runtime-kubeconfig-check
runtime-kubeconfig-check:
	@$(call check-kubeconfig,$(runtime-kubeconfig))

.PHONY: existing-workloads-wait
existing-workloads-wait: runtime-kubeconfig-check ## 等待本地生产安全组件与平台工作负载恢复,不修改资源
	$(MAKE) policy-controller-check $(with-runtime-kubeconfig)
	@$(runtime-file-kubectl) -n chaimir-system get deployment/chaimir-backend deployment/chaimir-frontend deployment/chaimir-sandbox-rbac-provisioner >/dev/null 2>&1 || { echo "平台工作负载尚未完成首次部署;请执行 make dev-up"; exit 1; }
	$(MAKE) external-secrets-check $(with-runtime-kubeconfig)
	$(runtime-file-kubectl) -n ingress-nginx rollout status deployment/ingress-nginx-controller --timeout=180s
	$(runtime-file-kubectl) -n kube-system rollout status deployment/metrics-server --timeout=180s
	$(runtime-file-kubectl) get runtimeclass gvisor
	$(runtime-file-kubectl) -n chaimir-data rollout status statefulset/postgres --timeout=180s
	$(runtime-file-kubectl) -n chaimir-data rollout status statefulset/redis --timeout=120s
	$(runtime-file-kubectl) -n chaimir-data rollout status statefulset/nats --timeout=120s
	$(runtime-file-kubectl) -n chaimir-data rollout status statefulset/rustfs --timeout=120s
	$(runtime-file-kubectl) -n chaimir-data rollout status statefulset/clamav --timeout=300s
	$(runtime-file-kubectl) -n chaimir-system rollout status deployment/chaimir-backend --timeout=180s
	$(runtime-file-kubectl) -n chaimir-system rollout status deployment/chaimir-frontend --timeout=180s
	$(runtime-file-kubectl) -n chaimir-system rollout status deployment/chaimir-sandbox-rbac-provisioner --timeout=180s
	@daemonsets=$$($(runtime-file-kubectl) -n chaimir-prepull get daemonset -o name) || exit; \
	while IFS= read -r daemonset; do \
		[ -n "$$daemonset" ] || continue; \
		$(runtime-file-kubectl) -n chaimir-prepull rollout status "$$daemonset" --timeout=900s || exit; \
	done <<< "$$daemonsets"
	@curl.exe --fail --silent --show-error --cacert "$(TLS_DIR)/tls.crt" https://www.chaimir.io/healthz >/dev/null

# ---- External Secrets Operator ----
.PHONY: component-kubeconfig-check
component-kubeconfig-check:
	@$(call check-kubeconfig,$(component-kubeconfig))

# Resolve once in the shared prerequisite; recipes consume only values checked in this make invocation.
.PHONY: external-secrets-install-inputs
external-secrets-install-inputs:
	$(eval override external-secrets-release-image := $(call locked-image,infra/external-secrets))
	$(eval override external-secrets-version := $(or $(call read-metadata,[regex]::Match((Get-ChaimirYamlValue -Lines (Get-ChaimirYamlBlock -Path '../images/infra/external-secrets/manifest.yaml' -BlockName upstream) -Key version),'\Av([0-9]+\.[0-9]+\.[0-9]+)\z').Groups[1].Value),$(error External Secrets manifest: missing or invalid upstream version)))

.NOTPARALLEL: external-secrets-up policy-controller-up
.PHONY: external-secrets-up
external-secrets-up: external-secrets-install-inputs supply-chain-image-input-check component-kubeconfig-check supply-chain-tools-pull ## 安装固定版本 External Secrets Operator 及其 CRD
	$(call helm-install,$(component-kubeconfig)) \
		-e EXTERNAL_SECRETS_RELEASE_IMAGE="$(external-secrets-release-image)" --entrypoint sh helm -lc 'set -eu; \
		helm repo add external-secrets https://charts.external-secrets.io --force-update; \
		helm repo update; \
		helm upgrade --install external-secrets external-secrets/external-secrets --version "$(external-secrets-version)" \
			--namespace external-secrets --create-namespace --rollback-on-failure --timeout 10m \
			--set installCRDs=true --set replicaCount=2 --set podDisruptionBudget.enabled=true \
			--set webhook.replicaCount=2 --set webhook.podDisruptionBudget.enabled=true \
		--set certController.replicaCount=2 --set certController.podDisruptionBudget.enabled=true \
			--set imagePullSecrets[0].name=chaimir-harbor-pull \
			--set webhook.imagePullSecrets[0].name=chaimir-harbor-pull \
			--set certController.imagePullSecrets[0].name=chaimir-harbor-pull \
		--post-renderer chaimir-external-secrets-digest --wait'
	$(MAKE) external-secrets-check KUBECONFIG="$(component-kubeconfig)"

.PHONY: external-secrets-check
external-secrets-check: ## 校验 External Secrets Operator、Webhook 和 CRD 已就绪
	kubectl -n external-secrets rollout status deployment/external-secrets --timeout=300s
	kubectl -n external-secrets rollout status deployment/external-secrets-webhook --timeout=300s
	kubectl -n external-secrets rollout status deployment/external-secrets-cert-controller --timeout=300s
	kubectl get crd externalsecrets.external-secrets.io secretstores.external-secrets.io

.PHONY: secret-source-up
secret-source-up: ## 更新受控密钥源并等待同步链路可用
	$(MAKE) external-secrets-check $(local-component-target)
	@test -f "$(SECRET_SOURCE_FILE)" || { echo "缺少受控密钥输入 $(SECRET_SOURCE_FILE)"; exit 1; }
	$(local-component-target) powershell -NoProfile -ExecutionPolicy Bypass -File scripts/configure-secret-source.ps1 -SecretEnvPath "$(SECRET_SOURCE_FILE)"

.PHONY: registry-pull-secret-bootstrap
registry-pull-secret-bootstrap: context-check ## 在签名准入前创建静态命名空间并同步工作负载 pull 凭据
	$(runtime-file-kubectl) apply -f base/namespaces/namespaces.yaml
	@set -eu; manifest=$$($(runtime-file-kubectl) create namespace external-secrets --dry-run=client -o yaml); printf '%s\n' "$$manifest" | $(runtime-file-kubectl) apply -f -
	$(call sync-harbor-pull,'external-secrets'$(comma)'chaimir-system'$(comma)'chaimir-data'$(comma)'chaimir-prepull')

.PHONY: registry-pull-secret-sync
.NOTPARALLEL: registry-pull-secret-sync
registry-pull-secret-sync: context-check harbor-projects-ensure ## 同步唯一 Harbor pull 凭据并刷新签名准入控制器
	$(call sync-harbor-pull,'cosign-system'$(comma)'chaimir-system'$(comma)'chaimir-data'$(comma)'chaimir-prepull')
	$(runtime-file-kubectl) -n cosign-system rollout restart deployment/policy-controller-webhook
	$(runtime-file-kubectl) -n cosign-system rollout status deployment/policy-controller-webhook --timeout=180s

# ---- ingress-nginx ----
# The pinned Chart and controller image must stay in the same controller version family.
.PHONY: ingress-install-inputs
ingress-install-inputs:
	$(eval override ingress-controller-digest := $(call locked-digest,infra/ingress-nginx))
	$(eval override ingress-webhook-digest := $(call locked-digest,infra/kube-webhook-certgen))

.NOTPARALLEL: ingress-up
.PHONY: ingress-up
ingress-up: ingress-install-inputs supply-chain-image-input-check context-check ## 应用受控命名空间和拉取凭据后安装 ingress-nginx
	$(call sync-harbor-pull,'ingress-nginx',-NamespaceManifestPath 'charts/ingress-nginx/namespace.yaml')
	$(call helm-install,$(runtime-kubeconfig)) \
		-e INGRESS_NGINX_DIGEST=$(ingress-controller-digest) \
		-e INGRESS_WEBHOOK_CERTGEN_DIGEST=$(ingress-webhook-digest) --entrypoint sh helm -lc 'set -eu; \
		helm repo add ingress-nginx https://kubernetes.github.io/ingress-nginx --force-update; \
		helm repo update; \
		helm upgrade --install ingress-nginx ingress-nginx/ingress-nginx --version 4.15.1 \
			--kube-context $(runtime-context) \
			--namespace ingress-nginx \
			--server-side=false \
			-f /workspace/deploy/charts/ingress-nginx/values.yaml \
			--set-string controller.image.digest="$$INGRESS_NGINX_DIGEST" \
			--set-string controller.admissionWebhooks.patch.image.digest="$$INGRESS_WEBHOOK_CERTGEN_DIGEST" \
			--rollback-on-failure --wait --timeout 5m'
	$(runtime-file-kubectl) -n ingress-nginx rollout status deployment/ingress-nginx-controller --timeout=180s
	$(runtime-file-kubectl) -n ingress-nginx get deployment,service,ingressclass

# ---- metrics-server ----
# 查询无输出表示 Secret 不存在；模板用 ! 区分已存在但数据不全。
.PHONY: metrics-up
metrics-up: ## 安装官方 metrics-server(生产/标准集群路径,不放宽 kubelet TLS)
	@set -euo pipefail; \
	$(if $(local-component-target),export $(local-component-target);) \
	serving_ca='{{with .data}}{{if and (index . "tls.crt") (index . "tls.key") (index . "ca.crt")}}{{index . "ca.crt"}}{{else}}!{{end}}{{else}}!{{end}}'; \
	ca_bundle=$$(kubectl -n kube-system get secret metrics-server-tls --ignore-not-found -o "go-template=$$serving_ca"); \
	if [ -z "$$ca_bundle" ]; then \
		tmp=$$(mktemp -d); \
		trap 'rm -f -- "$$tmp"/{ca.key,ca.crt,ca.srl,tls.key,tls.csr,tls.cnf,tls.crt}; rmdir -- "$$tmp"' EXIT; \
		docker run --rm --pull never --network none --entrypoint sh --mount "type=bind,source=$$tmp,target=/out" $(chain-tools-image) -ec ' \
			openssl req -x509 -newkey rsa:3072 -sha256 -nodes -days 30 -subj "/CN=Chaimir metrics-server CA" -keyout /out/ca.key -out /out/ca.crt >/dev/null 2>&1; \
			openssl req -newkey rsa:3072 -nodes -subj "/CN=metrics-server.kube-system.svc" -keyout /out/tls.key -out /out/tls.csr >/dev/null 2>&1; \
			printf "%s\\n" "[v3_req]" "subjectAltName=DNS:metrics-server,DNS:metrics-server.kube-system,DNS:metrics-server.kube-system.svc,DNS:metrics-server.kube-system.svc.cluster.local" "extendedKeyUsage=serverAuth" > /out/tls.cnf; \
			openssl x509 -req -sha256 -days 30 -in /out/tls.csr -CA /out/ca.crt -CAkey /out/ca.key -CAcreateserial -out /out/tls.crt -extfile /out/tls.cnf -extensions v3_req >/dev/null 2>&1; \
		'; \
		ca_bundle=$$(kubectl -n kube-system create secret generic metrics-server-tls --from-file=tls.crt="$$tmp/tls.crt" --from-file=tls.key="$$tmp/tls.key" --from-file=ca.crt="$$tmp/ca.crt" -o "go-template=$$serving_ca"); \
	fi; \
	case "$$ca_bundle" in ''|'!') echo "metrics-server-tls 缺少 tls.crt、tls.key 或 ca.crt" >&2; exit 1;; esac; \
	kubectl apply -k components/metrics-server; \
	kubectl patch apiservice v1beta1.metrics.k8s.io --type merge -p "{\"spec\":{\"caBundle\":\"$$ca_bundle\"}}"
	# 首次按摘要拉取固定上游镜像可能接近三分钟,为镜像拉取和 readiness 保留完整窗口。
	$(local-component-target) kubectl -n kube-system rollout status deployment/metrics-server --timeout=300s
	$(local-component-target) kubectl top nodes

# ---- CSI VolumeSnapshot ----
.PHONY: snapshot-up
snapshot-up: ## 安装 CSI VolumeSnapshot CRD 与 snapshot-controller(不安装具体存储驱动)
	@set -euo pipefail; \
	prerequisites=$$(kubectl kustomize components/csi-snapshotter); \
	controller=$$(kubectl set image --local -f components/csi-snapshotter/snapshot-controller-deployment.yaml \
		snapshot-controller=$(call locked-image,infra/snapshot-controller) -o yaml); \
	printf '%s\n---\n%s\n' "$$prerequisites" "$$controller" | kubectl apply -f -; \
	kubectl -n kube-system rollout status deployment/snapshot-controller --timeout=180s

.PHONY: snapshot-check
snapshot-check: ## 检查集群是否具备 M2 快照前置能力(CRD/controller/class/storage class)
	kubectl get volumesnapshotclasses.snapshot.storage.k8s.io
	kubectl get volumesnapshots.snapshot.storage.k8s.io --all-namespaces
	kubectl get volumesnapshotcontents.snapshot.storage.k8s.io
	kubectl get storageclass

# ---- gVisor 隔离运行时(沙箱强制) ----
.PHONY: gvisor-up
gvisor-up: runtime-kubeconfig-check ## 在自管 Kind 节点安装固定 gVisor 二进制并注册 containerd 运行时
	@set -euo pipefail; \
	nodes=$$($(runtime-file-kubectl) get nodes -o jsonpath='{.items[*].metadata.name}'); \
	needs_install=0; \
	for node in $$nodes; do \
		if ! docker exec $$node bash -c "printf '%s  /usr/local/bin/runsc\n%s  /usr/local/bin/containerd-shim-runsc-v1\n' '$(GVISOR_RUNSC_SHA512)' '$(GVISOR_SHIM_SHA512)' | sha512sum -c - >/dev/null && grep -q 'containerd.runtimes.runsc' /etc/containerd/config.toml"; then \
			needs_install=1; \
			break; \
		fi; \
	done; \
	if [ $$needs_install -eq 0 ]; then \
		echo "全部节点的 gVisor 二进制与 containerd 配置已匹配固定版本。"; \
	else \
		tmp=$$(mktemp -d); \
		trap 'rm -rf "$$tmp"' EXIT; \
		echo "下载并校验固定对象版本的 runsc 与 containerd shim..."; \
		curl -fsSL --retry 3 --retry-delay 2 --retry-all-errors --connect-timeout 20 --max-time 900 -o $$tmp/runsc '$(GVISOR_RUNSC_URL)'; \
		curl -fsSL --retry 3 --retry-delay 2 --retry-all-errors --connect-timeout 20 --max-time 900 -o $$tmp/containerd-shim-runsc-v1 '$(GVISOR_SHIM_URL)'; \
		printf '%s  runsc\n' '$(GVISOR_RUNSC_SHA512)' > $$tmp/runsc.sha512; \
		printf '%s  containerd-shim-runsc-v1\n' '$(GVISOR_SHIM_SHA512)' > $$tmp/containerd-shim-runsc-v1.sha512; \
		( cd $$tmp && sha512sum -c runsc.sha512 && sha512sum -c containerd-shim-runsc-v1.sha512 ) \
			|| { echo "runsc/shim 校验和不匹配,已中止安装。"; exit 1; }; \
		chmod +x $$tmp/runsc $$tmp/containerd-shim-runsc-v1; \
		for node in $$nodes; do \
			echo "==> 节点 $$node 安装 gVisor"; \
			docker cp $$tmp/runsc $$node:/usr/local/bin/runsc; \
			docker cp $$tmp/containerd-shim-runsc-v1 $$node:/usr/local/bin/containerd-shim-runsc-v1; \
			docker exec $$node bash -c 'set -e; chmod +x /usr/local/bin/runsc /usr/local/bin/containerd-shim-runsc-v1; grep -q "containerd.runtimes.runsc" /etc/containerd/config.toml || printf "\n        [plugins.\"io.containerd.grpc.v1.cri\".containerd.runtimes.runsc]\n          runtime_type = \"io.containerd.runsc.v1\"\n" >> /etc/containerd/config.toml; systemctl restart containerd'; \
		done; \
	fi; \
	$(runtime-file-kubectl) wait --for=condition=Ready nodes --all --timeout=180s; \
	$(runtime-file-kubectl) apply -k components/gvisor; \
	echo "gVisor 节点运行时安装完成,运行 make gvisor-check 验证。"

.PHONY: gvisor-check
gvisor-check: component-kubeconfig-check ## 校验 RuntimeClass 就绪并起一个 gVisor 测试 Pod 验证内核隔离
	$(with-component-kubeconfig) kubectl get runtimeclass gvisor
	$(with-component-kubeconfig) kubectl -n kube-system delete pod gvisor-check --ignore-not-found --wait=true
	@output=$$($(with-component-kubeconfig) kubectl -n kube-system run gvisor-check --rm -i --restart=Never --image=$(chain-tools-image) \
		--overrides='{"spec":{"runtimeClassName":"gvisor","imagePullSecrets":[{"name":"chaimir-harbor-pull"}]}}' -- dmesg) || { \
		status=$$?; printf '%s\n' "$$output" >&2; exit "$$status"; \
	}; \
	grep -E '^\[[[:space:]]*[0-9]+\.[0-9]+\][[:space:]]+Starting gVisor\.\.\.[[:space:]]*$$' <<< "$$output" || { \
		echo "未检测到 gVisor 内核启动标识,请确认节点已装 runsc" >&2; exit 1; \
	}; \
	echo "gVisor 隔离生效"

# ---- Sigstore policy-controller ----
.PHONY: policy-controller-up
policy-controller-up: supply-chain-image-input-check component-kubeconfig-check supply-chain-tools-pull ## 安装 Sigstore policy-controller CRD/controller 并注入 Cosign 公钥
	@set -euo pipefail; \
		export $(with-component-kubeconfig); \
		key_dir="$$($(call metadata-command,(Read-ChaimirEnvFile -Path '$(SUPPLY_CHAIN_CONFIG)' -RequiredKeys 'SUPPLY_CHAIN_COSIGN_KEY_HOST_DIR')['SUPPLY_CHAIN_COSIGN_KEY_HOST_DIR']))"; \
		public_key="$${key_dir%$$'\r'}/cosign.pub"; \
		test -s "$$public_key" || { echo "缺少 $$public_key。请先用供应链流程生成 Cosign 公私钥,私钥不得提交。"; exit 1; }; \
		test -s "$(TLS_DIR)/tls.crt" || { echo "缺少 Harbor CA $(TLS_DIR)/tls.crt。请先完成 Cilium 引导或恢复。"; exit 1; }; \
		key_manifest=$$(kubectl -n cosign-system create secret generic cosign-public-key --from-file="cosign.pub=$$public_key" --dry-run=client -o yaml); \
		ca_manifest=$$(kubectl -n cosign-system create configmap chaimir-registry-ca --from-file=ca-bundle.crt=$(TLS_DIR)/tls.crt --dry-run=client -o yaml); \
		test -n "$$key_manifest" && test -n "$$ca_manifest" || { echo '准入信任对象渲染为空' >&2; exit 1; }; \
		namespace=$$(kubectl get namespace cosign-system --ignore-not-found=true -o name); \
		if [ -z "$$namespace" ]; then kubectl create namespace cosign-system; fi; \
		printf '%s\n---\n%s\n' "$$key_manifest" "$$ca_manifest" | kubectl apply -f -
	# webhook 控制器会维护 CA 与 namespaceSelector;Helm 4 必须使用客户端三方补丁,避免 SSA 字段所有权冲突。
	# 平台仅用配置公钥验签,通过官方参数去除公共 keyless TUF 启动依赖。
	$(call helm-install,$(component-kubeconfig)) --entrypoint sh helm -lc 'set -u; \
		for attempt in 1 2 3; do \
			if helm repo add sigstore https://sigstore.github.io/helm-charts --force-update \
				&& helm repo update \
				&& helm upgrade --install policy-controller sigstore/policy-controller --version "$(POLICY_CONTROLLER_VERSION)" --namespace cosign-system --create-namespace --server-side=false --rollback-on-failure --timeout 10m --set webhook.extraArgs.disable-tuf=true --set webhook.registryCaBundle.name=chaimir-registry-ca --set webhook.registryCaBundle.key=ca-bundle.crt --set cosign.webhookTimeoutSeconds.mutating=$(POLICY_CONTROLLER_WEBHOOK_TIMEOUT_SECONDS) --set cosign.webhookTimeoutSeconds.validating=$(POLICY_CONTROLLER_WEBHOOK_TIMEOUT_SECONDS) --set webhook.webhookTimeoutSeconds.defaulting=$(POLICY_CONTROLLER_WEBHOOK_TIMEOUT_SECONDS) --set webhook.webhookTimeoutSeconds.validating=$(POLICY_CONTROLLER_WEBHOOK_TIMEOUT_SECONDS) --set webhook.replicaCount=$(POLICY_CONTROLLER_WEBHOOK_REPLICAS) --set-string webhook.resources.requests.cpu=$(POLICY_CONTROLLER_WEBHOOK_CPU_REQUEST) --set-string webhook.resources.limits.cpu=$(POLICY_CONTROLLER_WEBHOOK_CPU_LIMIT) --set webhook.failurePolicy=Fail --wait; then \
				exit 0; \
			fi; \
			if [ $$attempt -eq 3 ]; then echo "固定 policy-controller Chart 安装失败,已完成 3 次尝试。"; exit 1; fi; \
			echo "固定 policy-controller Chart 拉取或安装失败,5 秒后进行第 $$((attempt + 1)) 次尝试..."; \
			sleep 5; \
		done'
	$(with-component-kubeconfig) kubectl wait --for=condition=Established crd/clusterimagepolicies.policy.sigstore.dev --timeout=120s
	$(with-component-kubeconfig) bash -eu -c 'context=$$(kubectl config current-context); exec bash scripts/check-image-policy.sh "$$context" apply base/admission/image-signature-policy.yaml'

.PHONY: policy-controller-webhook-check
policy-controller-webhook-check: ## 等待控制器滚动、自动证书轮换及策略创建/更新准入可用
	bash scripts/check-image-policy.sh "$$(kubectl config current-context)" webhook base/admission/image-signature-policy.yaml

.PHONY: policy-controller-check
policy-controller-check: ## 在修改应用资源前确认公钥签名准入控制器与策略均已就绪
	bash scripts/check-image-policy.sh "$$(kubectl config current-context)" check base/admission/image-signature-policy.yaml

.PHONY: supply-chain-secret-check
supply-chain-secret-check: ## 校验供应链专用密钥文件存在,不注入应用 Pod
	@if [ ! -f $(SUPPLY_CHAIN_SECRET_FILE) ]; then \
		echo "缺少 $(SUPPLY_CHAIN_SECRET_FILE)。请复制 $(SUPPLY_CHAIN_SECRET_EXAMPLE) 为 $(SUPPLY_CHAIN_SECRET_FILE),按模板填入真实值。"; \
		exit 1; \
	else echo "$(SUPPLY_CHAIN_SECRET_FILE) 已存在"; fi

# ---- 统一发布事务 ----
.PHONY: release-acceptance
release-acceptance: runtime-kubeconfig-check ## 分阶段发布 acceptance;失败初始化不得更新应用工作负载
	$(with-runtime-kubeconfig) bash scripts/release.sh $(acceptance-overlay)

.PHONY: release-acceptance-seed
release-acceptance-seed: runtime-kubeconfig-check ## 首次引导完整 acceptance 与业务夹具
	$(with-runtime-kubeconfig) bash scripts/release.sh $(acceptance-overlay) --seed-acceptance

.PHONY: tls
tls: ## 校验现有 HTTPS 证书并补写固定验收集群的 TLS Secret
	powershell -NoProfile -ExecutionPolicy Bypass -File $(CILIUM_CLUSTER_SCRIPT) -Action RuntimeTls

.PHONY: generated-config-gc
generated-config-gc: runtime-kubeconfig-check ## 按本地工作负载引用清理未使用的生成 ConfigMap
	$(with-runtime-kubeconfig) powershell -NoProfile -ExecutionPolicy Bypass -File scripts/generated-config-gc.ps1 -Context $(runtime-context)

# ---- 镜像供应链工具与 Harbor(可选,本地/私有化私有仓)----
.PHONY: supply-chain-image-input-check
supply-chain-image-input-check: ## 校验并解析容器化供应链工具的不可变摘要锁
	$(eval override compose-tool-env := $(or $(call read-metadata,(Read-ChaimirComposeToolLocks -RepoRoot ..).GetEnumerator() | Sort-Object Key | ForEach-Object { '{0}={1}' -f \$$_.Key$(comma)\$$_.Value }),$(error invalid supply-chain tool locks)))

.PHONY: supply-chain-tools-pull
supply-chain-tools-pull: supply-chain-image-input-check ## 拉取容器化 Trivy/Cosign/Helm 工具镜像
	@set -e; \
	for attempt in 1 2 3; do \
		$(SUPPLY_CHAIN_COMPOSE) pull --policy missing trivy cosign helm && exit 0; \
		if [ $$attempt -eq 3 ]; then echo "固定摘要工具镜像拉取失败,已完成 3 次尝试。"; exit 1; fi; \
		echo "工具镜像拉取失败,5 秒后进行第 $$((attempt + 1)) 次尝试..."; \
		sleep 5; \
	done

.PHONY: supply-chain-tools-check
supply-chain-tools-check: supply-chain-image-input-check ## 通过 Docker 容器检查 Trivy/Cosign/Helm 可执行
	$(SUPPLY_CHAIN_COMPOSE) run --rm trivy --version
	$(SUPPLY_CHAIN_COMPOSE) run --rm cosign version
	$(SUPPLY_CHAIN_COMPOSE) run --rm helm version

.PHONY: harbor-up
.NOTPARALLEL: harbor-up
harbor-up: supply-chain-image-input-check supply-chain-secret-check ## 验证已签名 bootstrap bundle 后经容器化 Helm 安装固定 Harbor chart
	powershell -NoProfile -ExecutionPolicy Bypass -File scripts/ensure-harbor-database-password.ps1 -SecretPath "$(SUPPLY_CHAIN_SECRET_FILE)"
	@test -n "$$(sed -n 's/^HARBOR_ADMIN_PASSWORD=//p' $(SUPPLY_CHAIN_SECRET_FILE))" || { echo "请先在 $(SUPPLY_CHAIN_SECRET_FILE) 填写 HARBOR_ADMIN_PASSWORD"; exit 1; }
	@test -n "$$(sed -n 's/^HARBOR_DATABASE_PASSWORD=//p' $(SUPPLY_CHAIN_SECRET_FILE))" || { echo "请先在 $(SUPPLY_CHAIN_SECRET_FILE) 填写 HARBOR_DATABASE_PASSWORD"; exit 1; }
	@set -eu; \
		external_url=$$(sed -n 's/^SUPPLY_CHAIN_HARBOR_EXTERNAL_URL=//p' "$(SUPPLY_CHAIN_CONFIG)"); \
		: "$${external_url:?SUPPLY_CHAIN_HARBOR_EXTERNAL_URL is required}"; \
		repo=$$(cd .. && pwd -P); \
		base="$$repo/.tmp/harbor-bootstrap"; mkdir -p -- "$$base"; \
		test "$$(cd "$$base" && pwd -P)" = "$$base"; \
		work=$$(mktemp -d "$$base/helm.XXXXXXXX"); \
		[[ "$${work%/*}" = "$$base" && "$${work##*/}" =~ ^helm\.[a-zA-Z0-9]{8}$$ ]]; \
		trap 'rm -rf -- "$$work"' EXIT; \
		mkdir -- "$$work/chart"; \
		host_work="$$work"; if command -v cygpath >/dev/null; then host_work=$$(cygpath -am "$$work"); fi; \
		kubeconfig="$$host_work/harbor.kubeconfig"; \
		powershell -NoProfile -ExecutionPolicy Bypass -File $(CILIUM_CLUSTER_SCRIPT) -Action HarborTls -HarborKubeconfigPath "$$kubeconfig"; \
		powershell -NoProfile -ExecutionPolicy Bypass -File scripts/initialize-harbor-bootstrap.ps1 -RepoRoot "$$repo" -ConfigPath "$(SUPPLY_CHAIN_CONFIG)" -KubeconfigPath "$$kubeconfig" -OutputDirectory "$$host_work/chart"; \
		SUPPLY_CHAIN_HARBOR_EXTERNAL_URL="$$external_url" \
		HARBOR_ADMIN_PASSWORD="$$(sed -n 's/^HARBOR_ADMIN_PASSWORD=//p' $(SUPPLY_CHAIN_SECRET_FILE))" \
		HARBOR_DATABASE_PASSWORD="$$(sed -n 's/^HARBOR_DATABASE_PASSWORD=//p' $(SUPPLY_CHAIN_SECRET_FILE))" \
		MSYS2_ARG_CONV_EXCL='*' \
		$(call helm-install,$$kubeconfig) --env HARBOR_ADMIN_PASSWORD --env HARBOR_DATABASE_PASSWORD --volume "$$host_work/chart:/bootstrap:ro" \
			--env SUPPLY_CHAIN_HARBOR_EXTERNAL_URL --entrypoint sh helm -lc 'set -eu; \
			helm upgrade --install --server-side=true --force-conflicts harbor /bootstrap/harbor \
				--namespace harbor -f /workspace/deploy/charts/harbor/values.yaml \
				-f /bootstrap/bootstrap-images.values.yaml --set-string externalURL="$$SUPPLY_CHAIN_HARBOR_EXTERNAL_URL" \
				--set-string harborAdminPassword="$$HARBOR_ADMIN_PASSWORD" --set-string database.internal.password="$$HARBOR_DATABASE_PASSWORD"'

.PHONY: harbor-projects-ensure
harbor-projects-ensure: supply-chain-secret-check ## 按镜像分类创建 Harbor project 和供应链 robot
	@test -n "$$(sed -n 's/^SUPPLY_CHAIN_HARBOR_EXTERNAL_URL=//p' $(SUPPLY_CHAIN_CONFIG))" || { echo "请先在 $(SUPPLY_CHAIN_CONFIG) 填写 SUPPLY_CHAIN_HARBOR_EXTERNAL_URL"; exit 1; }
	powershell -NoProfile -ExecutionPolicy Bypass -File scripts/harbor-projects-ensure.ps1 -ConfigPath "$(SUPPLY_CHAIN_CONFIG)" -SecretPath "$(SUPPLY_CHAIN_SECRET_FILE)"

.PHONY: image-attestations-generate
image-attestations-generate: supply-chain-secret-check ## 私有化全量重证正式锁并回写 deploy 与 backend env 的沙箱准入证明
	$(metadata-shell) -NoProfile -ExecutionPolicy Bypass -File scripts/image-attestations-generate.ps1 -ConfigPath "$(SUPPLY_CHAIN_CONFIG)" -SecretPath "$(SUPPLY_CHAIN_SECRET_FILE)" -RefreshEnv -GenerateKeyIfMissing

# ---- 校验(无需集群)----
.PHONY: render validate
render: ## 渲染 overlay(检查 kustomize 构建)
validate: ## 用 kubeconform 校验渲染产物(需安装 kubeconform)
render validate:
	@set -eo pipefail; \
	for env in acceptance staging prod-saas prod-school; do \
		echo "=== $@ overlays/$$env ==="; \
		rendered="$$(kubectl kustomize "overlays/$$env")"; \
		if [[ "$@" == validate ]]; then \
			printf '%s\n' "$$rendered" | kubeconform -strict -ignore-missing-schemas -summary; \
		else \
			echo "OK"; \
		fi; \
	done

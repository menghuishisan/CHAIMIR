# Chaimir 部署(deploy/)

Chaimir 区块链「教学·实验·竞赛」平台的部署清单。双形态:SaaS 公网多租户 + 学校私有化。
编排用 **Kustomize**(base + overlays),依据 `docs/总-部署架构设计.md` 与 `docs/总-镜像与容器设计.md`。

> 更新：2026-12-01。应用镜像由正式供应链晋升到 `images/image-digests.lock`，同步至 `base/` 或资源所属 component；overlay 继承引用。缺少已验证 digest 时阻断部署。

## 目录结构

```
deploy/
├── Makefile                 本地一键拉起/销毁/校验
├── image-supply-chain.compose.yaml
│                            容器化 Trivy/Cosign/Helm 工具入口
├── config/                  「唯一」环境变量源(单一来源)
│   ├── chaimir.env          全平台非密配置(每项带注释)
│   ├── secret.env.example   受控密钥源输入模板(不直接注入应用 Pod)
│   ├── supply-chain.secret.env.example
│   │                       供应链工具专用密钥模板(不注入应用 Pod)
│   ├── external-secret/      SaaS ExternalSecret 统一模板(overlay 只覆盖环境差异)
│   └── kustomization.yaml   config component:生成两命名空间 ConfigMap
├── base/                    通用资源(命名空间/RBAC/应用/入口/策略/定时任务)
│   ├── namespaces/          chaimir-system / chaimir-data / monitoring + PodSecurity
│   ├── rbac/                后端 SA + 最小 ClusterRole(动态运行命名空间管理)
│   ├── backend/             后端单体 Deployment + Service
│   ├── frontend/            前端 Nginx Deployment + Service
│   ├── migrate/             迁移 + RLS 初始化 + seed Job
│   ├── ingress/             Ingress(/ 前端、/api 后端与统一实时通道)
│   ├── networkpolicy/       静态命名空间 deny-all + 精确放行;动态沙箱 deny-all 模板
│   └── cronjobs/            每日备份;业务生命周期清理由各模块后台任务负责
├── clusters/cilium-kind/    无默认 CNI Kind 配置、生产同版 Cilium values 与验收入口
├── components/middleware/   PostgreSQL/Redis/NATS/S3 对象存储 单实例(overlay 按需 include)
├── overlays/
│   ├── acceptance/          生产安全基线 + 单实例测试数据组件 + Harbor digest 镜像
│   ├── staging/             SaaS 形态,中间件外接,main 自动部署
│   ├── prod-saas/           多副本 + HPA,中间件外接,真实证书/KMS
│   └── prod-school/         k3s,单实例中间件,关平台层(私有化单校)
├── charts/                  第三方 Helm values(当前 Harbor)
└── ci/                      可复用 composite action + Trivy 配置与摘要锁
```

## Kustomize 与 Helm 边界

Chaimir 平台自身的 Kubernetes 资源统一维护在 `base/` + `overlays/` + `components/`。
不维护平台 Helm chart,避免同一批 Deployment/Service/RBAC/NetworkPolicy 同时存在 Kustomize
与 Helm 两套模板。

`deploy/charts/` 保存第三方 Kubernetes 组件的固定官方 chart 配置、必要补丁和安装说明；该目录不得放 Chaimir 平台自身模板。

ingress-nginx 通过 `make ingress-up` 安装。环境准备、Chart 与镜像绑定见[部署规范](../docs/总-部署架构设计.md#cilium-统一部署与验收基线)；组件配置见 [Namespace](charts/ingress-nginx/namespace.yaml) 和 [Chart values](charts/ingress-nginx/values.yaml)。

`chaimir-migrate` 是正式数据库初始化模板名，不是固定的集群 Job 名。发布输出本次 Job 的实际名字，可用于排查失败。

## 环境变量(单一来源)

全平台非密配置只在 **`config/chaimir.env`** 一处定义(每个变量带注释)。它经 `config/` 这个
Kustomize component 同时生成两个命名空间的 ConfigMap:

- `chaimir-config`(chaimir-system)— 后端/migrate `envFrom` 注入。
- `chaimir-data-config`(chaimir-data)— 中间件 Pod 引用(同源同值,无重复定义)。

各 overlay 仅用 `behavior: merge` 覆盖差异键(如 `DEPLOY_MODE`、`SCHOOL_TENANT_ID`、
中间件外接端点),不重写整份配置。

`backend/.env` 与 `config/secret.env` 都是被 Git 忽略的私有文件,不得提交。Kubernetes 运行中的后端不直接读取这些工作区文件:非密配置只由 `config/chaimir.env` 生成 ConfigMap,密钥统一由 External Secrets Operator 从受控 SecretStore 同步。`config/secret.env` 是私有化和验收密钥源的受控运维输入,也供浏览器验收读取账号凭据;它只更新 `chaimir-secrets/chaimir` 源 Secret,不会直接生成或注入应用 Secret。前端构建不读取客户端环境配置，同一产物用于各部署形态。前端部署形态和工具 origin 由初始化容器从同一个 `chaimir-config` 生成 `/runtime-config.js`,不再维护 overlay 专用配置文件。

**密钥**统一走 ExternalSecret + SecretStore/KMS。`secret.env.example` 仅列出受控验收账号需要的键名,实际部署值必须先写入环境对应的密钥提供方:

Cilium 引导在 `config/chaimir-tls/` 维护本地自签证书，并同步验收 TLS Secret。只有需要单独补写 Secret 时才执行 `make tls`；它校验证书后写入固定的 `kind-chaimir-cilium`，不依赖当前 context，不生成新证书。证书缺失或不可用时请执行 `make dev-up`（首次引导）或 `make dev-start`（恢复已有集群）。证书和私钥均不纳入 Git，生成和同步条件见[部署发布契约](../docs/总-部署架构设计.md#六cicd)。浏览器入口统一使用 `https://www.chaimir.io`，需将域名解析到 `127.0.0.1` 并信任 `config/chaimir-tls/tls.crt`；Cookie 不提供 HTTP 降级。

prod-school 交付前，学校运维须按所用 overlay 的 Ingress 声明预创建 TLS Secret。发布校验见[部署架构](../docs/总-部署架构设计.md#六cicd)。

- 所有 overlay 都引用 `config/external-secret/` 统一模板,由 External Secrets Operator 同步出 `chaimir-secret`。
- 包含内置中间件的部署形态同时引用 `config/external-secret-middleware/`,同步 `chaimir-data-secret` 和 `postgres-tls`。
  各目标命名空间的 `SecretStore` 由运维以 Kubernetes Secret/KMS/Vault 管理方式创建,仓库不硬编码第三方端点或凭据。

私有化和验收使用同一 Kubernetes Provider 契约。运维在被忽略的 `config/secret.env` 填写全部真实值，并准备 PostgreSQL 受信任证书和私钥。本地首次引导由 `make dev-up` 安装固定版本 Operator 并同步密钥。学校私有化则在校方 kubeconfig 上执行：

```bash
export KUBECONFIG=/path/to/school.kubeconfig
make external-secrets-up component-kubeconfig="$KUBECONFIG"
make secret-source-up
```

如需安装签名准入，也为 `policy-controller-up` 显式传入同一个 `component-kubeconfig`，并使用同一 `KUBECONFIG` 执行正式发布。集群选择规则见[部署发布契约](../docs/总-部署架构设计.md#六cicd)。

`secret-source-up` 由 `configure-secret-source.ps1` 校验必填键、拒绝模板占位值，在同一已固定的 kubectl context 内更新唯一源 Secret、应用正式 SecretStore 与 ExternalSecret 映射并主动触发同步。只有各 ExternalSecret 就绪、所拥有的目标 Secret 类型与完整字段匹配本次输入，且源内容未被并发修改时才成功；等待有超时，错误不输出密钥或其编码值。目标字段从正式映射推导，不手工维护第二份字段清单。后续轮换仍修改同一受控输入并再次执行 `make secret-source-up`,不得手工修改 `chaimir-system/chaimir-secret` 或 `chaimir-data/chaimir-data-secret`。

SaaS 生产的 `chaimir-staging-secret-store`、`chaimir-prod-secret-store` 由基础设施团队连接 KMS/Vault;每个环境的密钥后端保存一个名为 `chaimir` 的结构化对象,对象字段与 `config/secret.env.example` 的键一致。应用、前端构建和部署清单均不保存这些真实值。

正式发布统一经 `scripts/release.sh`，通过共享签名策略门禁、等待本次密钥映射协调及目标可消费后再启动后续阶段；详细完成条件、支持配置与独占窗口见[部署发布契约](../docs/总-部署架构设计.md#六cicd)。

## 统一部署与验收环境

验收由 `make dev-up` 首次引导、`make dev-refresh` 更新。私有化完成集群前置配置后，在仓库根目录执行 `bash deploy/scripts/release.sh deploy/overlays/prod-school --school-profile /path/to/school.json`。站点 JSON 示例为 `{"tenantId":37,"appHost":"learn.school.example","toolHost":"tools.school.example"}`。使用 `bash deploy/scripts/render-school.sh /path/to/school.json` 离线预览同一份清单。学校渲染需要 Python 3 和可写的 overlays 临时目录。发布入口需要 Bash、GNU Coreutils、`kubectl`（内置 Kustomize）、`jq`、OpenSSL 和 PowerShell；使用当前 kubeconfig 的目标 context，并在写入前校验本次渲染的 PostgreSQL 连接预算与全部容器镜像。不要直接 apply 整套 overlay。

校内已具备 Kubernetes、签名准入控制器、External Secrets、网络、存储和 Harbor 时，可以使用应用发行包安装。首次建仓另随附已签名的 [Harbor 引导材料](charts/harbor/README.md)。安装工具 `scripts/school-bundle.py` 与发行验证公钥通过受信渠道提供给学校，镜像验签公钥与校内准入策略一致。打包和导入工具需要 Python 3.12+、PyYAML、kubectl、PowerShell、OpenSSL 和支持 `save`、`load`、`--local-image` 的 Cosign。发行签名使用 OpenSSL 支持的 RSA 或 EC 私钥。

```bash
python deploy/scripts/school-bundle.py pack --version 1.0.0 --output school-release --signing-key /secure/release.key --image-key /trusted/cosign.pub
python school-bundle.py import --bundle school-release --output installed-platform --release-key /trusted/release.pub --image-key /trusted/cosign.pub
cd installed-platform
bash deploy/scripts/release.sh deploy/overlays/prod-school --school-profile /school/site.json
```

`school-release` 包含 `platform.tar` 和独立签名 `platform.sig`。版本记录在已签名的 `release.json`。导入先验证整包、正式镜像锁、全部 OCI 层和逐镜像签名及 CycloneDX 证明，再写入当前校内 DNS 指向的 Harbor。网络中断时保留已上传的不可变内容，修复连接后以同一份包重新导入。导入完成才创建安装目录。每个版本使用独立目录，数据备份由校内存储负责。

本地生命周期在 Cilium 引导或恢复后按[部署发布契约](../docs/总-部署架构设计.md#六cicd)固定运行集群。直接发布不使用本地 Make 入口的默认目标。

本地 Cilium 引导需要 `docker`、`kubectl`（内置 Kustomize）、`jq` 和 Windows PowerShell；可选 `kubeconform`（校验）。`dev-up` 和 `dev-refresh` 还需要 PATH 中的 Python 3，在所用虚拟环境中执行 `python -m pip install -r requirements-render.txt` 安装离线预检依赖。Trivy、Cosign、Helm 不要求安装到宿主机，统一通过 `image-supply-chain.compose.yaml` 的容器化工具入口运行。项目脚本按 [`cilium-cluster.ps1`](scripts/cilium-cluster.ps1) 的声明下载固定 Kind 到被忽略的 `.tmp/tools`，校验官方 SHA256 后执行；不使用宿主机上的未知 Kind 版本。

Sigstore policy-controller 的 webhook 控制器会在运行期维护 CA 与 `namespaceSelector` 排除条件。容器化 Helm 4 安装该 chart 时固定使用客户端三方补丁模式,避免 Server-Side Apply 与控制器对同一 webhook 字段争夺所有权;这不改变 chart 声明的 `policy.sigstore.dev/include=true`、`failurePolicy=Fail` 或超时配置。canonical Harbor 使用受控 CA 时,部署入口把同一 CA 写入 `cosign-system/chaimir-registry-ca` ConfigMap,并通过 chart 原生 `webhook.registryCaBundle` 只读挂载;不得使用跳过 TLS 校验参数。

平台签名只使用 `cosign-system/cosign-public-key` 中的平台 Cosign 公钥,不依赖公共 keyless 身份或透明日志。固定官方 Chart 通过 `webhook.extraArgs.disable-tuf=true` 设置控制器的原生 `disable-tuf` 参数,使启动无需下载公共 TUF 元数据;Harbor CA 和全部公钥验签继续生效。`policy-controller-webhook-check` 等待控制器滚动完成并有界执行正式策略的服务端 dry-run,确认 TLS、资源转换与创建/更新准入可用后才应用策略,防止 Pod 已就绪而自动证书轮换尚未完成。首次安装、`dev-start` 与 `dev-refresh` 共用 `policy-controller-check`,复用上述检查并确认 `ClusterImagePolicy` 就绪后才继续应用工作负载;失败时不删除迁移 Job。

节点重启改变地址时,组件等待流程先按当前 Node 地址修复派生 CiliumEndpoint,再等待 Cilium 组件与节点就绪。签名控制器的旧端点会使受保护 Pod 状态更新超时并阻塞 kubelet 状态队列,因此不能把端点修复安排在组件等待之后。完整安装与日常恢复复用这一顺序。

签名准入启用后,部署入口先应用静态 namespace,再把唯一 Harbor robot `dockerconfigjson` 以固定名称 `chaimir-harbor-pull` 同步到 `chaimir-system`、`chaimir-data` 与 `chaimir-prepull`,最后才提交受保护工作负载。policy-controller 的 `signaturePullSecrets` 从工作负载所在 namespace 读取该 Secret;不得把凭据同步放到工作负载创建之后。`chaimir-prepull` 中的目标凭据由部署生成时同时写入 `app=chaimir`、`module=sandbox`、`chaimir.io/managed-by=chaimir-backend`、`chaimir.io/purpose=image-pull`，与后端轮换使用同一归属契约；缺少归属的同名 Secret 不由后端接管。

所有运行位置执行同一套生产 Cilium 安全基线。`kind-chaimir-cilium` 从无默认 CNI 状态创建并运行完整平台、数据中间件、gVisor 和动态沙箱；`docker-desktop` 在本地流程中只承载外部 Harbor 和 HTTPS 入口，依赖集群边界见[部署架构](../docs/总-部署架构设计.md#cilium-统一部署与验收基线)。工作区直跑后端或前端不作为平台启动方式。若 Kind 节点继承的宿主代理指向回环地址,集群引导只在节点 containerd 服务层把代理主机改写为 `host.docker.internal`,避免把节点自身误当成宿主;同时由 CoreDNS 将 canonical Harbor 域名解析到同一宿主网关并通过临时 Pod 实测。Kubernetes 业务清单、镜像 digest 和安全策略不因此改变。

短信验证码仍走后端唯一的 HTTP 网关发送链路。`acceptance` 的 `APP_ENV=test` 只用于开启受控验收 seed 与集群内短信夹具这两类测试边界,不改变 Cilium、gVisor、TLS、镜像签名、NetworkPolicy 或应用资源等生产安全基线。短信夹具把 `SMS_HTTP_ENDPOINT_SCOPE` 设为 `cluster`,并限制到 `10.96.0.0/12` Service CIDR;正式交付使用 `APP_ENV=prod` 与 `public` 外部网关。该夹具由 `scripts/e2e/start-sms-gateway.ps1` 临时创建并按标签清理,不是项目运行时镜像,也不改变业务发送流程。

检查运行集群与外部 Harbor:

```bash
kubectl --context docker-desktop -n harbor get pods
kubectl --kubeconfig config/supply-chain.kubeconfig --context kind-chaimir-cilium get nodes
```

完整启动使用唯一入口:

```bash
cd deploy
make dev-up
```

该目标会验证外部 Harbor、创建或校验无默认 CNI 的 `kind-chaimir-cilium`、安装正式 digest 的 Cilium 并通过 NetworkPolicy 数据面测试,再安装 gVisor 并实际运行隔离 Pod 验证用户态内核、安装 ingress、metrics-server、policy-controller,部署完整 overlay 并运行迁移任务。启动完成后将 `www.chaimir.io` 解析到 `127.0.0.1`,信任 `config/chaimir-tls/tls.crt`,通过 `https://www.chaimir.io` 访问。验收 seed 只由明确的 seed Job 生成,不会进入 SaaS/学校交付 overlay;CNI、证书、签名、隔离运行时、日志级别和网络策略全部执行生产标准。

`make dev-up` 是完整环境的唯一首次入口，不接受 Kindnet 作为运行目标。`make dev-start` 恢复现有 Kind 节点、动态地址、Cilium、gVisor 节点 handler/RuntimeClass 与 HTTPS 入口；它不重新安装 Cilium、不运行全量网络数据面验收，每次用真实工作区 Pod 复验各节点 gVisor 内核、不重写验收数据。恢复前执行 `runtime-kubeconfig-check`，确认显式 kubeconfig 的 context 为 `kind-chaimir-cilium`；缺失、损坏、目标不符或 API 未就绪均停止，不回退宿主默认 context 或 Docker Desktop。首次 `dev-up` 与每次恢复调用相同 gVisor 收敛入口；只有完整交付包、实际 handler、PID 预算与逐节点内核探针通过核验的节点才具有 `chaimir.io/runtime-gvisor=true` 标签，RuntimeClass 通过 nodeSelector 限定沙箱调度。显式 `gvisor-up` 复用同一入口修复，`gvisor-check` 用真实 Pod 验证隔离。`make dev-refresh` 只在镜像、配置或数据库源码变化后恢复现有集群并重新应用唯一 overlay，等待迁移、角色授权及平台内置目录初始化；不重装 Cilium、不重跑验收业务 seed。`make dev-stop` 通过 Docker pause 暂停项目 Kind 节点的 CPU 执行并保留内存、volume、数据库进程与节点镜像缓存。首次 `dev-up` 等待应用滚动后运行验收业务 seed；运行时和判题器自检通过后才写入夹具，刷新保留现有业务数据。所有环境只使用 `make metrics-up`；节点服务证书只批准身份、主体和 SAN 均匹配的 kubelet CSR，不提供 `--kubelet-insecure-tls`。

Windows验收宿主在用户级`.wslconfig`的`[wsl2]`固定`localhostForwarding=false`,由Docker Desktop唯一发布80/443,消除重启后WSL回环转发与Docker正式监听重复。该设置影响用户全部WSL2发行版,本机不再依赖直接WSL服务的自动回环映射,不保留替代转发。修改后完整停止Desktop/WSL并由原监护恢复,使用`Get-NetTCPConnection -State Listen -LocalPort 80,443`确认唯一Docker监听,再沿原域名和原解析验证正常TLS/HTTPS与两层Ingress。诊断地址不作为正式入口,启动脚本不自动终止全局WSL进程；业务功能仍由正式页面回归验证。

Docker Desktop 重启不会删除 Kind 节点 `/var` Docker volume 或 Harbor PVC,因此同一 digest 的 Harbor 数据和节点 containerd 缓存会保留。集群入口把项目 Kind 节点的 Docker restart policy 固定为 `unless-stopped`,并会主动启动仍存在但已停止的节点;若节点容器地址在重启后变化,入口按 Pod 的 `spec.nodeName` 关联当前 Node 的唯一 `InternalIP`,只删除节点归属失效的派生 `CiliumEndpoint`,等待当前 Agent 以新地址重新发布,不重建业务 Pod 或清空镜像缓存。Pod 的 `status.hostIP` 可能滞留旧地址,端点识别与恢复等待均不以它作为地址权威。恢复验收从当前 `CiliumNode` 读取全部主机地址与健康端点地址,由每个 Kind 节点主动探测完整地址矩阵,不等待仍可能保留重启前结果的 Cilium 后台健康缓存。Docker 恢复后执行 `make dev-start` 即可恢复网站;只有镜像、配置或数据库源码变化时才执行 `make dev-refresh`。刷新后的配置回收范围见[部署规范](../docs/总-部署架构设计.md#七资源回收)。不得执行 `make cilium-cluster-down`、删除 Harbor PVC、删除 Kind 节点 volume 或带 volume 的全局 Docker prune,否则相应集群数据或镜像缓存会被明确删除并需要重新拉取。

Windows 自动恢复、资源配置、节点探测与运行时恢复边界统一见[部署规范](../docs/总-部署架构设计.md#cilium-统一部署与验收基线)。安装入口为 `make docker-runtime-watcher-install`；`dev-stop` 暂停监护后停止节点，`dev-start` 恢复监护。维护时使用 watcher 的 Suspend/Resume，避免维护操作触发自动启动。

上述目标都是前台一次性运维命令,完成后会返回 PowerShell 提示符,网站继续由 Docker/Kubernetes 托管,不需要保持终端命令运行。执行中可用 `Ctrl+C` 停止等待;已经提交给 Kubernetes 的幂等变更不会自动回滚,重新执行同一目标即可继续收敛。需要停止网站时使用 `make dev-stop`,不要用全局 Docker 清理命令。

M2 按已编译组合快照的完整镜像闭包预拉取并执行声明自检，包括显式选择和依赖展开的组件。范围不包含目录中的全部镜像，也不按运行时或生态标签加入默认工具。成功 DaemonSet 常驻以供新节点补拉；精确准入与失效规则见[沙箱架构](../docs/02-沙箱引擎/07-架构设计.md#211-镜像预拉取闭环)。

集群级入口:

```bash
make cilium-cluster-up       # 创建/修复无默认 CNI 集群并安装生产同版 Cilium
make cilium-cluster-start    # 恢复现有集群、动态网络地址和外部 HTTPS 入口
make cilium-cluster-check    # 校验 Cilium 状态与真实 NetworkPolicy 阻断/放行
make cilium-cluster-stop     # 暂停项目 Kind 节点并保留进程、数据与镜像缓存
make cilium-cluster-down     # 仅用于显式销毁，见部署规范中的数据边界
```

禁止在 `docker-desktop` 内删除 Kindnet 后直接安装 Cilium,也禁止 CNI chaining。Cilium Chart 固定为 `1.20.1@sha256:906ce40d35daad838d12add8a5ba7033e767767f51799a93c7eace2cec9cdc05`,agent/operator/Envoy 必须引用 `images/image-digests.lock` 的正式 Harbor digest,策略模式固定为 `always`。

M2 快照能力分为两层:通用 `VolumeSnapshot` CRD/snapshot-controller 与具体 CSI 存储驱动。
本仓库提供 `make snapshot-up` 安装 CSI snapshotter 集群组件，直接使用正式锁中的控制器镜像摘要，
前置条件见[部署架构设计](../docs/总-部署架构设计.md)。安装后提供 `make snapshot-check`
检查 CRD、`VolumeSnapshotClass` 与 `StorageClass` 是否存在。真正能创建快照还必须由集群安装
支持快照的 CSI 驱动,并在 `SANDBOX_STORAGE_CLASS_NAME`、`SANDBOX_VOLUME_SNAPSHOT_CLASS_NAME`
中填写真实类名。`rancher.io/local-path`、普通 Docker volume 或演示用 hostpath CSI 不作为生产
快照方案。

将 `www.chaimir.io` 指向 `127.0.0.1`(hosts)后,前端经 `https://www.chaimir.io` 访问,并信任 `config/chaimir-tls/tls.crt`。首次环境使用 `dev-up`;Docker 重启或此前执行过 `dev-stop` 时使用 `dev-start`;只有镜像、配置或数据库源码变化后才使用 `dev-refresh`。三个入口共用同一 Cilium 集群、生产安全基线和 acceptance overlay,不存在本地 CNI 或应用清单分叉。

镜像必须由统一供应链直接推送 Harbor、按 digest 回拉并通过门禁，再晋升到权威锁及资源所属的 base/component；ImagePull 失败须定位并修正，不作为可交付状态。

### 本地代码变更的选择性镜像刷新

测试阶段仍使用 Kubernetes + HTTPS,不在宿主机直跑 Go 或 pnpm。为缩短单次修改后的刷新时间,只对实际受影响的服务执行构建、按 digest 回拉和供应链证明:

- `frontend/**` 或 `images/service/frontend/**` 只更新 `service/frontend`。
- `backend/**` 会同时更新 `service/backend`、`service/migrate`、`service/cron`,因为三个 Dockerfile 都复制后端源码。
- 只改 `images/service/backend/**`、`images/service/migrate/**` 或 `images/service/cron/**` 时,只更新对应服务。
- 共享构建基座 digest 变化时,按 Dockerfile 的真实 `FROM` 依赖扩展受影响集合;未受影响镜像继续使用正式锁中的原 digest。

同一组 `-Images`（例如 `@('service/backend', 'service/migrate')`）依次传给构建、回拉和验签。构建 `images/build-images.ps1` 用 `-DigestLockOut <本次候选锁>` 写候选结果；回拉 `images/pull-images.ps1` 和验签 `deploy/scripts/image-attestations-generate.ps1` 都用 `-DigestLock <本次候选锁>`。验签另传 `-DigestFragmentsDir <本次新目录>`（可用绝对路径，相对路径以证据目录为基准）。成功后将输出的 `digest_fragments_dir` 传给 `images/sync-image-metadata.ps1 -FragmentsPath`，更新正式锁、所属 Kustomize 引用和静态准入证明。片段契约和禁用的旁路见[镜像构建规范](../docs/总-镜像与容器设计.md#十二构建规范)。最后仍执行 `make dev-refresh`；只有 digest 变化的工作负载才滚动更新。

`-EvidenceDir` 指定证据根目录。每次重证在其中创建独立的运行目录，Trivy 只写入本次目录，Cosign 只读本次生成的 SBOM。日志、报告和汇总以输出路径为准；不会覆盖其他调用的本地证据。候选片段仍交付到显式指定的 `-DigestFragmentsDir`，不从证据文件推断发布资格。

Trivy 每次尝试使用独立的输出路径；只有本次成功退出且生成非空报告或 SBOM 才继续。失败尝试的产物仅用于诊断，不能满足后续尝试的产物检查。

## Harbor 与供应链工具

Harbor 是供应链启动根，不是平台的 `images/` 运行期镜像。按 [Harbor 引导说明](charts/harbor/README.md)暂存锁定的 Chart 归档和已签名的 OCI 引导包；组件与运行门禁见[镜像与容器设计](../docs/总-镜像与容器设计.md#harbor-供应链引导组件)。Helm 本身不安装到宿主机。先确认宿主 kubeconfig 中已有 `docker-desktop` context；此时无需创建平台 Kind。复制 `config/supply-chain.secret.env.example` 为 `config/supply-chain.secret.env` 并填写 Harbor 管理员密码、robot 凭据和 Cosign 私钥口令，再执行:

```bash
cd deploy
make supply-chain-tools-pull
make supply-chain-tools-check
make harbor-up
make harbor-projects-ensure
```

`make supply-chain-tools-check` 不需要集群配置。容器化 Helm 安装只挂载调用指定的 kubeconfig。
`make cilium-cluster-up` 和 `make cilium-cluster-start` 在被忽略的
`config/supply-chain.kubeconfig` 维护平台运行集群连接，不切换宿主的当前 context。
`make harbor-up` 使用独立的[本次安装配置](../docs/总-部署架构设计.md#cilium-统一部署与验收基线)，不修改平台运行文件。

Docker Desktop 本地没有固定入口 IP 时,不要把 Ingress 的 `172.18.x.x` 写入配置或 hosts;该地址会随
Docker/Kubernetes 重启变化。`SUPPLY_CHAIN_HARBOR_EXTERNAL_URL`、`SUPPLY_CHAIN_REGISTRY` 与
`SUPPLY_CHAIN_REGISTRY_ENDPOINT` 必须都等于同一个 HTTPS 域名 `registry.chaimir.io`。宿主机 hosts 只解析该域名，
镜像构建、签名、验签、digest 锁和集群运行时都走其标准 443 入口；禁止 port-forward、附加端口或直连 `harbor-core`，
否则上传路径、TLS 和生产链路会分叉。

`harbor-projects-ensure` 创建镜像规范里的九个 Harbor project:`service/runtime/infra/tool/judger/sim/sidecar/init/base`,并创建供应链 robot 账号。平台镜像不得推到默认 `library`,否则 digest 锁和准入策略无法按分类审计。

该目标通过 `deploy/scripts/harbor-projects-ensure.ps1` 运行,避免把 PowerShell 逻辑塞进 Makefile 字符串里。首次创建 robot 时,Harbor 只返回一次 token;脚本会把 `HARBOR_ROBOT_USERNAME` 和 `HARBOR_ROBOT_PASSWORD` 回写到被忽略的 `deploy/config/supply-chain.secret.env`,不得提交。

私有化环境需要为已晋升镜像全量重证时，使用统一供应链入口:

```bash
cd deploy
make image-attestations-generate
```

该目标在 Windows 使用 `powershell`，在其他宿主使用 `pwsh`，以 `-RefreshEnv` 运行。通过容器化 Trivy/Cosign 扫描、生成 CycloneDX SBOM、签名镜像、签署 SBOM 证明并分别验证正式锁中的全部镜像，再把
`PLATFORM_IMAGE_ATTESTATIONS_JSON` 同步回写到 `deploy/config/chaimir.env` 与
`backend/.env`。`SUPPLY_CHAIN_COSIGN_KEY_HOST_DIR` 是私有化重证、Harbor 引导和本地准入控制器共同使用的密钥目录。首次初始化要求目标目录尚不存在；`-GenerateKeyIfMissing` 只在同一父目录下的独立临时目录生成一次，成功退出且生成两个非空密钥文件后无覆盖发布。并发调用中只有一个能发布，已有完整密钥对直接复用；已有不完整目录必须人工核对并恢复，不自动覆盖。签名和证明只读挂载私钥并传入口令。重证验签和 Harbor 引导验签只读挂载公钥，不注入口令；`make policy-controller-up` 只将该目录中的公钥交给集群。通用 Compose 工具不挂载仓库根目录，不接收 Cosign 密钥或口令。重证的 Trivy 从 Harbor 按 digest 扫描，不连接宿主 Docker socket；证明签署只读挂载本次 SBOM。Helm 只读挂载部署工件和目标 kubeconfig，Harbor 安装额外挂载本次验证后的引导目录。Docker registry 认证目录由 `SUPPLY_CHAIN_DOCKER_CONFIG_HOST_DIR`
指向,默认是 `deploy/config/docker-auth/`。这两个目录只保存本地/私有化凭据,已被 Git 忽略,
不得提交到仓库。Trivy/Cosign 使用 Docker host 网络直接复用受控 Harbor 443 入口,
不依赖本机代理或 host-gateway 转发。Helm 使用宿主网络访问目标 Kubernetes API，不直接拉取 Harbor 工作负载镜像。生产/预发布环境应由
CI/Harbor/KMS 提供对应密钥和认证配置。

本地供应链和实验测试都直接使用 `https://registry.chaimir.io` 的标准 443 入口；Cilium `Up` 和 `Start`
负责[节点与 Pod 的 Harbor 解析](../docs/总-部署架构设计.md#cilium-统一部署与验收基线)，节点内不会把宿主机的 `127.0.0.1` hosts 映射当作 registry 地址；日常只打开 Docker
Desktop 做其他项目时不会占用额外 Harbor 端口。生产与本地不使用两套 registry 地址。

Trivy、Cosign 和 Helm 的工具锁见[镜像与容器设计](../docs/总-镜像与容器设计.md)。升级时核实镜像摘要与命令参数，不使用可变 `latest`。本地、私有化与 CI 使用项目私钥且不上传公共透明日志。


## 校验(无需集群)

在 Bash 中进入 `deploy/` 执行；Windows 从 PowerShell 调用原生 Make 时，须显式将 `SHELL` 指向本机的 Git Bash 可执行文件。

```bash
make render      # 渲染四个 overlay,检查 kustomize 构建
make validate    # 渲染 + kubeconform 校验(需安装 kubeconform)
```

两条命令都对每个正式 overlay 只渲染一次，任一环境失败即停止；`validate` 仅校验本次完整渲染成功的输出。也可单独渲染：`kubectl kustomize overlays/acceptance`。所有 overlay 必须在默认加载限制下通过。

## CI/CD

GitHub Actions(`.github/workflows/`)+ 可复用配置(`deploy/ci/`):

- `ci.yml` 先执行全仓源码门禁，再调用 `backend.yml` / `frontend.yml` 按输入验证和构建服务；`images.yml` 独立处理通用镜像。构建、扫描、签名与晋升边界见[部署架构](../docs/总-部署架构设计.md#六cicd)。
- `image-metadata-promotion.yml` 由成功发布的作业交接明确的产物 ID，同步权威 lock、base/component 镜像引用和受控配置引用，再由机器人 PR 自动合并；晋升条件见[部署架构](../docs/总-部署架构设计.md#六cicd)。
- `deploy.yml`:`images/image-digests.lock` 合入 `main` 后,从同一权威锁按 digest 自动部署 staging;打 `v*` tag 后从该发布提交的锁按 digest 渲染,经 GitHub Environment 人工审批部署 prod-saas。

README、docs 或普通应用提交不直接创建 staging Deployment。只有已完成扫描、推送、签名、验签并由机器人 PR 晋升的权威锁变更才触发部署;backend、frontend、migrate、cron 必须同时存在有效 digest,不按 SHA tag、版本 tag 或 `latest` 降级。

所需 GitHub Secrets:`HARBOR_REGISTRY`、`HARBOR_USERNAME`、`HARBOR_PASSWORD`、
`COSIGN_KEY`、`COSIGN_PASSWORD`、`IMAGE_METADATA_BOT_TOKEN`、`KUBECONFIG_STAGING`、`KUBECONFIG_PROD_SAAS`。仓库还必须启用 Auto-merge;`IMAGE_METADATA_BOT_TOKEN` 使用能触发 PR 检查的 GitHub App 或细粒度 PAT,不得用默认 `GITHUB_TOKEN` 替代。

默认 `ubuntu-latest` runner 必须能通过 HTTPS 访问 `HARBOR_REGISTRY` 与目标 staging/prod Kubernetes API。本机 `registry.chaimir.io` 仅用于当前受控 Docker Desktop 环境，不能填写为 GitHub 托管 runner 的 registry。若交付环境只提供私网 Harbor/K8s,必须先在同一受控网络注册专用自托管 runner,再将镜像构建和部署 job 的 `runs-on` 收敛到该 runner 标签;不得通过暴露本机临时端口或提交本地凭据绕过网络边界。

## 安全基线

- NetworkPolicy 默认 deny-all,精确放行(系统↔数据严格隔离;动态沙箱完全隔离模板)。
- 后端 ServiceAccount 最小 RBAC,仅能管理动态沙箱/仿真计算命名空间与 Pod,绝不集群管理员。
- ValidatingAdmissionPolicy 约束后端 ServiceAccount 只能管理带对应引擎所有权标签的 `sbx-*`/`judge-*`/`battle-*`/`sim-*` 命名空间。
- 所有工作负载 PodSecurity restricted:non-root、禁特权、只读根、drop ALL capabilities、seccomp RuntimeDefault。
- 密钥经 Secret/KMS 注入,不入镜像/不入仓库。
- 镜像签名校验门禁(`base/admission/image-signature-policy.yaml`,集群侧 Sigstore policy-controller 执行)。

## 生产集群前置能力

`prod-saas` 集群必须安装并配置:

- External Secrets Operator:同步 `config/external-secret/` 定义的 `chaimir-secret`。
- metrics-server:暴露 `metrics.k8s.io`,供 M2 沙箱资源用量读取真实 CPU/内存指标。
- CSI snapshotter:提供 `VolumeSnapshot` CRD 与 snapshot-controller;生产还必须接入支持快照的 CSI
  存储驱动并创建 `VolumeSnapshotClass`。
- Sigstore policy-controller:执行平台镜像 Cosign 签名门禁。应用包含 `ClusterImagePolicy`,因此部署平台 overlay 前必须先运行 `make policy-controller-up`,由容器化 Helm 安装 CRD/controller 并把本地 `config/cosign/cosign.pub` 注入 `cosign-system/cosign-public-key` Secret。该目标消费 Cilium 引导已准备的 Harbor CA，不写验收 TLS Secret。它将准入 webhook 超时固定为 30 秒、保持 `failurePolicy=Fail`,并使用两个副本和 200m/500m CPU 请求/上限,覆盖一次性校验运行时、工具和基础设施镜像的预拉取请求。
- Ingress Controller 与证书签发器：基础设施团队先安装并维护 `prod-saas` 引用的 Ingress Controller 与外置 cert-manager；实际引用以 overlay 渲染为准，发布身份须可读取这些集群前置资源。CI 和手工发布共用[发布前置检查](../docs/总-部署架构设计.md#六cicd)，无需单独执行检查脚本。`acceptance` 由 Cilium 引导同步证书；`prod-school` 使用学校运维预置的 `kubernetes.io/tls` Secret，两者均不依赖 cert-manager。

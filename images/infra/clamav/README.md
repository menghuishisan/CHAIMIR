# infra/clamav

> 更新：2026-12-11。机器字段以本目录 [manifest](manifest.yaml) 为准；构建、供应链、通用隔离和验收遵循[镜像规范](../../../docs/总-镜像与容器设计.md)。

## 镜像职责

ClamAV clamd 病毒扫描安全薄封装镜像,供上传链路执行强制病毒校验。

## 生命周期

薄封装入口复用 digest 锁定的 ClamAV 1.5.5 Alpine 运行层 `/init-unprivileged`，以非 root 身份运行 clamd，并由官方 FreshClam 后台维护签名库。签名只保存在声明的数据卷，不重复烘焙进镜像；空卷时执行官方初始化下载，已有卷也继续检查更新。未使用的 milter 被禁用，clamd 的启动预算为 600 秒，与 Kubernetes 启动探针一致。

镜像原生身份为 UID/GID `100:101`，Kubernetes 工作负载沿用该身份并关闭无需的 ServiceAccount token。启动、就绪、存活探针统一调用上游 `clamdcheck.sh`，验证 clamd 的原生 `PING`，而不是只检查 TCP 端口；扫描调用方随后使用 `INSTREAM`。最终 `1.5.5_base` 候选在三节点 Kubernetes、真实空 PVC、正式 Cilium 网络策略及生产身份下通过签名初始化、PING、clean/EICAR 和 Pod-to-Service 扫描验证。Docker Desktop/WSL2 本机按 600 秒预算也完成了最终候选实测：签名更新通过，但 clamd 始终未响应 PING，Docker 扫描与业务联动未通过。当前批次证据与未验证边界见[项目状态页](../../../ARCHITECTURE-STATUS.md)。

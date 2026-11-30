# infra/snapshot-controller

本镜像协调 Kubernetes CSI 单卷快照，由 `make snapshot-up` 使用，不安装存储驱动，也不进入沙箱编排目录。镜像元数据见 [manifest](manifest.yaml)，部署及验证见[部署架构设计](../../../docs/总-部署架构设计.md)。

更新上游时，以 [Dockerfile](Dockerfile) 校验的源码归档为准，同时核对 `deploy/components/csi-snapshotter` 的单卷 CRD、权限、控制器参数及 [源码 CI 回归](../../../deploy/tests/bootstrap-metadata.sh)。运行镜像必须经过通用供应链晋升后才可安装。

# Kind 节点

本项是自管 Kind 节点唯一镜像来源，由原有镜像目录、构建输入、正式摘要锁与签名证明管理。它不是 Kubernetes Pod，也不进入 M2 的学生可选目录。部署层不再直接引用 kindest/node 或在线替换已有节点程序。

配方从固定 Ubuntu 26.04 摘要与 `ubuntu-packages.lock` 重建完整系统包集；Kind 0.33.0 源码提供原生入口、systemd、CRI 配置和存储清单，不再继承旧 kindest/node 及其预载内容。APT 可选择镜像，但签名、包哈希、精确版本与完整包集校验不能关闭。Kubernetes 固定在 Cilium 1.20 支持范围内的 1.36.8，八项程序与日志启动器共用同一源码、Go 1.27.4 和只读模块依赖锁。containerd 2.3.8、fuse-overlayfs snapshotter 2.1.7、runc 1.6.0、CRICTL 1.36.0 与 CNI 1.10.0 同批源码重建。

预载镜像在同一 Dockerfile 的 `preload-artifact` 阶段导出，使用 go-containerregistry 成熟库组装本批控制面程序与日志启动器；kube-proxy 和 local-path helper 使用相同 Ubuntu 包集。CoreDNS 1.15.0、etcd 3.6.17 及其管理工具、local-path provisioner 0.0.38 分别以独立 Go 模块锁重建，etcd 内部模块版本由构建检查约束。pause 与静态基座的来源摘要归 `preload-images.lock`；生成的存储清单与实际镜像摘要记录随节点交付，containerd 导入后逐项核对。Kindnet 不进入闭包，不在部署后清理或替换旧镜像。

当前 manifest 保持发布阻断。系统包、宿主 ELF、预载 OCI、双架构、原生创建及非破坏恢复需要分别取证，准确镜像的正式推送、SBOM、签名、验签与准入完成后才能晋升。实际通过与未验证范围归根目录状态页；局部重建或候选 tag 不能认证整节点。未通过前不写正式摘要或伪造证明，不回退官方旧节点。

唯一部署消费者为 cilium-cluster.ps1 及 gVisor 安装器共用的 KindNodeImage 模块：变更节点前校验 manifest、正式摘要和准确证明；恢复还核对 Docker 实际 image ID，拒绝旧节点和同名别名。创建临时使用 Harbor 专用 Docker 配置与原 engine，完成或失败均恢复调用环境，不触及其他集群或旧数据。

# gVisor 沙箱运行时

> 更新：2026-12-09。

运行不可信学生代码和工具的 Pod 必须使用已验证的隔离运行时。后端必填配置 `SANDBOX_RUNTIME_CLASS` 指定 RuntimeClass 名；本仓库部署基线使用 `gvisor`，handler 为 `runsc`，不是后端缺配置时的默认值。

## 节点前置

RuntimeClass 只映射运行时处理器。沙箱节点须安装已验证的完整运行包，包含 runsc、匹配的 containerd shim 和相邻的 gvisor-bin 辅助程序目录，并在 containerd 注册 handler；仅两个二进制及版本输出不能证明可运行。安装与节点生命周期由部署层负责。托管节点池须按提供者官方方式安装，并核验实际 handler、调度标签和隔离行为；名为“安全沙箱”的产品不能直接视为 gVisor。

自管 Kind 节点唯一消费 `infra/gvisor` 的正式不可变交付包，源码与原生 Go/C 安全重建见[镜像说明](../../../images/infra/gvisor/README.md)。该交付包复用镜像构建、实际 ELF 扫描、SBOM、签名、验签与晋升，不作为 Pod 或学生可编排组件。生命周期入口 `deploy/scripts/cilium-cluster.ps1` 与节点安装器 `deploy/scripts/gvisor-runtime.ps1` 共用 `GvisorRuntime.psm1` 的准确制品准入，先核对 manifest 准入、正式镜像锁和精确匹配的通过证明；任一缺失或不匹配均在节点操作前拒绝，已安装同摘要也不绕过门禁或回退旧版。通过门禁后核对 Kind 节点镜像、集群归属与原生架构，使用受控 Harbor 凭据和真实 CA 拉取目标平台。入口只创建并导出交付容器，不运行它；标准库提取器拒绝缺项、重复、链接、错误执行模式、错误 ELF 架构和动态加载器，只转运九个声明程序。安装器生成并复核文件与配置 SHA512、OCI rlimits 及 containerd handler。系统包扫描未识别依赖不能算通过；安装或修复前仍运行的 gVisor shim 会使操作拒绝。安装保留 containerd 原生配置，不改宿主 Docker context 或其他集群。

```sh
cd deploy
make gvisor-up
make gvisor-check
```

首次集群创建、`dev-start` 和 Docker Runtime Watcher 恢复都会在业务入口可用前调用同一幂等收敛入口，逐节点核验完整运行包与 PID 预算，必要时安装并重新验证，再应用正式 RuntimeClass。资格授予前以本次唯一、无节点选择器的临时管理 RuntimeClass 映射同一 runsc handler，逐节点直接绑定真实工作区探针验证内核，全部通过才设置就绪标签；结束或失败均回收本次 Pod 和临时 RuntimeClass。kubelet 也检查节点选择器，不能用尚未取得正式标签的节点运行正式类探针。显式 `gvisor-up` 复用该入口修复；`Check` 核验每个节点并运行短生命周期隔离探针，不安装运行时或改写节点就绪标签。恢复未能收敛时整体失败，不继续恢复业务入口。RuntimeClass 的 nodeSelector 只允许调度到运行包、handler 均通过实测并标记就绪的节点；后端缺少 RuntimeClass 配置仍启动失败，不回退共享宿主机内核。

`gvisor-up` 只安装到本地项目 Kind 集群。`gvisor-check` 默认验证同一集群；验证已按提供者方式安装的其他集群时，用 `make gvisor-check component-kubeconfig=/path/to/kubeconfig` 显式选择目标。两个入口都在操作前校验目标配置，不继承宿主默认 context。其他集群只验证带正式就绪标签的节点；配置查询、PID 预算、RuntimeClass 和内核标识任一失败均拒绝，检查不会替托管提供者安装 handler。

## 资源限制与验收

隔离验收核对实际 RuntimeClass、节点 handler 和 Pod 内 gVisor 标识。`make gvisor-check` 使用正式锁定的工作区镜像，在 kube-system 创建独立管理探针，禁用 ServiceAccount、只读根、禁止提权并清除默认能力；仅为读取隔离内核日志使用 UID 0 和 SYSLOG。学生工作区仍为 UID 1000、零附加能力，无权读取内核日志。入口先检查 RuntimeClass，再逐节点创建独立随机名称的探针 Pod，并在成功、失败或超时后清理本次 Pod；只有测试 Pod 的 `dmesg` 命令成功退出且打印带时间戳的 `Starting gVisor...` 内核消息才报告通过，Pod 名称和清理消息不算标识。命令失败时，即使已输出标识也判失败。隔离探针不代表资源防滥用已通过。

每个沙箱节点须使用 kubelet 原生 `podPidsLimit` 和节点 PID 预留；Kind 基线在集群配置中声明。宿主预算需容纳 Sentry、Gofer、平台线程和应用承载线程，且平台 `podPidsLimit` 至少为应用 NPROC 硬上限四倍。每次收敛都从各 Node 的真实 kubelet `configz` 核对 PID 上限、系统预留和服务预留，缺项或不足即拒绝设置 gVisor 就绪标签及应用 RuntimeClass。宿主 cgroup PID 计数不能代替隔离内核内的进程/线程计数；非 root 工作负载另由原生 OCI `RLIMIT_NPROC` 约束。

运行时的原生进程限制以本目录 `process-limits.json` 为唯一配置，当前 NPROC 为 512、NOFILE 为 65536，软硬上限相同。安装器使用节点原生 `ctr oci spec` 生成完整基础规范，只替换进程 rlimit，通过 `runsc.toml` 和 containerd 原生 imports/base_runtime_spec 应用于 runsc handler；不修改系统服务的默认运行时，不在工作区 shell 中补设限制。配置摘要参与安装身份，配置文件一并验哈希，重复安装不能跳过限制修复。实际初始进程、exec 和子进程均须验证上限继承、不可提高硬上限、进程/线程与 fd 超限失败及资源释放；同时核对节点保留可用性、非法出网拒绝和测试资源回收。配置存在和内核隔离标识不能代替这些行为验证。

在目标架构的 Linux 工具链中以 `cc -static -Os -pthread -Wall -Wextra -Werror -o gvisor-limits deploy/tests/gvisor-limits.c` 构建独立验收探针，再运行 `python deploy/tests/gvisor-runtime.py --kubeconfig <专用文件> --context <目标上下文> --image <正式工作区摘要引用> --probe <静态探针路径> --output <结果文件>`。脚本创建独立 restricted 命名空间，复用原生 Harbor 凭据投影，以非 root、只读根、默认拒绝网络和 256 MiB 工作区依次验证文件/终端与资源耗尽；探针有次数和时间边界，关闭文件、回收子进程并唤醒/join 线程，脚本无论成功或失败都清理命名空间及凭据。镜像层缓存、目标架构漏洞、节点供应链和 M7/M8 业务仍分别验收。

安全要求见[M2 安全设计](../../../docs/02-沙箱引擎/06-安全设计.md#3-资源限制与防滥用)，部署职责见[部署架构](../../../docs/总-部署架构设计.md)，上线条件见[验收标准](../../../docs/总-验收标准.md)。

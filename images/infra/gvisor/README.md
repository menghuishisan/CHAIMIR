# gVisor 完整节点运行时交付包

固定稳定版 release-20261130.0，使用其源提交 9ad4efe6c12ee65ef8a6103dc84beee7ade14cbe 准确对应的官方 Go 生成提交 f39412928ae8f0b84806dd97dfd5c19ed5ec9abf。原生生成分支支持标准 Go 工具，三个 C 辅助程序沿用同一源提交的 freestanding/static 构建要求。

官方原始二进制的两个架构均有高危依赖。security-deps.patch 固定修复后的原生 go.mod/go.sum；构建不在线升级，使用 Go 1.27.4，构建前后核对锁未变。containerd 选用最新兼容稳定补丁 2.3.8；2.4 的 Sandbox 服务增加接口，与该稳定版 shim 不兼容。native-api.patch 将实际进程等待者及调用方切换到 context 契约，并适配 OCI 1.3 可空 PID 上限。原生包内测试覆盖省略、零、正数和无限值、cgroup v1/v2、systemd 属性及等待取消/超时/退出。

最终 scratch 交付层仅含六个 Go 程序、三个静态无 libc 的 C 程序及许可证。prewarmer 与 proc-umounter 限定单个 4 KiB 页，无动态加载器。镜像可以非 root、只读运行版本自检；部署安装时创建并导出容器，不能运行交付容器安装节点。

本项复用 images/build-images.ps1、正式漏洞/密钥扫描、SBOM、Cosign 签名及证明、验签和镜像元数据晋升。deployable 只表示源码候选可参与这条流水线，不授予安装资格；缺少正式 digest 或准确通过证明仍须拒绝。逐架构扫描必须识别实际 ELF 依赖，Windows 解包目录的零识别结果无效。目标架构、完整包安装、原生 handler、受限工作区及资源上限另行验证。

唯一消费者为 deploy/scripts/gvisor-runtime.ps1，发布与节点要求见 [gVisor 部署说明](../../../deploy/components/gvisor/README.md)。本项不进入学生目录、沙箱编排或 Pod 运行闭包。

# tool/blockscout

> 更新：2026-12-06。机器字段以本目录 [manifest](manifest.yaml) 为准；构建、供应链、通用隔离和验收遵循[镜像规范](../../../docs/总-镜像与容器设计.md)。

## 镜像职责

EVM 区块链浏览器镜像。

从固定官方发布源码构建原生 OTP Release，运行层只携带同版 Alpine、ERTS 和必需库；Elixir、Mix、Node 与 Git 只用于构建。Web 资源使用由原生 pnpm 导入、兼容升级后固定的单一锁文件，构建删除上游 npm 锁并启用 frozen 安装；采用 Webpack 插件原生支持的 esbuild 压缩实现，保留许可证注释和 ES2020 输出目标。多编译器串行执行，Node 堆限制为 3 GiB；文件匹配使用 Node 标准库，实际直接使用的压缩器与浏览器 polyfill 显式登记依赖。静态摘要从伞形项目根执行原生 Mix 指定应用任务，共用根依赖覆盖与锁。删除上游已替换的 Evision 产物及重复的限流回退补丁。

`security-deps.patch` 固定安全依赖与原生 Mix 生成的完整锁记录，不能在构建时重新解析版本。Blockscout 的 Vault 使用 Cloak AES-GCM；构建删除未使用的 AES-CTR、旧 CTR 兼容模块和 PBKDF2 类型，保留认证加密及原生 Ecto 集成。Hex 对 Cloak 包仍会报告尚无修复版本的包级告警，须结合最终产物中模块缺失、AES-GCM 正反例和正式供应链证据评审，不能把系统包扫描零命中当作这些告警已消失。

运行连接池使用 manifest 明确限定的原生参数，适配声明的 CPU 和内存预算，保留索引、API 和账户功能。微服务 HTTP 池不沿用上游面向大型公共浏览器的默认规模。Erlang 原生端口表限制为 65536，迁移、服务和诊断命令共用同一个 ERL_FLAGS 声明；不让 Kubernetes 运行时的大文件描述符上限放大虚拟机启动内存，也不手动覆盖原生 CPU 配额检测。runtime-config.patch 使用 Tzdata 原生配置禁用在线自动更新；时区数据随固定依赖进入镜像，更新通过重建交付，运行时不下载数据或写入只读发布目录。

## bindings 与 links

就绪探针使用原生 `/api/health/readiness` 检查数据库查询能力；数据库连接和索引恢复须通过故障后的新交易另行验证。当前 Zod 的 GHSA-mrhx-c7xc-m3w5 高危告警尚未修复，Cloak 与 Cloak Ecto 包级告警尚待正式产物证据评审，manifest 明确阻断发布，正式 digest 锁和部署证明不保留该候选镜像。

- 数据库密码通过已有 jq 的 URI 编码进入原生 URL，保留空白、Unicode 和特殊字符；入口只接受 `ECTO_SSL_MODE=require`，连接串明确使用 `sslmode=require`。
- 固定上游源码中的整串 URL 解码和凭据正则由 `database-url.patch` 替换为已有 Ecto 解析器；保留环境变量优先级和 `search_path` 归一化，构建时补丁不匹配立即失败。

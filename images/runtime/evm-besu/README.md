# runtime/evm-besu

> 更新：2026-12-12。机器字段以本目录 [manifest](manifest.yaml) 为准；构建、供应链、通用隔离和验收遵循[镜像规范](../../../docs/总-镜像与容器设计.md)。

## 镜像职责

Hyperledger Besu 企业 EVM 教学运行时镜像。

运行层安装 manifest 锁定的 Java、curl 与 jq；协议自检使用镜像内这两个 HTTP/JSON 工具。Besu/JNA/Netty 的本机库解包目录统一放在私有 runtime-state 中，避免写只读根或依赖共享临时目录。Trivy 对 graphql-java JAR 内旧 Guava Maven 元数据的精确文件例外和实际 Guava 33.8.0 类库通过 SBOM 保留并单独复核。

## 初始化材料与运行时注入

- QBFT genesis 的预置部署账户为平台统一 EVM 部署账户 `0xfdaf0ea969c98d0a8410d76bac4ac8838d13c9d4`，地址不是密钥；真实签名仍只能来自平台 Secret/KMS 的 `CHAIMIR_EVM_DEPLOYER_PRIVATE_KEY`。轮换该 Secret 时必须按同一材料生成流程重新生成 genesis。
- 单验证者教学链使用 2 秒出块周期和 4 秒轮次超时；较短周期在长时间运行下会反复生成相同秒级时间戳，Besu 会拒绝区块并拖垮 JSON-RPC 响应。

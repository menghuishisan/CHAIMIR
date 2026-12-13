# infra/nats

> 更新：2026-12-06。机器字段以本目录 [manifest](manifest.yaml) 为准；构建、供应链、通用隔离和验收遵循[镜像规范](../../../docs/总-镜像与容器设计.md)。

## 镜像职责

固定 NATS 官方多架构镜像，最终以非 root 身份执行 `nats-server`。[入口](nats-entrypoint.sh)拒绝缺失或空的 `NATS_TOKEN`，通过官方参数原样传入（配置变量会把纯数字 token 解析成整数）。JetStream 写入 `/data`，Kubernetes 探针访问监控端口。镜像自检只验证二进制入口，不替代带 Secret、持久卷和网络策略的部署验收。

官方基座的 busybox、SSL 客户端和 OpenSSL 库固定到同一 Alpine 发布分支的安全修复版，不重复实现服务器或认证。根文件系统只读，只有显式数据卷可写；JetStream 持久化不需要根文件系统例外。

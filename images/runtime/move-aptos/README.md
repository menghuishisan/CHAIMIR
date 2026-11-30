# runtime/move-aptos

> 更新：2026-11-27。机器字段以本目录 [manifest](manifest.yaml) 为准；构建、供应链、通用隔离和验收遵循[镜像规范](../../../docs/总-镜像与容器设计.md)。

## 镜像职责

Aptos Move 单节点教学网络运行时镜像。最终镜像无 Shell，直接执行官方 Aptos CLI；默认网络启动参数只在 [Dockerfile](Dockerfile) 定义。版本自检直接调用 CLI，不启动网络。

# infra/ipfs

> 更新：2026-12-06。机器字段以本目录 [manifest](manifest.yaml) 为准；构建、供应链、通用隔离和验收遵循[镜像规范](../../../docs/总-镜像与容器设计.md)。

## 镜像职责

IPFS/Kubo 内容寻址存储节点镜像。

## 初始化材料与运行时注入

- 首次启动由固定 Kubo 源码编译的初始化器生成实例身份，通过 `runtime-state` 内的私有临时目录交给官方 `ipfs init`。无论生成或初始化是否成功都清理临时目录，保留初始化与清理错误；已有 repo 不重新生成身份。实例身份不是平台 Secret/KMS 材料。

## Secret / KMS

- 必需材料映射：无；平台 Secret/KMS 不向本镜像注入业务密钥，实例 node identity 仅按上述受控初始化流程生成并持久化在 runtime-state。

## 构建与写入边界

- 固定官方稳定发布源码及安全依赖的原生 go.mod/go.sum 补丁；构建只读锁，不重新解析升级。复用 base/runtime-min，删除独立目录准备基座。
- 根文件系统只读，repo、块与 pin 状态只写私有 runtime-state，临时文件使用显式 /tmp 挂载。默认启动不执行旧 repo 迁移；已有同版 repo 重启保留身份和内容。

## 验收条件

- 使用 `python deploy/tests/ipfs-runtime.py --image <本批 Kubo 镜像> --client-image <本批工作区镜像>`，从隔离空卷验证 HTTP API 添加、去重、按 CID 读取与 pin、网关原文、非受信 Origin 拒绝，以及重启和替换后的身份、内容保留。客户端不挂载节点状态；Kubernetes、真实 subgraph 和 M7/M8 按总验收标准另验。

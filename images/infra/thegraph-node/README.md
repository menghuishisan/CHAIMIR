# infra/thegraph-node

> 更新：2026-12-08。机器字段以本目录 [manifest](manifest.yaml) 为准；构建、供应链、通用隔离和验收遵循[镜像规范](../../../docs/总-镜像与容器设计.md)。

## 镜像职责

The Graph subgraph 索引节点镜像。从已校验的官方稳定发行源码构建，原生 Cargo 锁及必要补丁随本目录维护；构建按锁执行，不从上游镜像复制无法修补依赖的可执行文件，也不在构建时自动升级依赖。

更新锁时保留上游 Diesel 到 `num-bigint 0.2.6` 的数值依赖关系；Graph 固定的 `bigdecimal 0.1.2` 和数值哈希语义不能随安全依赖解析改成不兼容的大整数类型。最终构建必须使用 `--locked`，并在构建前后核对锁摘要。

2026-12-08 核对时，Wasmtime 采用当前 LTS 48 的最新补丁 48.0.11，复用官方对该稳定分支的安全修复；51.0.1 是同期普通发行版。官方 LTS 分支维护 24 个月、普通分支维护 2 个月，选择受支持的 LTS 以减少对 Graph 执行与数值语义的非必要变更。Rust 使用实际构建时核对的稳定 1.100.1，不沿用上游为已修复编译器问题保留的 1.94.0。

## bindings 与 links

- 三个必需连接分别提供链 RPC、索引数据库与 IPFS，目标由教师显式选择并随组合冻结。RPC 提供者可以是链节点或已声明同一能力的 RPC 网关，均不共享其账本卷。
- 数据库绑定只接收 `主机:端口`，端口范围 1–65535；链 RPC 和 IPFS 绑定须为无内嵌凭据和片段、带显式有效端口的 HTTP(S) URL。
- 网络名称、数据库名和账户参数可替换清单默认值；数据库配置须与所选提供者一致。

## 端口与服务

- 三个端点分别声明 ClusterIP Service；admin 与 index-status 不直接向学生或公网开放，只经已授权的显式连接访问。

## command / args 语义

- 入口校验绑定后替换 `POSTGRES_URL`、`ETHEREUM_RPC` 与 `IPFS`，不追加重复环境键；原生参数按 argv 传递。

## Secret / KMS

- 数据库密码由标准库转义后写入原生连接 URL，完整保留空白与特殊字符，不在错误中回显。
- 原生 URL 生成后清除 `POSTGRES_PASSWORD` 环境键；POI token 仅保留原生键的一份值。
- 数据库连接要求 TLS；证书由提供者经平台受控来源注入。
- 主池使用已有的 OpenSSL / tokio-postgres 连接适配器，再交给 Diesel Async 原生连接管理，保留错误、取消、通知和连接释放行为。`sslmode=require` 拒绝明文降级；主池与原生通知连接保持同一 TLS 语义，此模式本身不提供服务端证书身份校验，不得记作 verify-full 验收。

## 持久化与隔离边界

- 索引数据写入所绑定的 PostgreSQL，内容经 IPFS 获取；不创建未使用的本地持久状态域，不挂载链节点私有状态或工作区。根文件系统只读，临时文件仅使用声明的 `/tmp` 挂载。

## 验收条件

- 使用真实 RPC、PostgreSQL 与 IPFS 部署 subgraph，查询 `index-status` 的进度及错误，触发链上事件并用 GraphQL 验证结果；另验证 RPC 网关提供者、重启恢复与未授权访问拒绝。
- 固定官方 v0.45.0 源码及兼容安全依赖，使用受支持的稳定 Rust 工具链；Wasmtime 必须包含官方 aarch64 分支表修复。数据库 TLS、特殊字符密码、私有数据边界、真实映射执行及恢复均须在实际二进制上验证。版本选择、未验证项和证据见[状态页](../../../ARCHITECTURE-STATUS.md)，供应链阻断原因以 manifest 为准。
- 原生映射夹具位于 `deploy/tests/fixtures/graph-subgraph`，按冻结 pnpm 锁编译。正式 `deploy/tests/graph-runtime.py` 固定输入镜像的实际 ID，从隔离空库经 Kubo 与 Graph 管理 API 部署映射，验证链事件、查询、恢复和明文数据库拒绝；参数及分层边界见[验收标准](../../../docs/总-验收标准.md)。

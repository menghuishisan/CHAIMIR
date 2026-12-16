# runtime/evm-history

固定历史区块的完整只读 EVM 状态提供者，复用 `runtime/evm-geth` 内由同版本官方源码编译的 `chaimir-evm-history`。不启动 Geth 节点、同步网络或暴露写操作；不是可部署交易的开发链。历史库为 hash state scheme，支持 LevelDB 和 Pebble；path scheme 或 Anvil dump/RPC 缓存不能充当完整历史库。

内置材料 `base/ethereum-genesis` 提供 Ethereum 主网创世区块（链编号 1、高度 0）。其他高度由课程发布者准备完整材料镜像，把已正常关闭的 Geth 数据库放入材料镜像的 `/snapshot/chaindata/`，可包含 `ancient/`；不放入 keystore、JWT、配置和私钥。`snapshot/snapshot.json` 使用以下字段：`schema_version` 为 1，`engine` 为 `leveldb` 或 `pebble`，`block_number`、`chain_id` 为规范十进制字符串，`block_hash`、`state_root` 为完整 0x 哈希，`max_bytes` 为材料全部文件总容量上限（1 到 1 TiB）。该区块、前 256 个祖先区块与创世链配置必须可读，目标状态的全部账户、存储和字节码必须完整。读取器只复制材料镜像的 `/snapshot/snapshot.json` 和 `/snapshot/chaindata/`。

使用标准 `images/build-images.ps1` 构建；它按 manifest 解析 Geth 和历史材料，自动构建输入锁中缺少的上游，并把对应摘要传给 Dockerfile。为新课程发布不同高度的提供者时，在其 manifest 的 `build.sources` 中选择对应材料，复用本 Dockerfile。Dockerfile 的 `--verify` 流式遍历文件容量、全部状态 trie、存储 trie 和字节码，核验节点和代码哈希；缺材料或校验失败中止构建。冻结块和前 256 个祖先块须校验实际块头的编号、哈希，以及交易、叔块和提款列表与块头承诺的一致性；RPC 读取其他可用祖先块时执行同一校验，不能仅信任数据库索引。晋升仍须扫描、SBOM、签名和不可变 digest 锁，不能使用本地 tag。

组合参数 `history_block_number/history_block_hash/history_state_root/history_chain_id` 必须与镜像材料一致；M2 经 schema 注入环境变量。单独选用提供者时可省略全部四项，直接使用材料身份；显式固定身份时须同时提供四项，schema 与入口均拒绝残缺身份。竞赛 fork 仍须声明完整冻结身份。`--check` 检查材料身份和基本读取，供节点预拉取；不会重复全库遍历。数据库以 read-only 打开，镜像层不复制到 runtime-state。RPC 只提供链身份、固定块与祖先块，冻结高度以内已索引的规范链交易回执，以及固定状态的余额、nonce、代码和存储读取，明确拒绝写入和其他历史状态查询。

Anvil 等待本地交易时可查询历史回执。未索引或晚于冻结点的交易返回 `null`，已索引交易必须核对区块及回执根，材料损坏时报错。

平台原生动作仅声明 `query`，复用 Geth 适配器读取 `chainId`、`blockNumber`、`latest`、`balance:<address>` 或 `code:<address>`。自检通过同容器 RPC 读取 `chainId`。

`eth_getStorageAt` 的槽地址沿用同版本 Geth 解码约定：最多 32 字节的十六进制，接受 quantity、补零的完整槽地址、奇数位及可选 `0x/0X` 前缀，空十六进制表示零槽。不得用 quantity 的禁止前导零规则拒绝官方 `ethclient.StorageAt/StorageAtHash` 发送的 `common.Hash`；超长、非法十六进制和非冻结状态仍拒绝。

工作区以私有 RPC link 连接本提供者后执行原生 Anvil fork；链身份必须握手一致。发布前实测完整历史库镜像的 imagefs 占用、预拉取耗时、多个沙箱并发只读查询、重建及离线业务动作。受控小数据库测试不能替代这些验收。

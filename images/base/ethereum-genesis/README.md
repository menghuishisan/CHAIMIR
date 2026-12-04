# base/ethereum-genesis

为主网创世分配、账户余额和状态根实验生成区块 0 的完整只读材料。构建使用 `runtime/evm-geth` 内置的主网定义离线初始化 LevelDB。最终阶段只从生成目录复制关闭后的 `chaindata`，并按本目录 `snapshot.json` 中审核的主网身份和容量执行全库校验。构建生成的节点密钥留在中间阶段。

此基座只供构建使用。教师选用 `runtime/evm-history`。其他历史高度通过相同的 `/snapshot/snapshot.json` 和 `/snapshot/chaindata/` 接口提供独立材料。

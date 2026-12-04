#!/usr/bin/env sh
# 本脚本启动仅限沙箱内部访问的 geth dev 链。
set -eu
: "${CHAIMIR_RUNTIME_RPC_PORT:?CHAIMIR_RUNTIME_RPC_PORT is required}"

case "$CHAIMIR_RUNTIME_RPC_PORT" in
  ''|*[!0-9]*) echo "CHAIMIR_RUNTIME_RPC_PORT must be a valid TCP port" >&2; exit 2 ;;
esac
if [ "$CHAIMIR_RUNTIME_RPC_PORT" -lt 1 ] || [ "$CHAIMIR_RUNTIME_RPC_PORT" -gt 65535 ]; then
  echo "CHAIMIR_RUNTIME_RPC_PORT must be in 1-65535" >&2
  exit 2
fi

if [ "$#" -gt 0 ]; then
  exec "$@"
fi

state_dir="${CHAIMIR_CHAIN_STATE_DIR:?CHAIMIR_CHAIN_STATE_DIR is required}/geth"
deployer_address=$(chaimir-geth-account "$state_dir")
unset CHAIMIR_EVM_DEPLOYER_PRIVATE_KEY

# HTTP RPC 监听容器端口,真实对外入口由平台代理鉴权控制。
# Kubernetes 为名为 geth 的 Service 注入 GETH_* 变量,这些变量会被
# go-ethereum 解释为 CLI 环境配置;清除它们避免 Service 地址污染节点参数。
exec env \
  -u GETH_SERVICE_HOST \
  -u GETH_SERVICE_PORT \
  -u GETH_PORT \
  -u GETH_PORT_8545_TCP \
  -u GETH_PORT_8545_TCP_ADDR \
  -u GETH_PORT_8545_TCP_PORT \
  -u GETH_PORT_8545_TCP_PROTO \
  geth \
  --dev \
  --miner.pending.feeRecipient "$deployer_address" \
  --datadir "$state_dir" \
  --http \
  --http.addr 0.0.0.0 \
  --http.port "${CHAIMIR_RUNTIME_RPC_PORT}" \
  --http.api eth,net,web3,debug,txpool \
  --http.vhosts '*'

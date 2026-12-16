#!/usr/bin/env sh
# 镜像固定普通链的初始状态，历史 fork 始终从冻结区块启动。
set -eu
genesis=$1
shift
: "${CHAIMIR_CHAIN_STATE_DIR:?CHAIMIR_CHAIN_STATE_DIR is required}"
: "${CHAIMIR_RUNTIME_RPC_PORT:?CHAIMIR_RUNTIME_RPC_PORT is required}"

case "$CHAIMIR_RUNTIME_RPC_PORT" in
  ''|*[!0-9]*) echo "CHAIMIR_RUNTIME_RPC_PORT must be a valid TCP port" >&2; exit 2 ;;
esac
if [ "$CHAIMIR_RUNTIME_RPC_PORT" -lt 1 ] || [ "$CHAIMIR_RUNTIME_RPC_PORT" -gt 65535 ]; then
  echo "CHAIMIR_RUNTIME_RPC_PORT must be in 1-65535" >&2
  exit 2
fi

/usr/local/bin/chaimir-init-svm

: "${CHAIMIR_EVM_DEPLOYER_MNEMONIC:?CHAIMIR_EVM_DEPLOYER_MNEMONIC is required}"
set -f
mnemonic_words=0
for word in $CHAIMIR_EVM_DEPLOYER_MNEMONIC; do
  mnemonic_words=$((mnemonic_words + 1))
done
set +f
case "$mnemonic_words" in
  12|15|18|21|24) ;;
  *) echo "CHAIMIR_EVM_DEPLOYER_MNEMONIC 必须是有效长度的 BIP39 助记词" >&2; exit 2 ;;
esac

# 任一 fork 身份项出现时必须完整握手；不允许载入普通链状态或用附加 CLI 改写身份。
if [ "${CHAIMIR_EVM_FORK_RPC_URL+x}${CHAIMIR_EVM_FORK_BLOCK_NUMBER+x}${CHAIMIR_EVM_FORK_BLOCK_HASH+x}${CHAIMIR_EVM_FORK_STATE_ROOT+x}${CHAIMIR_EVM_FORK_CHAIN_ID+x}" != "" ]; then
  : "${CHAIMIR_EVM_FORK_RPC_URL:?历史状态私有连接缺失}"
  : "${CHAIMIR_EVM_FORK_BLOCK_NUMBER:?固定历史区块号缺失}"
  : "${CHAIMIR_EVM_FORK_BLOCK_HASH:?固定历史区块哈希缺失}"
  : "${CHAIMIR_EVM_FORK_STATE_ROOT:?固定历史状态根缺失}"
  : "${CHAIMIR_EVM_FORK_CHAIN_ID:?固定历史链编号缺失}"
  [ "$#" -eq 0 ] || { echo "历史 fork 不接受附加启动参数" >&2; exit 2; }
  case "$CHAIMIR_EVM_FORK_RPC_URL" in http://*) ;; *) echo "历史状态必须来自沙箱私有 HTTP 连接" >&2; exit 2 ;; esac
  block_hex=$(cast to-hex "$CHAIMIR_EVM_FORK_BLOCK_NUMBER")
  chain_hex=$(cast to-hex "$CHAIMIR_EVM_FORK_CHAIN_ID")
  chain_response=$(cast rpc --rpc-url "$CHAIMIR_EVM_FORK_RPC_URL" --rpc-timeout 10 eth_chainId)
  printf '%s' "$chain_response" | jq -e -s --arg expected "$chain_hex" '. == [$expected]' >/dev/null
  block_response=$(cast rpc --rpc-url "$CHAIMIR_EVM_FORK_RPC_URL" --rpc-timeout 10 eth_getBlockByNumber "$block_hex" false)
  printf '%s' "$block_response" |
    jq -e -s --arg number "$block_hex" --arg hash "$CHAIMIR_EVM_FORK_BLOCK_HASH" --arg root "$CHAIMIR_EVM_FORK_STATE_ROOT" \
      'length == 1 and .[0].number == $number and .[0].hash == $hash and .[0].stateRoot == $root' >/dev/null
  # 早期区块的 Gas 上限甚至不足以部署合约，只调整本地执行链。
  gas_limit=$(printf '%s' "$block_response" | jq -er '.gasLimit')
  if [ "$(cast to-dec "$gas_limit")" -lt 30000000 ]; then
    set -- --gas-limit 30000000
  fi
  if printf '%s' "$block_response" | jq -e '.baseFeePerGas == null' >/dev/null; then
    set -- "$@" --gas-price 1000000000
  fi
  # 握手成功才废弃上一轮部署引用，防止把交易发往已不存在的合约。
  rm -rf -- "$CHAIMIR_CHAIN_STATE_DIR/deployments"
  exec anvil --quiet --host 0.0.0.0 --port "$CHAIMIR_RUNTIME_RPC_PORT" \
    --fork-url "$CHAIMIR_EVM_FORK_RPC_URL" --fork-block-number "$CHAIMIR_EVM_FORK_BLOCK_NUMBER" \
    --chain-id "$CHAIMIR_EVM_FORK_CHAIN_ID" --no-storage-caching --mnemonic "$CHAIMIR_EVM_DEPLOYER_MNEMONIC" "$@"
fi

# 状态目录仅在首次启动时创建。已有卷缺少完整状态时拒绝退回创世链。
state_root="$CHAIMIR_CHAIN_STATE_DIR/anvil"
state_file="$state_root/state.json"
if [ -d "$state_root" ]; then
  [ -s "$state_file" ] || { echo "Anvil state is missing or empty" >&2; exit 1; }
  mv -fT "$state_file" "$state_root/loaded.json"
  set -- --load-state "$state_root/loaded.json" "$@"
else
  mkdir "$state_root"
  if [ "$genesis" != empty ]; then
    set -- --load-state "$genesis" "$@"
  fi
fi
exec anvil --quiet --host 0.0.0.0 --port "$CHAIMIR_RUNTIME_RPC_PORT" \
  --mnemonic "$CHAIMIR_EVM_DEPLOYER_MNEMONIC" --dump-state "$state_file" "$@"

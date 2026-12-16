#!/usr/bin/env sh
# 本脚本按项目类型执行 EVM 判题测试。
set -eu

: "${CHAIMIR_SUBMISSION_DIR:?CHAIMIR_SUBMISSION_DIR is required}"
RESULT_STDOUT="/tmp/chaimir-judge-stdout.txt"
: "${HOME:?HOME is required}"
export FOUNDRY_OFFLINE=true

# 私有归档只读挂载;判题编译产物必须落在 judger 自有工作目录,不能回写隐藏输入。
test -d "${CHAIMIR_SUBMISSION_DIR}"
rm -rf /judge/input
mkdir -p /judge/input
cp -R "${CHAIMIR_SUBMISSION_DIR}/." /judge/input/
CHAIMIR_WORK_DIR=/judge/input

# 判题进入编译/测试前必须确认实际连接到组合提供的 EVM runtime。
: "${CHAIMIR_EVM_RPC_URL:?CHAIMIR_EVM_RPC_URL is required}"
if ! response=$(cast rpc --rpc-url "$CHAIMIR_EVM_RPC_URL" --rpc-timeout 5 eth_chainId) ||
   ! printf '%s' "$response" | jq -es 'length == 1 and (.[0] | test("^0x[1-9a-fA-F][0-9a-fA-F]*$"))' >/dev/null; then
  echo "EVM runtime RPC 未返回有效 chainId" >&2
  exit 66
fi

cd "${CHAIMIR_WORK_DIR}"

if [ -f foundry.toml ]; then
  config=$(forge config --json)
  compiler=$(printf '%s' "$config" | jq -r '.solc // empty')
  version=${compiler#/usr/local/bin/solc-}
  if ! printf '%s' "$version" | jq -Res 'test("^[0-9]+\\.[0-9]+\\.[0-9]+\\z")' >/dev/null ||
     [ ! -x "/usr/local/bin/solc-$version" ]; then
    echo "Foundry 项目必须显式声明镜像内的 Solidity 编译器版本或固定路径" >&2
    exit 64
  fi
  /usr/local/bin/chaimir-init-svm
  set +e
  forge test >"${RESULT_STDOUT}" 2>&1
  status=$?
  set -e
  exec /usr/local/bin/normalize-result --mode exit-code --exit-code "${status}" --source foundry --stdout "${RESULT_STDOUT}"
fi

if [ -f hardhat.config.js ] || [ -f hardhat.config.ts ]; then
  if [ -L node_modules ]; then
    rm -f node_modules
  fi
  mkdir -p node_modules/.bin
  rm -rf node_modules/hardhat node_modules/.bin/hardhat
  ln -s /opt/chaimir/evm-hardhat/node_modules/hardhat node_modules/hardhat
  ln -s /opt/chaimir/evm-hardhat/node_modules/.bin/hardhat node_modules/.bin/hardhat
  hardhat_config="$(pwd)/$(if [ -f hardhat.config.js ]; then printf '%s' hardhat.config.js; else printf '%s' hardhat.config.ts; fi)"
  hardhat_wrapper="$(pwd)/.chaimir-hardhat-offline-wrapper.mjs"
  cp /opt/chaimir/testcase-evm/hardhat-offline-wrapper.mjs "${hardhat_wrapper}"
  set +e
  CHAIMIR_HARDHAT_ORIGINAL_CONFIG="${hardhat_config}" \
    ./node_modules/.bin/hardhat --config "${hardhat_wrapper}" test >"${RESULT_STDOUT}" 2>&1
  status=$?
  set -e
  rm -f "${hardhat_wrapper}"
  exec /usr/local/bin/normalize-result --mode exit-code --exit-code "${status}" --source hardhat --stdout "${RESULT_STDOUT}"
fi

echo "未发现 Foundry 或 Hardhat 测试项目" >&2
exit 64

# Anvil 原生动作共用同一套目标解析、交易和回执契约。
action="${1:-}"
: "${CHAIMIR_CHAIN_RPC_URL:?CHAIMIR_CHAIN_RPC_URL is required}"
: "${CHAIMIR_CHAIN_STATE_DIR:?CHAIMIR_CHAIN_STATE_DIR is required}"
: "${FOUNDRY_TRANSACTION_TIMEOUT:?FOUNDRY_TRANSACTION_TIMEOUT is required}"
rpc_url="$CHAIMIR_CHAIN_RPC_URL"
state_dir="$CHAIMIR_CHAIN_STATE_DIR/deployments"
last_contract_file="$state_dir/last-contract-address"
contracts_dir="$state_dir/contracts"

fail() {
  printf '%s\n' "$1" >&2
  exit "${2:-1}"
}

case "$FOUNDRY_TRANSACTION_TIMEOUT" in
  ''|*[!0-9]*) fail "FOUNDRY_TRANSACTION_TIMEOUT must be a positive integer" 22 ;;
esac
[ "$FOUNDRY_TRANSACTION_TIMEOUT" -gt 0 ] || fail "FOUNDRY_TRANSACTION_TIMEOUT must be positive" 22

deployment_address() {
  [ -f "$1" ] || fail "target_ref has no previous deployment" 66
  jq -eRrs 'select(test("^0x[0-9a-fA-F]{40}\\z") and . != "0x0000000000000000000000000000000000000000")' "$1" || fail "invalid deployment address" 66
}

read_payload() {
  payload="$(cat)"
  [ -n "$payload" ] || payload='{}'
  printf '%s' "$payload" | jq -ces '
    def valid_ref: type == "string" and test("^[A-Za-z0-9._-]{1,255}\\z") and . != "." and . != "..";
    if length == 1 then .[0] |
      if type == "object"
        and (if has("contract_ref") then (.contract_ref | valid_ref) else true end)
        and (if has("target_ref") then (.target_ref | valid_ref) and (has("to") | not) else true end)
        and (if has("to") then (.to | type == "string" and test("^0x[0-9a-fA-F]{40}\\z")) else true end)
        and (if has("constructor_args") then (.constructor_args | type == "array" and all(.[]; .type == "address" and (.target_ref | valid_ref))) else true end)
        and (if has("compile") then (.compile | type == "boolean") else true end)
        and (if has("expect_revert") then (.expect_revert | type == "boolean") else true end)
      then . else error("invalid action payload") end
    else error("expected one action payload") end' || fail "动作载荷、目标或部署引用无效" 22
}

json_string() {
  jq -r "$1 | if . == null then empty elif type == \"string\" then . else error(\"expected string\") end"
}

json_quantity() {
  jq -r "$1 | if . == null then empty elif type == \"string\" then . elif type == \"number\" and . >= 0 and floor == . then tostring else error(\"expected unsigned quantity\") end"
}

require_receipt() {
  jq -ces --arg status "$1" '
    if length == 1 then .[0] |
      if type == "object" and .status == $status
        and (.transactionHash | type == "string" and test("^0x[0-9a-fA-F]{64}$"))
      then . else error("unexpected transaction receipt") end
    else error("expected one transaction receipt") end' || fail "交易执行状态或回执无效" 70
}

send_transaction() {
  # 历史源不提供 eth_feeHistory，普通链保留 Cast 默认估算。
  if [ -n "${CHAIMIR_EVM_FORK_RPC_URL:-}" ]; then
    set -- --legacy "$@"
  fi
  cast send --rpc-url "$rpc_url" --timeout "$FOUNDRY_TRANSACTION_TIMEOUT" --json "$@"
}

record_deployment() {
  output="$(printf '%s' "$1" | require_receipt '0x1')"
  address="$(printf '%s' "$output" | jq -er '.contractAddress | select(type == "string" and test("^0x[0-9a-fA-F]{40}$") and . != "0x0000000000000000000000000000000000000000")')" || fail "deploy did not return a valid contract address" 70
  mkdir -p "$state_dir"
  printf '%s' "$address" > "$last_contract_file"
  if [ -n "$contract_ref" ]; then
    mkdir -p "$contracts_dir"
    printf '%s' "$address" > "$contracts_dir/$contract_ref"
  fi
  jq -cn --arg contract_address "$address" --argjson receipt "$output" \
    '{contract_address:$contract_address,receipt:$receipt}'
}

transaction_target() {
  to="$(printf '%s' "$payload" | json_string '.to')"
  target_ref="$(printf '%s' "$payload" | json_string '.target_ref')"
  if [ -n "$target_ref" ]; then
    to="$(deployment_address "$contracts_dir/$target_ref")"
  elif [ -z "$to" ] && [ -f "$last_contract_file" ]; then
    to="$(deployment_address "$last_contract_file")"
  fi
  [ -n "$to" ] || fail "tx payload requires to or a previous deployment" 22
  data="$(printf '%s' "$payload" | json_string '.data')"
  [ -n "$data" ] || fail "tx payload requires data" 22
  value="$(printf '%s' "$payload" | json_quantity '.value')"
}

send_call() {
  status="$1"
  shift
  if [ -n "$value" ]; then set -- "$@" --value "$value"; fi
  output="$(send_transaction "$@" "$to" "$data")"
  receipt="$(printf '%s' "$output" | require_receipt "$status")"
  jq -cen --argjson receipt "$receipt" --arg target "$to" '
    if ($receipt.to | ascii_downcase) == ($target | ascii_downcase) then {receipt:$receipt}
    else error("unexpected transaction target") end' || fail "交易回执目标不符" 70
}

query_chain() {
  case "$target" in
    latest|blockNumber)
      value="$(cast block-number --rpc-url "$rpc_url")"
      jq -cn --arg target "$target" --arg block_number "$value" '{target:$target,block_number:$block_number}'
      ;;
    chainId)
      value="$(cast chain-id --rpc-url "$rpc_url")"
      jq -cn --arg target "$target" --arg chain_id "$value" '{target:$target,chain_id:$chain_id}'
      ;;
    balance:*)
      address="${target#balance:}"
      value="$(cast balance --rpc-url "$rpc_url" "$address")"
      jq -cn --arg target "$target" --arg balance "$value" '{target:$target,balance:$balance}'
      ;;
    code:*)
      address="${target#code:}"
      value="$(cast code --rpc-url "$rpc_url" "$address")"
      jq -cn --arg target "$target" --arg code "$value" '{target:$target,code:$code}'
      ;;
    *) fail "unsupported query target" 22 ;;
  esac
}

payload="$(read_payload)"
case "$action" in
  deploy)
    contract_ref="$(printf '%s' "$payload" | json_string '.contract_ref')"
    ;;
  tx)
    if printf '%s' "$payload" | jq -e 'has("raw_transaction")' >/dev/null; then
      raw_transaction="$(printf '%s' "$payload" | jq -er 'if keys == ["raw_transaction"] and (.raw_transaction | type == "string" and test("^0x([0-9a-fA-F]{2})+$")) then .raw_transaction else error("invalid signed transaction payload") end')" || fail "raw_transaction must be the only field and contain non-empty hex bytes" 22
      output="$(timeout --signal=KILL "$FOUNDRY_TRANSACTION_TIMEOUT" cast publish --rpc-url "$rpc_url" --json "$raw_transaction")"
      output="$(printf '%s' "$output" | require_receipt '0x1')"
      jq -cn --argjson receipt "$output" '{receipt:$receipt}'
      exit 0
    fi
    transaction_target
    ;;
  query)
    target="$(printf '%s' "$payload" | json_string '.target')"
    [ -n "$target" ] || fail "query target is required" 22
    ;;
esac

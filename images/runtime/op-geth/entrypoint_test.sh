#!/usr/bin/env bash
set -euo pipefail

entrypoint=$(realpath "${1:?pass the compiled entrypoint}")
root=$(mktemp -d)
trap 'rm -rf -- "$root"' EXIT

export OP_GETH_DATA_DIR="$root/state"
export OP_GETH_GENESIS_PATH="$root/genesis.json"
export OP_GETH_ENGINE_PORT=8551 OP_GETH_RPC_PORT=8545
export OP_GETH_JWT_SECRET=$(printf '%064d' 0)
export CALLS="$root/calls"
export PATH="$root:$PATH"
printf '{}\n' > "$OP_GETH_GENESIS_PATH"
cat > "$root/geth" <<'GETH'
#!/usr/bin/env bash
set -euo pipefail
if [[ $1 == init ]]; then
  printf 'init\n' >> "$CALLS"
  exit "${INIT_STATUS:-0}"
fi
printf 'serve %s\n' "$$" >> "$CALLS"
exit 37
GETH
chmod +x "$root/geth"

run() {
  local expected_status=$1 expected_calls=$2 status=0 pid
  : > "$CALLS"
  "$entrypoint" > "$root/output" 2>&1 &
  pid=$!
  wait "$pid" || status=$?
  if [[ $status != "$expected_status" || $(< "$CALLS") != "${expected_calls/PID/$pid}" ]]; then
    printf 'entrypoint PID=%s, status=%s (want %s); geth calls:\n' "$pid" "$status" "$expected_status" >&2
    cat "$CALLS" "$root/output" >&2
    return 1
  fi
}

INIT_STATUS=9 run 2 init
marker="$OP_GETH_DATA_DIR/chaimir-genesis-initialized"
[[ ! -e "$marker" ]]
run 37 $'init\nserve PID'
[[ $(< "$marker") == "$(sha256sum < "$OP_GETH_GENESIS_PATH" | cut -d ' ' -f1)" ]]
run 37 'serve PID'
printf '{"changed":true}\n' > "$OP_GETH_GENESIS_PATH"
run 2 ''
grep -Fq 'does not match the initialized runtime state' "$root/output"
echo 'PASS OP Geth initialization, restart, genesis mismatch and process handoff'

#!/usr/bin/env bash
set -euo pipefail

entrypoint=${1:-$(dirname "$0")/entrypoint.sh}
root=$(mktemp -d)
pid=
cleanup_fixture() {
  local name
  if [[ -n "$pid" ]]; then
    kill -TERM "$pid" 2>/dev/null || true
    for name in orderer peer getinfo; do
      if [[ -s "$root/$name.pid" ]]; then
        kill -TERM "$(< "$root/$name.pid")" 2>/dev/null || true
      fi
    done
    wait "$pid" 2>/dev/null || true
  fi
  rm -rf -- "$root"
}
trap cleanup_fixture EXIT
export TEST_ROOT="$root"
export REAL_SLEEP=$(command -v sleep)
export CHAIMIR_FABRIC_CHANNEL=chaimir
export PATH="$root/bin:$PATH"
mkdir "$root/bin" "$root/config"
touch "$root/config/"{core,orderer}.yaml
# Redirect fixed paths into the fixture without introducing production flags.
sed -e 's|^ROOT=/runtime-state/fabric$|ROOT=${TEST_ROOT}/state|' \
    -e 's|/etc/hyperledger/fabric/|${TEST_ROOT}/config/|g' "$entrypoint" > "$root/entrypoint"

cat > "$root/bin/fixture" <<'FIXTURE'
#!/usr/bin/env bash
set -euo pipefail
state="$TEST_ROOT/state"
case "${0##*/} ${1-} ${2-}" in
  'sleep '*) exec "$REAL_SLEEP" 0.05 ;;
  'configtxgen '*) printf 'block\n' > "${!#}" ;;
  'cryptogen '*)
    cd "$state"
    while IFS='=' read -r _ path; do
      path=${path/\$\{CRYPTO_ROOT\}/crypto}
      mkdir -p "${path%/*}"
      touch "$path"
    done < <(grep -E '^[A-Z_]+=(.*\.(crt|pem|key))$' "$TEST_ROOT/entrypoint")
    ;;
  'orderer  '| 'peer node start')
    name=${0##*/}
    trap 'printf "stopped\n" > "$TEST_ROOT/$name.stopped"; exit 0' TERM
    if [[ ${FAIL_EARLY:-} == "$name" ]]; then exit 37; fi
    printf '%s\n' "$BASHPID" > "$TEST_ROOT/$name.pid"
    while [[ -d "$TEST_ROOT" && ! -f "$TEST_ROOT/$name.exit" ]]; do "$REAL_SLEEP" 0.05; done
    [[ -d "$TEST_ROOT" ]] && exit "$(< "$TEST_ROOT/$name.exit")"
    ;;
  'peer channel fetch')
    [[ $3 == 0 && -f "$state/orderer-channel" ]]
    [[ $* == *'--tls --cafile '* && $* == *'--clientauth --certfile '* ]]
    echo fetch >> "$TEST_ROOT/calls"
    printf 'block\n' > "$4"
    ;;
  'peer channel create')
    [[ $* == *'--tls --cafile '* && $* == *'--clientauth --certfile '* ]]
    while [[ $1 != --outputBlock ]]; do shift; done
    echo create >> "$TEST_ROOT/calls"
    [[ ! -e "$state/orderer-channel" ]]
    touch "$state/orderer-channel"
    if [[ ${INTERRUPT_CREATE:-0} == 1 ]]; then
      printf 'partial\n' > "$2"
      exit 37
    fi
    printf 'block\n' > "$2"
    ;;
  'peer channel join')
    echo join >> "$TEST_ROOT/calls"
    [[ ${FAIL_JOIN:-0} == 0 ]]
    [[ $3 == -b && $(< "$4") == block ]]
    touch "$state/joined"
    ;;
  'peer channel getinfo')
    [[ $3 == -c && $4 == "$CHAIMIR_FABRIC_CHANNEL" ]]
    if [[ ${STALL_GETINFO:-0} == 1 ]]; then
      trap 'exit 0' TERM
      printf '%s\n' "$BASHPID" > "$TEST_ROOT/getinfo.pid"
      while [[ -d "$TEST_ROOT" ]]; do "$REAL_SLEEP" 0.05; done
      exit 1
    fi
    [[ -f "$state/joined" ]]
    touch "$TEST_ROOT/readable"
    ;;
  'peer version ') echo 'fake peer version' ;;
  *) exit 99 ;;
esac
FIXTURE
for cmd in sleep configtxgen cryptogen orderer peer; do
  cp "$root/bin/fixture" "$root/bin/$cmd"
  chmod +x "$root/bin/$cmd"
done

run() {
  rm -f -- "$root/"{readable,peer.exit,peer.pid,peer.stopped,orderer.exit,orderer.pid,orderer.stopped,calls}
  bash "$root/entrypoint" > "$root/output" 2>&1 &
  pid=$!
}

await() {
  local i
  for ((i=0; i<240; i++)); do
    if [[ -f "$1" ]]; then return; fi
    if ! kill -0 "$pid" 2>/dev/null; then break; fi
    "$REAL_SLEEP" 0.05
  done
  echo "Missing marker: $1" >&2
  cat "$root/output" >&2
  return 1
}

expect_exit() {
  local want=$1 status=0 i name
  for ((i=0; i<240; i++)); do
    if ! kill -0 "$pid" 2>/dev/null; then break; fi
    "$REAL_SLEEP" 0.05
  done
  if kill -0 "$pid" 2>/dev/null; then
    echo "Entrypoint did not exit (wanted status $want)" >&2
    cat "$root/output" >&2
    return 1
  fi
  wait "$pid" || status=$?
  pid=
  if [[ $status != "$want" ]]; then
    echo "Entrypoint exited $status (wanted $want)" >&2
    cat "$root/output" >&2
    return 1
  fi
  for name in orderer peer getinfo; do
    if [[ -f "$root/$name.pid" ]] && kill -0 "$(< "$root/$name.pid")" 2>/dev/null; then
      echo "$name survived the entrypoint" >&2
      return 1
    fi
  done
}

[[ $(bash "$root/entrypoint" peer version) == 'fake peer version' && ! -e "$root/state" ]]
run
await "$root/state/joined"
[[ $(< "$root/calls") == $'create\njoin' ]]
# Let the old single-child wait start before terminating the orderer.
"$REAL_SLEEP" 0.2
printf '37\n' > "$root/orderer.exit"
expect_exit 37
[[ -f "$root/peer.stopped" ]]

run
await "$root/readable"
[[ ! -e "$root/calls" ]]
printf '0\n' > "$root/peer.exit"
expect_exit 1
[[ -f "$root/orderer.stopped" ]]

run
await "$root/readable"
kill -TERM "$pid"
expect_exit 143
[[ -f "$root/orderer.stopped" && -f "$root/peer.stopped" ]]

for name in orderer peer; do
  FAIL_EARLY=$name run
  expect_exit 37
done

rm -- "$root/state/joined" "$root/state/orderer-channel"
rm -f -- "$root/state/channel.block"
INTERRUPT_CREATE=1 run
await "$root/readable"
[[ $(< "$root/calls") == $'create\nfetch\njoin' ]]
kill -TERM "$pid"
expect_exit 143

# A killed container can leave a partial file while the orderer retains its ledger.
rm -- "$root/state/joined"
printf 'partial\n' > "$root/state/channel.block"
run
await "$root/readable"
[[ $(< "$root/calls") == $'fetch\njoin' ]]
kill -TERM "$pid"
expect_exit 143
[[ ! -e "$root/state/channel.block" ]]

rm -- "$root/state/joined"
FAIL_JOIN=1 run
expect_exit 1
[[ ! -e "$root/state/channel.block" && ! -e "$root/readable" ]]
grep -Fq 'cannot read channel chaimir' "$root/output"

STALL_GETINFO=1 run
await "$root/getinfo.pid"
kill -TERM "$pid"
expect_exit 143
[[ -f "$root/orderer.stopped" && -f "$root/peer.stopped" ]]
echo 'PASS Fabric child exit, stop, bootstrap failure and restart'

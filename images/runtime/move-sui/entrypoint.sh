#!/usr/bin/env sh
# 本脚本启动 Sui 单节点教学网络。
set -eu
: "${CHAIMIR_SUI_CONFIG_DIR:?CHAIMIR_SUI_CONFIG_DIR is required}"

export SUI_CONFIG_DIR="$CHAIMIR_SUI_CONFIG_DIR"
if [ ! -f "$SUI_CONFIG_DIR/network.yaml" ]; then
  for item in "$SUI_CONFIG_DIR"/* "$SUI_CONFIG_DIR"/.[!.]* "$SUI_CONFIG_DIR"/..?*; do
    if [ -e "$item" ] || [ -L "$item" ]; then
      echo "Sui state exists but network.yaml is missing" >&2
      exit 1
    fi
  done
  sui genesis --with-faucet
fi
exec sui start --with-faucet --network.config "$SUI_CONFIG_DIR"

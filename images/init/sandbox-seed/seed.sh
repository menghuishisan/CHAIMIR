#!/usr/bin/env sh
# 本脚本把公开初始化素材复制到学生工作区。
set -eu

: "${CHAIMIR_SEED_SOURCE:?CHAIMIR_SEED_SOURCE is required}"
: "${CHAIMIR_SEED_TARGET:?CHAIMIR_SEED_TARGET is required}"
SOURCE_DIR=${CHAIMIR_SEED_SOURCE}
TARGET_DIR=${CHAIMIR_SEED_TARGET}

while [ "$SOURCE_DIR" != / ] && [ "${SOURCE_DIR%/}" != "$SOURCE_DIR" ]; do SOURCE_DIR=${SOURCE_DIR%/}; done
if [ ! -d "$SOURCE_DIR" ]; then
  echo "seed source not found: $SOURCE_DIR" >&2
  exit 64
fi

case "$TARGET_DIR" in
  /workspace|/workspace/*) ;;
  *)
    echo "seed target must be under /workspace" >&2
    exit 66
    ;;
esac

# The init container owns the target before any student process starts.
case "/$TARGET_DIR/" in
  */../*|*/./*) echo "seed target must be a canonical workspace path" >&2; exit 66 ;;
esac
if ! invalid=$(find "$SOURCE_DIR" ! -type d ! -type f -print) || [ -n "$invalid" ] || [ -L "$SOURCE_DIR" ]; then
  echo "seed source must contain only regular files and directories" >&2
  exit 65
fi

while [ "${TARGET_DIR%/}" != "$TARGET_DIR" ]; do TARGET_DIR=${TARGET_DIR%/}; done
parent=$TARGET_DIR
while [ "$parent" != / ]; do
  if [ -L "$parent" ]; then
    echo "seed target contains a symlink" >&2
    exit 66
  fi
  parent=$(dirname "$parent")
done
if [ ! -d /workspace ] || [ -L /workspace ]; then
  echo "missing workspace directory" >&2
  exit 66
fi
mkdir -p "$TARGET_DIR"
if ! invalid=$(find "$TARGET_DIR" ! -type d ! -type f -print) || [ -n "$invalid" ]; then
  echo "seed target must contain only regular files and directories" >&2
  exit 66
fi
cp -R "$SOURCE_DIR"/. "$TARGET_DIR"/

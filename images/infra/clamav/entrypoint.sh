#!/bin/sh
set -eu

export CLAMAV_NO_MILTERD=true
export CLAMD_STARTUP_TIMEOUT=600

# The pinned upstream entrypoint supervises clamd and continuously refreshes
# signatures with freshclam. Keep the platform-specific entrypoint thin.
exec /init-unprivileged

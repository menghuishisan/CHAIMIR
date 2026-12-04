#!/bin/sh
set -eu
: "${NATS_TOKEN:?NATS_TOKEN is required}"
exec /usr/local/bin/nats-server -js -sd /data -m 8222 --auth "${NATS_TOKEN}"

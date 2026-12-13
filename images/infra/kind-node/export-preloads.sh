#!/bin/sh
set -eu
if [ "$#" -ne 2 ] || [ ! -s "$1" ] || [ ! -d "$2" ]; then
    echo 'usage: export-preloads INVENTORY OUTPUT_DIRECTORY' >&2
    exit 2
fi
containerd --config /dev/null > /tmp/containerd-export.log 2>&1 &
export_pid=$!
trap 'kill "$export_pid"; wait "$export_pid" || true' EXIT
for attempt in $(seq 1 30); do
    if ctr info >/dev/null 2>&1; then break; fi
    sleep 1
done
if ! ctr info >/dev/null 2>&1; then
    cat /tmp/containerd-export.log >&2
    exit 1
fi
: > /tmp/preloads-expected.refs
while read -r reference digest; do
    actual_digest=$(ctr --namespace k8s.io images list "name==$reference" | awk 'NR == 2 {print $3}')
    if [ "$actual_digest" != "$digest" ]; then
        echo "preload digest mismatch: $reference expected=$digest actual=$actual_digest" >&2
        exit 1
    fi
    canonical="${reference%:*}@$digest"
    actual_digest=$(ctr --namespace k8s.io images list "name==$canonical" | awk 'NR == 2 {print $3}')
    if [ "$actual_digest" != "$digest" ]; then
        echo "canonical preload digest mismatch: $canonical actual=$actual_digest" >&2
        exit 1
    fi
    printf '%s\n%s\n' "$reference" "$canonical" >> /tmp/preloads-expected.refs
done < "$1"
sort -o /tmp/preloads-expected.refs /tmp/preloads-expected.refs
ctr --namespace k8s.io images list --quiet | grep -v '^sha256:' | sort > /tmp/preloads-actual.refs
diff -u /tmp/preloads-expected.refs /tmp/preloads-actual.refs
index=0
while read -r reference digest; do
    index=$((index + 1))
    ctr --namespace k8s.io images export --local --all-platforms "$2/$index.tar" "$reference"
done < "$1"
cp "$1" "$2/preload-images.lock"

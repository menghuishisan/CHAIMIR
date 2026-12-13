#!/bin/sh
set -eu
containerd > /tmp/containerd-build.log 2>&1 &
node_containerd_pid=$!
trap 'kill "$node_containerd_pid"; wait "$node_containerd_pid" || true; rm /tmp/containerd-build.log' EXIT
for attempt in $(seq 1 30); do
    if ctr info >/dev/null 2>&1; then break; fi
    sleep 1
done
if ! ctr info >/dev/null 2>&1; then
    cat /tmp/containerd-build.log >&2
    exit 1
fi
for archive in /preloads/*.tar; do
    ctr --namespace k8s.io images import --local --label=io.cri-containerd.pinned=pinned --all-platforms --no-unpack "$archive"
done
: > /tmp/preloads-expected.refs
while read -r reference digest; do
    actual_digest=$(ctr --namespace k8s.io images list "name==$reference" | awk 'NR == 2 {print $3}')
    if [ "$actual_digest" != "$digest" ]; then
        echo "preload digest mismatch: $reference expected=$digest actual=$actual_digest" >&2
        exit 1
    fi
    repository=${reference%:*}
    canonical="$repository@$digest"
    ctr --namespace k8s.io images tag "$reference" "$canonical"
    printf '%s\n%s\n' "$reference" "$canonical" >> /tmp/preloads-expected.refs
    escaped_reference=$(printf '%s' "$reference" | sed 's/[.[\*^$\\]/\\&/g')
    sed -i "s|$escaped_reference|$canonical|g" /kind/manifests/default-storage.yaml
done < /kind/preload-images.lock
sort -o /tmp/preloads-expected.refs /tmp/preloads-expected.refs
ctr --namespace k8s.io images list --quiet | grep -v '^sha256:' | sort > /tmp/preloads-actual.refs
diff -u /tmp/preloads-expected.refs /tmp/preloads-actual.refs
rm /tmp/preloads-expected.refs /tmp/preloads-actual.refs

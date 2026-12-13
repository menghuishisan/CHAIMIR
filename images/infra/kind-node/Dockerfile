# Kind 原生节点格式;安全重建不在运行节点中覆盖程序。
ARG GO_BUILDER_IMAGE=invalid.invalid/base/go-builder:required
FROM ${GO_BUILDER_IMAGE} AS kind-files
ADD --checksum=sha256:8b00b127eb567f30b028cb032d236d990404e9fd83ce7798db7f9c7a305fab34 https://codeload.github.com/kubernetes-sigs/kind/tar.gz/refs/tags/v0.33.0 /tmp/kind.tar.gz
USER 0
RUN mkdir /kind-source && tar -xzf /tmp/kind.tar.gz --strip-components=1 -C /kind-source

FROM ubuntu:26.04@sha256:a8417def3fc37c2d8cf513fe69ef871d415a45a27847779fae461c5047710edd AS node-packages
ARG APT_MIRROR=http://archive.ubuntu.com/ubuntu
ARG APT_SECURITY_MIRROR=http://security.ubuntu.com/ubuntu
COPY ubuntu-packages.lock /tmp/ubuntu-packages.lock
RUN sed -i "s|http://archive.ubuntu.com/ubuntu/|${APT_MIRROR}/|; s|http://security.ubuntu.com/ubuntu/|${APT_SECURITY_MIRROR}/|; s/ resolute-backports//; s/main universe restricted multiverse/main universe/" /etc/apt/sources.list.d/ubuntu.sources \
    && apt-get -o APT::Update::Error-Mode=any -o Acquire::Retries=3 -o Acquire::By-Hash=force update \
    && for attempt in 1 2 3 4 5; do \
         if DEBIAN_FRONTEND=noninteractive xargs -r apt-get -o Acquire::Retries=5 install -y --no-install-recommends < /tmp/ubuntu-packages.lock; then \
           break; \
         fi; \
         if [ "$attempt" -eq 5 ]; then exit 1; fi; \
         sleep "$((attempt * 3))"; \
       done \
    && dpkg-query -W -f='${binary:Package}=${Version}\n' | sed 's/:amd64=/=/; s/:arm64=/=/' | sort > /tmp/installed.lock \
    && sort /tmp/ubuntu-packages.lock > /tmp/expected.lock && diff -u /tmp/expected.lock /tmp/installed.lock \
    && apt-get clean && rm -rf /var/lib/apt/lists/* /tmp/ubuntu-packages.lock /tmp/installed.lock /tmp/expected.lock

FROM node-packages AS node-os
COPY --from=kind-files --chmod=0755 /kind-source/images/base/files/usr/local/bin/ /usr/local/bin/
COPY --from=kind-files --chmod=0644 /kind-source/images/base/files/kind/ /kind/
COPY --from=kind-files --chmod=0755 /kind-source/images/base/files/kind/bin/ /kind/bin/
COPY --from=kind-files --chmod=0644 /kind-source/images/base/files/LICENSES/ /LICENSES/
COPY --from=kind-files --chmod=0644 /kind-source/images/base/files/etc/ /etc/
RUN chmod 0755 /kind /kind/bin \
    && find /lib/systemd/system/sysinit.target.wants/ -name systemd-tmpfiles-setup.service -delete \
    && rm -f /lib/systemd/system/multi-user.target.wants/* /etc/systemd/system/*.wants/* \
         /lib/systemd/system/local-fs.target.wants/* /lib/systemd/system/sockets.target.wants/*udev* \
         /lib/systemd/system/sockets.target.wants/*initctl* /lib/systemd/system/basic.target.wants/* \
    && printf '\nReadKMsg=no\n' >> /etc/systemd/journald.conf \
    && ln -s /usr/lib/systemd/systemd /sbin/init \
    && systemctl enable kubelet.service containerd.service undo-mount-hacks.service \
    && systemctl mask systemd-binfmt.service \
    && mkdir -p /etc/kubernetes/manifests /opt/cni/bin

FROM ${GO_BUILDER_IMAGE} AS kubernetes-build
ARG TARGETARCH
ARG HTTP_PROXY
ARG HTTPS_PROXY
ARG NO_PROXY
ARG GO_MODULE_PROXY=
ENV GOMAXPROCS=2 GOTOOLCHAIN=local GOWORK=off CGO_ENABLED=0 GODEBUG=http2client=0
ADD --chown=1000:1000 --checksum=sha256:82fb67ec4ecba138357b456ac8ba0c3f5720dc50d3367a4a3a6c5a8a4ceb353a https://codeload.github.com/kubernetes/kubernetes/tar.gz/refs/tags/v1.36.8 /tmp/kubernetes.tar.gz
RUN mkdir /src/kubernetes && tar -xzf /tmp/kubernetes.tar.gz --strip-components=1 -C /src/kubernetes && rm /tmp/kubernetes.tar.gz
WORKDIR /src/kubernetes
COPY kubernetes-security-deps.patch /tmp/
RUN git apply --check /tmp/kubernetes-security-deps.patch && git apply /tmp/kubernetes-security-deps.patch
RUN --mount=type=cache,target=/go/pkg,uid=1000,gid=1000 \
    --mount=type=cache,target=/tmp/go-cache,uid=1000,gid=1000 \
    export http_proxy="${HTTP_PROXY}" https_proxy="${HTTPS_PROXY}" no_proxy="${NO_PROXY}" \
    && if [ -n "${GO_MODULE_PROXY}" ]; then export GOPROXY="${GO_MODULE_PROXY}"; fi \
    && sha256sum go.mod go.sum > /tmp/module-lock \
    && go mod download \
    && go test -mod=readonly -p 2 k8s.io/component-base/logs/kube-log-runner/... ./cmd/kubeadm/app/constants ./cmd/kubeadm/app/images \
    && GOOS=linux GOARCH="${TARGETARCH}" go build -mod=readonly -p 2 -trimpath -buildvcs=false \
         -ldflags '-s -w -X k8s.io/client-go/pkg/version.gitVersion=v1.36.8-chaimir.1 -X k8s.io/client-go/pkg/version.gitMajor=1 -X k8s.io/client-go/pkg/version.gitMinor=36 -X k8s.io/component-base/version.gitVersion=v1.36.8-chaimir.1 -X k8s.io/component-base/version.gitMajor=1 -X k8s.io/component-base/version.gitMinor=36 -X k8s.io/component-base/version.gitCommit=v1.36.8 -X k8s.io/component-base/version.gitTreeState=clean -X k8s.io/component-base/version.buildDate=2026-12-09T00:00:00Z' \
         -o /out/ ./cmd/kubeadm ./cmd/kubelet ./cmd/kubectl ./cmd/kube-apiserver ./cmd/kube-controller-manager ./cmd/kube-scheduler ./cmd/kube-proxy k8s.io/component-base/logs/kube-log-runner \
    && sha256sum -c /tmp/module-lock

FROM scratch AS kubernetes-artifact
COPY --from=kubernetes-build --chmod=0755 /out/ /usr/local/bin/
COPY --from=kubernetes-build /src/kubernetes/LICENSE /LICENSES/kubernetes/LICENSE

FROM ${GO_BUILDER_IMAGE} AS components-builder
USER 1000
ARG TARGETARCH
ARG GO_MODULE_PROXY=
ENV GOMAXPROCS=2 GOTOOLCHAIN=local GOWORK=off CGO_ENABLED=0 GODEBUG=http2client=0
WORKDIR /src

FROM components-builder AS etcd-build
COPY components/etcd/ ./
RUN --mount=type=cache,target=/go/pkg,uid=1000,gid=1000 \
    --mount=type=cache,target=/tmp/go-cache,uid=1000,gid=1000 \
    if [ -n "${GO_MODULE_PROXY}" ]; then export GOPROXY="${GO_MODULE_PROXY}"; fi \
    && sha256sum go.mod go.sum > /tmp/module-lock \
    && go mod download \
    && go list -m all > /tmp/modules \
    && awk '$1 ~ /^go[.]etcd[.]io\/etcd\// {count++; if ($2 != "v3.6.17") exit 1} END {if (count < 7) exit 1}' /tmp/modules \
    && go test -mod=readonly -p 2 go.etcd.io/etcd/api/v3/version go.etcd.io/etcd/server/v3/config \
    && export GOOS=linux GOARCH="${TARGETARCH}" \
    && go build -mod=readonly -p 2 -trimpath -buildvcs=false -ldflags '-s -w -X go.etcd.io/etcd/api/v3/version.GitSHA=0689586e360e2c6b46f95ad5634c25d5fa1683db' -o /out/etcd go.etcd.io/etcd/server/v3 \
    && go build -mod=readonly -p 2 -trimpath -buildvcs=false -ldflags '-s -w' -o /out/etcdctl go.etcd.io/etcd/etcdctl/v3 \
    && go build -mod=readonly -p 2 -trimpath -buildvcs=false -ldflags '-s -w' -o /out/etcdutl go.etcd.io/etcd/etcdutl/v3 \
    && cp /go/pkg/mod/go.etcd.io/etcd/server/v3@v3.6.17/LICENSE /out/etcd.LICENSE \
    && sha256sum -c /tmp/module-lock

FROM components-builder AS coredns-build
COPY components/coredns/ ./
RUN --mount=type=cache,target=/go/pkg,uid=1000,gid=1000 \
    --mount=type=cache,target=/tmp/go-cache,uid=1000,gid=1000 \
    if [ -n "${GO_MODULE_PROXY}" ]; then export GOPROXY="${GO_MODULE_PROXY}"; fi \
    && sha256sum go.mod go.sum > /tmp/module-lock \
    && go mod download \
    && go test -mod=readonly -p 2 github.com/coredns/coredns/core/dnsserver \
    && export GOOS=linux GOARCH="${TARGETARCH}" \
    && go build -mod=readonly -p 2 -trimpath -buildvcs=false -ldflags '-s -w' -o /out/coredns github.com/coredns/coredns \
    && cp /go/pkg/mod/github.com/coredns/coredns@v1.15.0/LICENSE /out/coredns.LICENSE \
    && sha256sum -c /tmp/module-lock

FROM components-builder AS local-path-build
COPY components/local-path-provisioner/ ./
RUN --mount=type=cache,target=/go/pkg,uid=1000,gid=1000 \
    --mount=type=cache,target=/tmp/go-cache,uid=1000,gid=1000 \
    if [ -n "${GO_MODULE_PROXY}" ]; then export GOPROXY="${GO_MODULE_PROXY}"; fi \
    && sha256sum go.mod go.sum > /tmp/module-lock \
    && go mod download \
    && GOOS=linux GOARCH="${TARGETARCH}" go build -mod=readonly -p 2 -trimpath -buildvcs=false -ldflags '-s -w -X main.VERSION=v0.0.38' -o /out/local-path-provisioner github.com/rancher/local-path-provisioner \
    && cp /go/pkg/mod/github.com/rancher/local-path-provisioner@v0.0.38/LICENSE /out/local-path-provisioner.LICENSE \
    && sha256sum -c /tmp/module-lock

FROM scratch AS components-artifact
COPY --from=etcd-build /out/ /
COPY --from=coredns-build /out/ /
COPY --from=local-path-build /out/ /

FROM ${GO_BUILDER_IMAGE} AS preload-build
USER 1000
ARG TARGETARCH
ARG GO_MODULE_PROXY=
ENV GOMAXPROCS=2 GOTOOLCHAIN=local GODEBUG=http2client=0 CGO_ENABLED=0
WORKDIR /src/oci
COPY oci/ ./
COPY --from=kind-files --chown=1000:1000 /kind-source/pkg/build/nodeimage/const_storage.go ./native-storage.go
RUN sed -i 's/^package nodeimage$/package main/' native-storage.go
RUN sed -i 's|docker.io/kindest/local-path-provisioner:v20260820-69b56db7|registry.chaimir.io/infra/local-path-provisioner:v0.0.38|g; s|docker.io/kindest/local-path-helper:v20260131-7181c60a|registry.chaimir.io/infra/local-path-helper:ubuntu-26.04|g' native-storage.go
RUN --mount=type=cache,target=/go/pkg,uid=1000,gid=1000 \
    --mount=type=cache,target=/tmp/go-cache,uid=1000,gid=1000 \
    if [ -n "${GO_MODULE_PROXY}" ]; then export GOPROXY="${GO_MODULE_PROXY}"; fi \
    && sha256sum go.mod go.sum > /tmp/module-lock \
    && go build -mod=readonly -p 2 -trimpath -buildvcs=false -ldflags '-s -w' -o /tmp/node-oci . \
    && sha256sum -c /tmp/module-lock
COPY --from=kubernetes-build /out/ /kubernetes/
COPY --from=kubernetes-build /src/kubernetes/LICENSE /kubernetes/LICENSE
COPY --from=components-artifact / /components/
COPY preload-images.lock /tmp/preload-images.lock
COPY --from=node-packages / /proxy-root/
USER 0
RUN tar -C /proxy-root --numeric-owner -cf /tmp/proxy-root.tar . \
    && /tmp/node-oci -arch "${TARGETARCH}" -version v1.36.8 -binaries /kubernetes \
         -components /components -proxy-root /tmp/proxy-root.tar -lock /tmp/preload-images.lock -output /out

FROM scratch AS preload-artifact
COPY --from=preload-build /out/ /

FROM ${GO_BUILDER_IMAGE} AS containerd-build
ARG TARGETARCH
ARG HTTP_PROXY
ARG HTTPS_PROXY
ARG NO_PROXY
ARG GO_MODULE_PROXY=
ENV GOMAXPROCS=2 GOTOOLCHAIN=local CGO_ENABLED=0 GODEBUG=http2client=0
ADD --chown=1000:1000 --checksum=sha256:e57da2563c8cc40134cf0123c1acfa50eac33f564159baef1e0e3603f9280191 https://codeload.github.com/containerd/containerd/tar.gz/refs/tags/v2.3.8 /tmp/containerd.tar.gz
RUN mkdir /src/containerd && tar -xzf /tmp/containerd.tar.gz --strip-components=1 -C /src/containerd && rm /tmp/containerd.tar.gz
WORKDIR /src/containerd
COPY containerd-security-deps.patch /tmp/
RUN git apply --check /tmp/containerd-security-deps.patch && git apply /tmp/containerd-security-deps.patch
RUN --mount=type=cache,target=/go/pkg,uid=1000,gid=1000 \
    --mount=type=cache,target=/tmp/go-cache,uid=1000,gid=1000 \
    export http_proxy="${HTTP_PROXY}" https_proxy="${HTTPS_PROXY}" no_proxy="${NO_PROXY}" \
    && if [ -n "${GO_MODULE_PROXY}" ]; then export GOPROXY="${GO_MODULE_PROXY}"; fi \
    && sha256sum go.mod go.sum > /tmp/module-lock \
    && go mod download \
    && GODEBUG= GOFLAGS=-mod=readonly GOOS=linux GOARCH="${TARGETARCH}" make bin/containerd bin/ctr bin/containerd-shim-runc-v2 \
         STATIC=1 VERSION=v2.3.8-chaimir.1 REVISION=v2.3.8 \
         GO_GCFLAGS= PACKAGES= API_PACKAGES= TEST_REQUIRES_ROOT_PACKAGES= \
         BUILDTAGS='no_aufs no_zfs no_btrfs no_devmapper' \
         GO_BUILD_FLAGS='-mod=readonly -p 2 -trimpath -buildvcs=false' EXTRA_LDFLAGS='-s -w' \
    && sha256sum -c /tmp/module-lock

FROM ${GO_BUILDER_IMAGE} AS fuse-build
ARG TARGETARCH
ARG HTTP_PROXY
ARG HTTPS_PROXY
ARG NO_PROXY
ARG GO_MODULE_PROXY=
ENV GOMAXPROCS=2 GOTOOLCHAIN=local CGO_ENABLED=0 GODEBUG=http2client=0
ADD --chown=1000:1000 --checksum=sha256:333aa97470d8d81ca89ad2da456fa9685c310b64787f46347bcd6d2bc518f0a9 https://codeload.github.com/containerd/fuse-overlayfs-snapshotter/tar.gz/refs/tags/v2.1.7 /tmp/fuse-snapshotter.tar.gz
RUN mkdir /src/fuse-snapshotter && tar -xzf /tmp/fuse-snapshotter.tar.gz --strip-components=1 -C /src/fuse-snapshotter && rm /tmp/fuse-snapshotter.tar.gz
WORKDIR /src/fuse-snapshotter
COPY fuse-security-deps.patch /tmp/
RUN git apply --check /tmp/fuse-security-deps.patch && git apply /tmp/fuse-security-deps.patch
RUN --mount=type=cache,target=/go/pkg,uid=1000,gid=1000 \
    --mount=type=cache,target=/tmp/go-cache,uid=1000,gid=1000 \
    export http_proxy="${HTTP_PROXY}" https_proxy="${HTTPS_PROXY}" no_proxy="${NO_PROXY}" \
    && if [ -n "${GO_MODULE_PROXY}" ]; then export GOPROXY="${GO_MODULE_PROXY}"; fi \
    && sha256sum go.mod go.sum > /tmp/module-lock \
    && go mod download \
    && GOFLAGS=-mod=readonly GOOS=linux GOARCH="${TARGETARCH}" go build -mod=readonly -p 2 -trimpath -buildvcs=false \
         -ldflags '-s -w -X github.com/containerd/fuse-overlayfs-snapshotter/v2/cmd/containerd-fuse-overlayfs-grpc/version.Version=v2.1.7-chaimir.1 -X github.com/containerd/fuse-overlayfs-snapshotter/v2/cmd/containerd-fuse-overlayfs-grpc/version.Revision=v2.1.7' \
         -o /out/containerd-fuse-overlayfs-grpc ./cmd/containerd-fuse-overlayfs-grpc \
    && sha256sum -c /tmp/module-lock

FROM fuse-build AS cni-build
ARG TARGETARCH
ARG HTTP_PROXY
ARG HTTPS_PROXY
ARG NO_PROXY
ARG GO_MODULE_PROXY=
ENV GOMAXPROCS=2 GOTOOLCHAIN=local CGO_ENABLED=0 GODEBUG=http2client=0
ADD --chown=1000:1000 --checksum=sha256:15a36f0a88e90704126d2d523a9704c4cab2439a4a19c9ac23961b31c2a311c6 https://codeload.github.com/containernetworking/plugins/tar.gz/refs/tags/v1.10.0 /tmp/cni-plugins.tar.gz
RUN mkdir /src/cni-plugins && tar -xzf /tmp/cni-plugins.tar.gz --strip-components=1 -C /src/cni-plugins && rm /tmp/cni-plugins.tar.gz
WORKDIR /src/cni-plugins
COPY cni-security-deps.patch /tmp/
RUN git apply --check /tmp/cni-security-deps.patch && git apply /tmp/cni-security-deps.patch
RUN --mount=type=cache,target=/go/pkg,uid=1000,gid=1000 \
    --mount=type=cache,target=/tmp/go-cache,uid=1000,gid=1000 \
    export http_proxy="${HTTP_PROXY}" https_proxy="${HTTPS_PROXY}" no_proxy="${NO_PROXY}" \
    && if [ -n "${GO_MODULE_PROXY}" ]; then export GOPROXY="${GO_MODULE_PROXY}"; fi \
    && sha256sum go.mod go.sum > /tmp/module-lock \
    && go mod download \
    && go test -mod=readonly -p 2 ./plugins/ipam/host-local \
    && go test -mod=readonly -p 2 -run '^$' ./plugins/main/loopback ./plugins/main/ptp ./plugins/meta/portmap \
    && mkdir -p /out \
    && GOOS=linux GOARCH="${TARGETARCH}" go build -mod=readonly -p 2 -trimpath -buildvcs=false -ldflags '-X github.com/containernetworking/plugins/pkg/utils/buildversion.BuildVersion=v1.10.0-chaimir.1' -o /out/host-local ./plugins/ipam/host-local \
    && GOOS=linux GOARCH="${TARGETARCH}" go build -mod=readonly -p 2 -trimpath -buildvcs=false -ldflags '-X github.com/containernetworking/plugins/pkg/utils/buildversion.BuildVersion=v1.10.0-chaimir.1' -o /out/loopback ./plugins/main/loopback \
    && GOOS=linux GOARCH="${TARGETARCH}" go build -mod=readonly -p 2 -trimpath -buildvcs=false -ldflags '-X github.com/containernetworking/plugins/pkg/utils/buildversion.BuildVersion=v1.10.0-chaimir.1' -o /out/ptp ./plugins/main/ptp \
    && GOOS=linux GOARCH="${TARGETARCH}" go build -mod=readonly -p 2 -trimpath -buildvcs=false -ldflags '-X github.com/containernetworking/plugins/pkg/utils/buildversion.BuildVersion=v1.10.0-chaimir.1' -o /out/portmap ./plugins/meta/portmap \
    && sha256sum -c /tmp/module-lock

FROM cni-build AS crictl-build
ARG TARGETARCH
ARG HTTP_PROXY
ARG HTTPS_PROXY
ARG NO_PROXY
ARG GO_MODULE_PROXY=
ENV GOMAXPROCS=2 GOTOOLCHAIN=local CGO_ENABLED=0 GODEBUG=http2client=0
ADD --chown=1000:1000 --checksum=sha256:e0433207c55e08ab9e42e2fa3b3df3769ebae7695c145b600d79878be599e08f https://codeload.github.com/kubernetes-sigs/cri-tools/tar.gz/refs/tags/v1.36.0 /tmp/cri-tools.tar.gz
RUN mkdir /src/cri-tools && tar -xzf /tmp/cri-tools.tar.gz --strip-components=1 -C /src/cri-tools && rm /tmp/cri-tools.tar.gz
WORKDIR /src/cri-tools
COPY cri-tools-security-deps.patch /tmp/
RUN git apply --check /tmp/cri-tools-security-deps.patch && git apply /tmp/cri-tools-security-deps.patch
RUN --mount=type=cache,target=/go/pkg,uid=1000,gid=1000 \
    --mount=type=cache,target=/tmp/go-cache,uid=1000,gid=1000 \
    export http_proxy="${HTTP_PROXY}" https_proxy="${HTTPS_PROXY}" no_proxy="${NO_PROXY}" \
    && if [ -n "${GO_MODULE_PROXY}" ]; then export GOPROXY="${GO_MODULE_PROXY}"; fi \
    && sha256sum go.mod go.sum > /tmp/module-lock \
    && go mod download \
    && GOOS=linux GOARCH="${TARGETARCH}" go build -mod=readonly -p 2 -trimpath -buildvcs=false -o /out/crictl \
         -ldflags '-X sigs.k8s.io/cri-tools/pkg/version.Version=1.36.0-chaimir.1' ./cmd/crictl \
    && sha256sum -c /tmp/module-lock

FROM node-os AS runc-build
ARG TARGETARCH
ARG HTTP_PROXY
ARG HTTPS_PROXY
ARG NO_PROXY
ARG GO_MODULE_PROXY=
COPY --from=containerd-build /usr/local/go /usr/local/go
ENV http_proxy=${HTTP_PROXY} https_proxy=${HTTPS_PROXY} no_proxy=${NO_PROXY} \
    GOROOT=/usr/local/go GOPATH=/go PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    GOMAXPROCS=2 GOTOOLCHAIN=local CGO_ENABLED=1 CARGO_BUILD_JOBS=2
ADD --checksum=sha256:e3ee6cd56e1a7ce9c21620d9a3dd04c18211ba369a8bc958c4c546d41f580ed5 https://codeload.github.com/opencontainers/runc/tar.gz/refs/tags/v1.6.0 /tmp/runc.tar.gz
ADD --checksum=sha256:7b1e3a2c3cc0bd9f94187edbb6d1ba9737deb2bf7f724df1ee37653ea405b2b0 https://github.com/cyphar/libpathrs/releases/download/v0.2.6/libpathrs-0.2.6.tar.xz /tmp/libpathrs-0.2.6.tar.xz
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
         build-essential=12.12ubuntu2.26.04.2 gcc=4:15.2.0-5ubuntu1 make=4.4.1-3 pkg-config=2.5.1-4 git=1:2.53.0-1ubuntu1.2 \
         libseccomp-dev=2.6.0-2ubuntu5 rustc=1.93.1ubuntu1 cargo=1.93.1ubuntu1 \
         clang=1:21.1.6-71 lld=1:21.1.6-71 \
    && rm -rf /var/lib/apt/lists/* \
    && mkdir -p /src/runc /src/libpathrs \
    && tar -xzf /tmp/runc.tar.gz --strip-components=1 -C /src/runc \
    && tar -xJf /tmp/libpathrs-0.2.6.tar.xz --strip-components=1 -C /src/libpathrs \
    && rm /tmp/runc.tar.gz
WORKDIR /src/libpathrs
RUN make EXTRA_CARGO_FLAGS=--locked release \
    && ./install.sh --prefix=/usr/local
WORKDIR /src/runc
RUN --mount=type=cache,target=/go/pkg \
    --mount=type=cache,target=/root/.cache/go-build \
    export http_proxy="${HTTP_PROXY}" https_proxy="${HTTPS_PROXY}" no_proxy="${NO_PROXY}" \
    && if [ -n "${GO_MODULE_PROXY}" ]; then export GOPROXY="${GO_MODULE_PROXY}"; fi \
    && sha256sum go.mod go.sum > /tmp/module-lock \
    && go mod download \
    && make runc COMMIT=v1.6.0 EXTRA_VERSION=chaimir.1 EXTRA_FLAGS='-mod=readonly -p 2 -buildvcs=false' \
    && sha256sum -c /tmp/module-lock \
    && mkdir -p /out \
    && install -m 0755 runc /out/runc \
    && install -m 0644 /tmp/libpathrs-0.2.6.tar.xz /out/libpathrs-0.2.6.tar.xz

FROM scratch AS containerd-artifact
COPY --from=containerd-build --chmod=0755 /src/containerd/bin/containerd /src/containerd/bin/ctr /src/containerd/bin/containerd-shim-runc-v2 /usr/local/bin/
COPY --from=containerd-build /src/containerd/LICENSE /LICENSES/containerd/LICENSE
COPY --from=fuse-build --chmod=0755 /out/containerd-fuse-overlayfs-grpc /usr/local/bin/containerd-fuse-overlayfs-grpc
COPY --from=fuse-build /src/fuse-snapshotter/LICENSE /LICENSES/fuse-overlayfs-snapshotter/LICENSE
COPY --from=crictl-build --chmod=0755 /out/crictl /usr/local/bin/crictl
COPY --from=crictl-build /src/cri-tools/LICENSE /LICENSES/cri-tools/LICENSE
COPY --from=cni-build --chmod=0755 /out/host-local /out/loopback /out/ptp /out/portmap /opt/cni/bin/
COPY --from=cni-build /src/cni-plugins/LICENSE /LICENSES/cni-plugins/LICENSE
COPY --from=runc-build --chmod=0755 /out/runc /usr/local/sbin/runc
COPY --from=runc-build /usr/local/lib/libpathrs.so.0.2.6 /usr/local/lib/libpathrs.so.0.2.6
COPY --from=runc-build /out/libpathrs-0.2.6.tar.xz /LICENSES/libpathrs/libpathrs-0.2.6.tar.xz
COPY --from=runc-build /src/runc/LICENSE /LICENSES/runc/LICENSE

FROM node-os AS node
COPY --from=containerd-artifact / /
COPY --from=kubernetes-build --chmod=0755 /out/kubeadm /out/kubelet /out/kubectl /usr/bin/
COPY --from=kubernetes-build /src/kubernetes/LICENSE /LICENSES/kubernetes/LICENSE
RUN ctr oci spec | jq '.hooks.createContainer[.hooks.createContainer | length] |= . + {"path": "/kind/bin/mount-product-files.sh"} | del(.process.rlimits)' > /etc/containerd/cri-base.json \
    && printf 'v1.36.8\n' > /kind/version \
    && ln -s libpathrs.so.0.2.6 /usr/local/lib/libpathrs.so.0 \
    && ln -s libpathrs.so.0 /usr/local/lib/libpathrs.so \
    && ldconfig && containerd --version && ctr --version && containerd-shim-runc-v2 -v \
    && containerd-fuse-overlayfs-grpc invalid invalid 2>&1 | grep -F 'v2.1.7-chaimir.1' \
    && runc --version | grep -F '1.6.0' && crictl --version | grep -F '1.36.0-chaimir.1' \
    && kubeadm version -o short | grep -Fx 'v1.36.8-chaimir.1' \
    && kubelet --version | grep -Fx 'Kubernetes v1.36.8-chaimir.1' \
    && kubectl version --client -o json | grep -F 'v1.36.8-chaimir.1' \
    && test -x /opt/cni/bin/host-local && test -x /opt/cni/bin/loopback \
    && test -x /opt/cni/bin/ptp && test -x /opt/cni/bin/portmap \
    && ldd /usr/local/sbin/runc | grep -F 'libpathrs.so' \
    && ldd /usr/local/sbin/runc | grep -F 'libseccomp.so.2' \
    && runc features | grep -F '"seccomp"' \
    && for plugin in /opt/cni/bin/host-local /opt/cni/bin/loopback /opt/cni/bin/ptp /opt/cni/bin/portmap; do \
         CNI_COMMAND=VERSION CNI_CONTAINERID=version-probe CNI_NETNS=/proc/1/ns/net CNI_IFNAME=eth0 CNI_PATH=/opt/cni/bin "$plugin" </dev/null; \
       done

COPY --from=preload-build /out/default-storage.yaml /kind/manifests/default-storage.yaml
COPY --from=preload-build /out/preload-images.lock /kind/preload-images.lock
COPY --chmod=0755 export-preloads.sh /kind/bin/export-preloads
COPY import-preloads.sh /tmp/import-preloads.sh
COPY --from=preload-build /out/ /preloads/
RUN sed -i 's|registry.k8s.io/pause:3.10"|registry.k8s.io/pause:3.10.2"|' /etc/containerd/config.toml \
    && sh /tmp/import-preloads.sh \
    && rm /tmp/import-preloads.sh && rm -rf /preloads

FROM scratch
LABEL org.opencontainers.image.title="infra/kind-node"
LABEL org.opencontainers.image.description="Kind native node candidate; whole-node security admission required"
COPY --from=node / /
ENV container=docker
STOPSIGNAL SIGRTMIN+3
ENTRYPOINT ["/usr/local/bin/entrypoint", "/sbin/init"]

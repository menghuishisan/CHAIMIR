# 本文件定义 IPFS/Kubo 节点镜像,固定官方源码和原生模块锁并复用最小运行基座。
ARG GO_BUILDER_IMAGE=invalid.invalid/base/go-builder:required
ARG RUNTIME_IMAGE=invalid.invalid/base/runtime-min:required

FROM ${GO_BUILDER_IMAGE} AS kubo-build
ARG TARGETARCH
ARG HTTP_PROXY
ARG HTTPS_PROXY
ARG NO_PROXY
ARG GO_MODULE_PROXY=

ENV GOMAXPROCS=2 GOTOOLCHAIN=local GODEBUG=http2client=0 CGO_ENABLED=0

ADD --chown=1000:1000 --checksum=sha256:b0d7746e5c10b5f911f22bd63b83362ba051db9c66401e7b6c9c32c7a9e0da7b https://codeload.github.com/ipfs/kubo/tar.gz/6be1da369a4706377b06e39bbe698d03b5f3e0b5 /tmp/kubo.tar.gz
RUN mkdir -p /src/kubo \
    && tar -xzf /tmp/kubo.tar.gz --strip-components=1 -C /src/kubo \
    && rm /tmp/kubo.tar.gz
WORKDIR /src/kubo
COPY security-deps.patch /tmp/kubo-security.patch
RUN git apply --check /tmp/kubo-security.patch && git apply /tmp/kubo-security.patch
COPY config-init.go /src/kubo/cmd/chaimir-ipfs-config-init/main.go
RUN --mount=type=cache,target=/go/pkg,uid=1000,gid=1000 \
    --mount=type=cache,target=/tmp/go-cache,uid=1000,gid=1000 \
    export http_proxy="${HTTP_PROXY}" https_proxy="${HTTPS_PROXY}" no_proxy="${NO_PROXY}" \
    && if [ -n "${GO_MODULE_PROXY}" ]; then export GOPROXY="${GO_MODULE_PROXY}"; fi \
    && sha256sum go.mod go.sum > /tmp/kubo-module-lock \
    && go mod download \
    && GOOS=linux GOARCH="${TARGETARCH}" go build -mod=readonly -trimpath \
       -ldflags='-s -w -X github.com/ipfs/kubo.CurrentCommit=6be1da369a4706377b06e39bbe698d03b5f3e0b5' -o /out/ipfs ./cmd/ipfs \
    && GOOS=linux GOARCH="${TARGETARCH}" go build -mod=readonly -trimpath -ldflags='-s -w' -o /out/chaimir-ipfs-config-init ./cmd/chaimir-ipfs-config-init \
    && sha256sum -c /tmp/kubo-module-lock

FROM ${GO_BUILDER_IMAGE} AS entrypoint-build
ARG TARGETARCH
COPY entrypoint.go /src/entrypoint.go
RUN GO111MODULE=off CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH}" go build -trimpath -ldflags='-s -w' -o /out/chaimir-ipfs-entrypoint /src/entrypoint.go \
    && mkdir -p /out/runtime-state/ipfs /out/workspace

FROM ${RUNTIME_IMAGE}
LABEL org.opencontainers.image.title="infra/ipfs"
LABEL org.opencontainers.image.description="Chaimir IPFS Kubo node image"

COPY --from=kubo-build /out/ipfs /usr/local/bin/ipfs
COPY --from=kubo-build /out/chaimir-ipfs-config-init /usr/local/bin/chaimir-ipfs-config-init
COPY --from=entrypoint-build /out/chaimir-ipfs-entrypoint /usr/local/bin/chaimir-ipfs-entrypoint
COPY --chown=1000:1000 --from=entrypoint-build /out/runtime-state /runtime-state
COPY --chown=1000:1000 --from=entrypoint-build /out/workspace /workspace

ENV IPFS_PATH=/runtime-state/ipfs IPFS_TELEMETRY=off
USER 1000:1000
WORKDIR /workspace
EXPOSE 5001 8080
ENTRYPOINT ["/usr/local/bin/chaimir-ipfs-entrypoint"]
CMD ["daemon"]

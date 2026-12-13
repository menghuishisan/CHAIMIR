# 本文件定义 The Graph 索引节点镜像,固定官方源码、原生 TLS 适配和 Cargo 锁。
ARG GO_BUILDER_IMAGE=invalid.invalid/base/go-builder:required

FROM rust:1.100.1-slim-trixie@sha256:391b75c3f92c9be38199a8c5b93a4e05394f1b33e288aac99f327706f918a578 AS graph-build
RUN apt-get -o Acquire::Retries=3 update && apt-get -o Acquire::Retries=3 install -y --no-install-recommends build-essential ca-certificates cmake clang git patch pkg-config protobuf-compiler libprotobuf-dev perl && rm -rf /var/lib/apt/lists/*
ENV CARGO_BUILD_JOBS=1 RUSTUP_TOOLCHAIN=1.100.1
WORKDIR /src
ARG TARGETARCH

ADD --checksum=sha256:358fda522841d39862ad6ea1e5deef51dd8219a88efa63c91494e8170c1e313d https://codeload.github.com/graphprotocol/graph-node/tar.gz/5973cd995c235ff12fe1fc1b60ca21de589486b2 /tmp/graph-node.tar.gz
RUN tar -xzf /tmp/graph-node.tar.gz --strip-components=1 -C /src && rm /tmp/graph-node.tar.gz
COPY native-runtime.patch /tmp/graph-native.patch
RUN git apply --check /tmp/graph-native.patch && git apply /tmp/graph-native.patch
COPY Cargo.lock /src/Cargo.lock
RUN --mount=type=cache,id=chaimir-graph-cargo,target=/usr/local/cargo/registry \
    --mount=type=cache,id=chaimir-graph-git,target=/usr/local/cargo/git \
    --mount=type=cache,id=chaimir-graph-target-$TARGETARCH,target=/src/target \
    sha256sum Cargo.lock > /tmp/graph-cargo-lock \
    && cargo build --locked --release --package graph-node --bin graph-node \
    && sha256sum -c /tmp/graph-cargo-lock \
    && mkdir -p /out \
    && cp target/release/graph-node /out/graph-node \
    && ldd /out/graph-node

FROM ${GO_BUILDER_IMAGE} AS entrypoint-build
ARG TARGETARCH

COPY entrypoint.go /src/entrypoint.go
RUN CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH}" go build -trimpath -ldflags='-s -w' -o /out/chaimir-thegraph-entrypoint /src/entrypoint.go \
    && mkdir -p /out/workspace

FROM gcr.io/distroless/cc-debian13:nonroot@sha256:46bae1955087b0be4992274c775bbc94896c664fad4a45c0ab0cbbb6d4cf47ea

LABEL org.opencontainers.image.title="infra/thegraph-node"
LABEL org.opencontainers.image.description="Chaimir The Graph indexing node image"

COPY --from=graph-build /out/graph-node /usr/local/bin/graph-node
COPY --from=graph-build /src/Cargo.lock /usr/share/chaimir/graph-node/Cargo.lock
COPY --from=entrypoint-build /out/chaimir-thegraph-entrypoint /usr/local/bin/chaimir-thegraph-entrypoint
COPY --chown=1000:1000 --from=entrypoint-build /out/workspace /workspace

USER 1000:1000
WORKDIR /workspace
EXPOSE 8000 8020 8030 8040
ENTRYPOINT ["/usr/local/bin/chaimir-thegraph-entrypoint"]

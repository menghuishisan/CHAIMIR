# 本文件定义跨链桥中继器镜像,薄封装 Hyperlane 官方 relayer agent。
ARG GO_BUILDER_IMAGE=invalid.invalid/base/go-builder:required

FROM ${GO_BUILDER_IMAGE} AS config-build
ARG TARGETARCH
WORKDIR /src/bridge-relayer
COPY config.go .
RUN CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH}" go build -trimpath -ldflags="-s -w" -o /out/chaimir-hyperlane-config ./config.go

FROM ghcr.io/hyperlane-xyz/hyperlane-agent@sha256:ed2a0dcc7ebe7accd2bec88f82ce196bb455f4cf9a4d84d7a9192052b1911551

LABEL org.opencontainers.image.title="infra/bridge-relayer"
LABEL org.opencontainers.image.description="Chaimir Hyperlane bridge relayer image"

USER root
RUN for attempt in 1 2 3 4 5 6 7 8; do \
        rm -rf /var/lib/apt/lists/*; \
        if apt-get -o Acquire::Retries=5 update; then break; fi; \
        if [ "$attempt" -eq 8 ]; then exit 1; fi; \
        sleep $((attempt * 5)); \
    done \
    && DEBIAN_FRONTEND=noninteractive apt-get -o Acquire::Retries=5 install -y --no-install-recommends \
        libssl3=3.0.2-0ubuntu1.29 \
        openssl=3.0.2-0ubuntu1.29 \
    && groupadd --gid 1000 chaimir \
    && useradd --uid 1000 --gid 1000 --home-dir /workspace --create-home --shell /usr/sbin/nologin chaimir \
    && mkdir -p /workspace /runtime-state /hyperlane-config \
    && chown -R 1000:1000 /workspace /runtime-state /hyperlane-config \
    && rm -rf /var/lib/apt/lists/*

COPY entrypoint.sh /usr/local/bin/chaimir-bridge-relayer-entrypoint
COPY --from=config-build /out/chaimir-hyperlane-config /usr/local/bin/chaimir-hyperlane-config
RUN chmod +x /usr/local/bin/chaimir-bridge-relayer-entrypoint

ENV HOME=/workspace
WORKDIR /workspace
USER 1000:1000
ENTRYPOINT ["/usr/local/bin/chaimir-bridge-relayer-entrypoint"]

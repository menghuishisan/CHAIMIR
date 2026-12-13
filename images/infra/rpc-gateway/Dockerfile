# 本文件定义 RPC 网关镜像,复用 Envoy 作为生产级反向代理。
ARG GO_BUILDER_IMAGE=invalid.invalid/base/go-builder:required

FROM ${GO_BUILDER_IMAGE} AS entrypoint-build
ARG TARGETARCH
WORKDIR /src/rpc-gateway
COPY entrypoint.go envoy.yaml ./
RUN CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH}" go build -trimpath -ldflags="-s -w" -o /out/chaimir-rpc-gateway-entrypoint ./entrypoint.go

FROM envoyproxy/envoy:v1.40.2@sha256:8de97e654644827d62afdbf7e1d3dc9fee01a8690d410dd1c63a30dc6b6cecbb

LABEL org.opencontainers.image.title="infra/rpc-gateway"
LABEL org.opencontainers.image.description="Chaimir RPC gateway proxy image"

USER root

RUN apt-get update \
    && apt-get install -y --no-install-recommends apt=2.4.15ubuntu0.1 libapt-pkg6.0=2.4.15ubuntu0.1 \
    && rm -rf /var/lib/apt/lists/* \
    && mkdir -p /workspace && chown 1000:1000 /workspace
COPY --chmod=0755 --from=entrypoint-build /out/chaimir-rpc-gateway-entrypoint /usr/local/bin/chaimir-rpc-gateway-entrypoint

USER 1000:1000
WORKDIR /workspace
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/chaimir-rpc-gateway-entrypoint"]

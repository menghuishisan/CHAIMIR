# 本文件从 Prometheus 官方固定源码构建完整 Web UI 与安全二进制,并放入统一最小运行基座。
ARG GO_BUILDER_IMAGE=invalid.invalid/base/go-builder:required
ARG NODE_BUILDER_IMAGE=invalid.invalid/base/node-builder:required
ARG RUNTIME_IMAGE=invalid.invalid/base/runtime-min:required

FROM ${NODE_BUILDER_IMAGE} AS assets

ARG HTTP_PROXY
ARG HTTPS_PROXY
ARG NO_PROXY

ARG PROMETHEUS_SOURCE_URL=https://github.com/prometheus/prometheus/archive/refs/tags/v3.16.0.tar.gz
ARG PROMETHEUS_SOURCE_SHA256=2709a3bd43f9d15e0cecfc33ab473d011e2a69ab29265b91398cc1b8561403c0

USER root
RUN --mount=type=cache,target=/var/cache/apk,sharing=locked \
    export http_proxy="${HTTP_PROXY}" https_proxy="${HTTPS_PROXY}" no_proxy="${NO_PROXY}" \
    && for attempt in 1 2 3 4 5 6 7 8; do \
        apk add --cache-dir /var/cache/apk --update-cache bash=5.3.9-r2 gzip=1.15-r0 && break; \
        if [ "${attempt}" -eq 8 ]; then exit 1; fi; \
        sleep $((attempt * 3)); \
    done
USER node

# Prometheus 的生产静态资源不发布 source map;限制 Node 堆避免 Docker Desktop 在资源紧张时断开 BuildKit 状态流。
ENV GENERATE_SOURCEMAP=false \
    NODE_OPTIONS=--max-old-space-size=2048

ADD --chown=1000:1000 --chmod=0644 ${PROMETHEUS_SOURCE_URL} /tmp/prometheus-source.tar.gz
RUN echo "${PROMETHEUS_SOURCE_SHA256}  /tmp/prometheus-source.tar.gz" | sha256sum -c - \
    && mkdir -p /src/prometheus \
    && tar -xzf /tmp/prometheus-source.tar.gz -C /src/prometheus --strip-components=1 \
    && rm -f /tmp/prometheus-source.tar.gz

WORKDIR /src/prometheus/web/ui
RUN --mount=type=cache,target=/src/.pnpm-store,uid=1000,gid=1000 \
    export http_proxy="${HTTP_PROXY}" https_proxy="${HTTPS_PROXY}" no_proxy="${NO_PROXY}" \
    && pnpm install --frozen-lockfile --store-dir /src/.pnpm-store \
    && (cd react-app && pnpm install --frozen-lockfile --store-dir /src/.pnpm-store) \
    && pnpm run build

WORKDIR /src/prometheus
RUN scripts/compress_assets.sh

FROM ${GO_BUILDER_IMAGE} AS build
ARG TARGETARCH

ARG HTTP_PROXY
ARG HTTPS_PROXY
ARG NO_PROXY

ARG PROMETHEUS_VERSION=3.16.0
ARG PROMETHEUS_COMMIT=e2e28adeee2c5883d000fc82aca6008cfbf7e96d
ARG GO_MODULE_PROXY=https://proxy.golang.org|direct

# 将源码构建限制在受控 Docker Engine 的内存边界内。
ENV GOMEMLIMIT=768MiB \
    GOGC=50 \
    GOPROXY=${GO_MODULE_PROXY}

COPY --from=assets --chown=1000:1000 /src/prometheus /src/prometheus
WORKDIR /src/prometheus
RUN --mount=type=cache,target=/go/pkg,uid=1000,gid=1000 \
    --mount=type=cache,target=/tmp/go-cache,uid=1000,gid=1000 \
    export http_proxy="${HTTP_PROXY}" https_proxy="${HTTPS_PROXY}" no_proxy="${NO_PROXY}" \
    && for attempt in 1 2 3 4 5 6 7 8; do \
        if timeout 1800 go get github.com/klauspost/compress@v1.20.5 golang.org/x/crypto@v0.60.0 golang.org/x/net@v0.63.0 golang.org/x/text@v0.44.0 google.golang.org/grpc@v1.85.0; then \
            break; \
        fi; \
        if [ "${attempt}" -eq 8 ]; then exit 1; fi; \
        sleep $((attempt * 3)); \
    done \
    && go mod tidy \
    && mkdir -p /out/data \
    && common_ldflags="-s -w -X github.com/prometheus/common/version.Version=${PROMETHEUS_VERSION} -X github.com/prometheus/common/version.Revision=${PROMETHEUS_COMMIT} -X github.com/prometheus/common/version.Branch=HEAD -X github.com/prometheus/common/version.BuildUser=chaimir -X github.com/prometheus/common/version.BuildDate=19700101-00:00:00" \
    && ( \
        timeout 1800 env CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH}" GOMAXPROCS=1 go build -p=1 -tags netgo,builtinassets -trimpath -ldflags="${common_ldflags}" -o /out/prometheus ./cmd/prometheus & \
        build_pid=$!; \
        while kill -0 "$build_pid" 2>/dev/null; do echo "prometheus-go-build heartbeat"; sleep 30; done; \
        wait "$build_pid" \
    ) \
    && ( \
        timeout 1800 env CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH}" GOMAXPROCS=1 go build -p=1 -tags netgo,builtinassets -trimpath -ldflags="${common_ldflags}" -o /out/promtool ./cmd/promtool & \
        build_pid=$!; \
        while kill -0 "$build_pid" 2>/dev/null; do echo "prometheus-promtool-build heartbeat"; sleep 30; done; \
        wait "$build_pid" \
    )

FROM ${RUNTIME_IMAGE}

LABEL org.opencontainers.image.title="infra/prometheus"
LABEL org.opencontainers.image.description="Chaimir Prometheus source build"

COPY --from=build /out/prometheus /bin/prometheus
COPY --from=build /out/promtool /bin/promtool
COPY --from=build --chown=65532:65532 /src/prometheus/documentation/examples/prometheus.yml /etc/prometheus/prometheus.yml
COPY --from=build --chown=65532:65532 /out/data /prometheus

USER nonroot:nonroot
WORKDIR /prometheus
EXPOSE 9090
VOLUME ["/prometheus"]
ENTRYPOINT ["/bin/prometheus"]
CMD ["--config.file=/etc/prometheus/prometheus.yml", "--storage.tsdb.path=/prometheus"]

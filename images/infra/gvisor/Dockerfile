# 完整节点运行时交付包；从准确对应稳定版的官方生成源码原生重建。
ARG GO_BUILDER_IMAGE=invalid.invalid/base/go-builder:required
FROM ${GO_BUILDER_IMAGE} AS gvisor-build
ARG TARGETARCH
ARG HTTP_PROXY
ARG HTTPS_PROXY
ARG NO_PROXY
ARG GO_MODULE_PROXY=
ENV GOMAXPROCS=2 GOTOOLCHAIN=local CGO_ENABLED=0 GODEBUG=http2client=0
ADD --chown=1000:1000 --checksum=sha256:73c314756424d296af4da36809e486c7a1eb655b66230662677d9098c4405573 https://codeload.github.com/gvisor/gvisor/tar.gz/f39412928ae8f0b84806dd97dfd5c19ed5ec9abf /tmp/gvisor.tar.gz
RUN mkdir /src/gvisor && tar -xzf /tmp/gvisor.tar.gz --strip-components=1 -C /src/gvisor && rm /tmp/gvisor.tar.gz
WORKDIR /src/gvisor
COPY security-deps.patch native-api.patch /tmp/
RUN git apply --check /tmp/security-deps.patch /tmp/native-api.patch \
    && git apply /tmp/security-deps.patch /tmp/native-api.patch
RUN --mount=type=cache,target=/go/pkg,uid=1000,gid=1000 \
    --mount=type=cache,target=/tmp/go-cache,uid=1000,gid=1000 \
    export http_proxy="${HTTP_PROXY}" https_proxy="${HTTPS_PROXY}" no_proxy="${NO_PROXY}" \
    && if [ -n "${GO_MODULE_PROXY}" ]; then export GOPROXY="${GO_MODULE_PROXY}"; fi \
    && sha256sum go.mod go.sum > /tmp/module-lock \
    && go mod download \
    && go test -mod=readonly -p 2 ./runsc/cgroup ./pkg/shim/v1/proc \
    && mkdir -p /out/gvisor-bin \
    && for spec in runsc:runsc shim:containerd-shim-runsc-v1 \
         runsc/checkpointgofer:gvisor-bin/checkpointgofer \
         runsc/cmd/metricserver:gvisor-bin/runsc-metric-server \
         runsc/cmd/netgofer:gvisor-bin/runsc-netgofer \
         runsc/cmd/sentry:gvisor-bin/gvisor_sentry; do \
         package="${spec%%:*}"; output="${spec#*:}"; \
         GOOS=linux GOARCH="${TARGETARCH}" go build -mod=readonly -p 2 -trimpath \
           -ldflags='-buildid= -s -w -X gvisor.dev/gvisor/runsc/version.version=release-20261130.0-chaimir.1' \
           -o "/out/$output" "./$package" || exit 1; \
       done \
    && sha256sum -c /tmp/module-lock

FROM alpine:3.25@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc AS c-build
RUN apk add --no-cache gcc=15.2.0-r9 musl-dev=1.2.6-r7 linux-headers=7.2.1-r0 binutils=2.45.1-r1
COPY --from=gvisor-build /src/gvisor/runsc/fdparking/fdparking.c /src/fdparking.c
COPY --from=gvisor-build /src/gvisor/runsc/prewarmer/prewarmer.c /src/prewarmer.c
COPY --from=gvisor-build /src/gvisor/runsc/procumounter/procumounter.c /src/procumounter.c
# 原生三个 C 辅助程序保持 freestanding/static；其中两个须在单个 4 KiB 页内。
RUN mkdir /out && for spec in fdparking:runsc-fd-parking prewarmer:gvisor-sentry-prewarmer procumounter:gvisor-proc-umounter; do \
      source="${spec%%:*}"; output="${spec#*:}"; \
      gcc -Os -fno-pie -no-pie -ffreestanding -fno-sanitize=all -fno-stack-protector \
        -fno-asynchronous-unwind-tables -fno-unwind-tables -static -nostdlib -nostartfiles \
        -Wl,--build-id=none -Wl,--gc-sections -Wl,-n -Wl,-s -o "/out/$output" "/src/$source.c" || exit 1; \
      if readelf -l "/out/$output" | grep -q INTERP; then exit 1; fi; \
    done \
    && test "$(wc -c < /out/gvisor-sentry-prewarmer)" -le 4096 \
    && test "$(wc -c < /out/gvisor-proc-umounter)" -le 4096

FROM scratch
LABEL org.opencontainers.image.title="infra/gvisor"
LABEL org.opencontainers.image.description="Complete source-built gVisor node runtime artifact"
COPY --from=gvisor-build --chmod=0755 /out/ /usr/local/bin/
COPY --from=c-build --chmod=0755 /out/ /usr/local/bin/gvisor-bin/
COPY --from=gvisor-build /src/gvisor/LICENSE /src/gvisor/AUTHORS /usr/share/licenses/gvisor/
ENV PATH=/usr/local/bin
USER 1000:1000
ENTRYPOINT ["/usr/local/bin/runsc"]
CMD ["--version"]
